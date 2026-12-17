package txguard

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strings"

	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/spl"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

const (
	DefaultComputeUnitLimit = uint32(300_000)
	Vault0CPIHeadroomCU     = uint32(35_000)
)

type BalanceDelta struct {
	Direction       string `json:"direction"` // "out" | "in"
	Mint            string `json:"mint"`      // "SOL" or base58 mint
	Symbol          string `json:"symbol"`
	AmountRaw       string `json:"amountRaw"`
	Decimals        uint8  `json:"decimals"`
	FormattedAmount string `json:"formattedAmount"`
	VerifiedMint    bool   `json:"verifiedMint"`
}

// RPCClient is the narrow subset of chain.Client required by the Vault 0
// simulator, allowing full deterministic testing without a live validator.
type RPCClient interface {
	Accounts(ctx context.Context, keys []solana.PublicKey, commitment rpc.CommitmentType, minContextSlot uint64) (uint64, []*chain.Account, error)
	TokenAccounts(ctx context.Context, owner, program solana.PublicKey, commitment rpc.CommitmentType, minContextSlot uint64) (uint64, []chain.Account, error)
	Simulate(ctx context.Context, wire []byte, opts rpc.SimulateTransactionOpts) (chain.Simulated, error)
	Blockhash(ctx context.Context, commitment rpc.CommitmentType, minContextSlot uint64) (solana.Hash, uint64, uint64, error)
}

var _ RPCClient = (*chain.Client)(nil)

type WrapInput struct {
	SettingsPDA solana.PublicKey
	UserSigner  solana.PublicKey
	FeePayer    solana.PublicKey
	Vault0      solana.PublicKey
	Inner       []squads.Instruction
	Blockhash   solana.Hash
}

type WrappedTransaction struct {
	UnsignedTxBase64 string
	WireBytes        []byte
	WrappedIx        squads.Instruction
	WatchedAccounts  []solana.PublicKey
}

func computeBudgetSetLimitIx(units uint32) solana.Instruction {
	data := make([]byte, 5)
	data[0] = 2 // SetComputeUnitLimit
	binary.LittleEndian.PutUint32(data[1:], units)
	return solana.NewInstruction(ComputeBudgetProgramID, nil, data)
}

// WrapVault0Transaction separates any ComputeBudget instructions to the outer
// transaction (adding +35k CU headroom for Squads CPI) and wraps all remaining
// inner instructions inside ExecuteVaultSyncV2(AccountIndex: 0).
func WrapVault0Transaction(in WrapInput) (WrappedTransaction, error) {
	if in.SettingsPDA.IsZero() || in.UserSigner.IsZero() || in.Vault0.IsZero() {
		return WrappedTransaction{}, errors.New("WrapVault0Transaction requires settingsPDA, userSigner, and vault0")
	}
	feePayer := in.FeePayer
	if feePayer.IsZero() {
		feePayer = in.UserSigner
	}

	var cuLimit uint32
	var inner []squads.Instruction
	for _, ix := range in.Inner {
		if ix.ProgramID == ComputeBudgetProgramID {
			if len(ix.Data) == 5 && ix.Data[0] == 2 {
				cuLimit = binary.LittleEndian.Uint32(ix.Data[1:])
			}
			continue
		}
		inner = append(inner, ix)
	}
	if len(inner) == 0 {
		return WrappedTransaction{}, errors.New("no non-ComputeBudget inner instructions to wrap")
	}
	if cuLimit == 0 {
		cuLimit = DefaultComputeUnitLimit
	} else {
		cuLimit = min(cuLimit+Vault0CPIHeadroomCU, 1_400_000)
	}

	wrappedIx, err := squads.ExecuteVaultSyncV2(squads.ExecuteVaultSync{
		Settings:     in.SettingsPDA,
		Signer:       in.UserSigner,
		Vault:        in.Vault0,
		AccountIndex: 0,
		Inner:        inner,
	})
	if err != nil {
		return WrappedTransaction{}, err
	}

	metas := make([]*solana.AccountMeta, len(wrappedIx.Accounts))
	for i := range wrappedIx.Accounts {
		m := wrappedIx.Accounts[i]
		metas[i] = &m
	}
	outerIxs := []solana.Instruction{
		computeBudgetSetLimitIx(cuLimit),
		solana.NewInstruction(wrappedIx.ProgramID, metas, wrappedIx.Data),
	}

	blockhash := in.Blockhash
	if blockhash.IsZero() {
		blockhash = solana.MustHashFromBase58("11111111111111111111111111111111")
	}
	tx, err := solana.NewTransaction(outerIxs, blockhash, solana.TransactionPayer(feePayer))
	if err != nil {
		return WrappedTransaction{}, fmt.Errorf("compile wrapped vault0 tx: %w", err)
	}
	wire, err := tx.MarshalBinary()
	if err != nil {
		return WrappedTransaction{}, fmt.Errorf("marshal wrapped vault0 tx: %w", err)
	}

	// Collect unique writable accounts plus vault0 for simulation watch list.
	seen := map[solana.PublicKey]bool{in.Vault0: true}
	watched := []solana.PublicKey{in.Vault0}
	for _, ix := range inner {
		for _, m := range ix.Accounts {
			if m.IsWritable && !seen[m.PublicKey] {
				seen[m.PublicKey] = true
				watched = append(watched, m.PublicKey)
			}
		}
	}

	return WrappedTransaction{
		UnsignedTxBase64: base64.StdEncoding.EncodeToString(wire),
		WireBytes:        wire,
		WrappedIx:        wrappedIx,
		WatchedAccounts:  watched,
	}, nil
}

