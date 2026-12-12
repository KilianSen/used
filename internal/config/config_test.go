package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogonIsInput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	for val, ok := range map[string]bool{"auto": true, "always": true, "never": true, "sometimes": false} {
		_ = os.WriteFile(path, []byte("[presence]\nlogon_is_input = \""+val+"\"\n"), 0o644)
		c, err := Load(path)
		if ok != (err == nil) || ok && c.Presence.LogonIsInput != val {
			t.Errorf("%s: %v %q", val, err, c.Presence.LogonIsInput)
		}
	}
	if c, _ := Default(""); c.Presence.LogonIsInput != "auto" {
		t.Errorf("default %q", c.Presence.LogonIsInput)
	}
}

func TestSystemScope(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("USED_SYSTEM_DIR", dir)
	t.Setenv("USED_CONFIG", "")
	t.Setenv("USED_SYSTEM_SOCKET", "")
	c, err := LoadSystem()
	if err != nil || !c.System {
		t.Fatalf("LoadSystem: %v %+v", err, c.System)
	}
	if c.SocketPath() != SystemSocket() || strings.Contains(SystemSocket(), dir) {
		t.Errorf("socket %s", c.SocketPath())
	}
	id := c.MachineID()
	if b, _ := os.ReadFile(filepath.Join(dir, "machine-id")); string(b) != id || id == "" {
		t.Errorf("machine id %q, file %q", id, b)
	}
}
