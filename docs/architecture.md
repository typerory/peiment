# Peiment — Core Architecture

> Version: 0.1 | Author: Forge (API-2) | Status: Draft

## Overview

Peiment is a proxy-based payment guardrail that intercepts outbound financial API calls made by AI agents, enforces owner-defined rules, and writes immutable audit logs. It sits transparently between billing agents and payment processors.

```
  Agent (billing code)
       │
       ▼
  ┌──────────────┐
  │  Peiment     │  ← transparent HTTP/HTTPS proxy
  │  Proxy Core  │
  └──────┬───────┘
         │ (if allowed)
         ▼
  Payment Processor
  (Stripe, crypto, …)
```

**Phase 1 scope:** Stripe plugin + crypto wallet plugin, endpoint-level allow/deny rules, daily spend caps, kill switch, owner dashboard, audit log.

**Latency target:** <10ms proxy overhead on the critical path for high-frequency billing agents.

---

## 1. Proxy Middleware Structure

### 1.1 Request Pipeline

Every proxied request traverses a fixed middleware chain in sequence:

```
Inbound Request
      │
      ▼
┌─────────────────────┐
│  1. AuthMiddleware  │  Validates agent API key / JWT. Resolves agentId.
│                     │  Fast path: verify JWT signature locally (no DB hit).
└─────────┬───────────┘
          │
          ▼
┌─────────────────────┐
│  2. RouteMiddleware │  Matches URL to a registered plugin + endpoint definition.
│                     │  Rejects unknown targets (default-deny).
└─────────┬───────────┘
          │
          ▼
┌─────────────────────┐
│  3. RulesMiddleware │  Evaluates rules from in-process cache (hot reload).
│                     │  Enforces allow/deny, daily caps (atomic counter), kill switch.
└─────────┬───────────┘
          │ allowed?
          ▼
┌─────────────────────┐
│  4. ForwardMiddleware│ Forwards request to upstream payment API via keep-alive pool.
│                     │  Strips/replaces auth headers with plugin credentials.
└─────────┬───────────┘
          │
          ▼
┌─────────────────────┐
│  5. AuditMiddleware │  Writes audit event asynchronously (non-blocking).
│                     │  Response returned to agent before audit write completes.
└─────────────────────┘
          │
          ▼
  Upstream Response → Agent
```

### 1.2 Latency Budget

| Stage | Budget | Technique |
|---|---|---|
| Auth validation | ≤1ms | Local JWT verify (no DB) |
| Route match | ≤0.1ms | Pre-compiled trie |
| Rules evaluation | ≤1ms | In-memory rules cache (TTL 5s) |
| Cap check | ≤1ms | Redis INCR / atomic DB counter |
| Forward + upstream | Upstream dependent | Keep-alive connection pool |
| Audit write | async, off critical path | Buffered async queue |
| **Total overhead** | **<4ms (p99 target)** | |

### 1.3 Deployment Model

```
Agent process
  │
  │  HTTP(S) → proxy host:8080
  ▼
Peiment Proxy (single binary, port 8080)
  │
  ├── Rules Cache (in-process, hot-reloaded from DB every 5s)
  ├── Cap Counters (Redis or Postgres advisory locks)
  ├── Audit Queue (async, writes to Postgres audit_events table)
  │
  └── Upstream keep-alive pools per plugin
```

**Interception modes (agent configuration):**

| Mode | How | Use case |
|---|---|---|
| `explicit_proxy` | Agent sets `HTTP_PROXY=http://peiment:8080` | Most compatible |
| `sdk_wrapper` | Drop-in SDK wrapper re-routes calls | Language-specific, zero config change |
| `dns_redirect` | Internal DNS points stripe.com → peiment | Network-level, no agent code changes |

Phase 1 ships `explicit_proxy` and `sdk_wrapper` for the Stripe Node SDK.

---

## 2. Plugin Interface Contract

Plugins are Go packages (or WASM modules in future) that teach Peiment how to handle a specific payment provider.

### 2.1 Plugin Interface (Go)

```go
// Plugin is implemented by each payment processor adapter.
type Plugin interface {
    // Metadata
    Name()    string   // e.g. "stripe", "eth-wallet"
    Version() string   // semver

    // Lifecycle
    Validate(config PluginConfig) error
    Start(ctx context.Context, config PluginConfig) error
    Stop(ctx context.Context) error

    // Routing — returns all endpoint definitions this plugin owns
    Endpoints() []EndpointDef

    // Per-request hooks
    // RewriteRequest may modify headers/body before forwarding (e.g. inject API key).
    RewriteRequest(ctx context.Context, req *ProxyRequest) (*ProxyRequest, error)

    // ExtractMetadata pulls structured payment metadata for the audit log.
    ExtractMetadata(ctx context.Context, req *ProxyRequest, resp *ProxyResponse) PaymentMetadata
}
```

### 2.2 EndpointDef

