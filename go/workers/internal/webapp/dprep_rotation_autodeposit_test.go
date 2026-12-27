package webapp

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earncatalog"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnprep"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/spl"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

var rotationTestRouter = solana.MustPublicKeyFromBase58("9xQeWvG816bUx9EPjHmaT23yvVM2ZWbrrpZb9PusVFin")

type installedPolicy struct {
	seed        uint64
	delegate    solana.PublicKey
	constraints []squads.InstructionConstraintView
}

type rotationRules struct {
	route, setup, autodeposit []squads.InstructionConstraintView
}

func testRotationRules(t *testing.T, account EarnAccount) rotationRules {
	t.Helper()
	route, err := EarnRoutePayload(account.Cluster, account.Vault, nil)
	if err != nil {
		t.Fatal(err)
	}
	setup, err := EarnSetupPayload(account.Cluster, account.Vault)
	if err != nil {
		t.Fatal(err)
	}
	return rotationRules{route: route, setup: setup, autodeposit: testAutodepositConstraint(t, account, 250_000_000)}
}

func testAutodepositConstraint(t *testing.T, account EarnAccount, limit uint64) []squads.InstructionConstraintView {
	t.Helper()
	usdc := solana.MustPublicKeyFromBase58(earncatalog.USDC)
	walletATA, err := spl.AssociatedTokenAddress(account.Wallet, usdc, solana.TokenProgramID)
	if err != nil {
		t.Fatal(err)
	}
	vaultATA, err := spl.AssociatedTokenAddress(account.Vault, usdc, solana.TokenProgramID)
	if err != nil {
		t.Fatal(err)
	}
	return []squads.InstructionConstraintView{autodepositCanonicalTransferConstraint(
		autodepositSetupInput{AmountPerPeriodRaw: limit, WalletAddress: account.Wallet.String()},
		autodepositSubscriptionEventAuthority(), account.Vault, autodepositSubscriptionAuthority(account.Wallet, usdc), walletATA, vaultATA, usdc)}
}

func rotationRoutes(t *testing.T, account EarnAccount, walletLamports uint64, installed ...installedPolicy) earnRoutes {
	t.Helper()
	accounts := map[solana.PublicKey]testChainAccount{}
	if walletLamports > 0 {
		accounts[account.Wallet] = testChainAccount{owner: solana.SystemProgramID, lamports: walletLamports}
	}
	return rotationRoutesWith(t, account, accounts, installed...)
}

func rotationRoutesWith(t *testing.T, account EarnAccount, accounts map[solana.PublicKey]testChainAccount, installed ...installedPolicy) earnRoutes {
	t.Helper()
	var last uint64
	for _, policy := range installed {
		last = max(last, policy.seed)
		accounts[testPolicyAddress(t, account, policy.seed)] = testChainAccount{
			owner: squads.ProgramID, lamports: 3_000_000,
			data: encodeTestSquadsProgramPolicy(t, account.Settings, policy.seed, policy.delegate, earnprep.EarnVaultIndex, policy.constraints),
		}
	}
	accounts[account.Settings] = testChainAccount{owner: squads.ProgramID, lamports: 3_000_000, data: encodeTestSquadsSettings(t, account.Wallet, &last)}
	return earnRoutes{Earn: Earn{Chain: newMockAccountsChain(t, accounts), Cluster: Mainnet, PolicySigner: rotationTestRouter}}
}

func testPolicyAddress(t *testing.T, account EarnAccount, seed uint64) solana.PublicKey {
	t.Helper()
	address, _, err := squads.PolicyAddress(account.Settings, seed)
	if err != nil {
		t.Fatal(err)
	}
	return address
}

