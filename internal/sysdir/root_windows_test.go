package sysdir

import "golang.org/x/sys/windows"

// isRoot: the temp dir's owner (this user) counts as trusted if it's an admin.
func isRoot() bool {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	return err == nil && isLocalAdmin(u.User.Sid)
}