type SimulationReport struct {
	Slot         uint64
	Units        uint64
	Deltas       []BalanceDelta
	Logs         []string
	WrappedTxB64 string
}

// SimulateVault0 runs Loyal's own RPC simulation of the wrapped Vault 0
// transaction and extracts exact pre/post SOL + SPL token balance deltas for
// every account owned by Vault 0.
func SimulateVault0(ctx context.Context, client RPCClient, in WrapInput) (SimulationReport, error) {
	if client == nil {
		return SimulationReport{}, errors.New("RPC client not configured for simulation")
	}
	bh, _, slot, err := client.Blockhash(ctx, rpc.CommitmentConfirmed, 0)
	if err != nil {
		return SimulationReport{}, fmt.Errorf("fetch blockhash: %w", err)
	}
	in.Blockhash = bh

	wrapped, err := WrapVault0Transaction(in)
	if err != nil {
		return SimulationReport{}, err
	}

	// Build complete watch set: Vault 0 + writable accounts in tx + Vault 0's existing token accounts.
	watchSeen := map[solana.PublicKey]bool{}
	var watchKeys []solana.PublicKey
	addWatch := func(pk solana.PublicKey) {
		if !pk.IsZero() && !watchSeen[pk] {
			watchSeen[pk] = true
			watchKeys = append(watchKeys, pk)
		}
	}
	for _, k := range wrapped.WatchedAccounts {
		addWatch(k)
	}
	for _, prog := range []solana.PublicKey{SPLTokenProgramID, SPLToken2022ProgramID} {
		if _, existingTokens, tErr := client.TokenAccounts(ctx, in.Vault0, prog, rpc.CommitmentConfirmed, 0); tErr == nil {
			for _, ta := range existingTokens {
				addWatch(ta.Key)
			}
		}
	}
	if len(watchKeys) > 64 {
		watchKeys = watchKeys[:64]
	}

	// Fetch pre-state at confirmed commitment
	preSlot, preAccounts, err := client.Accounts(ctx, watchKeys, rpc.CommitmentConfirmed, slot)
	if err != nil {
		return SimulationReport{}, fmt.Errorf("read pre-simulation accounts: %w", err)
	}

	sim, err := client.Simulate(ctx, wrapped.WireBytes, rpc.SimulateTransactionOpts{
		SigVerify:              false,
		ReplaceRecentBlockhash: true,
		Commitment:             rpc.CommitmentConfirmed,
		MinContextSlot:         &preSlot,
		Accounts: &rpc.SimulateTransactionAccountsOpts{
			Encoding:  solana.EncodingBase64,
			Addresses: watchKeys,
		},
	})
	if err != nil {
		return SimulationReport{}, err
	}

	deltas := ComputeBalanceDeltas(in.Vault0, watchKeys, preAccounts, sim.Accounts)
	return SimulationReport{
		Slot:         sim.Slot,
		Units:        sim.Units,
		Deltas:       deltas,
		Logs:         sim.Logs,
		WrappedTxB64: wrapped.UnsignedTxBase64,
	}, nil
}

