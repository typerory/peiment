// Package dashboard serves the Peiment owner web UI and management REST API.
package dashboard

import (
	_ "embed"
	"encoding/json"
	"html/template"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/peiment/peiment/internal/billing"
	"github.com/peiment/peiment/internal/rules"
	"github.com/peiment/peiment/internal/store"
)

//go:embed static/index.html
var indexHTML string

// PluginInfo describes a registered plugin for the rules config UI.
type PluginInfo struct {
	Name      string         `json:"name"`
	Endpoints []EndpointInfo `json:"endpoints"`
}

// EndpointInfo is a serializable summary of a plugin endpoint.
type EndpointInfo struct {
	Method      string `json:"method"`
	Pattern     string `json:"pattern"`
	Description string `json:"description"`
	RiskLevel   string `json:"riskLevel"`
}

// ruleJSON is the wire shape for rules in the API.
type ruleJSON struct {
	ID              string `json:"id"`
	OwnerID         string `json:"ownerID"`
	AgentID         string `json:"agentID"`
	PluginName      string `json:"pluginName"`
	EndpointPattern string `json:"endpointPattern"`
	Type            string `json:"type"`
	CapAmount       int64  `json:"capAmount"`
	CapCurrency     string `json:"capCurrency"`
	CapPeriod       string `json:"capPeriod"`
	Priority        int    `json:"priority"`
	Enabled         bool   `json:"enabled"`
	Note            string `json:"note"`
}

func toRuleJSON(r rules.Rule) ruleJSON {
	return ruleJSON{
		ID:              r.ID,
		OwnerID:         r.OwnerID,
		AgentID:         r.AgentID,
		PluginName:      r.PluginName,
		EndpointPattern: r.EndpointPattern,
		Type:            string(r.Type),
		CapAmount:       r.CapAmount,
		CapCurrency:     r.CapCurrency,
		CapPeriod:       r.CapPeriod,
		Priority:        r.Priority,
		Enabled:         r.Enabled,
		Note:            r.Note,
	}
}

func fromRuleJSON(j ruleJSON) rules.Rule {
	return rules.Rule{
		ID:              j.ID,
		OwnerID:         j.OwnerID,
		AgentID:         j.AgentID,
		PluginName:      j.PluginName,
		EndpointPattern: j.EndpointPattern,
		Type:            rules.RuleType(j.Type),
		CapAmount:       j.CapAmount,
		CapCurrency:     j.CapCurrency,
		CapPeriod:       j.CapPeriod,
		Priority:        j.Priority,
		Enabled:         j.Enabled,
		Note:            j.Note,
	}
}

// Config holds all dependencies for the dashboard server.
type Config struct {
	// Addr is the listen address (e.g. ":8081").
	Addr string

	// OwnerID scopes the dashboard to a single owner.
	OwnerID string

	// Token is a shared secret for Bearer / X-Dashboard-Token auth.
	// Empty string disables auth (development only).
	Token string

	RuleStore  *store.RuleStore
	AuditStore *store.AuditStore
	Plugins    []PluginInfo

	// RulesCache is invalidated on every rule mutation so the proxy picks up
	// changes without waiting for the cache TTL.
	RulesCache *rules.Cache

	// BillingSvc is optional; when set it serves the billing API endpoints.
	BillingSvc *billing.Service
}

// Server is the Peiment dashboard HTTP server.
type Server struct {
	cfg Config
	mux *http.ServeMux
	tpl *template.Template
}

