// Package sysdir guards the system daemon's directory (config, token,
// machine ID, log). The daemon runs as root/SYSTEM and trusts what's in it,
// so it must be writable by administrators only: on Windows ProgramData lets
// any user create subfolders, and a folder a user created first stays theirs.
//
//   - Ensure (install, as admin): create the directory admin-owned with a
//     protected ACL, or accept an existing one only if admins own it.
//   - Check (daemon start): refuse to run on a directory others can write.
//   - WritePrivate / Write: create files atomically with their final
//     permissions (no window in which a user can open a secret).
package sysdir

import (
	"fmt"
	"os"
	"path/filepath"
)

// Insecure is returned when the directory or a file in it isn't admin-only.
type Insecure struct{ Path, Why string }

func (e *Insecure) Error() string {
	return fmt.Sprintf("%s is not safe for the system daemon (%s): remove it, then run `used install --system` again", e.Path, e.Why)
}

// testing: USED_SYSTEM_DIR points the system daemon at a scratch dir that
// an ordinary user owns; skip ownership checks there.
func testMode() bool { return os.Getenv("USED_SYSTEM_DIR") != "" }

// Ensure creates dir for the system daemon or verifies an existing one.
func Ensure(dir string) error {
	if testMode() {
		return os.MkdirAll(dir, 0o755)
	}
	if _, err := os.Lstat(dir); os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return err
		}
		if err := create(dir); err != nil {
			return err
		}
	}
	return Check(dir)
}

// Check verifies dir and everything directly in it is admin-only.
func Check(dir string) error {
	if testMode() {
		return nil
	}
	if err := checkOne(dir, true); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := checkOne(filepath.Join(dir, e.Name()), false); err != nil {
			return err
		}
	}
	return nil
}

// WritePrivate writes a file only admins can read (secrets: config, token).
func WritePrivate(path string, data []byte) error { return writeAtomic(path, data, true) }

// MakePrivate re-writes an existing file as private (repairs files written
// by older versions with looser permissions). A missing file is fine.
func MakePrivate(path string) error {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return WritePrivate(path, b)
}

// Write writes a file everyone may read but only admins change.
func Write(path string, data []byte) error { return writeAtomic(path, data, false) }
