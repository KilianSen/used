package power

import (
	"context"
	"testing"
	"time"
)

func TestClocks(t *testing.T) {
	if b := BootTime(); b.IsZero() || !b.Before(time.Now()) {
		t.Fatalf("boot time %v", b)
	}
	a := Slept()
	time.Sleep(50 * time.Millisecond)
	if b := Slept(); a < 0 || (b-a).Abs() > 100*time.Millisecond {
		t.Fatalf("slept %v then %v while awake", a, b)
	}
}

func TestShuttingDown(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	child, stop := context.WithCancel(ctx)
	defer stop()
	cancel(ErrShutdown)
	if !ShuttingDown(child) {
		t.Fatal("cause not seen through a child context")
	}
	plain, stop := context.WithCancel(context.Background())
	stop()
	if ShuttingDown(plain) {
		t.Fatal("a plain stop read as a machine shutdown")
	}
}

func TestLastShutdown(t *testing.T) {
	now := time.Date(2027, 1, 2, 8, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"shutdown  ~                         Thu Dec 31 23:10 \nshutdown  ~      Wed Dec 30 20:00\n\nwtmp begins Fri Jan  2 12:00\n": time.Date(2026, 12, 31, 23, 10, 0, 0, time.UTC),
		"shutdown time                              Fri Jan  1 09:05\n":                                                              time.Date(2027, 1, 1, 9, 5, 0, 0, time.UTC),
	} {
		if got, ok := lastShutdown(in, now); !ok || !got.Equal(want) {
			t.Errorf("%q: %v %v, want %v", in, got, ok, want)
		}
	}
	if _, ok := lastShutdown("\nwtmp begins Fri Jan  2 12:00\n", now); ok {
		t.Error("no shutdown recorded, but one was found")
	}
}
