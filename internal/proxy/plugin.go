package proxy

import (
	"context"
	"net/http"
)

// RiskLevel controls the default rule when no explicit rule matches.
type RiskLevel string

const (
	// RiskLevelRead is default-allow (safe reads like GET /v1/charges).
	RiskLevelRead RiskLevel = "read"
	// RiskLevelWrite is default-deny (mutations that move money).
	RiskLevelWrite RiskLevel = "write"
	// RiskLevelDestructive always requires explicit allow (irreversible ops).
	RiskLevelDestructive RiskLevel = "destructive"
)

// EndpointDef describes a single endpoint exposed by a plugin.
type EndpointDef struct {
	// HTTP method. "*" matches any.
	Method string

	// URL path pattern relative to provider base URL.
	// Supports named params: "/v1/customers/:id".
	Pattern string

	// Human-readable description shown in dashboard.
	Description string

	// RiskLevel governs default allow/deny when no rule matches.
	RiskLevel RiskLevel

	// Tags for dashboard grouping (e.g. "billing", "refund", "payout").
	Tags []string
}

// PluginConfig holds startup configuration injected by Peiment.
type PluginConfig struct {
	// Credentials from the Peiment secret store. Keys are plugin-defined.
	Credentials map[string]string

	// BaseURL overrides the provider URL (useful for test/sandbox mode).
	BaseURL string

	// Arbitrary plugin-specific settings.
	Settings map[string]any
}

// ProxyRequest wraps the inbound HTTP request with resolved context.
type ProxyRequest struct {
	*http.Request

	// AgentID resolved from the auth token.
	AgentID string

	// OwnerID resolved from the auth token.
	OwnerID string

	// MatchedEndpoint is the EndpointDef matched by the route middleware.
	MatchedEndpoint *EndpointDef

	// PluginName is the plugin that owns this request.
	PluginName string
}

// ProxyResponse wraps the upstream HTTP response.
type ProxyResponse struct {
	*http.Response
}

// PaymentMetadata is extracted by plugins for structured audit logging.
type PaymentMetadata struct {
	// Amount in smallest currency unit (cents, satoshi). nil for read-only calls.
	Amount *int64

	// ISO 4217 or crypto symbol (e.g. "USD", "ETH").
	Currency string

	// Provider-assigned transaction/charge ID extracted from the response.
	ProviderTransactionID string

	// Additional key/value pairs surfaced in the audit dashboard.
	Extra map[string]string
}

// Plugin is implemented by each payment processor adapter.
type Plugin interface {
	// Metadata
	Name() string
	Version() string

	// Lifecycle
	Validate(config PluginConfig) error
	Start(ctx context.Context, config PluginConfig) error
	Stop(ctx context.Context) error

	// Routing — returns all endpoint definitions owned by this plugin.
	Endpoints() []EndpointDef

	// RewriteRequest may modify headers before forwarding (e.g. inject API key).
	// Phase 1: used only to inject plugin credentials.
	RewriteRequest(ctx context.Context, req *ProxyRequest) (*ProxyRequest, error)

	// ExtractMetadata pulls structured payment metadata for the audit log.
	ExtractMetadata(ctx context.Context, req *ProxyRequest, resp *ProxyResponse) PaymentMetadata
}

// Registry holds all registered plugins.
var registry = map[string]Plugin{}

// RegisterPlugin registers a plugin by name. Called from plugin init() functions.
func RegisterPlugin(p Plugin) {
	registry[p.Name()] = p
}

// GetPlugin returns a registered plugin by name.
func GetPlugin(name string) (Plugin, bool) {
	p, ok := registry[name]
	return p, ok
}

// AllPlugins returns all registered plugins.
func AllPlugins() map[string]Plugin {
	out := make(map[string]Plugin, len(registry))
	for k, v := range registry {
		out[k] = v
	}
	return out
}
