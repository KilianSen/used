// Package workload knows which processes belong to scheduled work rather
// than to the user. A process is a workload if it, or any of its ancestors,
// holds a lease (via `used exec` or the API) or matches a static rule.
//
// Ancestry is the one mechanism shared by every OS; Linux additionally
// matches cgroups, which also covers processes that were reparented.
package workload

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// Lease marks a process tree as workload until it expires or its root exits.
// A detached one has no process here (a job in a container or on another
// machine): it only says that work is going on, until it's removed or expires.
type Lease struct {
	ID      string            `json:"id"`
	Tag     string            `json:"tag"`
	PID     int               `json:"pid"`             // 0 = detached
	Owner   string            `json:"owner,omitempty"` // API token that registered it
	Since   time.Time         `json:"since"`
	Expires time.Time         `json:"expires"`
	Meta    map[string]string `json:"meta,omitempty"`
}

// Registry holds leases and static rules. Safe for concurrent use.
type Registry struct {
	mu     sync.RWMutex
	leases map[string]Lease
	rules  []rule
	maxTTL time.Duration
	save   func([]byte) error // nil = in memory only
}

func NewRegistry(rules []Rule, maxTTL time.Duration) (*Registry, error) {
	r := &Registry{leases: map[string]Lease{}, maxTTL: maxTTL}
	for _, raw := range rules {
		c, err := compile(raw)
		if err != nil {
			return nil, err
		}
		r.rules = append(r.rules, c)
	}
	return r, nil
}

// saved is a lease on disk. Started tells the process from a later one
// with the same PID.
type saved struct {
	Lease
	Started int64 `json:"started,omitempty"`
}

// Persist keeps the leases in a file, so that a daemon restart doesn't
// forget running jobs: data is what was saved before (nil = nothing).
func (r *Registry) Persist(data []byte, save func([]byte) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.save = save
	if len(data) == 0 {
		return nil
	}
	var in []saved
	if err := json.Unmarshal(data, &in); err != nil {
		return err
	}
	for _, s := range in {
		if s.ID != "" && time.Now().Before(s.Expires) && (s.PID == 0 || s.Started != 0 && startTime(s.PID) == s.Started) {
			r.leases[s.ID] = s.Lease
		}
	}
	return nil
}

// store saves the leases; r.mu is held.
func (r *Registry) store() {
	if r.save == nil {
		return
	}
	out := make([]saved, 0, len(r.leases))
	for _, l := range r.leases {
		s := saved{Lease: l}
		if l.PID != 0 {
			s.Started = startTime(l.PID)
		}
		out = append(out, s)
	}
	if b, err := json.Marshal(out); err == nil {
		_ = r.save(b) // best effort: they still hold in memory
	}
}

// Add creates a lease. ttl 0 means maxTTL; larger values are clamped.
func (r *Registry) Add(tag string, pid int, ttl time.Duration, meta map[string]string) (Lease, error) {
	if pid <= 1 {
		return Lease{}, errors.New("lease needs a real pid")
	}
	if tag == "" {
		tag = fmt.Sprintf("pid-%d", pid)
	}
	return r.add(Lease{Tag: tag, PID: pid, Meta: meta}, ttl), nil
}

// maxDetached bounds the leases that no process exit cleans up.
const maxDetached = 1024

// AddDetached creates a lease without a process, owned by an API token
// ("" = a local admin).
func (r *Registry) AddDetached(tag, owner string, ttl time.Duration, meta map[string]string) (Lease, error) {
	if tag == "" {
		return Lease{}, errors.New("a workload without a process needs a tag")
	}
	n := 0
	for _, l := range r.Leases() {
		if l.PID == 0 {
			n++
		}
	}
	if n >= maxDetached {
		return Lease{}, errors.New("too many workloads")
	}
	return r.add(Lease{Tag: tag, Owner: owner, Meta: meta}, ttl), nil
}

func (r *Registry) add(l Lease, ttl time.Duration) Lease {
	now := time.Now()
	l.ID, l.Since, l.Expires = "wl_"+strings.ToLower(rand.Text()[:12]), now, now.Add(r.clamp(ttl))
	r.mu.Lock()
	r.leases[l.ID] = l
	r.store()
	r.mu.Unlock()
	return l
}

func (r *Registry) clamp(ttl time.Duration) time.Duration {
	if ttl <= 0 || ttl > r.maxTTL {
		return r.maxTTL
	}
	return ttl
}

// Renew makes a lease end ttl from now.
func (r *Registry) Renew(id string, ttl time.Duration) (Lease, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.leases[id]
	if ok {
		l.Expires = time.Now().Add(r.clamp(ttl))
		r.leases[id] = l
		r.store()
	}
	return l, ok
}

func (r *Registry) Get(id string) (Lease, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	l, ok := r.leases[id]
	return l, ok
}

func (r *Registry) Remove(id string) (Lease, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.leases[id]
	if ok {
		delete(r.leases, id)
		r.store()
	}
	return l, ok
}

// Prune drops expired leases and leases whose root process is gone.
func (r *Registry) Prune(now time.Time, alive func(pid int) bool) (ended []Lease) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, l := range r.leases {
		if now.After(l.Expires) || l.PID != 0 && !alive(l.PID) {
			ended = append(ended, l)
			delete(r.leases, id)
		}
	}
	if len(ended) > 0 {
		r.store()
	}
	return ended
}

func (r *Registry) Leases() []Lease {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Lease, 0, len(r.leases))
	for _, l := range r.leases {
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b Lease) int { return a.Since.Compare(b.Since) })
	return out
}

// Empty reports whether nothing could ever match (lets callers skip work).
func (r *Registry) Empty() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.leases) == 0 && len(r.rules) == 0
}

// Owner returns the workload tag owning pid, walking up its ancestry.
func (r *Registry) Owner(pid int, procs *Procs) (tag string, ok bool) {
	if pid <= 0 {
		return "", false
	}
	r.mu.RLock()
	byPID := make(map[int]string, len(r.leases))
	for _, l := range r.leases {
		byPID[l.PID] = l.Tag
	}
	r.mu.RUnlock()

	for cur, depth := pid, 0; cur > 1 && depth < 64; depth++ {
		if tag, ok := byPID[cur]; ok {
			return tag, true
		}
		p := procs.Get(cur)
		for _, ru := range r.rules {
			if ru.match(p) {
				return ru.tag, true
			}
		}
		if p.PPID == cur {
			break
		}
		cur = p.PPID
	}
	return "", false
}
