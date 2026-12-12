//go:build !windows

package sysdir

import (
	"os"
	"path/filepath"
	"syscall"
)

func create(dir string) error { return os.Mkdir(dir, 0o755) }

// checkOne: owned by root, not writable by group or others, not a symlink.
func checkOne(path string, isDir bool) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return &Insecure{path, "symlink"}
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid != 0 {
		return &Insecure{path, "not owned by root"}
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return &Insecure{path, "writable by group or others"}
	}
	if isDir && !fi.IsDir() {
		return &Insecure{path, "not a directory"}
	}
	return nil
}

func writeAtomic(path string, data []byte, private bool) error {
	mode := os.FileMode(0o644)
	if private {
		mode = 0o600
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(mode); err != nil { // before any data is in it
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
