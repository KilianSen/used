package power

import (
	"testing"
	"time"
)

func TestBootTypeSince(t *testing.T) {
	if n, ok := bootTypeSince(time.Now().Add(time.Hour)); ok {
		t.Fatalf("event from the future: %q", n)
	}
	n, ok := bootTypeSince(time.Time{}.AddDate(2000, 0, 0))
	t.Logf("newest boot type %q (found %v)", n, ok) // the log may have been cleared
}
