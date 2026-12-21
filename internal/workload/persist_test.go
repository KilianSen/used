package workload

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestLeasesSurviveRestart(t *testing.T) {
	var disk []byte
	save := func(b []byte) error { disk = b; return nil }
	start := func(data []byte) *Registry {
		r, _ := NewRegistry(nil, time.Hour)
		if err := r.Persist(data, save); err != nil {
			t.Fatal(err)
		}
		return r
	}
	r := start(nil)
	job, _ := r.AddDetached("job", "tok", 0, nil)
	mine, _ := r.Add("mine", os.Getpid(), 0, nil)

	r = start(disk)
	if l, ok := r.Get(job.ID); !ok || l.Owner != "tok" {
		t.Fatalf("detached: %+v %v", l, ok)
	}
	if _, ok := r.Get(mine.ID); !ok {
		t.Fatal("lease of a running process lost")
	}
	if _, ok := r.Remove(job.ID); !ok || len(start(disk).Leases()) != 1 {
		t.Fatal("removal not saved")
	}
	// The same PID, but another process by now.
	other := strings.Replace(string(disk), `"started":`, `"started":1`, 1)
	if n := len(start([]byte(other)).Leases()); n != 0 {
		t.Fatalf("%d leases for a reused PID", n)
	}
}
