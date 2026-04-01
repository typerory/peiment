// Package stripe implements the Peiment plugin for the Stripe payment API.
// Phase 1: endpoint-level allow/deny. No request body inspection.
package stripe

import (
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/peiment/peiment/internal/proxy"
)

const (
	defaultBaseURL = "https://api.stripe.com"
	name           = "stripe"
	version        = "0.1.0"
)

func init() {
	proxy.RegisterPlugin(&Plugin{})
}

// Plugin implements proxy.Plugin for the Stripe API.
type Plugin struct {
	baseURL    string
	apiKey     string
}

func (p *Plugin) Name() string    { return name }
func (p *Plugin) Version() string { return version }

func (p *Plugin) Validate(config proxy.PluginConfig) error {
	if config.Credentials["api_key"] == "" {
		return &ConfigError{"stripe api_key credential is required"}
	}
	return nil
}

func (p *Plugin) Start(_ context.Context, config proxy.PluginConfig) error {
	p.apiKey = config.Credentials["api_key"]
	p.baseURL = defaultBaseURL
	if config.BaseURL != "" {
		p.baseURL = strings.TrimRight(config.BaseURL, "/")
	}
	return nil
}

func (p *Plugin) Stop(_ context.Context) error { return nil }

// Endpoints returns all Stripe endpoints Peiment will route through this plugin.
// Phase 1 covers: charges, refunds, transfers, payouts, customers, payment intents.
func (p *Plugin) Endpoints() []proxy.EndpointDef {
	return []proxy.EndpointDef{
		// ── Charges ──────────────────────────────────────────────────────────
		{
			Method:      "POST",
			Pattern:     "/v1/charges",
			Description: "Create a charge",
			RiskLevel:   proxy.RiskLevelWrite,
			Tags:        []string{"billing"},
		},
		{
			Method:      "GET",
			Pattern:     "/v1/charges",
			Description: "List charges",
			RiskLevel:   proxy.RiskLevelRead,
			Tags:        []string{"billing"},
		},
		{
			Method:      "GET",
			Pattern:     "/v1/charges/:id",
			Description: "Retrieve a charge",
			RiskLevel:   proxy.RiskLevelRead,
			Tags:        []string{"billing"},
		},
		{
			Method:      "POST",
			Pattern:     "/v1/charges/:id",
			Description: "Update a charge",
			RiskLevel:   proxy.RiskLevelWrite,
			Tags:        []string{"billing"},
		},
		{
			Method:      "POST",
			Pattern:     "/v1/charges/:id/capture",
			Description: "Capture a charge",
			RiskLevel:   proxy.RiskLevelWrite,
			Tags:        []string{"billing"},
		},

		// ── Refunds ───────────────────────────────────────────────────────────
		{
			Method:      "POST",
			Pattern:     "/v1/refunds",
			Description: "Create a refund",
			RiskLevel:   proxy.RiskLevelDestructive,
			Tags:        []string{"refund"},
		},
		{
			Method:      "GET",
			Pattern:     "/v1/refunds",
			Description: "List refunds",
			RiskLevel:   proxy.RiskLevelRead,
			Tags:        []string{"refund"},
		},
		{
			Method:      "GET",
			Pattern:     "/v1/refunds/:id",
			Description: "Retrieve a refund",
			RiskLevel:   proxy.RiskLevelRead,
			Tags:        []string{"refund"},
		},
		{
			Method:      "POST",
			Pattern:     "/v1/refunds/:id",
			Description: "Update a refund",
			RiskLevel:   proxy.RiskLevelWrite,
			Tags:        []string{"refund"},
		},
		{
			Method:      "POST",
			Pattern:     "/v1/refunds/:id/cancel",
			Description: "Cancel a refund",
			RiskLevel:   proxy.RiskLevelDestructive,
			Tags:        []string{"refund"},
		},

		// ── Transfers ─────────────────────────────────────────────────────────
		{
			Method:      "POST",
			Pattern:     "/v1/transfers",
			Description: "Create a transfer",
			RiskLevel:   proxy.RiskLevelDestructive,
			Tags:        []string{"payout", "transfer"},
		},
		{
			Method:      "GET",
			Pattern:     "/v1/transfers",
			Description: "List transfers",
			RiskLevel:   proxy.RiskLevelRead,
			Tags:        []string{"payout", "transfer"},
		},
		{
			Method:      "GET",
			Pattern:     "/v1/transfers/:id",
			Description: "Retrieve a transfer",
			RiskLevel:   proxy.RiskLevelRead,
			Tags:        []string{"payout", "transfer"},
		},
		{
			Method:      "POST",
			Pattern:     "/v1/transfers/:id",
			Description: "Update a transfer",
			RiskLevel:   proxy.RiskLevelWrite,
			Tags:        []string{"payout", "transfer"},
		},
		{
			Method:      "POST",
			Pattern:     "/v1/transfers/:id/reversals",
			Description: "Reverse a transfer",
			RiskLevel:   proxy.RiskLevelDestructive,
			Tags:        []string{"payout", "transfer"},
		},

		// ── Payouts ───────────────────────────────────────────────────────────
		{
			Method:      "POST",
			Pattern:     "/v1/payouts",
			Description: "Create a payout",
			RiskLevel:   proxy.RiskLevelDestructive,
			Tags:        []string{"payout"},
		},
		{
			Method:      "GET",
			Pattern:     "/v1/payouts",
			Description: "List payouts",
			RiskLevel:   proxy.RiskLevelRead,
			Tags:        []string{"payout"},
		},
		{
			Method:      "GET",
			Pattern:     "/v1/payouts/:id",
			Description: "Retrieve a payout",
			RiskLevel:   proxy.RiskLevelRead,
			Tags:        []string{"payout"},
		},
		{
			Method:      "POST",
			Pattern:     "/v1/payouts/:id/cancel",
			Description: "Cancel a payout",
			RiskLevel:   proxy.RiskLevelDestructive,
			Tags:        []string{"payout"},
		},
		{
			Method:      "POST",
			Pattern:     "/v1/payouts/:id/reverse",
			Description: "Reverse a payout",
			RiskLevel:   proxy.RiskLevelDestructive,
			Tags:        []string{"payout"},
		},

		// ── Customers ─────────────────────────────────────────────────────────
		{
			Method:      "POST",
			Pattern:     "/v1/customers",
			Description: "Create a customer",
			RiskLevel:   proxy.RiskLevelWrite,
			Tags:        []string{"customer"},
		},
		{
			Method:      "GET",
			Pattern:     "/v1/customers",
			Description: "List customers",
			RiskLevel:   proxy.RiskLevelRead,
			Tags:        []string{"customer"},
		},
		{
			Method:      "GET",
			Pattern:     "/v1/customers/:id",
			Description: "Retrieve a customer",
			RiskLevel:   proxy.RiskLevelRead,
			Tags:        []string{"customer"},
		},
		{
			Method:      "POST",
			Pattern:     "/v1/customers/:id",
			Description: "Update a customer",
			RiskLevel:   proxy.RiskLevelWrite,
			Tags:        []string{"customer"},
		},
		{
			Method:      "DELETE",
			Pattern:     "/v1/customers/:id",
			Description: "Delete a customer",
			RiskLevel:   proxy.RiskLevelDestructive,
			Tags:        []string{"customer"},
		},

		// ── Payment Intents ───────────────────────────────────────────────────
		{
			Method:      "POST",
			Pattern:     "/v1/payment_intents",
			Description: "Create a payment intent",
			RiskLevel:   proxy.RiskLevelWrite,
			Tags:        []string{"billing"},
		},
		{
			Method:      "GET",
			Pattern:     "/v1/payment_intents",
			Description: "List payment intents",
			RiskLevel:   proxy.RiskLevelRead,
			Tags:        []string{"billing"},
		},
		{
			Method:      "GET",
			Pattern:     "/v1/payment_intents/:id",
			Description: "Retrieve a payment intent",
			RiskLevel:   proxy.RiskLevelRead,
			Tags:        []string{"billing"},
		},
		{
			Method:      "POST",
			Pattern:     "/v1/payment_intents/:id",
			Description: "Update a payment intent",
			RiskLevel:   proxy.RiskLevelWrite,
			Tags:        []string{"billing"},
		},
		{
			Method:      "POST",
			Pattern:     "/v1/payment_intents/:id/confirm",
			Description: "Confirm a payment intent",
			RiskLevel:   proxy.RiskLevelWrite,
			Tags:        []string{"billing"},
		},
		{
			Method:      "POST",
			Pattern:     "/v1/payment_intents/:id/capture",
			Description: "Capture a payment intent",
			RiskLevel:   proxy.RiskLevelWrite,
			Tags:        []string{"billing"},
		},
		{
			Method:      "POST",
			Pattern:     "/v1/payment_intents/:id/cancel",
			Description: "Cancel a payment intent",
			RiskLevel:   proxy.RiskLevelDestructive,
			Tags:        []string{"billing"},
		},

		// ── Balance ───────────────────────────────────────────────────────────
		{
			Method:      "GET",
			Pattern:     "/v1/balance",
			Description: "Retrieve balance",
			RiskLevel:   proxy.RiskLevelRead,
			Tags:        []string{"account"},
		},
		{
			Method:      "GET",
			Pattern:     "/v1/balance/history",
			Description: "List balance history",
			RiskLevel:   proxy.RiskLevelRead,
			Tags:        []string{"account"},
		},
	}
}