```go
type EndpointDef struct {
    // HTTP method. "*" matches any.
    Method string

    // URL path pattern (relative to provider base URL). Supports path params.
    // e.g. "/v1/charges", "/v1/customers/:id"
    Pattern string

    // Human description shown in dashboard.
    Description string

    // RiskLevel controls default rule if no explicit rule exists.
    // "read"  → default allow
    // "write" → default deny (must be explicitly allowed)
    // "destructive" → always require explicit allow + secondary confirmation
    RiskLevel RiskLevel

    // Tags for grouping in the dashboard (e.g. "billing", "refund", "payout").
    Tags []string
}
```

### 2.3 PluginConfig

```go
type PluginConfig struct {
    // Credentials injected at startup from Peiment secret store.
    // Keys are plugin-defined. e.g. {"api_key": "sk_live_..."}
    Credentials map[string]string

    // Provider base URL override (useful for test mode / sandbox).
    BaseURL string

    // Arbitrary plugin-specific settings.
    Settings map[string]any
}
```

### 2.4 PaymentMetadata (for audit)

```go
type PaymentMetadata struct {
    // Normalized amount in smallest currency unit (cents, satoshi, etc.)
    // May be nil for read-only calls.
    Amount    *int64
    Currency  string   // ISO 4217 or "ETH", "BTC", etc.

    // Provider-assigned transaction / charge ID (extracted from response).
    ProviderTransactionID string

    // Additional k/v pairs surfaced in the audit dashboard.
    Extra map[string]string
}
```

### 2.5 Plugin Registration

```go
// Plugins self-register at init() time.
func init() {
    peiment.RegisterPlugin(&StripePlugin{})
}
```

Peiment loads plugins listed in `peiment.yaml`:
```yaml
plugins:
  - name: stripe
    enabled: true
    config:
      base_url: https://api.stripe.com
  - name: eth-wallet
    enabled: true
    config:
      base_url: https://rpc.internal
```

---

## 3. Rules Engine Schema

### 3.1 Data Model

```sql
-- Core rules table
CREATE TABLE rules (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id        UUID NOT NULL REFERENCES owners(id),

    -- Scope: null = wildcard (applies to all agents / all endpoints in plugin)
    agent_id        UUID REFERENCES agents(id),   -- null → all agents
    plugin_name     TEXT,                          -- null → all plugins
    endpoint_pattern TEXT,                         -- null → all endpoints in plugin

    rule_type       TEXT NOT NULL CHECK (rule_type IN ('allow','deny','cap','kill_switch')),

    -- Cap rule fields (used when rule_type = 'cap')
    cap_amount      BIGINT,      -- in smallest unit (cents, satoshi)
    cap_currency    TEXT,        -- ISO 4217 or crypto symbol
    cap_period      TEXT CHECK (cap_period IN ('daily','monthly')),

    -- Ordering: lower number = higher priority (evaluated first)
    priority        INT NOT NULL DEFAULT 100,

    enabled         BOOLEAN NOT NULL DEFAULT TRUE,
    note            TEXT,        -- human annotation

    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX rules_lookup_idx ON rules (owner_id, agent_id, plugin_name, endpoint_pattern)
    WHERE enabled = TRUE;
```

### 3.2 Cap Counters

```sql
-- Rolling spend counters (reset at period boundary)
CREATE TABLE cap_counters (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    rule_id         UUID NOT NULL REFERENCES rules(id),
    agent_id        UUID NOT NULL,
    period_start    DATE NOT NULL,       -- start of daily/monthly window
    amount_used     BIGINT NOT NULL DEFAULT 0,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),

    UNIQUE (rule_id, agent_id, period_start)
);
```

Cap increment is done atomically:
```sql
INSERT INTO cap_counters (rule_id, agent_id, period_start, amount_used)
VALUES ($1, $2, current_date, $amount)
ON CONFLICT (rule_id, agent_id, period_start)
DO UPDATE SET amount_used = cap_counters.amount_used + $amount,
              updated_at  = now()
RETURNING amount_used;
-- If RETURNING amount_used > rule.cap_amount → block
```

For high-throughput scenarios: Redis `INCRBY` with daily key expiry (TTL = end of period).

### 3.3 Rules Resolution Algorithm

```
function evaluate(agentId, pluginName, endpointPattern, amount) → Decision:

  1. Load rules ordered by priority ASC where:
       (agent_id IS NULL OR agent_id = agentId)
       AND (plugin_name IS NULL OR plugin_name = pluginName)
       AND (endpoint_pattern IS NULL OR matches(endpoint_pattern, endpointPattern))
       AND enabled = TRUE

  2. For each rule in priority order:
     - kill_switch → return BLOCK immediately
     - deny        → return BLOCK immediately
     - allow        → continue to cap check, then return ALLOW
     - cap          → if amount_used + amount > cap_amount → BLOCK
                       else increment counter, continue

  3. If no explicit allow/deny matched:
     - RiskLevel == "read"        → ALLOW (default)
     - RiskLevel == "write"       → BLOCK (default-deny)
     - RiskLevel == "destructive" → BLOCK (always explicit)

Decision: { outcome: "allow"|"block", reason: string, matchedRuleId: UUID|nil }
```

### 3.4 Kill Switch

A kill switch rule with `agent_id = NULL` and `plugin_name = "stripe"` blocks all Stripe calls across all agents instantly. Flip `enabled = FALSE` to re-enable. Changes propagate within the rules cache TTL (≤5s).