// NewServer wires up routes and pre-parses the dashboard template.
func NewServer(cfg Config) *Server {
	s := &Server{cfg: cfg, mux: http.NewServeMux()}

	// Pre-render the index template once to catch errors at startup.
	tpl, err := template.New("index").Parse(indexHTML)
	if err != nil {
		log.Fatalf("[dashboard] failed to parse index template: %v", err)
	}
	s.tpl = tpl

	s.mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	s.mux.HandleFunc("GET /{$}", s.handleIndex)
	s.mux.HandleFunc("GET /api/rules", s.handleListRules)
	s.mux.HandleFunc("POST /api/rules", s.handleCreateRule)
	s.mux.HandleFunc("PUT /api/rules/{id}", s.handleUpdateRule)
	s.mux.HandleFunc("DELETE /api/rules/{id}", s.handleDeleteRule)
	s.mux.HandleFunc("GET /api/audit", s.handleListAudit)
	s.mux.HandleFunc("GET /api/plugins", s.handleListPlugins)
	s.mux.HandleFunc("GET /api/agents", s.handleListAgents)

	// Billing API (available when BillingSvc is set)
	s.mux.HandleFunc("GET /api/billing/usage", s.handleBillingUsage)
	s.mux.HandleFunc("POST /api/billing/account", s.handleBillingCreateAccount)
	s.mux.HandleFunc("POST /api/billing/stripe/webhook", s.handleStripeWebhook)
	s.mux.HandleFunc("POST /api/billing/affiliate/webhook", s.handleAffiliateWebhook)

	return s
}

// Handler returns the wrapped handler (auth + logging).
func (s *Server) Handler() http.Handler {
	return s.authMiddleware(s.mux)
}

// ListenAndServe starts the dashboard on cfg.Addr.
func (s *Server) ListenAndServe() error {
	log.Printf("[dashboard] listening on %s (owner=%s)", s.cfg.Addr, s.cfg.OwnerID)
	return http.ListenAndServe(s.cfg.Addr, s.Handler())
}

// ── Auth middleware ───────────────────────────────────────────────────────────