// RewriteRequest injects the Stripe API key as a Bearer token.
// Phase 1: credential injection only. No body inspection or rewriting.
func (p *Plugin) RewriteRequest(_ context.Context, req *proxy.ProxyRequest) (*proxy.ProxyRequest, error) {
	// Clone the request to avoid mutating the original.
	cloned := req.Clone(req.Context())
	cloned.Header.Set("Authorization", "Bearer "+p.apiKey)

	// Repoint to Stripe's API server.
	cloned.URL.Scheme = "https"
	cloned.URL.Host = strings.TrimPrefix(strings.TrimPrefix(p.baseURL, "https://"), "http://")
	cloned.Host = cloned.URL.Host

	return &proxy.ProxyRequest{Request: cloned, AgentID: req.AgentID, OwnerID: req.OwnerID, MatchedEndpoint: req.MatchedEndpoint, PluginName: req.PluginName}, nil
}

// ExtractMetadata parses the Stripe response to pull amount/currency/transaction ID.
// Phase 1: best-effort JSON parsing of the response body.
func (p *Plugin) ExtractMetadata(_ context.Context, req *proxy.ProxyRequest, resp *proxy.ProxyResponse) proxy.PaymentMetadata {
	if resp == nil || resp.Body == nil {
		return proxy.PaymentMetadata{}
	}

	// Only parse on successful charge/payment_intent responses (2xx).
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return proxy.PaymentMetadata{}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return proxy.PaymentMetadata{}
	}
	// Restore the body for the caller.
	resp.Body = io.NopCloser(strings.NewReader(string(body)))

	var parsed struct {
		Object   string `json:"object"`
		ID       string `json:"id"`
		Amount   *int64 `json:"amount"`
		Currency string `json:"currency"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return proxy.PaymentMetadata{}
	}

	meta := proxy.PaymentMetadata{
		Currency:              strings.ToUpper(parsed.Currency),
		ProviderTransactionID: parsed.ID,
	}
	if parsed.Amount != nil {
		meta.Amount = parsed.Amount
	}
	return meta
}

// ConfigError is returned by Validate when a required config field is missing.
type ConfigError struct{ msg string }

func (e *ConfigError) Error() string { return e.msg }

// Ensure Plugin satisfies the interface at compile time.
var _ proxy.Plugin = (*Plugin)(nil)
