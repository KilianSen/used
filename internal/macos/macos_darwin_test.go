//go:build darwin

package macos

import "testing"

func TestValues(t *testing.T) {
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	defer Pool()()
	s := Str("häh")
	defer Release(s)
	if got := String(s); got != "häh" {
		t.Errorf("String = %q", got)
	}
	if Bool(s) || Int(s) != 0 {
		t.Error("a string is neither true nor a number")
	}
	if Bool(0) || Int(0) != 0 || String(0) != "" {
		t.Error("NULL must be false, 0 and empty")
	}
}
