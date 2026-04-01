package rules

import (
	"context"
	"strings"
	"sync"
	"time"
)

// Rule represents an owner-defined allow/deny/cap/kill_switch rule.
type Rule struct {
	ID string

	// OwnerID scopes the rule to a specific owner.
	OwnerID string

	// Scope: empty string = wildcard (applies to all agents/plugins/endpoints).
	AgentID         string
	PluginName      string
	EndpointPattern string

	Type RuleType

	// Cap fields (only used when Type == RuleTypeCap).
	CapAmount   int64
	CapCurrency string
	CapPeriod   string // "daily" or "monthly"

	// Lower priority number = evaluated first.
	Priority int

	Enabled bool
	Note    string
}

// RuleType enumerates the supported rule kinds.
type RuleType string

const (
	RuleTypeAllow      RuleType = "allow"
	RuleTypeDeny       RuleType = "deny"
	RuleTypeCap        RuleType = "cap"
	RuleTypeKillSwitch RuleType = "kill_switch"
)

// Outcome is the result of evaluating rules for a request.
type Outcome string

const (
	OutcomeAllow Outcome = "allow"
	OutcomeBlock Outcome = "block"
)

// Decision is returned by the rules engine for each request.
type Decision struct {
	Outcome       Outcome
	Reason        string
	MatchedRuleID string // empty if default policy applied
}

// DefaultRisk maps risk levels to default outcomes when no rule matches.
type DefaultRisk string

const (
	DefaultRiskRead        DefaultRisk = "read"
	DefaultRiskWrite       DefaultRisk = "write"
	DefaultRiskDestructive DefaultRisk = "destructive"
)

// RulesLoader is called by the cache to refresh rules from the data store.
type RulesLoader func(ctx context.Context, ownerID string) ([]Rule, error)

// Cache holds a hot in-memory copy of rules with TTL-based refresh.
type Cache struct {
	mu      sync.RWMutex
	data    map[string]cacheEntry // keyed by ownerID
	ttl     time.Duration
	loader  RulesLoader
}

type cacheEntry struct {
	rules     []Rule
	loadedAt  time.Time
}

// NewCache creates a rule cache with the given TTL and loader function.
func NewCache(ttl time.Duration, loader RulesLoader) *Cache {
	return &Cache{
		data:   make(map[string]cacheEntry),
		ttl:    ttl,
		loader: loader,
	}
}

// Get returns the current rules for an owner, refreshing if stale.
func (c *Cache) Get(ctx context.Context, ownerID string) ([]Rule, error) {
	c.mu.RLock()
	entry, ok := c.data[ownerID]
	c.mu.RUnlock()

	if ok && time.Since(entry.loadedAt) < c.ttl {
		return entry.rules, nil
	}

	// Refresh from loader.
	rules, err := c.loader(ctx, ownerID)
	if err != nil {
		if ok {
			// Return stale data rather than failing the request.
			return entry.rules, nil
		}
		return nil, err
	}

	c.mu.Lock()
	c.data[ownerID] = cacheEntry{rules: rules, loadedAt: time.Now()}
	c.mu.Unlock()

	return rules, nil
}

// Invalidate forces a reload on the next Get call for an owner.
func (c *Cache) Invalidate(ownerID string) {
	c.mu.Lock()
	delete(c.data, ownerID)
	c.mu.Unlock()
}

// Engine evaluates rules for a given request.
type Engine struct {
	cache *Cache
}

// NewEngine creates a rules engine backed by the given cache.
func NewEngine(cache *Cache) *Engine {
	return &Engine{cache: cache}
}

// Evaluate runs the rules resolution algorithm for a request.
// defaultRisk is the risk level of the matched endpoint definition.
func (e *Engine) Evaluate(
	ctx context.Context,
	ownerID, agentID, pluginName, endpointPattern string,
	defaultRisk DefaultRisk,
) (Decision, error) {
	rules, err := e.cache.Get(ctx, ownerID)
	if err != nil {
		return Decision{}, err
	}

	// Evaluate rules in priority order (lowest priority number first).
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		if !ruleMatches(r, ownerID, agentID, pluginName, endpointPattern) {
			continue
		}

		switch r.Type {
		case RuleTypeKillSwitch:
			return Decision{
				Outcome:       OutcomeBlock,
				Reason:        "kill switch active",
				MatchedRuleID: r.ID,
			}, nil
		case RuleTypeDeny:
			return Decision{
				Outcome:       OutcomeBlock,
				Reason:        "explicit deny rule",
				MatchedRuleID: r.ID,
			}, nil
		case RuleTypeAllow:
			return Decision{
				Outcome:       OutcomeAllow,
				Reason:        "explicit allow rule",
				MatchedRuleID: r.ID,
			}, nil
		case RuleTypeCap:
			// Cap evaluation handled by caller after this returns allow.
			// For now skip cap rules and let subsequent rules decide.
			continue
		}
	}

	// No explicit rule matched — apply default policy based on risk level.
	switch defaultRisk {
	case DefaultRiskRead:
		return Decision{Outcome: OutcomeAllow, Reason: "default allow (read endpoint)"}, nil
	default:
		return Decision{Outcome: OutcomeBlock, Reason: "default deny (write/destructive endpoint)"}, nil
	}
}

// ruleMatches reports whether a rule applies to the given request context.
func ruleMatches(r Rule, ownerID, agentID, pluginName, endpointPattern string) bool {
	if r.OwnerID != ownerID {
		return false
	}
	if r.AgentID != "" && r.AgentID != agentID {
		return false
	}
	if r.PluginName != "" && r.PluginName != pluginName {
		return false
	}
	if r.EndpointPattern != "" && !patternMatches(r.EndpointPattern, endpointPattern) {
		return false
	}
	return true
}

// patternMatches does simple prefix/glob matching for endpoint patterns.
// Phase 1: exact match or wildcard suffix (*).
func patternMatches(rulePattern, endpoint string) bool {
	if rulePattern == endpoint {
		return true
	}
	if strings.HasSuffix(rulePattern, "*") {
		prefix := strings.TrimSuffix(rulePattern, "*")
		return strings.HasPrefix(endpoint, prefix)
	}
	return false
}