---

## 4. Audit Log Data Model

### 4.1 Schema

```sql
CREATE TABLE audit_events (
    id                      UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id                UUID NOT NULL,
    agent_id                UUID NOT NULL,

    -- Request
    plugin_name             TEXT NOT NULL,
    endpoint_pattern        TEXT NOT NULL,
    http_method             TEXT NOT NULL,
    upstream_url            TEXT NOT NULL,   -- full URL (no credentials)
    request_headers         JSONB,           -- sanitized: auth headers redacted
    request_body_digest     TEXT,            -- SHA-256 of body (body itself not stored)
    request_body_preview    TEXT,            -- first 2KB, credentials scrubbed

    -- Rules outcome
    outcome                 TEXT NOT NULL CHECK (outcome IN ('allowed','blocked','capped')),
    matched_rule_id         UUID,            -- null if default policy applied
    block_reason            TEXT,

    -- Response (only populated for allowed requests)
    response_status         INT,
    response_body_preview   TEXT,            -- first 1KB
    provider_transaction_id TEXT,

    -- Payment metadata (extracted by plugin)
    payment_amount          BIGINT,
    payment_currency        TEXT,
    payment_extra           JSONB,

    -- Performance
    proxy_latency_ms        INT NOT NULL,    -- Peiment overhead only
    upstream_latency_ms     INT,             -- time waiting for upstream

    -- Context
    source_ip               INET,
    trace_id                TEXT,            -- W3C trace context propagated from agent

    created_at              TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Indexes for dashboard queries
CREATE INDEX audit_events_owner_time_idx   ON audit_events (owner_id, created_at DESC);
CREATE INDEX audit_events_agent_time_idx   ON audit_events (agent_id,  created_at DESC);
CREATE INDEX audit_events_outcome_idx      ON audit_events (owner_id, outcome, created_at DESC);
CREATE INDEX audit_events_transaction_idx  ON audit_events (provider_transaction_id)
    WHERE provider_transaction_id IS NOT NULL;
```

### 4.2 Write Path

Audit events are written **asynchronously** off the critical request path:

```
Request completes → response returned to agent
      │
      ▼ (non-blocking)
Audit Queue (in-process ring buffer, 64k capacity)
      │
      ▼ (background goroutine, batched)
Postgres bulk INSERT (batch size 100, flush interval 50ms)
```

If the queue fills (e.g. DB unavailable), events are spilled to a local WAL file and replayed on recovery. Events are never silently dropped — if WAL is also full, the proxy enters a configurable degraded mode (default: `allow_with_warning`).

### 4.3 Retention & Compliance

| Field | Policy |
|---|---|
| `request_body_preview` | Truncated at 2KB, credentials auto-redacted via regex patterns per plugin |
| `response_body_preview` | Truncated at 1KB |
| Raw bodies | Never stored |
| Default retention | 90 days (configurable per owner) |
| Immutability | Append-only table; no UPDATE/DELETE exposed via API |

---

## 5. Technology Stack (Phase 1)

| Component | Choice | Rationale |
|---|---|---|
| Proxy core | Go (net/http + fasthttp for hot path) | Goroutine-per-request, <1ms overhead feasible |
| Rules/audit DB | PostgreSQL 16 | ACID, JSONB, good indexing |
| Cap counters (high-freq) | Redis 7 | Sub-ms atomic increments |
| Rules cache | In-process sync.Map, 5s TTL | Avoids DB round-trip on critical path |
| Plugin system | Go interfaces (compiled-in for Phase 1) | WASM dynamic loading in Phase 2 |
| Config | `peiment.yaml` + env vars for secrets | 12-factor |
| Observability | OpenTelemetry traces + Prometheus metrics | Latency SLO tracking |

---

## 6. Key Interfaces Summary

```
                      ┌────────────────────────────────────────┐
                      │           Peiment Proxy Core           │
                      │                                        │
  Agent ──HTTP──►     │  Auth → Route → Rules → Forward        │ ──HTTP──► Payment API
                      │                    │                   │
                      │           Audit Queue (async)          │
                      └────────────┬───────────────────────────┘
                                   │
                         ┌─────────▼─────────┐
                         │    PostgreSQL      │
                         │  rules            │
                         │  cap_counters     │
                         │  audit_events     │
                         └───────────────────┘
                                   │
                         ┌─────────▼─────────┐
                         │  Redis (optional)  │
                         │  cap INCRBY keys  │
                         └───────────────────┘
```

---

## 7. Open Questions / Next Steps

1. **Secret management** for plugin credentials — Vault, AWS Secrets Manager, or Peiment's own encrypted store?
2. **Agent authentication** — API key (simple) vs. mTLS (stronger) for high-value deployments.
3. **Dashboard API** — REST vs GraphQL for the owner-facing rules + audit UI.
4. **Plugin dynamic loading** — WASM for Phase 2 to allow community plugins without recompilation.
5. **Rate limiting** — per-agent request rate cap in addition to spend caps.
6. **Multi-tenancy isolation** — confirm row-level security in Postgres is sufficient or if schema-per-owner needed.
