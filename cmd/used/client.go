package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/KilianSen/used/internal/apitls"
	"github.com/KilianSen/used/internal/config"
	"github.com/KilianSen/used/internal/ipc"
)

var errNoDaemon = errors.New("daemon not running (start it with `used daemon`)")

// client talks to the daemon's local API: the system daemon if one runs,
// else the user's own. Each endpoint is checked for who serves it (ipc), and
// the API token only ever goes to the system daemon. With $USED_API it talks
// to that TCP endpoint instead, and only to that.
type client struct {
	targets []target
	err     error // $USED_API is unusable: every request fails with this
}

type target struct {
	http  *http.Client
	base  string // scheme and host; a placeholder for sockets
	token string
}

// dialErr marks "couldn't connect here": try the next endpoint.
type dialErr struct{ err error }

func (e dialErr) Error() string { return e.err.Error() }
func (e dialErr) Unwrap() error { return e.err }

func newTarget(path string, dialer func(context.Context, string) (net.Conn, error), token string) target {
	return target{base: "http://used", token: token, http: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := dialer(ctx, path)
			if err != nil {
				return nil, dialErr{err}
			}
			return c, nil
		},
	}}}
}

// remoteAPI: the CLI is pointed at a TCP endpoint.
func remoteAPI() bool { return os.Getenv("USED_API") != "" }

func dial(cfg config.Config) *client {
	// cfg.System asks for this machine's system daemon (the session agent).
	if api := os.Getenv("USED_API"); api != "" && !cfg.System {
		t, err := remoteTarget(api, os.Getenv("USED_TOKEN"), os.Getenv("USED_FINGERPRINT"))
		if err != nil {
			return &client{err: fmt.Errorf("USED_API: %w", err)}
		}
		return &client{targets: []target{t}}
	}
	return dialLocal(cfg)
}

// remoteTarget is the TCP endpoint of a system daemon, on this machine or
// another. Only that daemon may see the token: no redirects, no proxy, and
// plain http only where it doesn't leave the machine.
func remoteTarget(api, token, fingerprint string) (target, error) {
	u, err := url.Parse(api)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.Fragment != "" {
		return target{}, errors.New("want http://host:port or https://host:port")
	}
	tr := &http.Transport{
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	fingerprint = strings.ReplaceAll(strings.TrimSpace(fingerprint), ":", "")
	switch {
	case u.Scheme == "http" && fingerprint != "":
		return target{}, errors.New("USED_FINGERPRINT needs https")
	case u.Scheme == "http" && !staysLocal(u.Hostname()):
		return target{}, fmt.Errorf("plain http would send the token to %s unencrypted: use https", u.Hostname())
	case fingerprint != "":
		if b, err := hex.DecodeString(fingerprint); err != nil || len(b) != sha256.Size {
			return target{}, errors.New("USED_FINGERPRINT must be a SHA-256 in hex (64 digits)")
		}
		tr.TLSClientConfig = apitls.ClientConfig(fingerprint)
	}
	return target{
		base:  u.Scheme + "://" + u.Host,
		token: strings.TrimSpace(token),
		http: &http.Client{
			Transport:     tr,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// staysLocal: loopback, or the name containers have for their own host.
func staysLocal(host string) bool {
	host = strings.ToLower(host)
	ip := net.ParseIP(host)
	return host == "localhost" || host == "host.docker.internal" || ip != nil && ip.IsLoopback()
}

// dialLocal ignores $USED_API: for what is about this machine's own daemon.
func dialLocal(cfg config.Config) *client {
	switch {
	case cfg.System:
		tok, _ := os.ReadFile(config.TokenPath()) // readable by root/admins only
		return &client{targets: []target{newTarget(cfg.SocketPath(), ipc.DialSystem, strings.TrimSpace(string(tok)))}}
	case cfg.Socket != "" || os.Getenv("USED_SOCKET") != "":
		return &client{targets: []target{newTarget(cfg.SocketPath(), ipc.DialUser, "")}}
	}
	sys := cfg
	sys.System = true
	return &client{targets: append(dialLocal(sys).targets, newTarget(cfg.SocketPath(), ipc.DialUser, ""))}
}

func (c *client) get(path string, out any) error        { return c.do("GET", path, nil, out) }
func (c *client) post(path string, body, out any) error { return c.do("POST", path, body, out) }
func (c *client) delete(path string) error              { return c.do("DELETE", path, nil, nil) }

func (c *client) do(method, path string, body, out any) error {
	resp, err := c.send(method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// statusErr is an answer from the daemon with an error status.
type statusErr struct {
	code int
	msg  string
}

func (e *statusErr) Error() string { return e.msg }

// isNotRunning: nothing listens there (vs. something we refused).
func isNotRunning(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) || errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "cannot find")
}

func (c *client) send(method, path string, body any) (*http.Response, error) {
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return nil, err
		}
	}
	return c.sendBody(method, path, &buf)
}

// sendBody sends body as is; an io.Pipe streams it (to one endpoint only:
// a stream can't be replayed to the next).
func (c *client) sendBody(method, path string, body io.Reader, header ...string) (*http.Response, error) {
	if c.err != nil {
		return nil, c.err
	}
	var buf []byte
	if body != nil && len(c.targets) > 1 {
		var err error
		if buf, err = io.ReadAll(body); err != nil {
			return nil, err
		}
	}
	var resp *http.Response
	var refused error
	for _, t := range c.targets {
		b := body
		if buf != nil {
			b = bytes.NewReader(buf)
		}
		req, err := http.NewRequestWithContext(context.Background(), method, t.base+path, b)
		if err != nil {
			return nil, err
		}
		if t.token != "" {
			req.Header.Set("Authorization", "Bearer "+t.token)
		}
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		resp, err = t.http.Do(req)
		if de, ok := errors.AsType[dialErr](err); ok {
			if !isNotRunning(de.err) {
				refused = de.err // an endpoint we didn't trust
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		break
	}
	if resp == nil {
		if refused != nil {
			return nil, fmt.Errorf("%w (%w)", errNoDaemon, refused)
		}
		return nil, errNoDaemon
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		var e struct{ Error string }
		_ = json.NewDecoder(resp.Body).Decode(&e)
		return nil, &statusErr{code: resp.StatusCode, msg: fmt.Sprintf("%s %s: %s %s", method, path, resp.Status, e.Error)}
	}
	return resp, nil
}

// stream calls fn for each NDJSON line until the connection ends.
func (c *client) stream(path string, fn func([]byte)) error {
	resp, err := c.send("GET", path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		fn(sc.Bytes())
	}
	return sc.Err()
}
