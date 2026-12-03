package earn

import (
	"bytes"
	"context"
	"encoding/binary"
	"sort"
	"testing"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"
)

func encodeProgramInteractionPolicyAccount(
	t *testing.T,
	settings solana.PublicKey,
	seed uint64,
	vaultIndex uint8,
	threshold uint16,
	kind uint8,
	signers []solana.PublicKey,
) (solana.PublicKey, *chain.Account) {
	t.Helper()
	pda, bump, err := squads.PolicyAddress(settings, seed)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	write := func(value any) {
		if err := binary.Write(&buf, binary.LittleEndian, value); err != nil {
			t.Fatal(err)
		}
	}
	buf.Write(squads.PolicyDiscriminator[:])
	buf.Write(settings[:])
	write(seed)
	write(bump)
	write(uint64(1))
	write(uint64(0))
	write(uint32(len(signers)))
	for _, signer := range signers {
		buf.Write(signer[:])
		write(uint8(squads.FullPermissions))
	}
	write(threshold)
	write(uint32(0))
	write(kind)
	write(vaultIndex)
	return pda, &chain.Account{
		Key:      pda,
		Owner:    squads.ProgramID,
		Lamports: 1_000_000,
		Data:     buf.Bytes(),
	}
}

type fakeFinalizerRPC struct {
	slot        uint64
	accounts    map[solana.PublicKey]*chain.Account
	commitments []rpc.CommitmentType
	batches     [][]solana.PublicKey
}

func (f *fakeFinalizerRPC) Accounts(_ context.Context, keys []solana.PublicKey, commitment rpc.CommitmentType, _ uint64) (uint64, []*chain.Account, error) {
	f.commitments = append(f.commitments, commitment)
	f.batches = append(f.batches, append([]solana.PublicKey(nil), keys...))
	out := make([]*chain.Account, len(keys))
	for i, key := range keys {
		out[i] = f.accounts[key]
	}
	return f.slot, out, nil
}

type fakeFinalizerRow struct {
	row       UnfinalizedRoutePolicy
	cluster   string
	finalized bool
}

type fakeFinalizerStore struct {
	rows          []*fakeFinalizerRow
	skipPromoteID map[int64]bool
	promotedCalls []int64
}

func (f *fakeFinalizerStore) ListUnfinalizedRoutePolicies(_ context.Context, cluster string, afterSlot, afterID int64, limit int) ([]UnfinalizedRoutePolicy, error) {
	var matching []UnfinalizedRoutePolicy
	for _, item := range f.rows {
		if item.finalized {
			continue
		}
		if item.cluster != cluster && item.cluster != "unknown" {
			continue
		}
		if item.row.LastSeenSlot > afterSlot || (item.row.LastSeenSlot == afterSlot && item.row.ID > afterID) {
			matching = append(matching, item.row)
		}
	}
	sort.Slice(matching, func(i, j int) bool {
		if matching[i].LastSeenSlot == matching[j].LastSeenSlot {
			return matching[i].ID < matching[j].ID
		}
		return matching[i].LastSeenSlot < matching[j].LastSeenSlot
	})
	if len(matching) > limit {
		matching = matching[:limit]
	}
	return matching, nil
}

func (f *fakeFinalizerStore) PromoteRoutePolicyFinalized(_ context.Context, id, lastSeenSlot int64, lastSeenSignature, cluster string) (bool, error) {
	f.promotedCalls = append(f.promotedCalls, id)
	if f.skipPromoteID[id] {
		return false, nil
	}
	for _, item := range f.rows {
		if item.row.ID == id && !item.finalized && item.row.LastSeenSlot == lastSeenSlot && item.row.LastSeenSignature == lastSeenSignature {
			item.finalized = true
			if item.cluster == "unknown" {
				item.cluster = cluster
			}
			return true, nil
		}
	}
	return false, nil
}

