package billing

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// stripeEvent is a parsed Stripe webhook event envelope.
type stripeEvent struct {
	ID      string                 `json:"id"`
	Type    string                 `json:"type"`
	Data    map[string]interface{} `json:"data"`
	Created int64                  `json:"created"`
}

// HandleStripeWebhook processes an incoming Stripe webhook POST.
// It verifies the Stripe-Signature header (if WebhookSecret is set) and
// dispatches known event types.
func (s *Service) HandleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 65536))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}

	if s.webhookSecret != "" {
		sig := r.Header.Get("Stripe-Signature")
		if err := verifyStripeSignature(body, sig, s.webhookSecret); err != nil {
			log.Printf("[billing] webhook sig verification failed: %v", err)
			http.Error(w, "invalid signature", http.StatusBadRequest)
			return
		}
	}

	var event stripeEvent
	if err := json.Unmarshal(body, &event); err != nil {
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}

	s.processStripeEvent(event)
	w.WriteHeader(http.StatusOK)
}

func (s *Service) processStripeEvent(event stripeEvent) {
	obj, _ := event.Data["object"].(map[string]interface{})
	if obj == nil {
		return
	}

	switch event.Type {
	case "customer.subscription.created":
		subID, _ := obj["id"].(string)
		customerID, _ := obj["customer"].(string)
		log.Printf("[billing] subscription created sub=%s customer=%s", subID, customerID)
		if ownerID, ok := s.store.FindOwnerByCustomerID(customerID); ok {
			s.store.UpdateAccount(ownerID, func(a *Account) {
				a.StripeSubID = subID
				if a.StripeMeterItemID == "" {
					a.StripeMeterItemID = extractMeterItemID(obj)
				}
			})
		}

	case "customer.subscription.deleted":
		subID, _ := obj["id"].(string)
		customerID, _ := obj["customer"].(string)
		log.Printf("[billing] subscription cancelled sub=%s customer=%s — downgrading to free", subID, customerID)
		if ownerID, ok := s.store.FindOwnerByCustomerID(customerID); ok {
			s.store.UpdateAccount(ownerID, func(a *Account) {
				a.Tier = TierFree
				a.StripeSubID = ""
				a.StripeMeterItemID = ""
			})
		}

	case "invoice.payment_failed":
		customerID, _ := obj["customer"].(string)
		amountDue, _ := obj["amount_due"].(float64)
		log.Printf("[billing] payment_failed customer=%s amount=$%.2f — manual review required", customerID, amountDue/100)

	default:
		// Acknowledged but not acted on.
	}
}

// HandleAffiliateWebhook is the Rewardful stub endpoint.
// Phase 2 will integrate the full Rewardful flow; for now we log and acknowledge.
func (s *Service) HandleAffiliateWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 65536))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}

	var payload map[string]interface{}
	if err := json.Unmarshal(body, &payload); err != nil {
		// Non-JSON payload — just log raw
		log.Printf("[billing] affiliate webhook (stub): raw=%q", string(body))
	} else {
		eventType, _ := payload["event"].(string)
		log.Printf("[billing] affiliate webhook (stub): event=%q — full Rewardful integration is Phase 2", eventType)
	}

	// Always acknowledge to prevent Rewardful retries
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"received":true}`))
}

// verifyStripeSignature validates the Stripe-Signature header against the body.
// See https://stripe.com/docs/webhooks/signatures
func verifyStripeSignature(payload []byte, sigHeader, secret string) error {
	var ts int64
	var sigs []string
	for _, part := range strings.Split(sigHeader, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch kv[0] {
		case "t":
			ts, _ = strconv.ParseInt(kv[1], 10, 64)
		case "v1":
			sigs = append(sigs, kv[1])
		}
	}

	if ts == 0 || len(sigs) == 0 {
		return fmt.Errorf("missing timestamp or v1 signature in Stripe-Signature header")
	}

	// Reject webhooks older than 5 minutes
	if time.Now().Unix()-ts > 300 {
		return fmt.Errorf("webhook timestamp too old (%d)", ts)
	}

	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.%s", ts, payload)
	expected := hex.EncodeToString(mac.Sum(nil))

	for _, sig := range sigs {
		if hmac.Equal([]byte(sig), []byte(expected)) {
			return nil
		}
	}
	return fmt.Errorf("webhook signature mismatch")
}
