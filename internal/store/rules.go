package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sort"
	"sync"

	"github.com/peiment/peiment/internal/rules"
)

// RuleStore is a thread-safe in-memory store for owner-defined rules.
// It implements rules.RulesLoader so it can back the rules.Cache.
type RuleStore struct {
	mu    sync.RWMutex
	rules map[string]rules.Rule // keyed by Rule.ID
}

// NewRuleStore creates an empty rule store.
func NewRuleStore() *RuleStore {
	return &RuleStore{rules: make(map[string]rules.Rule)}
}

// List returns all rules for an owner, sorted by priority ascending.
// Pass ownerID="" to list all owners (admin use only).
func (s *RuleStore) List(ownerID string) []rules.Rule {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]rules.Rule, 0, len(s.rules))
	for _, r := range s.rules {
		if ownerID == "" || r.OwnerID == ownerID {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority < out[j].Priority
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Get returns a single rule by ID.
func (s *RuleStore) Get(id string) (rules.Rule, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.rules[id]
	return r, ok
}

// Upsert creates or replaces a rule. If r.ID is empty, a new ID is assigned.
// Returns the stored rule (with ID populated).
func (s *RuleStore) Upsert(r rules.Rule) rules.Rule {
	if r.ID == "" {
		r.ID = newID()
	}
	s.mu.Lock()
	s.rules[r.ID] = r
	s.mu.Unlock()
	return r
}

// Delete removes a rule by ID. Returns true if it existed.
func (s *RuleStore) Delete(id string) bool {
	s.mu.Lock()
	_, ok := s.rules[id]
	delete(s.rules, id)
	s.mu.Unlock()
	return ok
}

// Load implements rules.RulesLoader for use with rules.NewCache.
func (s *RuleStore) Load(ctx context.Context, ownerID string) ([]rules.Rule, error) {
	return s.List(ownerID), nil
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
