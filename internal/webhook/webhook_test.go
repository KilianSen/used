package webhook

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/KilianSen/used/internal/bus"
)

func TestQueueDropsHeartbeatsFirst(t *testing.T) {
	q := &queue{max: 3}
	q.push(bus.Msg{Type: "state.changed", ID: "s1"})
	q.push(bus.Msg{Type: "heartbeat", ID: "h1"})
	q.push(bus.Msg{Type: "heartbeat", ID: "h2"})
	if d, ok := q.push(bus.Msg{Type: "state.changed", ID: "s2"}); !ok || d.ID != "h1" {
		t.Fatalf("dropped %v %t, want the oldest heartbeat", d, ok)
	}
	q.push(bus.Msg{Type: "workload.started", ID: "w1"}) // drops h2
	if d, ok := q.push(bus.Msg{Type: "state.changed", ID: "s3"}); !ok || d.ID != "s1" {
		t.Fatalf("no heartbeat left: dropped %v, want the oldest event", d)
	}
	var order []string
	for m, ok := q.pop(); ok; m, ok = q.pop() {
		order = append(order, m.ID)
	}
	if got := len(order); got != 3 || order[0] != "s2" || order[2] != "s3" {
		t.Fatalf("order %v", order)
	}
}

// An event the endpoint rejects must not block the ones behind it; one that
// fails for another reason is retried, in order.
func TestRejectedEventIsDropped(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   []string // deliveries, in order
	}{
		{http.StatusBadRequest, []string{"e1", "e2"}},
		{http.StatusRequestEntityTooLarge, []string{"e1", "e2"}},
		{http.StatusUnprocessableEntity, []string{"e1", "e2"}},
		{http.StatusUnauthorized, []string{"e1", "e1", "e2"}},
		{http.StatusInternalServerError, []string{"e1", "e1", "e2"}},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			t.Parallel()
			got := make(chan string, 10)
			first := true // requests come one at a time
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if first {
					first = false
					w.WriteHeader(tc.status)
				}
				got <- r.Header.Get("X-Used-Delivery")
			}))
			defer srv.Close()
			s, err := New(Config{URL: srv.URL}, slog.New(slog.DiscardHandler))
			if err != nil {
				t.Fatal(err)
			}
			events := make(chan bus.Msg, 2)
			events <- bus.Msg{Type: "state.changed", ID: "e1"}
			events <- bus.Msg{Type: "state.changed", ID: "e2"}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go s.Run(ctx, events)
			for i, want := range tc.want {
				select {
				case id := <-got:
					if id != want {
						t.Fatalf("delivery %d: got %s, want %s", i, id, want)
					}
				case <-time.After(10 * time.Second):
					t.Fatalf("delivery %d: none, want %s", i, want)
				}
			}
		})
	}
}
