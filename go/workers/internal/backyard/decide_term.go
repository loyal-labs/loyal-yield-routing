package backyard

const (
	termDeleverSeconds  int64 = 24 * 3600
	termMaturityUnknown int64 = -1
)

func applyDebtTerm(s *Snapshot, accounts []ConfirmedAccount, route RuntimeRoute) error {
	s.ChainUnix = clockUnixTimestamp(accounts)
	end, err := observedDebtTermEnd(accounts, route)
	if err != nil {
		return err
	}
	s.DebtTermEndUnix = end
	return nil
}

func termSecondsLeft(s Snapshot) (int64, bool) {
	if s.PositionDebtRaw <= 0 || s.DebtTermEndUnix <= 0 || s.ChainUnix <= 0 {
		return 0, false
	}
	return s.DebtTermEndUnix - s.ChainUnix, true
}

func termDebtUnknown(s Snapshot) bool {
	return s.PositionDebtRaw > 0 && s.DebtTermEndUnix == termMaturityUnknown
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
