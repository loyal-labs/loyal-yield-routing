package earnreconcile

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	kaminocatalog "github.com/loyal-labs/loyal-yield-routing/go/workers/internal/observer/kamino"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/observer/watch"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/kamino"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/spl"
	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"
)

const (
	defaultHistoryPageSize  = 1000
	defaultMaxHistoryPages  = 50
	defaultExecutionBatchSz = 10
	defaultMaxRPCRetries    = 8
	defaultInitialBackoff   = 400 * time.Millisecond
	defaultMaxBackoff       = 8 * time.Second
	defaultRPCRPS           = 12
)

// ChainReader abstracts the Solana RPC operations used by the reconciler so
// unit tests can exercise scanning without network calls.
type ChainReader interface {
	ScanUnrecordedExecutions(ctx context.Context, vaultKey solana.PublicKey, minSlot uint64, known map[string]struct{}) (ScannedHistory, error)
	ReadLiveVaultValue(ctx context.Context, vaultKey solana.PublicKey) (int64, uint64, error)
	VerifyUnanchored(ctx context.Context, vaultKey, settingsKey solana.PublicKey, signatures []string) (provenUnanchored, anchored []string, err error)
}

// ScannedHistory holds unrecorded finalized executions fetched for one vault,
// along with the set of all non-failed finalized signatures touching the vault
// at or after minSlot.
type ScannedHistory struct {
	ScannedSignatures  int
	Truncated          bool
	AllVaultSignatures map[string]struct{}
	Executions         []FetchedExecution
}

// FetchedExecution pairs a signature with its decoded finalized execution.
type FetchedExecution struct {
	Signature string
	Execution *chain.Execution
}

// pacer enforces a simple shared RPC request cadence across concurrent workers
// so fleet audits do not burst past Helius rate limits.
type pacer struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
}

func newPacer(rps float64) *pacer {
	if rps <= 0 {
		return nil
	}
	return &pacer{interval: time.Duration(float64(time.Second) / rps)}
}

