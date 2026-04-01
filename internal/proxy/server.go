package proxy

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/peiment/peiment/internal/audit"
	"github.com/peiment/peiment/internal/rules"
)

// AgentResolver resolves an API key or JWT bearer token to an (agentID, ownerID) pair.
// Phase 1: implementors may use a static map or DB lookup; local JWT verify preferred.
type AgentResolver func(ctx context.Context, token string) (agentID, ownerID string, err error)

// ServerConfig holds all dependencies needed to run the proxy.
type ServerConfig struct {
	Addr          string
	Router        *Router
	RulesEngine   *rules.Engine
	AuditWriter   *audit.Writer
	AgentResolver AgentResolver

	// UpstreamTransport is used for forwarding requests. Defaults to a keep-alive pool.
	UpstreamTransport http.RoundTripper
}

// Server is the Peiment proxy HTTP server.
type Server struct {
	cfg    ServerConfig
	httpSrv *http.Server
}

// NewServer creates a proxy server from the given config.
func NewServer(cfg ServerConfig) *Server {
	if cfg.UpstreamTransport == nil {
		cfg.UpstreamTransport = &http.Transport{
			DialContext: (&net.Dialer{
				Timeout:   5 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			MaxIdleConns:        100,
			MaxIdleConnsPerHost: 20,
			IdleConnTimeout:     90 * time.Second,
			TLSHandshakeTimeout: 5 * time.Second,
		}
	}

	s := &Server{cfg: cfg}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	mux.HandleFunc("/", s.handle)

	s.httpSrv = &http.Server{
		Addr:         cfg.Addr,
		Handler:      mux,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 60 * time.Second,
	}
	return s
}

// Handler returns the proxy's http.Handler for use in tests or embedding.
func (s *Server) Handler() http.Handler { return s.httpSrv.Handler }

// ListenAndServe starts the proxy. Blocks until ctx is cancelled.
func (s *Server) ListenAndServe(ctx context.Context) error {
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = s.httpSrv.Shutdown(shutCtx)
	}()
	log.Printf("[proxy] listening on %s", s.cfg.Addr)
	if err := s.httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// handle is the main request handler that runs the full middleware chain:
//   Auth → Route → Rules → Forward → Audit (async)
func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	// ── 1. Auth ──────────────────────────────────────────────────────────────
	token := extractBearerToken(r)
	if token == "" {
		http.Error(w, "missing authorization", http.StatusUnauthorized)
		return
	}

	agentID, ownerID, err := s.cfg.AgentResolver(r.Context(), token)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	// ── 2. Route ─────────────────────────────────────────────────────────────
	match, ok := s.cfg.Router.Match(r)
	if !ok {
		http.Error(w, "endpoint not registered in Peiment", http.StatusForbidden)
		return
	}

	proxyReq := &ProxyRequest{
		Request:         r,
		AgentID:         agentID,
		OwnerID:         ownerID,
		MatchedEndpoint: &match.Endpoint,
		PluginName:      match.Plugin.Name(),
	}

	// ── 3. Rules ─────────────────────────────────────────────────────────────
	defaultRisk := rules.DefaultRisk(match.Endpoint.RiskLevel)
	decision, err := s.cfg.RulesEngine.Evaluate(
		r.Context(),
		ownerID, agentID, match.Plugin.Name(), match.Endpoint.Pattern,
		defaultRisk,
	)
	if err != nil {
		log.Printf("[proxy] rules error: %v", err)
		http.Error(w, "internal error evaluating rules", http.StatusInternalServerError)
		return
	}

	if decision.Outcome == rules.OutcomeBlock {
		proxyLatency := int(time.Since(start).Milliseconds())
		s.writeAuditEvent(audit.Event{
			OwnerID:         ownerID,
			AgentID:         agentID,
			PluginName:      match.Plugin.Name(),
			EndpointPattern: match.Endpoint.Pattern,
			HTTPMethod:      r.Method,
			UpstreamURL:     r.URL.String(),
			Outcome:         "blocked",
			MatchedRuleID:   decision.MatchedRuleID,
			BlockReason:     decision.Reason,
			ProxyLatencyMs:  proxyLatency,
			SourceIP:        clientIP(r),
			TraceID:         r.Header.Get("traceparent"),
			CreatedAt:       time.Now(),
		})
		http.Error(w, fmt.Sprintf("blocked: %s", decision.Reason), http.StatusForbidden)
		return
	}

	// ── 4. Forward ───────────────────────────────────────────────────────────
	rewritten, err := match.Plugin.RewriteRequest(r.Context(), proxyReq)
	if err != nil {
		http.Error(w, "failed to rewrite request", http.StatusInternalServerError)
		return
	}

	upstreamStart := time.Now()
	resp, err := s.cfg.UpstreamTransport.RoundTrip(rewritten.Request)
	upstreamLatency := int(time.Since(upstreamStart).Milliseconds())
	if err != nil {
		log.Printf("[proxy] upstream error: %v", err)
		http.Error(w, "upstream error", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	// Copy response headers and body to the original writer.
	for k, vv := range resp.Header {
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	body, _ := io.ReadAll(resp.Body)
	_, _ = w.Write(body)

	// ── 5. Audit (async) ──────────────────────────────────────────────────────
	proxyLatency := int(time.Since(start).Milliseconds())

	proxyResp := &ProxyResponse{Response: resp}
	proxyResp.Body = io.NopCloser(strings.NewReader(string(body)))
	meta := match.Plugin.ExtractMetadata(r.Context(), proxyReq, proxyResp)

	event := audit.Event{
		OwnerID:               ownerID,
		AgentID:               agentID,
		PluginName:            match.Plugin.Name(),
		EndpointPattern:       match.Endpoint.Pattern,
		HTTPMethod:            r.Method,
		UpstreamURL:           rewritten.URL.String(),
		Outcome:               "allowed",
		MatchedRuleID:         decision.MatchedRuleID,
		ResponseStatus:        resp.StatusCode,
		ProviderTransactionID: meta.ProviderTransactionID,
		PaymentAmount:         meta.Amount,
		PaymentCurrency:       meta.Currency,
		ProxyLatencyMs:        proxyLatency,
		UpstreamLatencyMs:     upstreamLatency,
		SourceIP:              clientIP(r),
		TraceID:               r.Header.Get("traceparent"),
		CreatedAt:             time.Now(),
	}
	s.writeAuditEvent(event)
}

func (s *Server) writeAuditEvent(e audit.Event) {
	if s.cfg.AuditWriter != nil {
		s.cfg.AuditWriter.Write(e)
	}
}

func extractBearerToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if after, ok := strings.CutPrefix(auth, "Bearer "); ok {
		return after
	}
	return ""
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.SplitN(xff, ",", 2)
		return strings.TrimSpace(parts[0])
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	return host
}
