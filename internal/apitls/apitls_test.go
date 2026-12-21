package apitls

import (
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func load(t *testing.T, dir string, hosts ...string) (tls.Certificate, string) {
	t.Helper()
	cert, fp, err := Load(dir, hosts)
	if err != nil {
		t.Fatal(err)
	}
	return cert, fp
}

func serve(t *testing.T, cert tls.Certificate) *httptest.Server {
	t.Helper()
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	s.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func TestLoadIsStable(t *testing.T) {
	dir := t.TempDir()
	cert, fp := load(t, dir, "172.17.0.1", "0.0.0.0", "", "nas.example", "not a name")
	if _, again := load(t, dir, "10.0.0.1"); again != fp {
		t.Error("another host list changed the certificate")
	}
	if got, err := Fingerprint(filepath.Join(dir, "api.crt")); err != nil || got != fp || len(fp) != 64 || strings.ToLower(fp) != fp {
		t.Errorf("fingerprint %q %q %v", got, fp, err)
	}
	for _, h := range []string{"172.17.0.1", "nas.example", "localhost", "127.0.0.1", "::1", "host.docker.internal"} {
		if err := cert.Leaf.VerifyHostname(h); err != nil {
			t.Error(err)
		}
	}
	for _, ip := range cert.Leaf.IPAddresses {
		if ip.IsUnspecified() {
			t.Error("0.0.0.0 is in the certificate")
		}
	}
}

func TestLoadAtOnce(t *testing.T) {
	dir := t.TempDir()
	fps := make([]string, 8)
	var wg sync.WaitGroup
	for i := range fps {
		wg.Go(func() { _, fps[i], _ = Load(dir, nil) })
	}
	wg.Wait()
	for _, fp := range fps {
		if fp == "" || fp != fps[0] {
			t.Fatalf("different certificates: %q", fps)
		}
	}
}

func TestLoadBrokenPair(t *testing.T) {
	other := t.TempDir()
	load(t, other)
	otherKey, _ := os.ReadFile(filepath.Join(other, "api.key"))
	for name, damage := range map[string]func(crt, key string) error{
		"mismatch": func(_, key string) error { return os.WriteFile(key, otherKey, 0o600) },
		"no key":   func(_, key string) error { return os.Remove(key) },
		"no cert":  func(crt, _ string) error { return os.Remove(crt) },
		"garbage":  func(crt, _ string) error { return os.WriteFile(crt, []byte("x"), 0o644) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			load(t, dir)
			if err := damage(filepath.Join(dir, "api.crt"), filepath.Join(dir, "api.key")); err != nil {
				t.Fatal(err)
			}
			if _, _, err := Load(dir, nil); err == nil {
				t.Error("no error")
			}
		})
	}
}

func TestPinning(t *testing.T) {
	cert, fp := load(t, t.TempDir())
	_, otherFP := load(t, t.TempDir())
	s := serve(t, cert)
	get := func(cfg *tls.Config) error {
		tr := &http.Transport{TLSClientConfig: cfg}
		defer tr.CloseIdleConnections()
		resp, err := (&http.Client{Transport: tr}).Get(s.URL)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	for _, good := range []string{fp, strings.ToUpper(fp[:2] + ":" + fp[2:])} {
		if err := get(ClientConfig(good)); err != nil {
			t.Error(err)
		}
	}
	for _, bad := range []string{otherFP, "", fp[:62]} {
		if get(ClientConfig(bad)) == nil {
			t.Errorf("fingerprint %q accepted", bad)
		}
	}
	// As a CA file, like curl --cacert.
	pool := x509.NewCertPool()
	pool.AddCert(cert.Leaf)
	if err := get(&tls.Config{RootCAs: pool}); err != nil {
		t.Error(err)
	}
	if get(&tls.Config{RootCAs: x509.NewCertPool()}) == nil {
		t.Error("accepted without trusting it")
	}
}

// A session made under another pin must not get around the check.
func TestPinningOnResumption(t *testing.T) {
	cert, fp := load(t, t.TempDir())
	s := serve(t, cert)
	cache := tls.NewLRUClientSessionCache(4)
	dial := func(pin string) (resumed bool, err error) {
		cfg := ClientConfig(pin)
		cfg.ServerName = "localhost"
		cfg.ClientSessionCache = cache
		cfg.MaxVersion = tls.VersionTLS12 //nolint:gosec // the ticket comes with the handshake
		c, err := net.Dial("tcp", s.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		verify := cfg.VerifyConnection
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			resumed = cs.DidResume
			return verify(cs)
		}
		err = tls.Client(c, cfg).Handshake()
		return resumed, err
	}
	if _, err := dial(fp); err != nil {
		t.Fatal(err)
	}
	if resumed, err := dial(fp); err != nil || !resumed {
		t.Fatalf("the second connection must resume, or this tests nothing: resumed %v, %v", resumed, err)
	}
	if resumed, err := dial(strings.Repeat("0", 64)); err == nil || !resumed {
		t.Errorf("wrong pin on a resumed session: resumed %v, %v", resumed, err)
	}
}
