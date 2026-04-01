package billing

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Service is the Peiment billing service. It owns Stripe integration,
// usage tracking, auto-recharge, and upgrade nudge logic.
type Service struct {
	stripe        *stripeHTTP
	store         *BillingStore
	webhookSecret string
}

// Config holds the configuration for the billing service.
type Config struct {
	StripeAPIKey  string
	StripeBaseURL string // defaults to https://api.stripe.com
	WebhookSecret string // for verifying Stripe webhook signatures
}

// NewService creates a billing service backed by the given store.
func NewService(cfg Config, store *BillingStore) *Service {
	baseURL := cfg.StripeBaseURL
	if baseURL == "" {
		baseURL = "https://api.stripe.com"
	}
	return &Service{
		stripe: &stripeHTTP{
			apiKey:  cfg.StripeAPIKey,
			baseURL: strings.TrimRight(baseURL, "/"),
			client:  &http.Client{Timeout: 30 * time.Second},
		},
		store:         store,
		webhookSecret: cfg.WebhookSecret,
	}
}

// SetupProducts idempotently creates Stripe Products and Prices for all tiers.
// It looks up existing objects by metadata before creating new ones.
// Safe to call on every startup when StripeAPIKey is set.
func (s *Service) SetupProducts(ctx context.Context) error {
	if s.stripe.apiKey == "" {
		log.Printf("[billing] STRIPE_API_KEY not set — skipping Stripe product setup")
		return nil
	}
	for _, tier := range tierOrder {
		if err := s.ensureTierProduct(ctx, tier); err != nil {
			return fmt.Errorf("billing: setup tier %s: %w", tier, err)
		}
	}
	log.Printf("[billing] Stripe products configured for all tiers")
	return nil
}

func (s *Service) ensureTierProduct(ctx context.Context, tier Tier) error {
	info := tierInfos[tier]

	// Look up existing product by peiment_tier metadata
	if info.StripeProductID == "" {
		result, err := s.stripe.get(ctx, "/v1/products?limit=100&active=true")
		if err != nil {
			return err
		}
		if data, ok := result["data"].([]interface{}); ok {
			for _, item := range data {
				p, _ := item.(map[string]interface{})
				meta, _ := p["metadata"].(map[string]interface{})
				if meta["peiment_tier"] == string(tier) {
					info.StripeProductID, _ = p["id"].(string)
					break
				}
			}
		}
	}

	if info.StripeProductID == "" {
		created, err := s.stripe.post(ctx, "/v1/products", url.Values{
			"name":                   {info.Name + " Tier"},
			"metadata[peiment_tier]": {string(tier)},
		})
		if err != nil {
			return fmt.Errorf("create product: %w", err)
		}
		info.StripeProductID, _ = created["id"].(string)
		log.Printf("[billing] created Stripe product for tier %s: %s", tier, info.StripeProductID)
	}

	// Monthly flat price (skip for free tier)
	if tier != TierFree && info.StripeMonthPriceID == "" {
		priceID, err := s.ensurePrice(ctx, info.StripeProductID, "monthly", url.Values{
			"unit_amount":             {fmt.Sprintf("%d", info.MonthlyCents)},
			"currency":                {"usd"},
			"recurring[interval]":     {"month"},
			"product":                 {info.StripeProductID},
			"metadata[peiment_tier]":  {string(tier)},
			"metadata[peiment_kind]":  {"monthly"},
		})
		if err != nil {
			return fmt.Errorf("ensure monthly price: %w", err)
		}
		info.StripeMonthPriceID = priceID
	}

	// Metered per-call price (all tiers, for usage reporting)
	if info.StripeMeterPriceID == "" {
		// unit_amount_decimal in cents: e.g. $0.005 → "0.5" cents
		perCallCentDecimal := fmt.Sprintf("%.4f", float64(info.PerCallMicroUSD)/10_000.0)
		priceID, err := s.ensurePrice(ctx, info.StripeProductID, "metered", url.Values{
			"unit_amount_decimal":         {perCallCentDecimal},
			"currency":                    {"usd"},
			"recurring[interval]":         {"month"},
			"recurring[usage_type]":       {"metered"},
			"billing_scheme":              {"per_unit"},
			"product":                     {info.StripeProductID},
			"metadata[peiment_tier]":      {string(tier)},
			"metadata[peiment_kind]":      {"metered"},
		})
		if err != nil {
			return fmt.Errorf("ensure metered price: %w", err)
		}
		info.StripeMeterPriceID = priceID
	}

	return nil
}