// ComputeBalanceDeltas computes exact Vault 0 SOL and SPL/Token-2022 balance
// deltas from pre-state and simulated post-state account snapshots.
func ComputeBalanceDeltas(vault0 solana.PublicKey, keys []solana.PublicKey, pre, post []*chain.Account) []BalanceDelta {
	var deltas []BalanceDelta

	// 1. Vault 0 native SOL lamport delta
	for i, k := range keys {
		if k != vault0 {
			continue
		}
		var preLamports, postLamports uint64
		if i < len(pre) && pre[i] != nil {
			preLamports = pre[i].Lamports
		}
		if i < len(post) && post[i] != nil {
			postLamports = post[i].Lamports
		}
		if preLamports != postLamports {
			diff := new(big.Int).Sub(new(big.Int).SetUint64(postLamports), new(big.Int).SetUint64(preLamports))
			deltas = append(deltas, formatDelta("SOL", "SOL", diff, 9, true))
		}
		break
	}

	// 2. SPL Token & Token-2022 accounts owned by Vault 0
	type mintAgg struct {
		mint solana.PublicKey
		diff *big.Int
	}
	byMint := map[solana.PublicKey]*mintAgg{}
	addMintDiff := func(mint solana.PublicKey, preAmt, postAmt uint64) {
		if preAmt == postAmt {
			return
		}
		agg, ok := byMint[mint]
		if !ok {
			agg = &mintAgg{mint: mint, diff: new(big.Int)}
			byMint[mint] = agg
		}
		delta := new(big.Int).Sub(new(big.Int).SetUint64(postAmt), new(big.Int).SetUint64(preAmt))
		agg.diff.Add(agg.diff, delta)
	}

	for i := range keys {
		var preAcc, postAcc *chain.Account
		if i < len(pre) {
			preAcc = pre[i]
		}
		if i < len(post) {
			postAcc = post[i]
		}
		preTok, preOK := decodeVaultToken(vault0, preAcc)
		postTok, postOK := decodeVaultToken(vault0, postAcc)
		switch {
		case preOK && postOK && preTok.Mint == postTok.Mint:
			addMintDiff(preTok.Mint, preTok.Amount, postTok.Amount)
		case preOK && !postOK:
			addMintDiff(preTok.Mint, preTok.Amount, 0)
		case !preOK && postOK:
			addMintDiff(postTok.Mint, 0, postTok.Amount)
		}
	}

	var mintKeys []solana.PublicKey
	for m := range byMint {
		mintKeys = append(mintKeys, m)
	}
	sort.Slice(mintKeys, func(i, j int) bool {
		return mintKeys[i].String() < mintKeys[j].String()
	})
	for _, m := range mintKeys {
		agg := byMint[m]
		if agg.diff.Sign() == 0 {
			continue
		}
		symbol := shortKey(m)
		decimals := uint8(6)
		verified := false
		if meta, ok := LookupMint(m); ok {
			symbol = meta.Symbol
			decimals = meta.Decimals
			verified = meta.Verified
		}
		deltas = append(deltas, formatDelta(m.String(), symbol, agg.diff, decimals, verified))
	}

	// Outflows first, then inflows, for clear user visual hierarchy.
	sort.SliceStable(deltas, func(i, j int) bool {
		if deltas[i].Direction != deltas[j].Direction {
			return deltas[i].Direction == "out"
		}
		return deltas[i].Symbol < deltas[j].Symbol
	})
	return deltas
}

func decodeVaultToken(vault0 solana.PublicKey, acc *chain.Account) (spl.TokenAccount, bool) {
	if acc == nil {
		return spl.TokenAccount{}, false
	}
	if acc.Owner != SPLTokenProgramID && acc.Owner != SPLToken2022ProgramID {
		return spl.TokenAccount{}, false
	}
	tok, err := spl.DecodeTokenAccount(acc)
	if err != nil || tok.Owner != vault0 {
		return spl.TokenAccount{}, false
	}
	return tok, true
}

func formatDelta(mint, symbol string, diff *big.Int, decimals uint8, verified bool) BalanceDelta {
	dir := "in"
	signPrefix := "+"
	abs := new(big.Int).Abs(diff)
	if diff.Sign() < 0 {
		dir = "out"
		signPrefix = "-"
	}
	return BalanceDelta{
		Direction:       dir,
		Mint:            mint,
		Symbol:          symbol,
		AmountRaw:       abs.String(),
		Decimals:        decimals,
		FormattedAmount: signPrefix + formatUnits(abs, decimals),
		VerifiedMint:    verified,
	}
}

func formatUnits(raw *big.Int, decimals uint8) string {
	if decimals == 0 {
		return raw.String()
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil)
	whole := new(big.Int).Div(raw, scale)
	rem := new(big.Int).Mod(raw, scale)
	if rem.Sign() == 0 {
		return whole.String()
	}
	frac := fmt.Sprintf("%0*s", int(decimals), rem.String())
	frac = strings.TrimRight(frac, "0")
	if len(frac) > 6 {
		frac = frac[:6]
	}
	return whole.String() + "." + frac
}

