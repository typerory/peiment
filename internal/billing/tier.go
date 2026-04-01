// Package billing implements Peiment's subscription tiers, usage metering,
// Stripe integration, and upgrade nudge logic.
package billing

// Tier identifies a Peiment subscription tier.
type Tier string

const (
	TierFree    Tier = "free"
	TierStarter Tier = "starter"
	TierGrowth  Tier = "growth"
	TierPro     Tier = "pro"
)

// TierInfo describes the pricing and Stripe IDs for one tier.
// StripeProductID and price IDs are populated by Service.SetupProducts.
type TierInfo struct {
	Name               string
	MonthlyCents       int64  // monthly flat fee in cents (0 for free)
	PerCallMicroUSD    int64  // per-call rate in micro-USD (1 micro-USD = $0.000001)
	StripeProductID    string
	StripeMonthPriceID string // empty for free tier
	StripeMeterPriceID string
}

// tierInfos is the canonical pricing table.
// PerCallMicroUSD: $0.005 = 5_000, $0.002 = 2_000, $0.001 = 1_000, $0.0005 = 500
var tierInfos = map[Tier]*TierInfo{
	TierFree:    {Name: "Free",    MonthlyCents: 0,     PerCallMicroUSD: 5_000},
	TierStarter: {Name: "Starter", MonthlyCents: 500,   PerCallMicroUSD: 2_000},
	TierGrowth:  {Name: "Growth",  MonthlyCents: 2_900, PerCallMicroUSD: 1_000},
	TierPro:     {Name: "Pro",     MonthlyCents: 9_900, PerCallMicroUSD: 500},
}

// tierOrder is used for tier progression logic.
var tierOrder = []Tier{TierFree, TierStarter, TierGrowth, TierPro}

// upgradeCallThresholds is the monthly call count at which the upgrade nudge fires.
// Crossovers from the task spec:
//   Free→Starter at ~1,667 calls (N×$0.005 = $5+N×$0.002 → N≈1,667)
//   Starter→Growth at ~29,000 calls
//   Growth→Pro at ~198,000 calls
var upgradeCallThresholds = map[Tier]int64{
	TierFree:    1_667,
	TierStarter: 29_000,
	TierGrowth:  198_000,
}

// GetTierInfo returns pricing info for the given tier (defaults to Free if unknown).
func GetTierInfo(t Tier) *TierInfo {
	if info, ok := tierInfos[t]; ok {
		return info
	}
	return tierInfos[TierFree]
}

// NextTier returns the tier above t, or ("", false) if already at Pro.
func NextTier(t Tier) (Tier, bool) {
	for i, tier := range tierOrder {
		if tier == t && i < len(tierOrder)-1 {
			return tierOrder[i+1], true
		}
	}
	return "", false
}
