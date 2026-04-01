// Command proxy runs the Peiment payment proxy and owner dashboard.
package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/peiment/peiment/internal/audit"
	"github.com/peiment/peiment/internal/billing"
	"github.com/peiment/peiment/internal/dashboard"
	"github.com/peiment/peiment/internal/proxy"
	"github.com/peiment/peiment/internal/rules"
	"github.com/peiment/peiment/internal/store"

	// Side-effect: registers the Stripe plugin.
	_ "github.com/peiment/peiment/plugins/stripe"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ownerID := getenv("PEIMENT_OWNER_ID", "dev-owner")
	agentID := getenv("PEIMENT_AGENT_ID", "dev-agent")

	// ── Shared stores ─────────────────────────────────────────────────────────
	ruleStore := store.NewRuleStore()
	auditStore := store.NewAuditStore(0) // default 10k cap

	// ── Rules cache backed by the store ───────────────────────────────────────
	rulesCache := rules.NewCache(5*time.Second, ruleStore.Load)
	rulesEngine := rules.NewEngine(rulesCache)

	// ── Billing service ───────────────────────────────────────────────────────
	billingStore := billing.NewBillingStore()
	billingSvc := billing.NewService(billing.Config{
		StripeAPIKey:  os.Getenv("STRIPE_API_KEY"),
		StripeBaseURL: os.Getenv("STRIPE_BASE_URL"),
		WebhookSecret: os.Getenv("STRIPE_WEBHOOK_SECRET"),
	}, billingStore)

	// Idempotently create/verify Stripe products on startup (non-fatal).
	setupCtx, setupCancel := context.WithTimeout(ctx, 30*time.Second)
	if err := billingSvc.SetupProducts(setupCtx); err != nil {
		log.Printf("[billing] product setup error (non-fatal): %v", err)
	}
	setupCancel()

	// ── Audit writer — logs to stdout, feeds the in-memory store, and records billing ──
	auditWriter := audit.NewWriter(
		func(ctx context.Context, events []audit.Event) error {
			for _, e := range events {
				auditStore.Append(e)
				log.Printf("[audit] outcome=%s agent=%s plugin=%s endpoint=%s latency=%dms",
					e.Outcome, e.AgentID, e.PluginName, e.EndpointPattern, e.ProxyLatencyMs)
				// Record usage for billing on every allowed proxied call.
				if e.Outcome == "allowed" && e.OwnerID != "" {
					billingSvc.RecordCall(ctx, e.OwnerID)
				}
			}
			return nil
		},
		65536,            // queue capacity
		100,              // batch size
		50*time.Millisecond,
	)
	defer auditWriter.Stop()

	// ── Router ────────────────────────────────────────────────────────────────
	plugins := proxy.AllPlugins()
	baseURLs := map[string]string{
		"stripe": "https://api.stripe.com",
	}
	router := proxy.NewRouter(plugins, baseURLs)

	// ── Agent resolver ────────────────────────────────────────────────────────
	// Phase 1: read from env vars for testing. Replace with JWT validation.
	agentResolver := func(ctx context.Context, token string) (string, string, error) {
		if token == "" {
			return "", "", errors.New("empty token")
		}
		return agentID, ownerID, nil
	}

	// ── Start plugins ─────────────────────────────────────────────────────────
	stripeKey := os.Getenv("STRIPE_API_KEY")
	if p, ok := proxy.GetPlugin("stripe"); ok {
		cfg := proxy.PluginConfig{
			Credentials: map[string]string{"api_key": stripeKey},
			BaseURL:     getenv("STRIPE_BASE_URL", "https://api.stripe.com"),
		}
		if err := p.Validate(cfg); err != nil {
			log.Fatalf("stripe plugin config invalid: %v", err)
		}
		if err := p.Start(ctx, cfg); err != nil {
			log.Fatalf("stripe plugin start failed: %v", err)
		}
	}

	// ── Proxy server ──────────────────────────────────────────────────────────
	proxyAddr := getenv("PEIMENT_ADDR", ":8080")
	srv := proxy.NewServer(proxy.ServerConfig{
		Addr:          proxyAddr,
		Router:        router,
		RulesEngine:   rulesEngine,
		AuditWriter:   auditWriter,
		AgentResolver: agentResolver,
	})

	// ── Dashboard server ──────────────────────────────────────────────────────
	dashAddr := getenv("PEIMENT_DASHBOARD_ADDR", ":8081")
	dashToken := os.Getenv("PEIMENT_DASHBOARD_TOKEN")
	if dashToken == "" {
		log.Fatal("[dashboard] FATAL: PEIMENT_DASHBOARD_TOKEN is required but not set — refusing to start with an unprotected dashboard")
	}

	// Build plugin info list for the rules config UI.
	var pluginInfos []dashboard.PluginInfo
	for _, p := range plugins {
		info := dashboard.PluginInfo{Name: p.Name()}
		for _, ep := range p.Endpoints() {
			info.Endpoints = append(info.Endpoints, dashboard.EndpointInfo{
				Method:      ep.Method,
				Pattern:     ep.Pattern,
				Description: ep.Description,
				RiskLevel:   string(ep.RiskLevel),
			})
		}
		pluginInfos = append(pluginInfos, info)
	}

	dash := dashboard.NewServer(dashboard.Config{
		Addr:       dashAddr,
		OwnerID:    ownerID,
		Token:      dashToken,
		RuleStore:  ruleStore,
		AuditStore: auditStore,
		Plugins:    pluginInfos,
		RulesCache: rulesCache,
		BillingSvc: billingSvc,
	})

	go func() {
		if err := dash.ListenAndServe(); err != nil {
			log.Printf("[dashboard] server error: %v", err)
		}
	}()

	if err := srv.ListenAndServe(ctx); err != nil {
		log.Fatalf("proxy error: %v", err)
	}
}

func getenv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