func preparedRotation(t *testing.T, routes earnRoutes, account EarnAccount, current solana.PublicKey) *EarnPolicyRotatePrepareResponse {
	t.Helper()
	state, err := routes.resolveEarnPolicyRotationState(t.Context(), account)
	if err != nil {
		t.Fatal(err)
	}
	autodeposit, err := carryAutodeposit(account, routes.PolicySigner, state, []string{current.String()})
	if err != nil {
		t.Fatal(err)
	}
	response, err := buildEarnPolicyRotationResponse(account, state, autodeposit, routes.PolicySigner)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func rotationStages(response *EarnPolicyRotatePrepareResponse) (stages []string) {
	for _, tx := range response.Transactions {
		stages = append(stages, tx.Stage)
	}
	return stages
}

func refusalCode(err error) string {
	var refused *routeError
	if errors.As(err, &refused) {
		return refused.Detail.Code
	}
	return ""
}

func TestRotationCarriesAutodepositThroughEveryInterruption(t *testing.T) {
	account := testEarnAccount(t)
	rules := testRotationRules(t, account)
	retired := retiredCompromisedRouterSigner
	oldRoute, oldSetup := installedPolicy{1, retired, rules.route}, installedPolicy{2, retired, rules.setup}
	leftover, autodeposit := installedPolicy{3, retired, rules.autodeposit}, installedPolicy{4, retired, rules.autodeposit}
	newRoute, newSetup := installedPolicy{5, rotationTestRouter, rules.route}, installedPolicy{6, rotationTestRouter, rules.setup}
	current := testPolicyAddress(t, account, autodeposit.seed)

	for name, tc := range map[string]struct {
		installed []installedPolicy
		stages    []string
		removed   []uint64
	}{
		"nothing landed": {
			[]installedPolicy{oldRoute, oldSetup, leftover, autodeposit},
			[]string{"atomic_rotate", "setup_finalize", "update_autodeposit"}, []uint64{1, 2, 3},
		},
		"route landed": {
			[]installedPolicy{leftover, autodeposit, newRoute},
			[]string{"setup_finalize", "update_autodeposit"}, []uint64{3},
		},
		"pair landed": {
			[]installedPolicy{autodeposit, newRoute, newSetup},
			[]string{"update_autodeposit"}, nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			response := preparedRotation(t, rotationRoutes(t, account, 0, tc.installed...), account, current)
			if stages := rotationStages(response); !slices.Equal(stages, tc.stages) {
				t.Fatalf("stages = %v, want %v", stages, tc.stages)
			}
			var removed, want []string
			for _, tx := range response.Transactions {
				removed = append(removed, tx.RemovedPolicyAccounts...)
				if tx.SerializedBytes > depositMaxPacketBytes {
					t.Fatalf("%s takes %d bytes", tx.Stage, tx.SerializedBytes)
				}
			}
			for _, seed := range tc.removed {
				want = append(want, testPolicyAddress(t, account, seed).String())
			}
			if !slices.Equal(removed, want) {
				t.Fatalf("removed %v, want %v", removed, want)
			}
			if refund := uint64(len(want)) * 3_000_000; response.EstimatedRefundLamports != refund {
				t.Fatalf("refund = %d, want %d", response.EstimatedRefundLamports, refund)
			}

			last := response.Transactions[len(response.Transactions)-1]
			if last.UpdatedPolicyAccount == nil || *last.UpdatedPolicyAccount != current.String() {
				t.Fatalf("last transaction updates %v, want %s", last.UpdatedPolicyAccount, current)
			}
			actions, err := squads.DecodeSettingsActions(decodeWireOperationInstruction(t, last.Operation))
			if err != nil || len(actions) != 1 {
				t.Fatalf("update decodes to %v, %v", actions, err)
			}
			if actions[0].PolicyAccount != current || !slices.Equal(actions[0].DelegatedSigners, []solana.PublicKey{rotationTestRouter}) ||
				!squads.ConstraintsEqual(actions[0].Payload.Constraints, rules.autodeposit) {
				t.Fatalf("update changes more than the router key: %+v", actions[0])
			}
		})
	}
}

func TestAutodepositOnlyAccountPaysForNoNewPair(t *testing.T) {
	account := testEarnAccount(t)
	rules := testRotationRules(t, account)
	routes := rotationRoutes(t, account, 0, installedPolicy{3, retiredCompromisedRouterSigner, rules.autodeposit})
	policy := testPolicyAddress(t, account, 3)

	for name, tc := range map[string]struct {
		current solana.PublicKey
		stage   string
		removed []string
	}{
		"still the wallet's Autodeposit": {policy, "update_autodeposit", []string{}},
		"left behind by a closed one":    {solana.PublicKey{}, "remove_retired", []string{policy.String()}},
	} {
		t.Run(name, func(t *testing.T) {
			response := preparedRotation(t, routes, account, tc.current)
			if len(response.Transactions) != 1 || response.Transactions[0].Stage != tc.stage || !slices.Equal(response.Transactions[0].RemovedPolicyAccounts, tc.removed) {
				t.Fatalf("transactions = %+v, want one %s", response.Transactions, tc.stage)
			}
			if response.Transactions[0].CreatedPolicyAccount != nil || response.Persistence != nil {
				t.Fatalf("an account without a route was given one: %+v", response)
			}
		})
	}
}

func TestRotationRefusesToDropAnAutodepositItCannotKeep(t *testing.T) {
	account := testEarnAccount(t)
	rules := testRotationRules(t, account)
	installed := installedPolicy{3, retiredCompromisedRouterSigner, rules.autodeposit}

	// No database answer: the rotation cannot tell a live Autodeposit from a
	// leftover, so it must not guess.
	_, err := rotationRoutes(t, account, 0, installed).prepareEarnPolicyRotation(t.Context(), account, "")
	if code := refusalCode(err); code != "autodeposit_state_unavailable" {
		t.Fatalf("refusal = %q (%v)", code, err)
	}

	// Two open records, each with a retired policy: only one can be carried.
	second := installedPolicy{4, retiredCompromisedRouterSigner, rules.autodeposit}
	routes := rotationRoutes(t, account, 0, installed, second)
	state, err := routes.resolveEarnPolicyRotationState(t.Context(), account)
	if err != nil {
		t.Fatal(err)
	}
	_, err = carryAutodeposit(account, rotationTestRouter, state, []string{testPolicyAddress(t, account, 3).String(), testPolicyAddress(t, account, 4).String()})
	if code := refusalCode(err); code != "autodeposit_not_portable" {
		t.Fatalf("second Autodeposit: refusal = %q (%v)", code, err)
	}
}

