// Command proxy runs the Peiment payment proxy.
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
	"github.com/peiment/peiment/internal/proxy"
	"github.com/peiment/peiment/internal/rules"

	// Side-effect: registers the Stripe plugin.
	_ "github.com/peiment/peiment/plugins/stripe"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// ── Rules cache ───────────────────────────────────────────────────────────
	// Phase 1: empty loader — no DB yet. All requests use default endpoint risk.
	rulesCache := rules.NewCache(5*time.Second, func(ctx context.Context, ownerID string) ([]rules.Rule, error) {
		return nil, nil
	})
	rulesEngine := rules.NewEngine(rulesCache)

	// ── Audit writer ──────────────────────────────────────────────────────────
	// Phase 1: logs to stdout. Replace flush fn with a real DB writer in production.
	auditWriter := audit.NewWriter(
		func(ctx context.Context, events []audit.Event) error {
			for _, e := range events {
				log.Printf("[audit] outcome=%s agent=%s plugin=%s endpoint=%s latency=%dms",
					e.Outcome, e.AgentID, e.PluginName, e.EndpointPattern, e.ProxyLatencyMs)
			}
			return nil
		},
		65536,        // queue capacity
		100,          // batch size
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
	// Phase 1: read from PEIMENT_AGENT_ID + PEIMENT_OWNER_ID env vars for testing.
	// Replace with JWT validation in production.
	agentID := getenv("PEIMENT_AGENT_ID", "dev-agent")
	ownerID := getenv("PEIMENT_OWNER_ID", "dev-owner")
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
	addr := getenv("PEIMENT_ADDR", ":8080")
	srv := proxy.NewServer(proxy.ServerConfig{
		Addr:          addr,
		Router:        router,
		RulesEngine:   rulesEngine,
		AuditWriter:   auditWriter,
		AgentResolver: agentResolver,
	})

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