func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Webhook endpoints use their own signature verification — skip dashboard auth.
		if strings.HasPrefix(r.URL.Path, "/api/billing/") && strings.HasSuffix(r.URL.Path, "/webhook") {
			next.ServeHTTP(w, r)
			return
		}
		if s.cfg.Token == "" {
			next.ServeHTTP(w, r)
			return
		}
		token := extractBearer(r)
		if token == "" {
			token = r.Header.Get("X-Dashboard-Token")
		}
		if token != s.cfg.Token {
			w.Header().Set("WWW-Authenticate", `Bearer realm="Peiment Dashboard"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func extractBearer(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if after, ok := strings.CutPrefix(auth, "Bearer "); ok {
		return after
	}
	return ""
}

// ── Handlers ─────────────────────────────────────────────────────────────────

type indexData struct {
	OwnerID string
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tpl.Execute(w, indexData{OwnerID: s.cfg.OwnerID}); err != nil {
		log.Printf("[dashboard] template error: %v", err)
	}
}

func (s *Server) handleListRules(w http.ResponseWriter, r *http.Request) {
	list := s.cfg.RuleStore.List(s.cfg.OwnerID)
	out := make([]ruleJSON, len(list))
	for i, rule := range list {
		out[i] = toRuleJSON(rule)
	}
	writeJSON(w, out)
}

func (s *Server) handleCreateRule(w http.ResponseWriter, r *http.Request) {
	var j ruleJSON
	if err := json.NewDecoder(r.Body).Decode(&j); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	j.ID = "" // ensure new ID is generated
	j.OwnerID = s.cfg.OwnerID
	if !validRuleType(j.Type) {
		http.Error(w, "invalid rule type", http.StatusBadRequest)
		return
	}
	stored := s.cfg.RuleStore.Upsert(fromRuleJSON(j))
	s.invalidate()
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, toRuleJSON(stored))
}

func (s *Server) handleUpdateRule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.cfg.RuleStore.Get(id); !ok {
		http.Error(w, "rule not found", http.StatusNotFound)
		return
	}
	var j ruleJSON
	if err := json.NewDecoder(r.Body).Decode(&j); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	j.ID = id
	j.OwnerID = s.cfg.OwnerID
	if !validRuleType(j.Type) {
		http.Error(w, "invalid rule type", http.StatusBadRequest)
		return
	}
	stored := s.cfg.RuleStore.Upsert(fromRuleJSON(j))
	s.invalidate()
	writeJSON(w, toRuleJSON(stored))
}

func (s *Server) handleDeleteRule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.cfg.RuleStore.Delete(id) {
		http.Error(w, "rule not found", http.StatusNotFound)
		return
	}
	s.invalidate()
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleListAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	events := s.cfg.AuditStore.Query(store.QueryOpts{
		OwnerID: s.cfg.OwnerID,
		AgentID: q.Get("agentID"),
		Outcome: q.Get("outcome"),
		Plugin:  q.Get("plugin"),
		Limit:   limit,
	})
	writeJSON(w, events)
}

func (s *Server) handleListPlugins(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.cfg.Plugins)
}

func (s *Server) handleListAgents(w http.ResponseWriter, r *http.Request) {
	agents := s.cfg.AuditStore.AgentIDs(s.cfg.OwnerID)
	writeJSON(w, agents)
}

// ── Helpers ───────────────────────────────────────────────────────────────────

func (s *Server) invalidate() {
	if s.cfg.RulesCache != nil {
		s.cfg.RulesCache.Invalidate(s.cfg.OwnerID)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		log.Printf("[dashboard] json encode error: %v", err)
	}
}

func validRuleType(t string) bool {
	switch rules.RuleType(t) {
	case rules.RuleTypeAllow, rules.RuleTypeDeny, rules.RuleTypeCap, rules.RuleTypeKillSwitch:
		return true
	}
	return false
}

// ── Billing handlers ──────────────────────────────────────────────────────────

func (s *Server) handleBillingUsage(w http.ResponseWriter, r *http.Request) {
	if s.cfg.BillingSvc == nil {
		http.Error(w, "billing not configured", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, s.cfg.BillingSvc.GetUsage(s.cfg.OwnerID))
}

// createAccountRequest is the body for POST /api/billing/account.
type createAccountRequest struct {
	Email        string         `json:"email"`
	ReferralCode string         `json:"referralCode"`
	Tier         billing.Tier   `json:"tier"`
}

func (s *Server) handleBillingCreateAccount(w http.ResponseWriter, r *http.Request) {
	if s.cfg.BillingSvc == nil {
		http.Error(w, "billing not configured", http.StatusServiceUnavailable)
		return
	}
	var req createAccountRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid JSON", http.StatusBadRequest)
		return
	}
	tier := req.Tier
	if tier == "" {
		tier = billing.TierFree
	}
	acct, err := s.cfg.BillingSvc.EnsureAccount(r.Context(), s.cfg.OwnerID, req.Email, req.ReferralCode, tier)
	if err != nil {
		log.Printf("[dashboard] billing create account: %v", err)
		http.Error(w, "failed to create account", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, map[string]interface{}{
		"ownerID":          acct.OwnerID,
		"tier":             acct.Tier,
		"balanceUSD":       float64(acct.BalanceMicroUSD) / 1_000_000.0,
		"stripeCustomerID": acct.StripeCustomerID,
		"referralCode":     acct.ReferralCode,
	})
}

// handleStripeWebhook delegates to the billing service's Stripe webhook handler.
// Note: Stripe webhooks do NOT go through the auth middleware — Stripe sends
// its own Stripe-Signature header for verification.
func (s *Server) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	if s.cfg.BillingSvc == nil {
		http.Error(w, "billing not configured", http.StatusServiceUnavailable)
		return
	}
	s.cfg.BillingSvc.HandleStripeWebhook(w, r)
}

func (s *Server) handleAffiliateWebhook(w http.ResponseWriter, r *http.Request) {
	if s.cfg.BillingSvc == nil {
		// Stub acknowledgement even without billing configured
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"received":true}`))
		return
	}
	s.cfg.BillingSvc.HandleAffiliateWebhook(w, r)
}

