package flightctl

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"
)

func TestTriesAgain(t *testing.T) {
	for _, test := range []struct {
		name  string
		codes []int // the answers; 0 is a connection that breaks
		do    func(context.Context, *Client) error
		calls int
		ok    bool
	}{
		{"busy", []int{429, 429, 200}, read, 3, true},
		{"away for a moment", []int{503, 200}, read, 2, true},
		{"broken connection", []int{0, 200}, read, 2, true},
		{"away", []int{503, 502, 504, 200}, read, 3, false},
		{"not allowed", []int{403, 200}, read, 1, false},
		{"our mistake", []int{500, 200}, read, 1, false},
		{"labels", []int{503, 200}, label, 2, true},
		{"approval, refused", []int{429, 200}, approve, 2, true},
		{"approval that may have arrived", []int{503, 200}, approve, 1, false},
		{"approval, broken connection", []int{0, 200}, approve, 1, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			c := serve(t, func(w http.ResponseWriter, r *http.Request) {
				code := test.codes[calls]
				calls++
				if body, _ := io.ReadAll(r.Body); r.Method != http.MethodGet && len(body) == 0 {
					t.Error("a try without its body")
				}
				if code == 0 {
					panic(http.ErrAbortHandler)
				}
				w.WriteHeader(code)
				_, _ = io.WriteString(w, `{}`)
			})
			c.gap = time.Millisecond
			if err := test.do(t.Context(), c); (err == nil) != test.ok || calls != test.calls {
				t.Errorf("%d calls, %v", calls, err)
			}
		})
	}
}

func read(ctx context.Context, c *Client) error { _, err := c.Device(ctx, "d"); return err }
func label(ctx context.Context, c *Client) error {
	return c.SetLabels(ctx, "d", map[string]string{"a": "b"})
}
func approve(ctx context.Context, c *Client) error { return c.Approve(ctx, "r", nil) }

func TestWaitsAsLongAsTheServerSays(t *testing.T) {
	for after, want := range map[time.Duration]time.Duration{4 * time.Second: 4 * time.Second, time.Hour: longestGap} {
		if gap, again := retryIn(http.MethodGet, &answerError{code: 429, after: after}, time.Second); gap != want || !again {
			t.Errorf("%s: %s %v", after, gap, again)
		}
	}
	// It ends with the program, also in the time between.
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "9")
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	ctx, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	began := time.Now()
	if err := read(ctx, c); err == nil || time.Since(began) > 5*time.Second {
		t.Error(err, time.Since(began))
	}
}