func (s *Service) ensurePrice(ctx context.Context, productID, kind string, createParams url.Values) (string, error) {
	result, err := s.stripe.get(ctx, "/v1/prices?limit=100&active=true&product="+productID)
	if err != nil {
		return "", err
	}
	if data, ok := result["data"].([]interface{}); ok {
		for _, item := range data {
			p, _ := item.(map[string]interface{})
			meta, _ := p["metadata"].(map[string]interface{})
			if meta["peiment_kind"] == kind {
				id, _ := p["id"].(string)
				return id, nil
			}
		}
	}
	created, err := s.stripe.post(ctx, "/v1/prices", createParams)
	if err != nil {
		return "", fmt.Errorf("create price (%s): %w", kind, err)
	}
	id, _ := created["id"].(string)
	return id, nil
}

// EnsureAccount returns the billing account for ownerID, creating one if it does
// not exist. On creation it creates a Stripe customer and (for paid tiers) a
// subscription, and seeds a $10 prepaid deposit.
func (s *Service) EnsureAccount(ctx context.Context, ownerID, email, referralCode string, tier Tier) (*Account, error) {
	if a, ok := s.store.GetAccount(ownerID); ok {
		return a, nil
	}

	a := &Account{
		OwnerID:         ownerID,
		Tier:            tier,
		ReferralCode:    referralCode,
		BalanceMicroUSD: depositMicroUSD,
		CreatedAt:       time.Now(),
	}

	if s.stripe.apiKey != "" {
		customerParams := url.Values{
			"metadata[peiment_owner]": {ownerID},
		}
		if email != "" {
			customerParams.Set("email", email)
		}
		if referralCode != "" {
			customerParams.Set("metadata[referral_code]", referralCode)
		}
		customer, err := s.stripe.post(ctx, "/v1/customers", customerParams)
		if err != nil {
			log.Printf("[billing] warning: create Stripe customer for %s: %v", ownerID, err)
		} else {
			a.StripeCustomerID, _ = customer["id"].(string)
		}

		if tier != TierFree && a.StripeCustomerID != "" {
			info := tierInfos[tier]
			if info.StripeMonthPriceID != "" && info.StripeMeterPriceID != "" {
				sub, err := s.stripe.post(ctx, "/v1/subscriptions", url.Values{
					"customer":         {a.StripeCustomerID},
					"items[0][price]":  {info.StripeMonthPriceID},
					"items[1][price]":  {info.StripeMeterPriceID},
					"payment_behavior": {"default_incomplete"},
					"payment_settings[save_default_payment_method]": {"on_subscription"},
				})
				if err != nil {
					log.Printf("[billing] warning: create subscription for %s: %v", ownerID, err)
				} else {
					a.StripeSubID, _ = sub["id"].(string)
					a.StripeMeterItemID = extractMeterItemID(sub)
				}
			}
		}
	}

	s.store.SetAccount(a)
	log.Printf("[billing] account created for owner=%s tier=%s referral=%q", ownerID, tier, referralCode)
	return a, nil
}

// extractMeterItemID finds the metered subscription item ID from a Stripe subscription object.
func extractMeterItemID(sub map[string]interface{}) string {
	items, _ := sub["items"].(map[string]interface{})
	if items == nil {
		return ""
	}
	data, _ := items["data"].([]interface{})
	for _, rawItem := range data {
		item, _ := rawItem.(map[string]interface{})
		price, _ := item["price"].(map[string]interface{})
		recurring, _ := price["recurring"].(map[string]interface{})
		if recurring["usage_type"] == "metered" {
			id, _ := item["id"].(string)
			return id
		}
	}
	return ""
}

