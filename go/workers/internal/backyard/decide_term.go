package backyard

const (
	termDeleverSeconds int64 = 24 * 3600
)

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
