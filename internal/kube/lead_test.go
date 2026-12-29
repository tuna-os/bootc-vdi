package kube

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func election(client *k8sfake.Clientset, id string) *Election {
	return &Election{client: client.CoordinationV1(), home: "ctl", id: id, lease: 30 * time.Second, renew: 20 * time.Second, retry: 5 * time.Second}
}

// install makes the Lease without a holder.
func emptyLease() *coordinationv1.Lease {
	return &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: "bootc-vdi", Namespace: "ctl"}}
}

// The second controller begins only after the work of the first one has ended,
// although that takes a while.
func TestNextControllerWaitsForTheWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := k8sfake.NewClientset(emptyLease())
		var working atomic.Int32
		var order []string
		var last time.Time
		var mu sync.Mutex
		work := func(id string) func(context.Context) {
			return func(ctx context.Context) {
				if working.Add(1) != 1 {
					t.Errorf("%s works beside another one", id)
				}
				mu.Lock()
				order, last = append(order, id), time.Now()
				mu.Unlock()
				<-ctx.Done()
				time.Sleep(10 * time.Second) // it finishes a step
				working.Add(-1)
			}
		}
		var all sync.WaitGroup
		run := func(e *Election) context.CancelFunc {
			ctx, stop := context.WithCancel(t.Context())
			all.Go(func() {
				if err := e.Run(ctx, work(e.id)); err != nil {
					t.Error(e.id, err)
				}
			})
			return stop
		}
		one, two := election(client, "one"), election(client, "two")
		if two.HasLeader() {
			t.Error("a leader before the start")
		}
		stopOne := run(one)
		time.Sleep(time.Second)
		stopTwo := run(two)
		time.Sleep(5 * time.Minute)
		if !two.HasLeader() || working.Load() != 1 {
			t.Error("the first one does not work, or the second one does not know it")
		}
		stopOne()
		stopped := time.Now()
		time.Sleep(time.Minute)
		mu.Lock()
		// 10 seconds of work, and then no wait for the end of the Lease.
		if took := last.Sub(stopped); len(order) != 2 || order[1] != "two" || took < 10*time.Second || took > 25*time.Second {
			t.Errorf("%q, the next one after %s", order, took)
		}
		mu.Unlock()
		stopTwo()
		all.Wait()
	})
}

// One that cannot reach Kubernetes stops its work before another may begin.
func TestControllerThatCannotRenewStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := k8sfake.NewClientset(emptyLease())
		var away atomic.Bool
		client.PrependReactor("*", "leases", func(k8stesting.Action) (bool, runtime.Object, error) {
			if away.Load() {
				return true, nil, errors.New("no answer")
			}
			return false, nil, nil
		})
		var cut, ended time.Time
		ran := make(chan error, 1)
		go func() {
			ran <- election(client, "one").Run(t.Context(), func(ctx context.Context) {
				<-ctx.Done()
				ended = time.Now()
			})
		}()
		time.Sleep(time.Minute)
		cut = time.Now()
		away.Store(true)
		if err := <-ran; err == nil {
			t.Error("no error, so Kubernetes would not start it again")
		}
		if took := ended.Sub(cut); took <= 0 || took >= 30*time.Second {
			t.Errorf("it worked for %s without the Lease", took)
		}
	})
}

func TestControllerThatNeverWorkedStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := k8sfake.NewClientset(emptyLease())
		first, stopFirst := context.WithCancel(t.Context())
		var all sync.WaitGroup
		all.Go(func() { _ = election(client, "one").Run(first, func(ctx context.Context) { <-ctx.Done() }) })
		time.Sleep(time.Second)
		ctx, stop := context.WithCancel(t.Context())
		all.Go(func() {
			if err := election(client, "two").Run(ctx, func(context.Context) { t.Error("two works") }); err != nil {
				t.Error(err)
			}
		})
		time.Sleep(time.Minute)
		stop()
		time.Sleep(time.Second)
		stopFirst()
		all.Wait()
	})
}
