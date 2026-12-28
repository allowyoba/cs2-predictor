package quota

import "time"

type Limits struct {
	PerMinute, PerDay, PerMonth int
	BytesPerDay                 int64
}

// Shadow budgets are shared by all features and chats, independent of API keys.
func ShadowLimits(provider string) (Limits, bool) {
	switch provider {
	case "PROPLINE":
		return Limits{PerMinute: 4, PerDay: 96, BytesPerDay: 5_000_000_000}, true
	case "MOVIODDS":
		return Limits{PerMinute: 30, PerDay: 48, PerMonth: 1500}, true
	case "ODDSLINK":
		return Limits{PerMinute: 2, PerDay: 20, PerMonth: 620}, true
	case "START.GG":
		return Limits{PerMinute: 20, PerDay: 96}, true
	}
	return Limits{}, false
}

// Allowance describes the provider remainder at observation, before local reservations.
type Allowance struct {
	ObservedAt, ResetAt time.Time
	Remaining           int
	BytesRemaining      int64
}

type Request struct {
	AccountCheck bool
	Provider     string
	Units        int
	MaxBytes     int64
	Objects      int
	Account      Allowance
}

func (r Request) Allowed(l Limits, now time.Time) bool {
	if r.AccountCheck {
		return r.validAccountCheck()
	}
	a := r.Account
	if r.Units < 1 || r.MaxBytes < 1 || r.MaxBytes > 50_000_000 || a.Remaining < r.Units || !now.Before(a.ResetAt) || a.ObservedAt.After(now) || now.Sub(a.ObservedAt) > 24*time.Hour {
		return false
	}
	if r.Provider == "START.GG" && (r.Objects < 1 || r.Objects > 1000) {
		return false
	}
	return l.BytesPerDay == 0 || a.BytesRemaining >= r.MaxBytes
}

func (r Request) validAccountCheck() bool {
	return r.Provider == "ODDSLINK" && r.Units == 1 && r.MaxBytes > 0 && r.MaxBytes <= 65536
}
