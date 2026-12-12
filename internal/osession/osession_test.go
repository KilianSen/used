package osession

import (
	"os"
	"testing"
)

// Smoke test: whatever the OS reports must be self-consistent.
func TestListConsistent(t *testing.T) {
	for _, s := range List() {
		if s.ID == "" || s.User == "" {
			t.Errorf("incomplete session %+v", s)
		}
		if !Alive(s.ID) {
			t.Errorf("listed session %s not alive", s.ID)
		}
	}
	if s, ok := OfPID(os.Getpid()); ok {
		t.Logf("this test runs in session %+v", s)
	}
}
