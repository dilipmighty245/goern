package rpc

import (
	"crypto/rand"
	"encoding/hex"
	"sort"
	"sync"
	"time"

	"goern/cpg/graph"
)

// registry owns the open graph snapshots. A snapshot is mapped read-only and is
// only unmapped when it has been closed (explicitly, by idle expiry, by
// replacement or at shutdown) and the last lease on it has been released, so a
// running query can never read unmapped memory.
type registry struct {
	mu       sync.Mutex
	sessions map[string]*session
	max      int
	idle     time.Duration
	now      func() time.Time
	// mapped counts snapshots whose memory is still mapped, including closed
	// ones that a running query still holds; the limit applies to it.
	mapped int
}

type session struct {
	id       string
	path     string
	store    *graph.Graph
	stats    graph.Stats
	isMapped bool
	opened   time.Time
	lastUse  time.Time
	leases   int
	closed   bool // no new leases; unmapped when leases reaches zero
}

func newRegistry(max int, idle time.Duration) *registry {
	return &registry{sessions: map[string]*session{}, max: max, idle: idle, now: time.Now}
}

// lease is a pin on one snapshot. Release is idempotent.
type lease struct {
	registry *registry
	session  *session
	once     sync.Once
}

// Store returns the pinned graph; it stays valid until Release.
func (l *lease) Store() *graph.Graph { return l.session.store }

func (l *lease) Release() {
	l.once.Do(func() { l.registry.release(l.session) })
}

func (r *registry) release(s *session) {
	r.mu.Lock()
	s.leases--
	s.lastUse = r.now()
	closeNow := s.closed && s.leases == 0
	if closeNow {
		r.mapped--
	}
	r.mu.Unlock()
	if closeNow {
		_ = s.store.Close()
	}
}

// reserve claims capacity for one more mapped snapshot before it is opened.
func (r *registry) reserve() *Error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.mapped >= r.max {
		return newError(CodeGraphLimit, 1, "graph_limit", "%d graphs are open or still in use; close one with graph.close", r.mapped)
	}
	r.mapped++
	return nil
}

func (r *registry) unreserve() {
	r.mu.Lock()
	r.mapped--
	r.mu.Unlock()
}

// add registers an opened graph whose capacity was reserved.
func (r *registry) add(path string, store *graph.Graph) (*session, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	now := r.now()
	s := &session{id: "g-" + hex.EncodeToString(raw[:]), path: path, store: store, stats: store.Stats(), isMapped: store.IsMapped(), opened: now, lastUse: now}
	r.mu.Lock()
	r.sessions[s.id] = s
	r.mu.Unlock()
	return s, nil
}

func (r *registry) acquire(id string) (*lease, *Error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, found := r.sessions[id]
	if !found {
		return nil, newError(CodeUnknownGraph, 2, "unknown_graph", "graph %q is unknown, closed or expired after idling", id)
	}
	s.leases++
	s.lastUse = r.now()
	return &lease{registry: r, session: s}, nil
}

// close removes the session from the table. The mapping goes away now if no
// query holds it, otherwise when the last one finishes. It reports whether the
// id existed and whether the unmapping was deferred.
func (r *registry) close(id string) (found, deferred bool) {
	r.mu.Lock()
	s, found := r.sessions[id]
	if !found {
		r.mu.Unlock()
		return false, false
	}
	delete(r.sessions, id)
	s.closed = true
	deferred = s.leases > 0
	closeNow := !deferred
	if closeNow {
		r.mapped--
	}
	r.mu.Unlock()
	if closeNow {
		_ = s.store.Close()
	}
	return true, deferred
}

// expire closes sessions that have no lease and were last used more than the
// idle lifetime ago. It returns how many it closed.
func (r *registry) expire() int {
	if r.idle <= 0 {
		return 0
	}
	r.mu.Lock()
	var stale []*session
	cutoff := r.now().Add(-r.idle)
	for id, s := range r.sessions {
		if s.leases == 0 && s.lastUse.Before(cutoff) {
			stale = append(stale, s)
			delete(r.sessions, id)
			s.closed = true
			r.mapped--
		}
	}
	r.mu.Unlock()
	for _, s := range stale {
		_ = s.store.Close()
	}
	return len(stale)
}

// closeAll closes every session; mappings still leased are released by their last lease.
func (r *registry) closeAll() {
	r.mu.Lock()
	ids := make([]string, 0, len(r.sessions))
	for id := range r.sessions {
		ids = append(ids, id)
	}
	r.mu.Unlock()
	for _, id := range ids {
		r.close(id)
	}
}

type sessionInfo struct {
	Graph       string      `json:"graph"`
	Path        string      `json:"path"`
	Mapped      bool        `json:"mapped"`
	Stats       graph.Stats `json:"stats"`
	Leases      int         `json:"active_queries"`
	IdleSeconds float64     `json:"idle_seconds"`
}

func (r *registry) list() []sessionInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]sessionInfo, 0, len(r.sessions))
	now := r.now()
	for _, s := range r.sessions {
		out = append(out, sessionInfo{s.id, s.path, s.isMapped, s.stats, s.leases, now.Sub(s.lastUse).Seconds()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Graph < out[j].Graph })
	return out
}

// counts returns open sessions and mapped snapshots (the latter includes closed-but-leased).
func (r *registry) counts() (open, mapped int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.sessions), r.mapped
}