func TestPromoteFinalizedPoliciesAndKeysetPagination(t *testing.T) {
	delegate := solana.PublicKey{9}

	settingsLegacy := solana.PublicKey{1}
	pdaLegacy, accLegacy := encodeProgramInteractionPolicyAccount(t, settingsLegacy, 1, 1, 1, uint8(squads.PolicyProgramInteraction), []solana.PublicKey{delegate})

	settingsDead := solana.PublicKey{2}
	pdaDead, _, err := squads.PolicyAddress(settingsDead, 1)
	if err != nil {
		t.Fatal(err)
	}

	settingsConfirmed := solana.PublicKey{3}
	pdaConfirmed, accConfirmed := encodeProgramInteractionPolicyAccount(t, settingsConfirmed, 2, 1, 1, uint8(squads.PolicyProgramInteraction), []solana.PublicKey{delegate})

	settingsPending := solana.PublicKey{4}
	pdaPending, accPending := encodeProgramInteractionPolicyAccount(t, settingsPending, 1, 1, 1, uint8(squads.PolicyProgramInteraction), []solana.PublicKey{delegate})

	settingsConcurrent := solana.PublicKey{5}
	pdaConcurrent, accConcurrent := encodeProgramInteractionPolicyAccount(t, settingsConcurrent, 1, 1, 1, uint8(squads.PolicyProgramInteraction), []solana.PublicKey{delegate})

	store := &fakeFinalizerStore{
		skipPromoteID: map[int64]bool{5: true},
		rows: []*fakeFinalizerRow{
			// Occupies page 1 (batchSize=2) alongside legacy row; missing on-chain must NOT starve page 2.
			{
				cluster: "unknown",
				row: UnfinalizedRoutePolicy{
					ID: 1, Settings: settingsDead.String(), PolicySeed: 1, PolicyAccount: pdaDead.String(),
					VaultIndex: 1, DelegatedSigners: []string{delegate.String()}, Threshold: 1,
					LastSeenSlot: 100, LastSeenSignature: "sig-dead",
				},
			},
			{
				cluster: "unknown",
				row: UnfinalizedRoutePolicy{
					ID: 2, Settings: settingsLegacy.String(), PolicySeed: 1, PolicyAccount: pdaLegacy.String(),
					VaultIndex: 1, DelegatedSigners: []string{delegate.String()}, Threshold: 1,
					LastSeenSlot: 100, LastSeenSignature: "sig-legacy",
				},
			},
			{
				cluster: "mainnet-beta",
				row: UnfinalizedRoutePolicy{
					ID: 3, Settings: settingsConfirmed.String(), PolicySeed: 2, PolicyAccount: pdaConfirmed.String(),
					VaultIndex: 1, DelegatedSigners: []string{delegate.String()}, Threshold: 1,
					LastSeenSlot: 150, LastSeenSignature: "sig-confirmed",
				},
			},
			{
				cluster: "mainnet-beta",
				row: UnfinalizedRoutePolicy{
					ID: 5, Settings: settingsConcurrent.String(), PolicySeed: 1, PolicyAccount: pdaConcurrent.String(),
					VaultIndex: 1, DelegatedSigners: []string{delegate.String()}, Threshold: 1,
					LastSeenSlot: 160, LastSeenSignature: "sig-concurrent",
				},
			},
			{
				cluster: "mainnet-beta",
				row: UnfinalizedRoutePolicy{
					ID: 4, Settings: settingsPending.String(), PolicySeed: 1, PolicyAccount: pdaPending.String(),
					VaultIndex: 1, DelegatedSigners: []string{delegate.String()}, Threshold: 1,
					LastSeenSlot: 250, LastSeenSignature: "sig-pending",
				},
			},
		},
	}

	rpcClient := &fakeFinalizerRPC{
		slot: 200,
		accounts: map[solana.PublicKey]*chain.Account{
			pdaLegacy:     accLegacy,
			pdaConfirmed:  accConfirmed,
			pdaPending:    accPending,
			pdaConcurrent: accConcurrent,
		},
	}

	outcome, findings, err := promoteFinalizedPolicies(context.Background(), store, rpcClient, "mainnet-beta", 2, 10)
	if err != nil {
		t.Fatalf("promoteFinalizedPolicies failed: %v", err)
	}
	if outcome.Checked != 5 || outcome.Promoted != 2 || outcome.Pending != 1 || outcome.Unverified != 1 {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}
	if len(findings) != 1 || findings[0].row.ID != 1 || findings[0].reason != "account_missing_at_finalized" {
		t.Fatalf("unexpected findings: %+v", findings)
	}
	if len(rpcClient.commitments) != 3 {
		t.Fatalf("expected 3 finalized RPC batches for 5 rows at batchSize=2, got %d", len(rpcClient.commitments))
	}
	for i, commitment := range rpcClient.commitments {
		if commitment != rpc.CommitmentFinalized {
			t.Fatalf("batch %d used commitment %q, want finalized", i, commitment)
		}
	}
	if !store.rows[1].finalized || store.rows[1].cluster != "mainnet-beta" {
		t.Fatalf("legacy row was not promoted and stamped with mainnet-beta: %+v", store.rows[1])
	}
	if !store.rows[2].finalized {
		t.Fatalf("confirmed row on page 2 was not promoted: %+v", store.rows[2])
	}
	if store.rows[0].finalized || store.rows[3].finalized || store.rows[4].finalized {
		t.Fatalf("unexpected promotion of dead/concurrent/pending row")
	}
}

