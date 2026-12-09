package backyard

// A term reserve (KLend v1.25 term debt; the wYLDS reserve 34GJ… lends for
// 30 days) admits a borrow only while two deadlines are ahead: its market-wide
// DebtMaturityTimestamp, when it has one, and each obligation's own term end,
// its last borrow plus DebtTermSeconds. Every borrow on the reserve starts the
// obligation's term again. Past its end a borrow can borrow no more
// (DebtReachedReserveDebtTerm) and becomes liquidatable.

func kaminoReserveTermOpen(reserve decodedKaminoReserve, now int64) bool {
	t := reserve.terms
	return t.SupportedInterestTerms() == nil && (t.DebtMaturityTimestamp == 0 || now >= 0 && uint64(now) < t.DebtMaturityTimestamp)
}

// termDebt reads an obligation's borrow on reserve as chain keeps it: the
// slot's renewable end (last borrow plus the reserve's debt term), the
// reserve's market-wide maturity, which a renewal does not move, and the
// slot's rollover consent. Nil when it owes nothing there or the reserve has
// no term; SlotUnknown when term debt carries no borrow time.
func termDebt(obligation decodedKaminoObligation, reserve decodedKaminoReserve) *TermDebt {
	terms := reserve.terms
	if obligation.debtRaw == 0 || terms.DebtTermSeconds == 0 && terms.DebtMaturityTimestamp == 0 {
		return nil
	}
	c := obligation.debtBorrow.Rollover
	t := &TermDebt{Config: RolloverConfig{Enabled: c.Enabled, WindowDays: c.WindowDays, MaxBorrowRateBPS: c.MaxBorrowRateBPS, MinDebtTermSeconds: c.MinDebtTermSeconds},
		ReserveTermSeconds: terms.DebtTermSeconds}
	for _, p := range terms.BorrowRateCurve {
		t.ReserveMaxRateBPS = max(t.ReserveMaxRateBPS, p.BorrowRateBPS)
	}
	end, ok := obligation.debtBorrow.DebtTermEnd(terms)
	switch {
	case terms.DebtTermSeconds != 0 && (!ok || end > 1<<62):
		t.SlotUnknown = true
	case ok:
		t.SlotEndUnix = int64(end)
	}
	if market, has := terms.DebtMaturity(); has && market <= 1<<62 {
		t.ReserveMaturityUnix = int64(market)
	}
	if t.SlotEndUnix == 0 && t.ReserveMaturityUnix == 0 && !t.SlotUnknown {
		return nil
	}
	return t
}

func kaminoObligationTermOpen(obligation decodedKaminoObligation, reserve decodedKaminoReserve, now int64) bool {
	t := termDebt(obligation, reserve)
	end, known := t.Deadline()
	return kaminoReserveTermOpen(reserve, now) && !t.Unknown() && (!known || now < end)
}

func observedTermDebt(accounts []ConfirmedAccount, route RuntimeRoute) (*TermDebt, error) {
	account := accountAt(accounts, route.Kamino.Obligation)
	if account.Address != route.Kamino.Obligation || account.Lamports == 0 {
		return nil, nil
	}
	reserve, err := decodeKaminoReserve(accountAt(accounts, route.Kamino.DebtReserve), route.Kamino.DebtMint, route.Kamino)
	if err != nil {
		return nil, err
	}
	obligation, err := decodeKaminoObligation(account, route.Kamino)
	if err != nil {
		return nil, err
	}
	return termDebt(obligation, reserve), nil
}
