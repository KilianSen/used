package main

import (
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KilianSen/used/internal/apitls"
	"github.com/KilianSen/used/internal/config"
)

// remoteEnv points the CLI at api, with a local admin token lying around.
func remoteEnv(t *testing.T, api, token, fingerprint string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "token"), []byte("local-admin-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("USED_SYSTEM_DIR", dir)
	t.Setenv("USED_SOCKET", "")
	t.Setenv("USED_API", api)
	t.Setenv("USED_TOKEN", token)
	t.Setenv("USED_FINGERPRINT", fingerprint)
}

func TestRemoteTokens(t *testing.T) {
	var auth string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
	}))
	defer s.Close()
	for token, want := range map[string]string{"used_abc": "Bearer used_abc", "": ""} {
		remoteEnv(t, s.URL+"/", token, "")
		if err := dial(config.Config{}).get("/v1/status", nil); err != nil {
			t.Fatal(err)
		}
		if auth != want {
			t.Errorf("sent %q, want %q", auth, want)
		}
	}
	// Local endpoints get the local token or none, never USED_TOKEN.
	remoteEnv(t, s.URL, "used_abc", "")
	for _, c := range []*client{dialLocal(config.Config{}), dial(config.Config{System: true})} {
		for i, tg := range c.targets {
			if want := []string{"local-admin-token", ""}[i]; tg.token != want || tg.base != "http://used" {
				t.Errorf("target %d: %q %q", i, tg.token, tg.base)
			}
		}
	}
}

func TestRemoteNoRedirect(t *testing.T) {
	reached := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer other.Close()
	s := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer s.Close()
	remoteEnv(t, s.URL, "used_abc", "")
	var se *statusErr
	if err := dial(config.Config{}).get("/v1/status", nil); !errors.As(err, &se) || se.code != 307 {
		t.Errorf("got %v", err)
	}
	if reached {
		t.Error("followed the redirect")
	}
}

func TestRemoteTLS(t *testing.T) {
	cert, fp, err := apitls.Load(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests++ }))
	s.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	s.StartTLS()
	defer s.Close()
	// Without a pin the system roots decide, and they don't know it.
	for pin, ok := range map[string]bool{fp: true, strings.ToUpper(fp): true, strings.Repeat("0", 64): false, "": false} {
		requests = 0
		remoteEnv(t, s.URL, "used_abc", pin)
		err := dial(config.Config{}).get("/v1/status", nil)
		if (err == nil) != ok || (requests == 1) != ok {
			t.Errorf("pin %q: %v, %d requests", pin, err, requests)
		}
	}
}

func TestRemoteAddress(t *testing.T) {
	pin := strings.Repeat("a", 64)
	for _, tc := range []struct {
		api, pin string
		ok       bool
	}{
		{"http://127.0.0.1:9427", "", true},
		{"http://[::1]:9427", "", true},
		{"http://localhost:9427", "", true},
		{"http://Host.Docker.Internal:9427", "", true},
		{"https://nas.example:9427", "", true},
		{"https://nas.example:9427", pin, true},
		{"https://nas.example:9427", "abc", false},
		{"http://127.0.0.1:9427", pin, false},
		{"http://172.17.0.1:9427", "", false},
		{"http://localhost.evil.example:9427", "", false},
		{"http://127.0.0.1@evil.example:9427", "", false},
		{"https://user:pw@nas.example:9427", "", false},
		{"https://nas.example:9427/api", "", false},
		{"nas.example:9427", "", false},
		{"unix:///run/used.sock", "", false},
		{"https://", "", false},
	} {
		remoteEnv(t, tc.api, "used_abc", tc.pin)
		c := dial(config.Config{})
		if (c.err == nil) != tc.ok {
			t.Errorf("%s pin %q: %v", tc.api, tc.pin, c.err)
		}
		if !tc.ok {
			if err := c.get("/v1/status", nil); err == nil || errors.Is(err, errNoDaemon) {
				t.Errorf("%s: request gave %v", tc.api, err)
			}
		}
	}
}
