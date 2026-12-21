// Package webhook delivers events to HTTP endpoints, signed and retried.
//
// Signature: X-Used-Signature: t=<unix>,v1=<hex HMAC-SHA256(secret, "<t>.<body>")>
// Receivers should reject timestamps older than a few minutes.
package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/KilianSen/used/internal/bus"
	"github.com/KilianSen/used/internal/secret"
)

type Config struct {
	URL     string            `toml:"url"`
	Secret  string            `toml:"secret"`  // literal, env:NAME or file:/path
	Events  []string          `toml:"events"`  // empty = all
	Headers map[string]string `toml:"headers"` // values support env:/file: too
}

type Sender struct {
	cfg     Config
	secret  []byte
	headers map[string]string
	client  *http.Client
	log     *slog.Logger
}

func New(cfg Config, log *slog.Logger) (*Sender, error) {
	if cfg.URL == "" {
		return nil, fmt.Errorf("webhook: url is required")
	}
	key, err := secret.Resolve(cfg.Secret)
	if err != nil {
		return nil, fmt.Errorf("webhook %s: secret: %w", cfg.URL, err)
	}
	s := &Sender{cfg: cfg, secret: []byte(key), headers: map[string]string{},
		client: &http.Client{Timeout: 10 * time.Second}, log: log.With("webhook", cfg.URL)}
	for k, v := range cfg.Headers {
		if s.headers[k], err = secret.Resolve(v); err != nil {
			return nil, fmt.Errorf("webhook %s: header %s: %w", cfg.URL, k, err)
		}
	}
	return s, nil
}

// queueMax bounds the events waiting for a failing endpoint.
const queueMax = 1024

// Run delivers events in order until ctx ends. A failing endpoint is retried
// with backoff; events arriving meanwhile wait in a queue that, when full,
// drops the oldest heartbeat first (the next one carries the same state):
// state changes, workload and override events are kept.
func (s *Sender) Run(ctx context.Context, events <-chan bus.Msg) {
	q := &queue{max: queueMax}
	wake := make(chan struct{}, 1)
	go func() { // take events off the bus at once, so it never drops them
		for {
			select {
			case <-ctx.Done():
				return
			case m, ok := <-events:
				if !ok {
					return
				}
				if !bus.Wants(s.cfg.Events, m.Type) {
					continue
				}
				if dropped, ok := q.push(m); ok {
					s.log.Warn("queue full, dropped an event", "event", dropped.Type)
				}
				select {
				case wake <- struct{}{}:
				default:
				}
			}
		}
	}()
	for {
		m, ok := q.pop()
		if !ok {
			select {
			case <-ctx.Done():
				return
			case <-wake:
			}
			continue
		}
		s.deliver(ctx, m)
		if ctx.Err() != nil {
			return
		}
	}
}

// queue is a FIFO that, past max, drops the oldest heartbeat (or, with
// none queued, the oldest event).
type queue struct {
	mu    sync.Mutex
	items []bus.Msg
	max   int
}

func (q *queue) push(m bus.Msg) (dropped bus.Msg, did bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items = append(q.items, m)
	if len(q.items) <= q.max {
		return bus.Msg{}, false
	}
	i := max(slices.IndexFunc(q.items, func(m bus.Msg) bool { return m.Type == "heartbeat" }), 0)
	dropped = q.items[i]
	q.items = slices.Delete(q.items, i, i+1)
	return dropped, true
}

func (q *queue) pop() (bus.Msg, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return bus.Msg{}, false
	}
	m := q.items[0]
	q.items = q.items[1:]
	return m, true
}

// errRejected: the endpoint refuses this event itself, so sending it again
// can't help and would block the events behind it.
var errRejected = errors.New("event rejected")

func (s *Sender) deliver(ctx context.Context, m bus.Msg) {
	backoff := time.Second
	for attempt := 1; ; attempt++ {
		err := s.post(ctx, m)
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errRejected) {
			s.log.Error("endpoint rejected the event, dropped it", "event", m.Type, "id", m.ID, "err", err)
			return
		}
		wait := backoff + rand.N(backoff/2+1) //nolint:gosec // jitter
		s.log.Warn("delivery failed", "event", m.Type, "attempt", attempt, "retry_in", wait.Round(time.Millisecond), "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		backoff = min(backoff*2, 5*time.Minute)
	}
}

func (s *Sender) post(ctx context.Context, m bus.Msg) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.cfg.URL, bytes.NewReader(m.Body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "used")
	req.Header.Set("X-Used-Event", m.Type)
	req.Header.Set("X-Used-Delivery", m.ID)
	if len(s.secret) > 0 {
		req.Header.Set("X-Used-Signature", Sign(s.secret, time.Now(), m.Body))
	}
	for k, v := range s.headers {
		req.Header.Set(k, v)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	switch resp.StatusCode {
	// Only what is about the event. Others (401, 404, …) can be a
	// misconfiguration that someone fixes, so those are retried.
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: status %s", errRejected, resp.Status)
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("status %s", resp.Status)
	}
	return nil
}

// Sign produces the X-Used-Signature header value.
func Sign(secret []byte, t time.Time, body []byte) string {
	ts := strconv.FormatInt(t.Unix(), 10)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	return "t=" + ts + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}