// The owner signs the carried rules again for a key that is in use, so nothing
// but the wallet's own Autodeposit may come along.
func TestRotationSignsNoRulesButTheOwnersAutodeposit(t *testing.T) {
	account := testEarnAccount(t)
	stranger := solana.MustPublicKeyFromBase58("4Nd1mBQtrMJVYVfKf2PJy9NZUZdTAsp7D4xWLs4gDB4T")
	type rules = []squads.InstructionConstraintView
	pin := func(index int, key solana.PublicKey) func(rules) rules {
		return func(r rules) rules {
			r[0].AccountConstraints[index].Pubkeys = []solana.PublicKey{key}
			return r
		}
	}
	for name, change := range map[string]func(rules) rules{
		"another wallet's tokens": pin(2, stranger),
		"another destination":     pin(3, stranger),
		"another token":           pin(4, stranger),
		"another vault as signer": pin(6, stranger),
		"a second destination": func(r rules) rules {
			r[0].AccountConstraints[3].Pubkeys = append(slices.Clone(r[0].AccountConstraints[3].Pubkeys), stranger)
			return r
		},
		"no destination": func(r rules) rules {
			r[0].AccountConstraints = slices.Delete(slices.Clone(r[0].AccountConstraints), 3, 4)
			return r
		},
		"no limit": func(r rules) rules {
			delegation := &r[0].AccountConstraints[0]
			delegation.AccountData = delegation.AccountData[:len(delegation.AccountData)-1]
			return r
		},
		"another instruction": func(r rules) rules {
			r[0].DataConstraints[0].DataValue.U8++
			return r
		},
		"any instruction besides": func(r rules) rules {
			return append(r, squads.InstructionConstraintView{ProgramID: autodepositSubscriptionsProgram})
		},
	} {
		t.Run(name, func(t *testing.T) {
			routes := rotationRoutes(t, account, 0, installedPolicy{3, retiredCompromisedRouterSigner, change(testAutodepositConstraint(t, account, 250_000_000))})
			state, err := routes.resolveEarnPolicyRotationState(t.Context(), account)
			if err != nil {
				t.Fatal(err)
			}
			update, err := carryAutodeposit(account, rotationTestRouter, state, []string{testPolicyAddress(t, account, 3).String()})
			if code := refusalCode(err); update != nil || code != "autodeposit_not_portable" {
				t.Fatalf("update = %+v, refusal = %q (%v)", update, code, err)
			}
		})
	}
}

func TestRotationAsksForTheSolItsTransactionsNeed(t *testing.T) {
	account := testEarnAccount(t)
	rules := testRotationRules(t, account)
	retired := retiredCompromisedRouterSigner
	const fee, walletMinimum = 30_000, 128 * 2_575
	rent := func(size uint64) uint64 { return (128 + size) * 2_575 }

	for name, tc := range map[string]struct {
		installed []installedPolicy
		current   uint64
		required  uint64
	}{
		// The first refund pays for everything after it.
		"full pair and Autodeposit": {
			[]installedPolicy{{1, retired, rules.route}, {2, retired, rules.setup}, {3, retired, rules.autodeposit}}, 3, fee + rent(1110),
		},
		// Nothing is refunded before the setup policy is paid for.
		"resumed after the route landed": {
			[]installedPolicy{{3, retired, rules.autodeposit}, {4, rotationTestRouter, rules.route}}, 3,
			fee + rent(1190) + fee + rent(1377) - 3_000_000 + walletMinimum,
		},
		"leftover Autodeposit only": {
			[]installedPolicy{{3, retired, rules.autodeposit}}, 0, fee + walletMinimum,
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, balance := range []uint64{0, tc.required - 1, tc.required} {
				routes := rotationRoutes(t, account, balance, tc.installed...)
				response := preparedRotation(t, routes, account, testPolicyAddress(t, account, tc.current))
				err := routes.requireRotationSol(t.Context(), account.Wallet, response.Transactions)
				if balance == tc.required {
					if err != nil {
						t.Fatalf("a wallet holding the requirement was refused: %v", err)
					}
					continue
				}
				if code := refusalCode(err); code != "insufficient_native_sol" {
					t.Fatalf("balance %d of %d: refusal = %q (%v)", balance, tc.required, code, err)
				}
				var refused *routeError
				errors.As(err, &refused)
				for _, want := range []string{"about " + solRoundedUp(tc.required) + " SOL", "at least " + solRoundedUp(tc.required-balance) + " SOL", "Nothing was changed"} {
					if !strings.Contains(refused.Detail.Message, want) {
						t.Fatalf("message %q lacks %q", refused.Detail.Message, want)
					}
				}
			}
		})
	}
	if got := solRoundedUp(3_200_001); got != "0.0033" {
		t.Fatalf("0.003200001 SOL is asked for as %s", got)
	}
}