// RecordCall records one proxied API call for ownerID:
//   - Deducts the tier's per-call rate from the prepaid balance
//   - Triggers auto-recharge if balance drops below $2
//   - Reports a usage record to Stripe metered billing (async, best-effort)
//   - Updates the upgrade nudge flag if call count crossed the threshold
//
// If no account exists for ownerID a free-tier account is auto-created.
func (s *Service) RecordCall(ctx context.Context, ownerID string) {
	a, ok := s.store.GetAccount(ownerID)
	if !ok {
		a = &Account{
			OwnerID:         ownerID,
			Tier:            TierFree,
			BalanceMicroUSD: depositMicroUSD,
			CreatedAt:       time.Now(),
		}
		s.store.SetAccount(a)
	}

	info := GetTierInfo(a.Tier)
	month := time.Now().UTC().Format("2006-01")

	_, needsRecharge := s.store.RecordCallUsage(ownerID, month, info.PerCallMicroUSD)

	// Report to Stripe metered billing (async, best-effort)
	if a.StripeMeterItemID != "" && s.stripe.apiKey != "" {
		go func(itemID string) {
			rctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, err := s.stripe.post(rctx, "/v1/subscription_items/"+itemID+"/usage_records", url.Values{
				"quantity":  {"1"},
				"action":    {"increment"},
				"timestamp": {fmt.Sprintf("%d", time.Now().Unix())},
			})
			if err != nil {
				log.Printf("[billing] usage_record error owner=%s: %v", ownerID, err)
			}
		}(a.StripeMeterItemID)
	}

	// Auto-recharge (async)
	if needsRecharge && a.StripeCustomerID != "" && s.stripe.apiKey != "" {
		go s.triggerRecharge(ownerID, a.StripeCustomerID)
	}

	// Update upgrade nudge (async — nudge is eventually consistent)
	go s.maybeUpdateNudge(ownerID, a.Tier, month)
}

func (s *Service) triggerRecharge(ownerID, customerID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	amountCents := rechargeMicroUSD / 10_000 // $10 → 1000 cents
	_, err := s.stripe.post(ctx, "/v1/payment_intents", url.Values{
		"amount":                  {fmt.Sprintf("%d", amountCents)},
		"currency":                {"usd"},
		"customer":                {customerID},
		"confirm":                 {"true"},
		"off_session":             {"true"},
		"description":             {"Peiment auto-recharge"},
		"metadata[peiment_owner]": {ownerID},
		"metadata[recharge_type]": {"auto"},
	})
	if err != nil {
		log.Printf("[billing] auto-recharge failed owner=%s: %v", ownerID, err)
		return
	}
	s.store.ApplyRecharge(ownerID)
	log.Printf("[billing] auto-recharge $10 applied owner=%s", ownerID)
}

func (s *Service) maybeUpdateNudge(ownerID string, currentTier Tier, month string) {
	threshold, ok := upgradeCallThresholds[currentTier]
	if !ok {
		return
	}
	usage := s.store.GetUsage(ownerID, month)
	if usage.CallCount < threshold {
		return
	}
	nextTier, ok := NextTier(currentTier)
	if !ok {
		return
	}

	info := GetTierInfo(currentTier)
	nextInfo := GetTierInfo(nextTier)

	n := usage.CallCount
	currentCostMicro := int64(info.MonthlyCents)*10_000 + n*info.PerCallMicroUSD
	nextCostMicro := int64(nextInfo.MonthlyCents)*10_000 + n*nextInfo.PerCallMicroUSD
	savesMicro := currentCostMicro - nextCostMicro
	if savesMicro <= 0 {
		return
	}

	nudge := &NudgeInfo{
		CurrentTier: currentTier,
		NextTier:    nextTier,
		SpendUSD:    float64(usage.SpendMicroUSD) / 1_000_000.0,
		SavesUSD:    float64(savesMicro) / 1_000_000.0,
	}

	// Generate Stripe Customer Portal link (best-effort)
	if a, ok := s.store.GetAccount(ownerID); ok && a.StripeCustomerID != "" && s.stripe.apiKey != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		result, err := s.stripe.post(ctx, "/v1/billing_portal/sessions", url.Values{
			"customer": {a.StripeCustomerID},
		})
		if err == nil {
			nudge.PortalURL, _ = result["url"].(string)
		}
	}

	s.store.UpdateAccount(ownerID, func(a *Account) {
		a.UpgradeNudge = nudge
	})
}

