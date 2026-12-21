package daemon

import (
	"context"
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/KilianSen/used/internal/apitls"
	"github.com/KilianSen/used/internal/apitoken"
	"github.com/KilianSen/used/internal/config"
)

// The TCP listener ([api] listen) serves containers and other machines.
// TCP says nothing about who is calling, so every request needs a token
// (`used token create`), which opens only what its scopes name. The local
// admin token isn't accepted here. Anything but loopback is TLS.

// listenRetry: an address can be missing at boot (docker0, a VPN).
const listenRetry = 10 * time.Second

func (d *Daemon) serveRemote(ctx context.Context, addr string) {
	h := d.remoteRoutes(apitoken.NewStore(apitoken.Path()))
	warned := false
	for ctx.Err() == nil {
		if err := d.listenRemote(ctx, h, addr); err != nil && ctx.Err() == nil && !warned {
			d.log.Warn("api listener failed; retrying", "addr", addr, "err", err)
			warned = true
		}
		select {
		case <-ctx.Done():
		case <-time.After(listenRetry):
		}
	}
}

func (d *Daemon) listenRemote(ctx context.Context, h http.Handler, addr string) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
		ErrorLog: log.New(io.Discard, "", 0)} // failed handshakes: strangers could fill the log
	secure, fingerprint := !config.LoopbackAddr(addr), ""
	if secure {
		cert, fp, err := apitls.Load(config.SystemDir(), d.apiHosts())
		if err != nil {
			return err
		}
		fingerprint = fp
		srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { srv.Close(); ln.Close() })
	defer stop()
	d.log.Info("api listener", "addr", ln.Addr(), "tls", secure, "fingerprint", fingerprint)
	if secure {
		return srv.ServeTLS(ln, "", "")
	}
	return srv.Serve(ln)
}

// apiHosts are the names the certificate should carry.
func (d *Daemon) apiHosts() []string {
	var hosts []string
	for _, a := range d.cfg.API.Listen {
		h, _, err := net.SplitHostPort(a)
		if ip := net.ParseIP(h); err != nil || h == "" || ip != nil && ip.IsUnspecified() {
			continue
		}
		hosts = append(hosts, h)
	}
	return hosts
}

// remoteRoutes puts the token check in front of the API. What scopeFor
// doesn't list isn't available over TCP.
func (d *Daemon) remoteRoutes(tokens *apitoken.Store) http.Handler {
	inner := d.routes()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var tok apitoken.Token
		secret, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if ok {
			tok, ok = tokens.Lookup(secret)
		}
		if !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			fail(w, http.StatusUnauthorized, "needs a token from `used token create`")
			return
		}
		scope, ok := scopeFor(r.Method, r.URL.Path)
		if !ok {
			fail(w, http.StatusForbidden, "not available over TCP")
			return
		}
		if !tok.Has(scope) {
			fail(w, http.StatusForbidden, "this token lacks the scope "+string(scope))
			return
		}
		ci := conn{peer: Peer{UID: -1}, remote: true, token: tok.Name,
			valid: func() bool { t, ok := tokens.Lookup(secret); return ok && t.Has(scope) }}
		r = r.Clone(context.WithValue(r.Context(), peerKey{}, ci))
		r.Header.Del("Authorization") // checked; not for the admin token check behind this
		inner.ServeHTTP(w, r)
	})
}

func scopeFor(method, path string) (apitoken.Scope, bool) {
	switch path {
	case "/v1/status", "/v1/explain", "/v1/history", "/v1/events":
		return apitoken.Read, method == http.MethodGet
	case "/v1/restore":
		if method == http.MethodGet {
			return apitoken.Read, true
		}
		return apitoken.Restore, true
	}
	if path == "/v1/workloads" || strings.HasPrefix(path, "/v1/workloads/") {
		return apitoken.Workloads, true
	}
	return "", false
}

// remoteName is the name of the token a request over TCP came with.
func remoteName(r *http.Request) (string, bool) {
	c := connFrom(r.Context())
	return c.token, c.remote
}
