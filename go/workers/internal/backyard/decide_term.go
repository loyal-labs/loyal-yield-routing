package backyard

const (
	termDeleverSeconds int64 = 24 * 3600
)

// The rollover policy's writes (policy.go termRolloverPolicy) and the window
// KLend renews in.
const (
	renewMaxRateBPS     uint32 = 800
	renewMinTermSeconds uint64 = 2_592_000
	renewWindowDays     uint8  = 4
	renewWindowSeconds  int64  = int64(renewWindowDays) * 86_400
)

// termPhase is what a lane's term debt asks of the engine this tick. It is
// derived from the snapshot alone and kept nowhere.
type termPhase uint8

const (
	termNone termPhase = iota
	termUnknown
	termMaturity
	termConsentStanding
	termRenewDue
	termRunning
)

const (
	termRenewReason         = "term_renew"
	termConsentRevokeReason = "term_consent_revoke"
)

// termPhaseOf reads phases in order. Maturity pays off whatever else holds.
// Consent left enabled outside our own packet lets KLend move the debt to any
// reserve meeting it, so it is revoked before any renewal. A renewal is due
// inside the window when KLend would accept it (reserve.rs max_borrow_rate_bps;
// obligation.rs DebtReserveConstraint::check_satisfying, maturity at least the
// minimum term away) and the policy that signs it is installed once.
func termPhaseOf(s Snapshot) termPhase {
	t := s.Term
	switch {
	case t == nil || s.PositionDebtRaw <= 0:
		return termNone
	case termDebtUnknown(s):
		return termUnknown
	case termDeleverDue(s):
		return termMaturity
	case !t.Renewable:
		return termRunning
	case t.Config.Enabled:
		return termConsentStanding
	}
	left, ok := termSecondsLeft(s)
	maturityOK := t.ReserveMaturityUnix == 0 || t.ReserveMaturityUnix-s.ChainUnix >= int64(renewMinTermSeconds)
	if ok && t.SlotEndUnix > 0 && t.SlotEndUnix-s.ChainUnix <= renewWindowSeconds && left > 0 && maturityOK &&
		t.ReserveMaxRateBPS <= renewMaxRateBPS && t.ReserveTermSeconds >= renewMinTermSeconds && t.RenewPolicyOnce {
		return termRenewDue
	}
	return termRunning
}

// renewWindowOpen gates the policy read observation makes for renewal.
func renewWindowOpen(s Snapshot) bool {
	t := s.Term
	return t != nil && t.Renewable && !t.SlotUnknown && t.SlotEndUnix > 0 && s.ChainUnix > 0 && t.SlotEndUnix-s.ChainUnix <= renewWindowSeconds
}

func applyDebtTerm(s *Snapshot, accounts []ConfirmedAccount, route RuntimeRoute) error {
	s.ChainUnix = clockUnixTimestamp(accounts)
	term, err := observedTermDebt(accounts, route)
	if err != nil {
		return err
	}
	s.Term = term
	return nil
}

func termSecondsLeft(s Snapshot) (int64, bool) {
	end, known := s.Term.Deadline()
	if s.PositionDebtRaw <= 0 || !known || end <= 0 || s.ChainUnix <= 0 {
		return 0, false
	}
	return end - s.ChainUnix, true
}

func termDebtUnknown(s Snapshot) bool {
	return s.PositionDebtRaw > 0 && s.Term.Unknown()
}

func termDeleverDue(s Snapshot) bool {
	if !earnActiveLane(s.RouteLane) || !s.HasPosition {
		return false
	}
	left, ok := termSecondsLeft(s)
	return ok && (left < termDeleverSeconds)
}

func termDays(s Snapshot) (float64, bool) {
	left, ok := termSecondsLeft(s)
	return float64(left) / 86_400, ok
}

func termMatured(s Snapshot) bool {
	end, known := s.Term.Deadline()
	return known && end > 0 && end <= s.ChainUnix
}
