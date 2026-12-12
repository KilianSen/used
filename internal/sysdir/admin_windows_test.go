package sysdir

import (
	"testing"

	"golang.org/x/sys/windows"
)

func TestIsLocalAdmin(t *testing.T) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("this user is a local admin: %t", isLocalAdmin(u.User.Sid))
	guest, err := windows.CreateWellKnownSid(windows.WinBuiltinGuestsSid)
	if err == nil && isLocalAdmin(guest) {
		t.Error("the Guests group counted as an admin user")
	}
}
