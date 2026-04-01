package billing

import (
	"sync"
	"time"
)

const (
	// depositMicroUSD is the initial prepaid balance on account creation ($10).
	depositMicroUSD = 10_000_000
	// rechargeMicroUSD is the top-up amount per auto-recharge ($10).
	rechargeMicroUSD = 10_000_000
	// rechargeTriggerMicroUSD is the balance threshold that triggers auto-recharge ($2).
	rechargeTriggerMicroUSD = 2_000_000
)

// Account holds billing state for one Peiment owner.
type Account struct {
	OwnerID           string
	Tier              Tier
	StripeCustomerID  string
	StripeSubID       string // Stripe subscription ID
	StripeMeterItemID string // metered subscription item ID
	BalanceMicroUSD   int64  // prepaid balance in micro-USD
	ReferralCode      string
	UpgradeNudge      *NudgeInfo
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// NudgeInfo is populated when upgrading to the next tier would save money.
type NudgeInfo struct {
	CurrentTier Tier    `json:"currentTier"`
	NextTier    Tier    `json:"nextTier"`
	SpendUSD    float64 `json:"spendUSD"`
	SavesUSD    float64 `json:"savesUSD"`
	PortalURL   string  `json:"portalURL,omitempty"`
}

// MonthlyUsage tracks call count and spend for one owner-month.
type MonthlyUsage struct {
	OwnerID       string
	Month         string // "YYYY-MM"
	CallCount     int64
	SpendMicroUSD int64
}

// BillingStore is an in-memory store for billing accounts and usage.
type BillingStore struct {
	mu       sync.RWMutex
	accounts map[string]*Account      // ownerID → account
	usage    map[string]*MonthlyUsage // ownerID:month → usage
}

// NewBillingStore creates an empty billing store.
func NewBillingStore() *BillingStore {
	return &BillingStore{
		accounts: make(map[string]*Account),
		usage:    make(map[string]*MonthlyUsage),
	}
}

// GetAccount returns the account for ownerID, if it exists.
func (s *BillingStore) GetAccount(ownerID string) (*Account, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	a, ok := s.accounts[ownerID]
	return a, ok
}

// SetAccount creates or replaces the account for a.OwnerID.
func (s *BillingStore) SetAccount(a *Account) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a.UpdatedAt = time.Now()
	s.accounts[a.OwnerID] = a
}

// UpdateAccount applies fn to the account atomically. No-op if account not found.
func (s *BillingStore) UpdateAccount(ownerID string, fn func(*Account)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a, ok := s.accounts[ownerID]; ok {
		fn(a)
		a.UpdatedAt = time.Now()
	}
}

// GetUsage returns the monthly usage record; returns a zero-value record if absent.
func (s *BillingStore) GetUsage(ownerID, month string) MonthlyUsage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if r, ok := s.usage[ownerID+":"+month]; ok {
		return *r
	}
	return MonthlyUsage{OwnerID: ownerID, Month: month}
}

// RecordCallUsage increments the call counter, deducts perCallMicro from the
// account balance, and returns (newBalance, needsRecharge).
// If the account does not exist the call is silently no-op (returns 0, false).
func (s *BillingStore) RecordCallUsage(ownerID, month string, perCallMicro int64) (balanceMicroUSD int64, needsRecharge bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	key := ownerID + ":" + month
	r, ok := s.usage[key]
	if !ok {
		r = &MonthlyUsage{OwnerID: ownerID, Month: month}
		s.usage[key] = r
	}
	r.CallCount++
	r.SpendMicroUSD += perCallMicro

	a, ok := s.accounts[ownerID]
	if !ok {
		return 0, false
	}
	a.BalanceMicroUSD -= perCallMicro
	a.UpdatedAt = time.Now()
	return a.BalanceMicroUSD, a.BalanceMicroUSD < rechargeTriggerMicroUSD
}

// ApplyRecharge adds rechargeMicroUSD to the account balance.
func (s *BillingStore) ApplyRecharge(ownerID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a, ok := s.accounts[ownerID]; ok {
		a.BalanceMicroUSD += rechargeMicroUSD
		a.UpdatedAt = time.Now()
	}
}

// FindOwnerByCustomerID scans accounts and returns the ownerID whose
// StripeCustomerID matches. Returns ("", false) if not found.
// O(n) — fine for small in-memory maps.
func (s *BillingStore) FindOwnerByCustomerID(customerID string) (string, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for ownerID, a := range s.accounts {
		if a.StripeCustomerID == customerID {
			return ownerID, true
		}
	}
	return "", false
}
