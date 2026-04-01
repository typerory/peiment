package store

import (
	"sync"
	"time"

	"github.com/peiment/peiment/internal/audit"
)

const defaultAuditCap = 10_000

// AuditStore holds a bounded in-memory ring of recent audit events.
type AuditStore struct {
	mu     sync.RWMutex
	events []audit.Event
	cap    int
}

// NewAuditStore creates a store capped at cap events (oldest are evicted).
// Pass cap <= 0 to use the default (10 000).
func NewAuditStore(cap int) *AuditStore {
	if cap <= 0 {
		cap = defaultAuditCap
	}
	return &AuditStore{cap: cap}
}

// Append adds an event, evicting oldest entries when the cap is reached.
func (s *AuditStore) Append(e audit.Event) {
	s.mu.Lock()
	s.events = append(s.events, e)
	if len(s.events) > s.cap {
		s.events = s.events[len(s.events)-s.cap:]
	}
	s.mu.Unlock()
}

// QueryOpts filters for Query. Zero-value fields are not applied.
type QueryOpts struct {
	OwnerID string
	AgentID string
	Outcome string
	Plugin  string
	Since   time.Time
	Limit   int
}

// Query returns matching events newest-first, up to opts.Limit entries.
func (s *AuditStore) Query(opts QueryOpts) []audit.Event {
	if opts.Limit <= 0 || opts.Limit > 1000 {
		opts.Limit = 200
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	out := make([]audit.Event, 0, opts.Limit)
	for i := len(s.events) - 1; i >= 0 && len(out) < opts.Limit; i-- {
		e := s.events[i]
		if opts.OwnerID != "" && e.OwnerID != opts.OwnerID {
			continue
		}
		if opts.AgentID != "" && e.AgentID != opts.AgentID {
			continue
		}
		if opts.Outcome != "" && e.Outcome != opts.Outcome {
			continue
		}
		if opts.Plugin != "" && e.PluginName != opts.Plugin {
			continue
		}
		if !opts.Since.IsZero() && e.CreatedAt.Before(opts.Since) {
			continue
		}
		out = append(out, e)
	}
	return out
}

// AgentIDs returns the distinct agent IDs seen in the log for ownerID.
// Pass ownerID="" to include all owners.
func (s *AuditStore) AgentIDs(ownerID string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	seen := make(map[string]struct{})
	for _, e := range s.events {
		if ownerID == "" || e.OwnerID == ownerID {
			seen[e.AgentID] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	return out
}