func TestVerifyFinalizedPolicyAccountRejectsMismatches(t *testing.T) {
	delegate := solana.PublicKey{9}
	otherDelegate := solana.PublicKey{10}
	settings := solana.PublicKey{7}
	pda, account := encodeProgramInteractionPolicyAccount(t, settings, 4, 1, 1, uint8(squads.PolicyProgramInteraction), []solana.PublicKey{delegate})
	baseRow := UnfinalizedRoutePolicy{
		ID:                42,
		Settings:          settings.String(),
		PolicySeed:        4,
		PolicyAccount:     pda.String(),
		VaultIndex:        1,
		DelegatedSigners:  []string{delegate.String()},
		Threshold:         1,
		LastSeenSlot:      500,
		LastSeenSignature: "sig-ok",
	}

	if ok, pending, reason := verifyFinalizedPolicyAccount(baseRow, account, 500); !ok || pending || reason != "" {
		t.Fatalf("valid account rejected: ok=%v pending=%v reason=%q", ok, pending, reason)
	}
	if ok, pending, reason := verifyFinalizedPolicyAccount(baseRow, account, 499); ok || !pending || reason != "slot_not_finalized" {
		t.Fatalf("slot before last_seen_slot should be pending: ok=%v pending=%v reason=%q", ok, pending, reason)
	}

	cases := []struct {
		name       string
		mutateRow  func(*UnfinalizedRoutePolicy)
		mutateAcc  func(*chain.Account)
		wantReason string
	}{
		{
			name:       "wrong owner",
			mutateAcc:  func(a *chain.Account) { a.Owner = solana.SystemProgramID },
			wantReason: "decode_failed",
		},
		{
			name:       "wrong settings",
			mutateRow:  func(r *UnfinalizedRoutePolicy) { r.Settings = solana.PublicKey{88}.String() },
			wantReason: "settings_mismatch",
		},
		{
			name:       "wrong seed",
			mutateRow:  func(r *UnfinalizedRoutePolicy) { r.PolicySeed = 5 },
			wantReason: "seed_mismatch",
		},
		{
			name:       "wrong vault index",
			mutateRow:  func(r *UnfinalizedRoutePolicy) { r.VaultIndex = 2 },
			wantReason: "vault_index_mismatch",
		},
		{
			name:       "wrong threshold",
			mutateRow:  func(r *UnfinalizedRoutePolicy) { r.Threshold = 2 },
			wantReason: "threshold_mismatch",
		},
		{
			name:       "wrong signers",
			mutateRow:  func(r *UnfinalizedRoutePolicy) { r.DelegatedSigners = []string{otherDelegate.String()} },
			wantReason: "signers_mismatch",
		},
		{
			name:       "wrong pda key",
			mutateAcc:  func(a *chain.Account) { a.Key = solana.PublicKey{99} },
			wantReason: "pda_mismatch",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := baseRow
			accCopy := *account
			accCopy.Data = append([]byte(nil), account.Data...)
			if tc.mutateRow != nil {
				tc.mutateRow(&row)
			}
			if tc.mutateAcc != nil {
				tc.mutateAcc(&accCopy)
			}
			ok, pending, reason := verifyFinalizedPolicyAccount(row, &accCopy, 500)
			if ok || pending || reason != tc.wantReason {
				t.Fatalf("got ok=%v pending=%v reason=%q, want false/false/%q", ok, pending, reason, tc.wantReason)
			}
		})
	}
}
