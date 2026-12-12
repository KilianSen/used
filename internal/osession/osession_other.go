//go:build !windows && !linux && !darwin

package osession

func list() []Info               { return nil }
func idOfPID(int) (string, bool) { return "", false }
