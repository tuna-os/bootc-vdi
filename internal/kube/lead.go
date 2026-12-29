package kube

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"sync/atomic"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	coordination "k8s.io/client-go/kubernetes/typed/coordination/v1"
	"k8s.io/client-go/tools/leaderelection"
	"k8s.io/client-go/tools/leaderelection/resourcelock"

	"github.com/tuna-os/bootc-vdi/deploy"
)

// Election has one of several controllers work while the others wait.
type Election struct {
	client coordination.LeasesGetter
	home   string
	id     string
	// Another one takes over when it saw no sign of life for lease. The one that
	// cannot give a sign stops after renew, so there are never two.
	lease, renew, retry time.Duration
	elector             atomic.Pointer[leaderelection.LeaderElector]
}

// Election is over the Lease in the namespace home.
func (c *Cluster) Election(home string) (*Election, error) {
	client, err := coordination.NewForConfig(c.cfg)
	if err != nil {
		return nil, err
	}
	host, err := os.Hostname() // the name of the Pod
	if err != nil {
		return nil, err
	}
	return &Election{
		client: client, home: home, id: host + "_" + rand.Text(),
		lease: 30 * time.Second, renew: 20 * time.Second, retry: 5 * time.Second,
	}, nil
}

// HasLeader reports whether some controller works, as far as this one saw.
func (e *Election) HasLeader() bool {
	le := e.elector.Load()
	return le != nil && le.GetLeader() != ""
}

// Run waits until this controller is the one that works, and calls work. It ends
// with ctx, or with an error when another controller may work now. The Lease is
// free for the next one only after work has ended.
func (e *Election) Run(ctx context.Context, work func(context.Context)) error {
	const (
		works = iota + 1
		gaveUp
	)
	var state atomic.Int32
	electing, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()
	done := make(chan struct{})
	le, err := leaderelection.NewLeaderElector(leaderelection.LeaderElectionConfig{
		Name: deploy.Name,
		Lock: &resourcelock.LeaseLock{
			LeaseMeta: metav1.ObjectMeta{Name: deploy.Name, Namespace: e.home}, Client: e.client,
			LockConfig: resourcelock.ResourceLockConfig{Identity: e.id},
		},
		LeaseDuration: e.lease, RenewDeadline: e.renew, RetryPeriod: e.retry, ReleaseOnCancel: true,
		Callbacks: leaderelection.LeaderCallbacks{
			OnStartedLeading: func(holding context.Context) {
				defer close(done)
				defer stop()
				if !state.CompareAndSwap(0, works) {
					return
				}
				working, end := context.WithCancel(holding)
				defer end()
				defer context.AfterFunc(ctx, end)()
				work(working)
			},
			OnStoppedLeading: func() {},
		},
	})
	if err != nil {
		return err
	}
	e.elector.Store(le)
	defer context.AfterFunc(ctx, func() {
		if state.CompareAndSwap(0, gaveUp) {
			stop()
		}
	})()
	le.Run(electing)
	if state.Load() == gaveUp {
		return nil
	}
	<-done
	if ctx.Err() == nil {
		return errors.New("this controller could not renew its Lease, so another one may work now")
	}
	return nil
}
