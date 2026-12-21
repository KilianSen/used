package power

import (
	"testing"
	"time"
)

func TestRanAfter(t *testing.T) {
	boot := BootTime()
	if RanAfter(boot.Add(-time.Minute), boot) {
		t.Fatal("no time in between, but it ran")
	}
	t.Logf("System log has entries from the 30 days before the boot: %v", RanAfter(boot.AddDate(0, 0, -30), boot))
}

func TestBootTypeSince(t *testing.T) {
	if n, ok := bootTypeSince(time.Now().Add(time.Hour)); ok {
		t.Fatalf("event from the future: %q", n)
	}
	n, ok := bootTypeSince(time.Time{}.AddDate(2000, 0, 0))
	t.Logf("newest boot type %q (found %v)", n, ok) // the log may have been cleared
}