func (p *pacer) wait(ctx context.Context, units int) error {
	if p == nil || units <= 0 {
		return nil
	}
	cost := time.Duration(units) * p.interval
	p.mu.Lock()
	now := time.Now()
	if p.next.Before(now) {
		p.next = now
	}
	waitUntil := p.next
	p.next = p.next.Add(cost)
	p.mu.Unlock()

	delay := time.Until(waitUntil)
	if delay <= 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// RPCScanner implements ChainReader on top of *chain.Client with shared pacing,
// bounded retries, and an in-memory Kamino reserve cache for fleet-wide audits.
type RPCScanner struct {
	client          *chain.Client
	markets         []solana.PublicKey
	stables         []watch.Stablecoin
	stableMintSet   map[solana.PublicKey]struct{}
	maxHistoryPages int
	batchSize       int
	pacer           *pacer

	mu       sync.RWMutex
	reserves map[solana.PublicKey]kamino.Reserve
}

// NewRPCScanner constructs an RPCScanner using the full supported Kamino market
// catalog and Earn stablecoin set.
func NewRPCScanner(client *chain.Client) *RPCScanner {
	return NewRPCScannerWithRPS(client, defaultRPCRPS)
}

// NewRPCScannerWithRPS constructs an RPCScanner paced to rps RPC calls/sec
// (each getTransaction inside a batch counts as 1 unit).
func NewRPCScannerWithRPS(client *chain.Client, rps float64) *RPCScanner {
	stables := watch.Stablecoins()
	mintSet := make(map[solana.PublicKey]struct{}, len(stables))
	for _, s := range stables {
		mintSet[s.Mint] = struct{}{}
	}
	return &RPCScanner{
		client:          client,
		markets:         kaminocatalog.PolicyMarketKeys("aggressive"),
		stables:         stables,
		stableMintSet:   mintSet,
		maxHistoryPages: defaultMaxHistoryPages,
		batchSize:       defaultExecutionBatchSz,
		pacer:           newPacer(rps),
		reserves:        make(map[solana.PublicKey]kamino.Reserve),
	}
}

func (s *RPCScanner) retry(ctx context.Context, units int, fn func(context.Context) (any, error)) (any, error) {
	backoff := defaultInitialBackoff
	for attempt := 0; attempt < defaultMaxRPCRetries; attempt++ {
		if err := s.pacer.wait(ctx, units); err != nil {
			return nil, err
		}
		val, err := fn(ctx)
		if err == nil {
			return val, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !errors.Is(err, chain.ErrRateLimited) && !errors.Is(err, chain.ErrUnavailable) {
			return nil, err
		}
		if attempt == defaultMaxRPCRetries-1 {
			return nil, err
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		backoff *= 2
		if backoff > defaultMaxBackoff {
			backoff = defaultMaxBackoff
		}
	}
	return nil, errors.New("rpc retry loop exhausted")
}

// ScanUnrecordedExecutions pages finalized signatures for vaultKey back to
// minSlot, skips failed and already-known signatures, and fetches the remaining
// executions in bounded batches.
func (s *RPCScanner) ScanUnrecordedExecutions(ctx context.Context, vaultKey solana.PublicKey, minSlot uint64, known map[string]struct{}) (ScannedHistory, error) {
	result := ScannedHistory{
		AllVaultSignatures: make(map[string]struct{}),
	}
	var toFetch []solana.Signature
	var before solana.Signature

	for page := 0; page < s.maxHistoryPages; page++ {
		raw, err := s.retry(ctx, 1, func(ctx context.Context) (any, error) {
			return s.client.History(ctx, vaultKey, defaultHistoryPageSize, before, rpc.CommitmentFinalized, 0)
		})
		if err != nil {
			return result, fmt.Errorf("history page %d for %s: %w", page, vaultKey, err)
		}
		rows := raw.([]chain.Signed)
		if len(rows) == 0 {
			break
		}
		reachedMinSlot := false
		for _, row := range rows {
			result.ScannedSignatures++
			if row.Slot < minSlot {
				reachedMinSlot = true
				continue
			}
			if row.Failed {
				continue
			}
			sigStr := row.Signature.String()
			result.AllVaultSignatures[sigStr] = struct{}{}
			if _, ok := known[sigStr]; ok {
				continue
			}
			toFetch = append(toFetch, row.Signature)
		}
		if reachedMinSlot || len(rows) < defaultHistoryPageSize {
			break
		}
		before = rows[len(rows)-1].Signature
		if page == s.maxHistoryPages-1 {
			result.Truncated = true
		}
	}

	result.Executions = make([]FetchedExecution, 0, len(toFetch))
	for start := 0; start < len(toFetch); start += s.batchSize {
		end := min(start+s.batchSize, len(toFetch))
		batch := toFetch[start:end]
		raw, err := s.retry(ctx, len(batch), func(ctx context.Context) (any, error) {
			return s.client.Executions(ctx, batch, rpc.CommitmentFinalized)
		})
		if err != nil {
			return result, fmt.Errorf("fetch executions batch [%d:%d] for %s: %w", start, end, vaultKey, err)
		}
		execs := raw.([]*chain.Execution)
		for i, sig := range batch {
			if execs[i] == nil {
				return result, fmt.Errorf("finalized transaction %s unavailable from RPC", sig)
			}
			result.Executions = append(result.Executions, FetchedExecution{
				Signature: sig.String(),
				Execution: execs[i],
			})
		}
	}
	return result, nil
}

// ReadLiveVaultValue reads the vault's finalized on-chain Kamino obligations
// and idle stablecoin ATAs, converting collateral deposits into redeemable
// liquidity via each reserve's exchange rate.
func (s *RPCScanner) ReadLiveVaultValue(ctx context.Context, vaultKey solana.PublicKey) (int64, uint64, error) {
	obligations := make([]solana.PublicKey, 0, len(s.markets))
	for _, market := range s.markets {
		ob, err := kamino.VanillaObligation(vaultKey, market)
		if err != nil {
			return 0, 0, fmt.Errorf("derive obligation for market %s: %w", market, err)
		}
		obligations = append(obligations, ob)
	}
	idleATAs := make([]solana.PublicKey, 0, len(s.stables))
	for _, stable := range s.stables {
		ata, err := spl.AssociatedTokenAddress(vaultKey, stable.Mint, stable.TokenProgram)
		if err != nil {
			return 0, 0, fmt.Errorf("derive idle ATA for mint %s: %w", stable.Mint, err)
		}
		idleATAs = append(idleATAs, ata)
	}

	addresses := make([]solana.PublicKey, 0, len(obligations)+len(idleATAs))
	addresses = append(addresses, obligations...)
	addresses = append(addresses, idleATAs...)

	type accountsResp struct {
		slot     uint64
		accounts []*chain.Account
	}
	raw, err := s.retry(ctx, 1, func(ctx context.Context) (any, error) {
		slot, accs, err := s.client.Accounts(ctx, addresses, rpc.CommitmentFinalized, 0)
		return accountsResp{slot: slot, accounts: accs}, err
	})
	if err != nil {
		return 0, 0, fmt.Errorf("read live vault accounts for %s: %w", vaultKey, err)
	}
	resp := raw.(accountsResp)

	type openDeposit struct {
		market  solana.PublicKey
		reserve solana.PublicKey
		amount  uint64
	}
	var deposits []openDeposit
	missingReserves := make(map[solana.PublicKey]struct{})

	for i := 0; i < len(obligations); i++ {
		acc := resp.accounts[i]
		if acc == nil || acc.Owner != kamino.ProgramID {
			continue
		}
		ob, err := kamino.DecodeObligation(acc)
		if err != nil {
			return 0, 0, fmt.Errorf("decode obligation %s: %w", obligations[i], err)
		}
		if ob.Owner != vaultKey {
			continue
		}
		for _, dep := range ob.Deposits {
			if dep.Reserve.IsZero() || dep.DepositedAmount == 0 {
				continue
			}
			deposits = append(deposits, openDeposit{
				market:  ob.LendingMarket,
				reserve: dep.Reserve,
				amount:  dep.DepositedAmount,
			})
			if _, ok := s.cachedReserve(dep.Reserve); !ok {
				missingReserves[dep.Reserve] = struct{}{}
			}
		}
	}

	if len(missingReserves) > 0 {
		keys := make([]solana.PublicKey, 0, len(missingReserves))
		for k := range missingReserves {
			keys = append(keys, k)
		}
		rawRes, err := s.retry(ctx, 1, func(ctx context.Context) (any, error) {
			slot, accs, err := s.client.Accounts(ctx, keys, rpc.CommitmentFinalized, 0)
			return accountsResp{slot: slot, accounts: accs}, err
		})
		if err != nil {
			return 0, 0, fmt.Errorf("read Kamino reserves for %s: %w", vaultKey, err)
		}
		rResp := rawRes.(accountsResp)
		s.mu.Lock()
		for i, key := range keys {
			acc := rResp.accounts[i]
			if acc == nil || acc.Owner != kamino.ProgramID {
				s.mu.Unlock()
				return 0, 0, fmt.Errorf("reserve account %s unavailable", key)
			}
			decoded, err := kamino.DecodeReserve(acc)
			if err != nil {
				s.mu.Unlock()
				return 0, 0, fmt.Errorf("decode reserve %s: %w", key, err)
			}
			s.reserves[key] = decoded
		}
		s.mu.Unlock()
	}

	var total uint64
	for _, dep := range deposits {
		reserve, ok := s.cachedReserve(dep.reserve)
		if !ok {
			return 0, 0, fmt.Errorf("reserve %s missing from cache", dep.reserve)
		}
		if reserve.LendingMarket != dep.market {
			continue
		}
		if _, supported := s.stableMintSet[reserve.LiquidityMint]; !supported {
			continue
		}
		liq, err := reserve.CollateralToLiquidity(dep.amount)
		if err != nil {
			return 0, 0, fmt.Errorf("convert collateral to liquidity for %s: %w", dep.reserve, err)
		}
		if total+liq < total {
			return 0, 0, errors.New("live vault value overflow")
		}
		total += liq
	}

	for i := 0; i < len(idleATAs); i++ {
		acc := resp.accounts[len(obligations)+i]
		if acc == nil {
			continue
		}
		held, err := spl.DecodeTokenAccount(acc)
		if err != nil {
			return 0, 0, fmt.Errorf("decode idle token account %s: %w", idleATAs[i], err)
		}
		if held.Owner != vaultKey {
			continue
		}
		if _, supported := s.stableMintSet[held.Mint]; !supported {
			continue
		}
		if total+held.Amount < total {
			return 0, 0, errors.New("live vault idle value overflow")
		}
		total += held.Amount
	}

	if total > math.MaxInt64 {
		return 0, 0, errors.New("live vault value exceeds int64")
	}
	return int64(total), resp.slot, nil
}

func (s *RPCScanner) cachedReserve(key solana.PublicKey) (kamino.Reserve, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	res, ok := s.reserves[key]
	return res, ok
}

// VerifyUnanchored fetches finalized executions for candidate signatures and
// proves whether each transaction touched zero Earn vault anchors (vault PDA,
// Squads settings, Kamino obligations, or vault stablecoin idle ATAs) or failed
// on-chain.
func (s *RPCScanner) VerifyUnanchored(ctx context.Context, vaultKey, settingsKey solana.PublicKey, signatures []string) (provenUnanchored, anchored []string, err error) {
	if len(signatures) == 0 {
		return nil, nil, nil
	}
	anchors := map[solana.PublicKey]struct{}{
		vaultKey:    {},
		settingsKey: {},
	}
	for _, market := range s.markets {
		ob, derr := kamino.VanillaObligation(vaultKey, market)
		if derr != nil {
			return nil, nil, fmt.Errorf("derive obligation anchor for %s: %w", market, derr)
		}
		anchors[ob] = struct{}{}
	}
	for _, stable := range s.stables {
		ata, derr := spl.AssociatedTokenAddress(vaultKey, stable.Mint, stable.TokenProgram)
		if derr != nil {
			return nil, nil, fmt.Errorf("derive idle ATA anchor for %s: %w", stable.Mint, derr)
		}
		anchors[ata] = struct{}{}
	}

	parsed := make([]solana.Signature, len(signatures))
	for i, sig := range signatures {
		key, perr := solana.SignatureFromBase58(sig)
		if perr != nil {
			return nil, nil, fmt.Errorf("invalid candidate unanchored signature %q: %w", sig, perr)
		}
		parsed[i] = key
	}

	for start := 0; start < len(parsed); start += s.batchSize {
		end := min(start+s.batchSize, len(parsed))
		batch := parsed[start:end]
		raw, rerr := s.retry(ctx, len(batch), func(ctx context.Context) (any, error) {
			return s.client.Executions(ctx, batch, rpc.CommitmentFinalized)
		})
		if rerr != nil {
			return nil, nil, fmt.Errorf("verify unanchored batch [%d:%d] for %s: %w", start, end, vaultKey, rerr)
		}
		execs := raw.([]*chain.Execution)
		for i, sig := range batch {
			exec := execs[i]
			if exec == nil {
				return nil, nil, fmt.Errorf("candidate unanchored transaction %s unavailable from RPC", sig)
			}
			if exec.Err != nil {
				provenUnanchored = append(provenUnanchored, sig.String())
				continue
			}
			touchesVault := false
			for _, key := range exec.Keys {
				if _, ok := anchors[key]; ok {
					touchesVault = true
					break
				}
			}
			if touchesVault {
				anchored = append(anchored, sig.String())
			} else {
				provenUnanchored = append(provenUnanchored, sig.String())
			}
		}
	}
	return provenUnanchored, anchored, nil
}
