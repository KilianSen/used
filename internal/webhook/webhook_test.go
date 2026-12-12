package webhook

import (
	"testing"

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