// ── Usage response ─────────────────────────────────────────────────────────

// UsageResponse is the payload returned by GET /api/billing/usage.
type UsageResponse struct {
	OwnerID             string     `json:"ownerID"`
	Tier                Tier       `json:"tier"`
	Month               string     `json:"month"`
	CallCount           int64      `json:"callCount"`
	SpendUSD            float64    `json:"spendUSD"`
	BalanceUSD          float64    `json:"balanceUSD"`
	ProjectedMonthlyUSD float64    `json:"projectedMonthlyUSD"`
	UpgradeNudge        *NudgeInfo `json:"upgradeNudge,omitempty"`
}

// GetUsage returns the billing usage summary for ownerID.
func (s *Service) GetUsage(ownerID string) UsageResponse {
	month := time.Now().UTC().Format("2006-01")
	usage := s.store.GetUsage(ownerID, month)

	tier := TierFree
	var balanceMicro int64
	var nudge *NudgeInfo
	if a, ok := s.store.GetAccount(ownerID); ok {
		tier = a.Tier
		balanceMicro = a.BalanceMicroUSD
		nudge = a.UpgradeNudge
	}

	info := GetTierInfo(tier)
	spendMicro := usage.SpendMicroUSD

	// Project monthly total based on elapsed days
	var projectedMicro int64
	if usage.CallCount > 0 {
		now := time.Now().UTC()
		dayOfMonth := int64(now.Day())
		daysInMonth := int64(daysInMonth(now.Year(), now.Month()))
		if dayOfMonth > 0 {
			projectedMicro = spendMicro * daysInMonth / dayOfMonth
		}
	}
	// Add monthly flat fee for paid tiers
	projectedMicro += int64(info.MonthlyCents) * 10_000

	return UsageResponse{
		OwnerID:             ownerID,
		Tier:                tier,
		Month:               month,
		CallCount:           usage.CallCount,
		SpendUSD:            float64(spendMicro) / 1_000_000.0,
		BalanceUSD:          float64(balanceMicro) / 1_000_000.0,
		ProjectedMonthlyUSD: float64(projectedMicro) / 1_000_000.0,
		UpgradeNudge:        nudge,
	}
}

func daysInMonth(year int, month time.Month) int {
	return int(time.Date(year, month+1, 1, 0, 0, 0, 0, time.UTC).
		Sub(time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)).
		Hours() / 24)
}

// WebhookSecret returns the webhook signing secret (used by the webhook handler).
func (s *Service) WebhookSecret() string { return s.webhookSecret }

// ── Minimal Stripe HTTP client ────────────────────────────────────────────────

type stripeHTTP struct {
	apiKey  string
	baseURL string
	client  *http.Client
}

func (c *stripeHTTP) post(ctx context.Context, path string, params url.Values) (map[string]interface{}, error) {
	if c.apiKey == "" {
		return map[string]interface{}{}, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, strings.NewReader(params.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return c.do(req)
}

func (c *stripeHTTP) get(ctx context.Context, path string) (map[string]interface{}, error) {
	if c.apiKey == "" {
		return map[string]interface{}{"data": []interface{}{}}, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	return c.do(req)
}

func (c *stripeHTTP) do(req *http.Request) (map[string]interface{}, error) {
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 65536))
	if err != nil {
		return nil, err
	}
	var result map[string]interface{}
	if err := json.Unmarshal(body, &result); err != nil {
		return nil, fmt.Errorf("stripe parse error: %w", err)
	}
	if resp.StatusCode >= 400 {
		if errObj, ok := result["error"].(map[string]interface{}); ok {
			return nil, fmt.Errorf("stripe: %v", errObj["message"])
		}
		return nil, fmt.Errorf("stripe: HTTP %d", resp.StatusCode)
	}
	return result, nil
}