// HasSimulationDrifted compares an intent's initial Loyal RPC simulation deltas
// against a fresh re-simulation run when the user opens the Approval Screen.
// Returns true if any mint appeared/disappeared, flipped direction, or shifted
// by more than toleranceBps (default 50 bps = 0.5%).
func HasSimulationDrifted(initial, latest []BalanceDelta, toleranceBps int64) bool {
	if toleranceBps <= 0 {
		toleranceBps = 50
	}
	if len(initial) != len(latest) {
		return true
	}
	byKey := map[string]BalanceDelta{}
	for _, d := range initial {
		byKey[d.Mint+":"+d.Direction] = d
	}
	for _, d := range latest {
		prev, ok := byKey[d.Mint+":"+d.Direction]
		if !ok {
			return true
		}
		a, okA := new(big.Int).SetString(prev.AmountRaw, 10)
		b, okB := new(big.Int).SetString(d.AmountRaw, 10)
		if !okA || !okB {
			return true
		}
		if a.Cmp(b) == 0 {
			continue
		}
		diff := new(big.Int).Abs(new(big.Int).Sub(a, b))
		// diff * 10000 > a * toleranceBps
		lhs := new(big.Int).Mul(diff, big.NewInt(10000))
		rhs := new(big.Int).Mul(a, big.NewInt(toleranceBps))
		if lhs.Cmp(rhs) > 0 {
			return true
		}
	}
	return false
}

// BuildSPLTransferInstruction builds a canonical SPL Token TransferChecked
// instruction from Vault 0's ATA to a destination ATA.
func BuildSPLTransferInstruction(sourceATA, mint, destATA, vault0, tokenProgram solana.PublicKey, amount uint64, decimals uint8) squads.Instruction {
	if tokenProgram.IsZero() {
		tokenProgram = SPLTokenProgramID
	}
	data := make([]byte, 10)
	data[0] = 12 // TransferChecked
	binary.LittleEndian.PutUint64(data[1:9], amount)
	data[9] = decimals
	return squads.Instruction{
		ProgramID: tokenProgram,
		Accounts: []solana.AccountMeta{
			{PublicKey: sourceATA, IsWritable: true},
			{PublicKey: mint},
			{PublicKey: destATA, IsWritable: true},
			{PublicKey: vault0, IsSigner: true},
		},
		Data: data,
	}
}

// BuildCreateATAIdempotentInstruction builds Associated Token Program
// CreateIdempotent (opcode 1) funded by payer.
func BuildCreateATAIdempotentInstruction(payer, ata, owner, mint, tokenProgram solana.PublicKey) squads.Instruction {
	if tokenProgram.IsZero() {
		tokenProgram = SPLTokenProgramID
	}
	return squads.Instruction{
		ProgramID: AssociatedTokenProgramID,
		Accounts: []solana.AccountMeta{
			{PublicKey: payer, IsSigner: true, IsWritable: true},
			{PublicKey: ata, IsWritable: true},
			{PublicKey: owner},
			{PublicKey: mint},
			{PublicKey: SystemProgramID},
			{PublicKey: tokenProgram},
		},
		Data: []byte{1}, // CreateIdempotent
	}
}

func ParseDecimalToRaw(amountStr string, decimals uint8) (uint64, error) {
	s := strings.TrimSpace(amountStr)
	if s == "" || strings.HasPrefix(s, "-") {
		return 0, errors.New("amount must be a positive decimal")
	}
	rat, ok := new(big.Rat).SetString(s)
	if !ok || rat.Sign() <= 0 {
		return 0, fmt.Errorf("invalid positive amount %q", amountStr)
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil)
	rat.Mul(rat, new(big.Rat).SetInt(scale))
	num := new(big.Int).Quo(rat.Num(), rat.Denom())
	if num.Sign() <= 0 || !num.IsUint64() {
		return 0, fmt.Errorf("amount %q out of uint64 range", amountStr)
	}
	return num.Uint64(), nil
}

func FormatRawAmount(amount uint64, decimals uint8) string {
	return formatUnits(new(big.Int).SetUint64(amount), decimals)
}

func FormatUSD(amount uint64, decimals uint8) string {
	f := float64(amount) / math.Pow10(int(decimals))
	return fmt.Sprintf("$%.2f", f)
}
