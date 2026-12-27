package webapp

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/solana-foundation/solana-go/v2"
	"github.com/solana-foundation/solana-go/v2/rpc"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnprep"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

type dprepGeneration int

const (
	dprepGenerationNone dprepGeneration = iota
	dprepGenerationCompatible
	dprepGenerationLegacy
)

type dprepRentCandidate struct {
	account solana.PublicKey
	known   bool
	kind    string
	label   string
	space   uint64
	stage   string
}

type dprepResolvedPolicy struct {
	account      solana.PublicKey
	seed         uint64
	setupAccount *solana.PublicKey
	setupSeed    uint64
	operation    *DepositWirePreparedOperation
	finalize     *DepositWirePreparedOperation
	persistence  *EarnPolicyPersistence
	rent         []dprepRentCandidate
}

type dprepKnownRoute struct {
	account solana.PublicKey
	seed    uint64
}

type dprepPolicyShapes struct {
	route, legacyRoute, setup squads.Policy
}

func dprepShapesFor(account EarnAccount) (dprepPolicyShapes, error) {
	route, err := EarnRoutePayload(account.Cluster, account.Vault, nil)
	if err != nil {
		return dprepPolicyShapes{}, err
	}
	legacy, err := EarnRoutePayload(account.Cluster, account.Vault, &depositTokenProgramID)
	if err != nil {
		return dprepPolicyShapes{}, err
	}
	setup, err := EarnSetupPayload(account.Cluster, account.Vault)
	if err != nil {
		return dprepPolicyShapes{}, err
	}
	return dprepPolicyShapes{
		route:       squads.Policy{VaultIndex: earnprep.EarnVaultIndex, Constraints: route},
		legacyRoute: squads.Policy{VaultIndex: earnprep.EarnVaultIndex, Constraints: legacy},
		setup:       squads.Policy{VaultIndex: earnprep.EarnVaultIndex, Constraints: setup},
	}, nil
}

func dprepPolicyOf(decoded squads.DecodedPolicy) squads.Policy {
	policy := squads.Policy{VaultIndex: decoded.VaultIndex, Constraints: decoded.Constraints}
	if decoded.Full != nil {
		policy.SpendingLimits = decoded.Full.Payload.SpendingLimits
	}
	return policy
}

func (s dprepPolicyShapes) generation(decoded squads.DecodedPolicy) dprepGeneration {
	policy := dprepPolicyOf(decoded)
	switch {
	case policy.Equal(s.route):
		return dprepGenerationCompatible
	case policy.Equal(s.legacyRoute):
		return dprepGenerationLegacy
	}
	return dprepGenerationNone
}

func dprepAssertTokenProgram(generation dprepGeneration, tokenProgram solana.PublicKey) error {
	if generation == dprepGenerationLegacy && tokenProgram == solana.Token2022ProgramID {
		return earnError(http.StatusConflict, "earn_policy_update_required",
			"This Earn policy must be updated before it can deposit Token-2022 assets.")
	}
	return nil
}

const (
	retiredPolicyScanTimeout         = 10 * time.Second
	retiredPolicyScanMaxSeeds uint64 = 1000
	maxScannablePolicySeed    uint64 = min(depositMaxPolicySeed, retiredPolicyScanMaxSeeds)
)

func policyUsesRetiredSigner(decoded squads.DecodedPolicy) bool {
	for _, signer := range decoded.Signers {
		if isCompromisedPolicySigner(signer) {
			return true
		}
	}
	return false
}

func policyAccountRetiredSigners(decoded squads.PolicyAccount) []solana.PublicKey {
	var out []solana.PublicKey
	for _, signer := range decoded.Signers {
		if isCompromisedPolicySigner(signer.Key) && !slices.Contains(out, signer.Key) {
			out = append(out, signer.Key)
		}
	}
	return out
}

func policyAccountUsesRetiredSigner(decoded squads.PolicyAccount) bool {
	return len(policyAccountRetiredSigners(decoded)) > 0
}

func policyAccountIsEarnVault(decoded squads.PolicyAccount) bool {
	return decoded.Kind == squads.PolicyProgramInteraction &&
		decoded.AccountIndex != nil &&
		*decoded.AccountIndex == earnprep.EarnVaultIndex
}

func earnPolicyRotationRequiredError(message string) error {
	return earnError(http.StatusConflict, "earn_policy_rotation_required", message)
}

func (h dprepRoutes) assertCanonical(account EarnAccount, address solana.PublicKey, decoded squads.DecodedPolicy, want squads.Policy, label string, seed uint64) error {
	if err := h.requireActivePolicySigner(); err != nil {
		return err
	}
	if seed > depositMaxPolicySeed {
		return fmt.Errorf("%s seed is too large for this client.", label)
	}
	expected, _, err := squads.PolicyAddress(account.Settings, seed)
	if err != nil {
		return err
	}
	switch {
	case address != expected:
		return fmt.Errorf("%s account does not match its policy seed.", label)
	case decoded.Settings != account.Settings:
		return fmt.Errorf("%s belongs to another Settings account.", label)
	case decoded.Seed != seed:
		return fmt.Errorf("%s seed does not match its account.", label)
	case decoded.Threshold != 1:
		return fmt.Errorf("%s threshold is not canonical.", label)
	case decoded.TimeLock != 0:
		return fmt.Errorf("%s timelock is not canonical.", label)
	case policyUsesRetiredSigner(decoded):
		return earnPolicyRotationRequiredError(fmt.Sprintf("%s uses retired compromised router signer and must be rotated.", label))
	case len(decoded.Signers) != 1:
		return fmt.Errorf("%s signer set is not canonical.", label)
	case decoded.Signers[0] != h.PolicySigner:
		return fmt.Errorf("%s deployment signer does not match.", label)
	case len(decoded.Permissions) != 1 || decoded.Permissions[0] != squads.FullPermissions:
		return fmt.Errorf("%s signer permissions are not canonical.", label)
	case !dprepPolicyOf(decoded).Equal(want):
		return fmt.Errorf("%s instruction constraints are not canonical.", label)
	}
	return nil
}

func (h dprepRoutes) policyAt(ctx context.Context, address solana.PublicKey, label string) (*squads.DecodedPolicy, error) {
	_, read, err := h.Chain.Accounts(ctx, []solana.PublicKey{address}, rpc.CommitmentConfirmed, 0)
	if err != nil {
		return nil, err
	}
	if read[0] == nil {
		return nil, nil
	}
	if read[0].Owner != squads.ProgramID {
		return nil, fmt.Errorf("%s %s has an unexpected owner.", label, address)
	}
	decoded, err := squads.DecodeProgramInteractionPolicy(read[0])
	if err != nil {
		return nil, fmt.Errorf("%s %s is not a decodable policy account.", label, address)
	}
	return &decoded, nil
}

func dprepPolicyAddress(settings solana.PublicKey, seed uint64) (solana.PublicKey, error) {
	address, _, err := squads.PolicyAddress(settings, seed)
	return address, err
}

func dprepCurrentSeed(settings squads.Settings) uint64 {
	if settings.PolicySeed == nil {
		return 0
	}
	return *settings.PolicySeed
}

func (h dprepRoutes) resolvePolicy(ctx context.Context, account EarnAccount, tokenProgram solana.PublicKey, known *dprepKnownRoute) (dprepResolvedPolicy, error) {
	if err := h.requireActivePolicySigner(); err != nil {
		return dprepResolvedPolicy{}, err
	}
	shapes, err := dprepShapesFor(account)
	if err != nil {
		return dprepResolvedPolicy{}, err
	}
	if known != nil {
		return h.resolveKnownPolicy(ctx, account, tokenProgram, shapes, *known)
	}
	return h.scanPolicies(ctx, account, tokenProgram, shapes)
}

func (h dprepRoutes) resolveKnownPolicy(ctx context.Context, account EarnAccount, tokenProgram solana.PublicKey, shapes dprepPolicyShapes, known dprepKnownRoute) (dprepResolvedPolicy, error) {
	setupSeed := known.seed + 1
	if setupSeed > depositMaxPolicySeed {
		return dprepResolvedPolicy{}, errors.New("Earn setup policy seed is too large for this client.")
	}
	setupAddress, err := dprepPolicyAddress(account.Settings, setupSeed)
	if err != nil {
		return dprepResolvedPolicy{}, err
	}
	settings, retired, _, err := h.scanRetiredPoliciesWithAccounts(ctx, account.Settings)
	if err != nil {
		return dprepResolvedPolicy{}, err
	}
	if len(retired) > 0 {
		return dprepResolvedPolicy{}, earnPolicyRotationRequiredError("This Earn account has active policies signed by a retired router key and must be rotated before depositing.")
	}
	route, err := h.policyAt(ctx, known.account, "Earn route policy")
	if err != nil {
		return dprepResolvedPolicy{}, err
	}
	setup, err := h.policyAt(ctx, setupAddress, "Earn setup policy")
	if err != nil {
		return dprepResolvedPolicy{}, err
	}
	if route == nil {
		return h.scanPolicies(ctx, account, tokenProgram, shapes)
	}
	if policyUsesRetiredSigner(*route) {
		return dprepResolvedPolicy{}, earnPolicyRotationRequiredError("Earn route policy uses a retired router signer and must be rotated before depositing.")
	}
	if setup != nil && policyUsesRetiredSigner(*setup) {
		return dprepResolvedPolicy{}, earnPolicyRotationRequiredError("Earn setup policy uses a retired router signer and must be rotated before depositing.")
	}
	generation := shapes.generation(*route)
	if generation == dprepGenerationNone {
		if err := h.assertCanonical(account, known.account, *route, shapes.route, "Earn route policy", known.seed); err != nil {
			return dprepResolvedPolicy{}, err
		}
		return dprepResolvedPolicy{}, errors.New("Earn route policy capability is not recognized.")
	}
	if err := h.assertCanonical(account, known.account, *route, shapes.routeFor(generation), "Earn route policy", known.seed); err != nil {
		return dprepResolvedPolicy{}, err
	}
	if err := dprepAssertTokenProgram(generation, tokenProgram); err != nil {
		return dprepResolvedPolicy{}, err
	}
	if setup != nil {
		if err := h.assertCanonical(account, setupAddress, *setup, shapes.setup, "Earn setup policy", setupSeed); err != nil {
			return dprepResolvedPolicy{}, err
		}
		return dprepResolvedPolicy{account: known.account, seed: known.seed, setupAccount: &setupAddress, setupSeed: setupSeed}, nil
	}
	if dprepCurrentSeed(settings) != known.seed {
		return dprepResolvedPolicy{}, errors.New("Earn setup policy is absent but the Settings seed has advanced. Refresh policy state before depositing.")
	}
	return h.createSetupOnly(ctx, account, known.seed)
}

func (s dprepPolicyShapes) routeFor(generation dprepGeneration) squads.Policy {
	if generation == dprepGenerationLegacy {
		return s.legacyRoute
	}
	return s.route
}

type dprepScannedRoute struct {
	address    solana.PublicKey
	decoded    squads.DecodedPolicy
	generation dprepGeneration
}

func (h dprepRoutes) scanPolicies(ctx context.Context, account EarnAccount, tokenProgram solana.PublicKey, shapes dprepPolicyShapes) (dprepResolvedPolicy, error) {
	settings, retired, _, err := h.scanRetiredPoliciesWithAccounts(ctx, account.Settings)
	if err != nil {
		return dprepResolvedPolicy{}, err
	}
	if len(retired) > 0 {
		return dprepResolvedPolicy{}, earnPolicyRotationRequiredError("This Earn account has active policies signed by a retired router key and must be rotated before depositing.")
	}
	installed, err := h.installedPolicies(ctx, account.Settings, settings)
	if err != nil {
		return dprepResolvedPolicy{}, fmt.Errorf("Cannot safely scan Earn policies. %w", err)
	}

	var routes []dprepScannedRoute
	setups := map[uint64]solana.PublicKey{}
	for _, entry := range installed {
		decoded := entry.decoded
		if decoded.VaultIndex != earnprep.EarnVaultIndex || len(decoded.Constraints) == 0 {
			continue
		}
		if policyUsesRetiredSigner(decoded) {
			return dprepResolvedPolicy{}, earnPolicyRotationRequiredError("This Earn account has active policies signed by a retired router key and must be rotated before depositing.")
		}
		if !dprepAllKLend(decoded.Constraints) {
			continue
		}
		if generation := shapes.generation(decoded); generation != dprepGenerationNone {
			if err := h.assertCanonical(account, entry.address, decoded, shapes.routeFor(generation), "Earn route policy", decoded.Seed); err != nil {
				return dprepResolvedPolicy{}, err
			}
			routes = append(routes, dprepScannedRoute{address: entry.address, decoded: decoded, generation: generation})
			continue
		}
		if dprepPolicyOf(decoded).Equal(shapes.setup) {
			if err := h.assertCanonical(account, entry.address, decoded, shapes.setup, "Earn setup policy", decoded.Seed); err != nil {
				return dprepResolvedPolicy{}, err
			}
			setups[decoded.Seed] = entry.address
			continue
		}
		slog.Warn(fmt.Sprintf("[smart-account-vaults] skipping non-canonical Earn policy %s (seed %d) during policy scan", entry.address, decoded.Seed))
	}

	slices.SortStableFunc(routes, func(left, right dprepScannedRoute) int {
		if left.generation != right.generation {
			if left.generation == dprepGenerationCompatible {
				return -1
			}
			return 1
		}
		if left.decoded.Seed > right.decoded.Seed {
			return -1
		}
		return 1
	})
	for i := range routes {
		route := routes[i]
		setupSeed := route.decoded.Seed + 1
		if setupSeed > maxScannablePolicySeed {
			return dprepResolvedPolicy{}, errors.New("Earn setup policy seed is too large for this client.")
		}
		if setupAddress, ok := setups[setupSeed]; ok {
			if err := dprepAssertTokenProgram(route.generation, tokenProgram); err != nil {
				return dprepResolvedPolicy{}, err
			}
			return dprepResolvedPolicy{account: route.address, seed: route.decoded.Seed, setupAccount: &setupAddress, setupSeed: setupSeed}, nil
		}
	}
	var newest *dprepScannedRoute
	var occupiedErr error
	for i := range routes {
		route := routes[i]
		setupSeed := route.decoded.Seed + 1
		setupAddress, err := dprepPolicyAddress(account.Settings, setupSeed)
		if err != nil {
			return dprepResolvedPolicy{}, err
		}
		occupied, err := h.policyAt(ctx, setupAddress, "Earn setup policy")
		if err != nil {
			return dprepResolvedPolicy{}, err
		}
		if occupied != nil {
			if occupiedErr == nil {
				occupiedErr = fmt.Errorf("Policy seed %d is occupied by an incompatible Earn setup account.", setupSeed)
			}
			continue
		}
		if newest == nil {
			newest = &routes[i]
			break
		}
	}

	if newest != nil {
		if err := dprepAssertTokenProgram(newest.generation, tokenProgram); err != nil {
			return dprepResolvedPolicy{}, err
		}
		if dprepCurrentSeed(settings) != newest.decoded.Seed {
			return dprepResolvedPolicy{}, errors.New("Earn route policy has no setup twin and the Settings seed has advanced. Refresh policy state before depositing.")
		}
		return h.createSetupOnly(ctx, account, newest.decoded.Seed)
	}
	if occupiedErr != nil {
		return dprepResolvedPolicy{}, occupiedErr
	}
	if len(setups) > 0 {
		return dprepResolvedPolicy{}, errors.New("Earn setup policy exists without its canonical route policy. Refresh policy state before depositing.")
	}

	nextSeed := squads.NextPolicySeed(settings)
	if nextSeed > maxScannablePolicySeed || nextSeed+1 > maxScannablePolicySeed {
		return dprepResolvedPolicy{}, errors.New("Earn setup policy seed is too large for this client.")
	}
	for _, candidate := range []struct {
		seed  uint64
		label string
	}{{nextSeed, "Earn route policy"}, {nextSeed + 1, "Earn setup policy"}} {
		address, err := dprepPolicyAddress(account.Settings, candidate.seed)
		if err != nil {
			return dprepResolvedPolicy{}, err
		}
		occupied, err := h.policyAt(ctx, address, candidate.label)
		if err != nil {
			return dprepResolvedPolicy{}, err
		}
		if occupied != nil {
			return dprepResolvedPolicy{}, fmt.Errorf("%s account is already occupied at the next Settings seed.", candidate.label)
		}
	}
	latest, err := depositSettingsFor(ctx, h.Chain, account.Settings)
	if err != nil {
		return dprepResolvedPolicy{}, err
	}
	if squads.NextPolicySeed(latest) != nextSeed {
		return dprepResolvedPolicy{}, errors.New("Earn policy Settings seed changed during preparation. Refresh and try again.")
	}
	return h.createPolicies(account, nextSeed)
}

func dprepAllKLend(constraints []squads.InstructionConstraintView) bool {
	for _, constraint := range constraints {
		if constraint.ProgramID != depositKLendProgramID {
			return false
		}
	}
	return true
}

type dprepInstalledPolicy struct {
	address solana.PublicKey
	decoded squads.DecodedPolicy
}

func (h dprepRoutes) installedPolicies(ctx context.Context, settingsKey solana.PublicKey, settings squads.Settings) ([]dprepInstalledPolicy, error) {
	current := dprepCurrentSeed(settings)
	if current == 0 {
		return nil, nil
	}
	addresses := make([]solana.PublicKey, 0, current)
	for seed := uint64(1); seed <= current; seed++ {
		address, err := dprepPolicyAddress(settingsKey, seed)
		if err != nil {
			return nil, err
		}
		addresses = append(addresses, address)
	}
	_, accounts, err := h.Chain.Accounts(ctx, addresses, rpc.CommitmentConfirmed, 0)
	if err != nil {
		return nil, err
	}
	var out []dprepInstalledPolicy
	for _, account := range accounts {
		if account == nil {
			continue
		}
		if account.Owner != squads.ProgramID {
			return nil, fmt.Errorf("Policy account %s has an unexpected owner.", account.Key)
		}
		decoded, err := squads.DecodeProgramInteractionPolicy(account)
		if err != nil {
			continue
		}
		if decoded.Settings != settingsKey {
			return nil, fmt.Errorf("Policy account %s belongs to an unexpected Settings account.", account.Key)
		}
		out = append(out, dprepInstalledPolicy{address: account.Key, decoded: decoded})
	}
	return out, nil
}

func (h dprepRoutes) createdPolicies(account EarnAccount, seed uint64) (*EarnPolicyPrepareResponse, error) {
	prior := seed - 1
	return depositPreparePolicyResponse(account, squads.Settings{PolicySeed: &prior}, h.PolicySigner)
}

func (h dprepRoutes) createPolicies(account EarnAccount, seed uint64) (dprepResolvedPolicy, error) {
	created, err := h.createdPolicies(account, seed)
	if err != nil {
		return dprepResolvedPolicy{}, err
	}
	wire := created.PreparedPolicy
	setupAccount := solana.MustPublicKeyFromBase58(wire.SetupPolicy.Account)
	routeAccount := solana.MustPublicKeyFromBase58(wire.Policy.Account)
	return dprepResolvedPolicy{
		account:      routeAccount,
		seed:         seed,
		setupAccount: &setupAccount,
		setupSeed:    seed + 1,
		operation:    &wire.Prepared,
		finalize:     wire.FinalizePrepared,
		persistence:  &wire.Persistence,
		rent: []dprepRentCandidate{
			dprepPolicyRent(routeAccount, "Earn route policy account rent", wire.Prepared, "policy"),
			dprepPolicyRent(setupAccount, "Earn setup policy account rent", *wire.FinalizePrepared, "policy-finalize"),
		},
	}, nil
}

func (h dprepRoutes) createSetupOnly(ctx context.Context, account EarnAccount, seed uint64) (dprepResolvedPolicy, error) {
	latest, err := depositSettingsFor(ctx, h.Chain, account.Settings)
	if err != nil {
		return dprepResolvedPolicy{}, err
	}
	if dprepCurrentSeed(latest) != seed {
		return dprepResolvedPolicy{}, errors.New("Earn policy Settings changed during setup resolution. Refresh and try again.")
	}
	created, err := h.createPolicies(account, seed)
	if err != nil {
		return dprepResolvedPolicy{}, err
	}
	return dprepResolvedPolicy{
		account:      created.account,
		seed:         seed,
		setupAccount: created.setupAccount,
		setupSeed:    created.setupSeed,
		finalize:     created.finalize,
		rent:         created.rent[1:],
	}, nil
}

type retiredPolicyAccount struct {
	address        solana.PublicKey
	seed           uint64
	lamports       uint64
	kind           squads.PolicyKind
	retiredSigners []solana.PublicKey
	autodeposit    bool
}

func (h earnRoutes) scanRetiredPoliciesWithAccounts(ctx context.Context, settingsKey solana.PublicKey) (squads.Settings, []retiredPolicyAccount, []*chain.Account, error) {
	scanCtx, cancel := context.WithTimeout(ctx, retiredPolicyScanTimeout)
	defer cancel()
	settings, err := depositSettingsFor(scanCtx, h.Chain, settingsKey)
	if err != nil {
		return squads.Settings{}, nil, nil, err
	}
	current := dprepCurrentSeed(settings)
	if current == 0 {
		return settings, nil, nil, nil
	}
	if current > retiredPolicyScanMaxSeeds {
		return squads.Settings{}, nil, nil, fmt.Errorf("Settings policy seed %d exceeds scan limit %d.", current, retiredPolicyScanMaxSeeds)
	}
	addresses := make([]solana.PublicKey, 0, current)
	for seed := uint64(1); seed <= current; seed++ {
		address, err := dprepPolicyAddress(settingsKey, seed)
		if err != nil {
			return squads.Settings{}, nil, nil, err
		}
		addresses = append(addresses, address)
	}
	_, accounts, err := h.Chain.Accounts(scanCtx, addresses, rpc.CommitmentConfirmed, 0)
	if err != nil {
		return squads.Settings{}, nil, nil, err
	}
	var retired []retiredPolicyAccount
	for _, account := range accounts {
		if account == nil || account.Owner != squads.ProgramID {
			continue
		}
		decoded, err := squads.DecodePolicyAccount(account)
		if err != nil || decoded.Settings != settingsKey || !policyAccountIsEarnVault(decoded) {
			continue
		}
		if signers := policyAccountRetiredSigners(decoded); len(signers) > 0 {
			retired = append(retired, retiredPolicyAccount{
				address:        account.Key,
				seed:           decoded.Seed,
				lamports:       account.Lamports,
				kind:           decoded.Kind,
				retiredSigners: signers,
				autodeposit:    isAutodepositPolicy(account),
			})
		}
	}
	return settings, retired, accounts, nil
}

func hasCompromisedSignerString(signers []string) bool {
	for _, raw := range signers {
		if pk, err := solana.PublicKeyFromBase58(raw); err == nil && isCompromisedPolicySigner(pk) {
			return true
		}
	}
	return false
}

// earnPolicyRotationStatus is what earn-state reports to clients. Required
// mirrors exactly when prepareEarnPolicyRotation returns transactions instead
// of 409 policy_rotation_not_required, so a client never shows a "required
// security update" it cannot complete, and never hides one it still owes:
// after a partial rotation (route tx landed, setup tx declined) the retired
// policies are already gone, yet the pair is still incomplete.
type earnPolicyRotationStatus struct {
	RetiredPolicyAddresses []string
	Required               bool
}

func (h earnRoutes) detectEarnPolicyRotation(ctx context.Context, account EarnAccount, pair *RoutePolicyPair) earnPolicyRotationStatus {
	if h.Chain != nil {
		state, err := h.resolveEarnPolicyRotationState(ctx, account)
		if err == nil {
			var out []string
			for _, entry := range state.retired {
				out = append(out, entry.address.String())
			}
			return earnPolicyRotationStatus{RetiredPolicyAddresses: out, Required: state.required()}
		}
		slog.Warn("earn-state failed to scan on-chain policies for retired signer; falling back to database policy pair",
			"settings", account.Settings.String(), "error", err)
	}
	if pair == nil {
		return earnPolicyRotationStatus{}
	}
	var out []string
	if hasCompromisedSignerString(pair.Route.DelegatedSigners) {
		out = append(out, pair.Route.PolicyAccount)
	}
	if pair.Setup != nil && hasCompromisedSignerString(pair.Setup.DelegatedSigners) && !slices.Contains(out, pair.Setup.PolicyAccount) {
		out = append(out, pair.Setup.PolicyAccount)
	}
	return earnPolicyRotationStatus{RetiredPolicyAddresses: out, Required: len(out) > 0}
}

type EarnPolicyRotateTransaction struct {
	Operation             DepositWirePreparedOperation `json:"operation"`
	SerializedBytes       int                          `json:"serializedBytes"`
	RemovedPolicyAccounts []string                     `json:"removedPolicyAccounts"`
	CreatedPolicyAccount  *string                      `json:"createdPolicyAccount,omitempty"`
	CreatedPolicySeed     *string                      `json:"createdPolicySeed,omitempty"`
	UpdatedPolicyAccount  *string                      `json:"updatedPolicyAccount,omitempty"`
	Stage                 string                       `json:"stage"`

	cost rotationCost
}

type EarnPolicyRotatePrepareResponse struct {
	SettingsPda             string                         `json:"settingsPda"`
	VaultIndex              uint8                          `json:"vaultIndex"`
	VaultPubkey             string                         `json:"vaultPubkey"`
	RetiredSigner           string                         `json:"retiredSigner"`
	RetiredSigners          []string                       `json:"retiredSigners,omitempty"`
	NewPolicySigner         string                         `json:"newPolicySigner"`
	RetiredPolicyAddresses  []string                       `json:"retiredPolicyAddresses"`
	EstimatedRefundLamports uint64                         `json:"estimatedRefundLamports"`
	AtomicSingleTx          bool                           `json:"atomicSingleTx"`
	Prepared                DepositWirePreparedOperation   `json:"prepared"`
	FinalizePrepared        *DepositWirePreparedOperation  `json:"finalizePrepared,omitempty"`
	AdditionalRemovals      []DepositWirePreparedOperation `json:"additionalRemovals,omitempty"`
	Transactions            []EarnPolicyRotateTransaction  `json:"transactions"`
	Persistence             *EarnPolicyPersistence         `json:"persistence,omitempty"`
}

// earnPolicyRotationState is the on-chain rotation picture shared by
// earn-state detection and rotate/prepare, so both agree on whether a
// rotation is still owed.
type earnPolicyRotationState struct {
	settings      squads.Settings
	retired       []retiredPolicyAccount
	existingRoute *dprepKnownRoute
	existingSetup *dprepKnownRoute
	incomplete    bool
	accounts      []*chain.Account
}

func (s earnPolicyRotationState) required() bool {
	return len(s.retired) > 0 || s.incomplete
}

// needsPair is false for an account whose only leftovers are Autodeposit
// policies: it has no route to replace, so it must not pay for a new one.
func (s earnPolicyRotationState) needsPair() bool {
	return s.incomplete || slices.ContainsFunc(s.retired, func(entry retiredPolicyAccount) bool { return !entry.autodeposit })
}

func (h earnRoutes) prepareEarnPolicyRotation(ctx context.Context, account EarnAccount, idleUSDC string) (*EarnPolicyRotatePrepareResponse, error) {
	if err := h.requireActivePolicySigner(); err != nil {
		return nil, err
	}
	state, err := h.resolveEarnPolicyRotationState(ctx, account)
	if err != nil {
		return nil, err
	}
	if !state.required() {
		return nil, earnError(http.StatusConflict, "policy_rotation_not_required",
			"No retired policies require rotation on this smart account.")
	}
	autodeposit, err := h.rotationAutodeposit(ctx, account, state)
	if err != nil {
		return nil, err
	}
	response, err := buildEarnPolicyRotationResponse(account, state, autodeposit, h.PolicySigner)
	if err != nil {
		return nil, err
	}
	idleReturn, err := h.rotationIdleReturn(ctx, account, idleUSDC)
	if err != nil {
		return nil, err
	}
	// After everything else: money sent back while a retired key can still pull
	// it would only be taken again.
	if idleReturn != nil {
		response.Transactions = append(response.Transactions, *idleReturn)
		response.AtomicSingleTx = false
	}
	return response, nil
}

func (h earnRoutes) resolveEarnPolicyRotationState(ctx context.Context, account EarnAccount) (earnPolicyRotationState, error) {
	settings, retired, accounts, err := h.scanRetiredPoliciesWithAccounts(ctx, account.Settings)
	if err != nil {
		return earnPolicyRotationState{}, err
	}

	shapes, err := dprepShapesFor(account)
	if err != nil {
		return earnPolicyRotationState{}, err
	}
	validator := dprepRoutes{earnRoutes: h}
	var canonicalRoutes []dprepKnownRoute
	canonicalSetups := map[uint64]solana.PublicKey{}
	for _, raw := range accounts {
		if raw == nil || raw.Owner != squads.ProgramID {
			continue
		}
		decoded, decErr := squads.DecodeProgramInteractionPolicy(raw)
		if decErr != nil || decoded.Settings != account.Settings || decoded.VaultIndex != earnprep.EarnVaultIndex {
			continue
		}
		if validator.assertCanonical(account, raw.Key, decoded, shapes.route, "Earn route policy", decoded.Seed) == nil {
			canonicalRoutes = append(canonicalRoutes, dprepKnownRoute{account: raw.Key, seed: decoded.Seed})
		}
		if validator.assertCanonical(account, raw.Key, decoded, shapes.setup, "Earn setup policy", decoded.Seed) == nil {
			canonicalSetups[decoded.Seed] = raw.Key
		}
	}

	// Pick reusable canonical state with strict seed-adjacency invariants:
	//  1. Complete adjacent canonical pair (setup.Seed == route.Seed + 1), preferring highest route seed.
	//  2. Resumable route-only when route.Seed == dprepCurrentSeed(settings) so nextSeed == route.Seed + 1
	//     and setupSeed is unoccupied.
	//  3. Otherwise allocate a fresh consecutive (nextSeed, nextSeed+1) pair.
	var existingRoute, existingSetup *dprepKnownRoute
	for _, r := range canonicalRoutes {
		if setupAddr, ok := canonicalSetups[r.seed+1]; ok {
			if existingRoute == nil || r.seed > existingRoute.seed {
				routeCopy := r
				setupCopy := dprepKnownRoute{account: setupAddr, seed: r.seed + 1}
				existingRoute = &routeCopy
				existingSetup = &setupCopy
			}
		}
	}
	if existingRoute == nil {
		currentSeed := dprepCurrentSeed(settings)
		for _, r := range canonicalRoutes {
			if r.seed != currentSeed || r.seed+1 > maxScannablePolicySeed {
				continue
			}
			// Verify seed+1 is not occupied on-chain by an incompatible account
			// before treating route as a resumable incomplete pair.
			setupAddr, addrErr := dprepPolicyAddress(account.Settings, r.seed+1)
			if addrErr != nil {
				return earnPolicyRotationState{}, addrErr
			}
			_, nextAccounts, readErr := h.Chain.Accounts(ctx, []solana.PublicKey{setupAddr}, rpc.CommitmentConfirmed, 0)
			if readErr != nil {
				return earnPolicyRotationState{}, readErr
			}
			if len(nextAccounts) > 0 && nextAccounts[0] != nil {
				continue
			}
			routeCopy := r
			existingRoute = &routeCopy
			break
		}
	}

	// If an incomplete canonical route exists without a complete adjacent pair
	// (e.g., route at seed S while another vault occupies seed S+1), allocate a
	// fresh consecutive (nextSeed, nextSeed+1) pair even when no retired
	// policies remain so deposits are not left broken.
	incompleteRotation := len(canonicalRoutes) > 0 && existingSetup == nil
	return earnPolicyRotationState{
		settings:      settings,
		retired:       retired,
		existingRoute: existingRoute,
		existingSetup: existingSetup,
		incomplete:    incompleteRotation,
		accounts:      accounts,
	}, nil
}

func buildEarnPolicyRotationResponse(account EarnAccount, state earnPolicyRotationState, autodeposit *autodepositUpdate, policySigner solana.PublicKey) (*EarnPolicyRotatePrepareResponse, error) {
	settings, retired, incompleteRotation := state.settings, state.retired, state.incomplete
	existingRoute, existingSetup := state.existingRoute, state.existingSetup
	if isCompromisedPolicySigner(policySigner) || policySigner.IsZero() {
		return nil, earnError(http.StatusServiceUnavailable, "policy_signer_compromised",
			"Earn policy signer is configured to a retired compromised key and cannot serve requests.")
	}

	// Enforce adjacency invariant defensively in case callers pass non-adjacent pairs.
	hasCanonicalRoute := false
	hasCanonicalSetup := false
	if existingRoute != nil && existingSetup != nil && existingSetup.seed == existingRoute.seed+1 {
		hasCanonicalRoute = true
		hasCanonicalSetup = true
	} else if existingRoute != nil && existingSetup == nil && existingRoute.seed == dprepCurrentSeed(settings) {
		hasCanonicalRoute = true
	} else {
		existingRoute = nil
		existingSetup = nil
	}

	if len(retired) == 0 && (!hasCanonicalRoute || hasCanonicalSetup) && !incompleteRotation {
		return nil, earnError(http.StatusConflict, "policy_rotation_not_required",
			"No retired policies require rotation on this smart account.")
	}

	retiredKeys := make([]solana.PublicKey, 0, len(retired))
	retiredAddresses := make([]string, 0, len(retired))
	var retiredSigners []string
	var estimatedRefund uint64
	refunds := map[solana.PublicKey]uint64{}
	for _, entry := range retired {
		retiredAddresses = append(retiredAddresses, entry.address.String())
		if autodeposit == nil || entry.address != autodeposit.policy {
			retiredKeys = append(retiredKeys, entry.address)
			estimatedRefund += entry.lamports
			refunds[entry.address] = entry.lamports
		}
		for _, pk := range entry.retiredSigners {
			signerStr := pk.String()
			if !slices.Contains(retiredSigners, signerStr) {
				retiredSigners = append(retiredSigners, signerStr)
			}
		}
	}
	primaryRetiredSigner := ""
	if len(retiredSigners) > 0 {
		primaryRetiredSigner = retiredSigners[0]
	}

	refundOf := func(removed []solana.PublicKey) (total uint64) {
		for _, key := range removed {
			total += refunds[key]
		}
		return total
	}

	remaining := retiredKeys
	nextSeed := squads.NextPolicySeed(settings)
	needsPair := state.needsPair()
	if !needsPair {
		// Nothing below creates a policy.
	} else if !hasCanonicalRoute && !hasCanonicalSetup {
		if nextSeed > maxScannablePolicySeed || nextSeed+1 > maxScannablePolicySeed {
			return nil, earnError(http.StatusConflict, "policy_seed_limit_exceeded",
				fmt.Sprintf("Earn policy rotation requires seeds %d-%d which exceed the scannable policy seed limit %d.", nextSeed, nextSeed+1, maxScannablePolicySeed))
		}
	} else if !hasCanonicalSetup {
		if nextSeed > maxScannablePolicySeed {
			return nil, earnError(http.StatusConflict, "policy_seed_limit_exceeded",
				fmt.Sprintf("Earn policy rotation requires seed %d which exceeds the scannable policy seed limit %d.", nextSeed, maxScannablePolicySeed))
		}
	}
	var (
		txs                []EarnPolicyRotateTransaction
		finalizeOp         *DepositWirePreparedOperation
		additionalRemovals []DepositWirePreparedOperation
		finalRoutePolicy   *solana.PublicKey
		finalRouteSeed     uint64
		finalSetupPolicy   *solana.PublicKey
		finalSetupSeed     uint64
	)
	if hasCanonicalRoute {
		routeAddr := existingRoute.account
		finalRoutePolicy = &routeAddr
		finalRouteSeed = existingRoute.seed
	}
	if hasCanonicalSetup {
		setupAddr := existingSetup.account
		finalSetupPolicy = &setupAddr
		finalSetupSeed = existingSetup.seed
	}

	if needsPair && !hasCanonicalRoute {
		if nextSeed > maxScannablePolicySeed {
			return nil, earnError(http.StatusConflict, "policy_seed_limit_exceeded",
				fmt.Sprintf("Earn policy rotation requires seed %d which exceeds the scannable policy seed limit %d.", nextSeed, maxScannablePolicySeed))
		}
		routeConstraints, err := EarnRoutePayload(account.Cluster, account.Vault, nil)
		if err != nil {
			return nil, err
		}
		routeApply := squads.PolicyApply{
			Settings:    account.Settings,
			RentPayer:   account.Wallet,
			Signer:      account.Wallet,
			Delegate:    policySigner,
			Seed:        nextSeed,
			VaultIndex:  earnprep.EarnVaultIndex,
			Constraints: routeConstraints,
		}
		routePolicy, err := routeApply.Policy()
		if err != nil {
			return nil, err
		}
		ix, packed, packetLen, err := packPolicyApplyWithRemovals(account.Wallet, routeApply, remaining)
		if err != nil {
			return nil, earnError(http.StatusInternalServerError, "prepare_failed", "Earn route policy rotation exceeds the Solana transaction size limit.")
		}
		removedSlice := remaining[:packed]
		remaining = remaining[packed:]
		op := depositWireOperation(depositExecuteSettingsOperation, account.Wallet, ix,
			depositEarnPolicyCreateDiagnostics(routePolicy, nextSeed, depositPolicyStageRoute, account.Settings, ix))
		policyStr := routePolicy.String()
		seedStr := strconv.FormatUint(nextSeed, 10)
		stage := "atomic_rotate"
		if packed == 0 {
			stage = "create_route"
		}
		txs = append(txs, EarnPolicyRotateTransaction{
			Operation:             op,
			SerializedBytes:       packetLen,
			RemovedPolicyAccounts: depositKeyStrings(removedSlice),
			CreatedPolicyAccount:  &policyStr,
			CreatedPolicySeed:     &seedStr,
			Stage:                 stage,
			cost: rotationCost{
				accountSpace:   policySpace(len(ix.Data)-packed*policyRemoveActionBytes+policySpaceOverCreate, routeConstraints),
				refundLamports: refundOf(removedSlice),
			},
		})
		finalRoutePolicy = &routePolicy
		finalRouteSeed = nextSeed
		nextSeed++
	}

	if needsPair && !hasCanonicalSetup {
		if nextSeed > maxScannablePolicySeed {
			return nil, earnError(http.StatusConflict, "policy_seed_limit_exceeded",
				fmt.Sprintf("Earn policy rotation requires seed %d which exceeds the scannable policy seed limit %d.", nextSeed, maxScannablePolicySeed))
		}
		setupConstraints, err := EarnSetupPayload(account.Cluster, account.Vault)
		if err != nil {
			return nil, err
		}
		setupApply := squads.PolicyApply{
			Settings:    account.Settings,
			RentPayer:   account.Wallet,
			Signer:      account.Wallet,
			Delegate:    policySigner,
			Seed:        nextSeed,
			VaultIndex:  earnprep.EarnVaultIndex,
			Constraints: setupConstraints,
		}
		setupPolicy, err := setupApply.Policy()
		if err != nil {
			return nil, err
		}
		ix, packed, packetLen, err := packPolicyApplyWithRemovals(account.Wallet, setupApply, remaining)
		if err != nil {
			return nil, earnError(http.StatusInternalServerError, "prepare_failed", "Earn setup policy rotation exceeds the Solana transaction size limit.")
		}
		removedSlice := remaining[:packed]
		remaining = remaining[packed:]
		op := depositWireOperation(depositExecuteSettingsOperation, account.Wallet, ix,
			depositEarnPolicyCreateDiagnostics(setupPolicy, nextSeed, depositPolicyStageSetup, account.Settings, ix))
		policyStr := setupPolicy.String()
		seedStr := strconv.FormatUint(nextSeed, 10)
		hadEarlierTx := len(txs) > 0
		txs = append(txs, EarnPolicyRotateTransaction{
			Operation:             op,
			SerializedBytes:       packetLen,
			RemovedPolicyAccounts: depositKeyStrings(removedSlice),
			CreatedPolicyAccount:  &policyStr,
			CreatedPolicySeed:     &seedStr,
			Stage:                 "setup_finalize",
			cost: rotationCost{
				accountSpace:   policySpace(len(ix.Data)-packed*policyRemoveActionBytes+policySpaceOverCreate, setupConstraints),
				refundLamports: refundOf(removedSlice),
			},
		})
		// Only populate FinalizePrepared when a separate primary tx precedes setup creation;
		// when resuming route-only, Prepared IS already this setup tx.
		if hadEarlierTx {
			opCopy := op
			finalizeOp = &opCopy
		}
		finalSetupPolicy = &setupPolicy
		finalSetupSeed = nextSeed
		nextSeed++
	}

	for len(remaining) > 0 {
		ix, packed, packetLen, err := packRemoveOnlyChunk(account.Settings, account.Wallet, remaining)
		if err != nil {
			return nil, earnError(http.StatusInternalServerError, "prepare_failed", "Earn retired policy removal exceeds the Solana transaction size limit.")
		}
		removedSlice := remaining[:packed]
		remaining = remaining[packed:]
		op := depositWireOperationWithoutDiagnostics(depositExecuteSettingsOperation, account.Wallet, ix)
		if len(txs) > 0 {
			additionalRemovals = append(additionalRemovals, op)
		}
		txs = append(txs, EarnPolicyRotateTransaction{
			Operation:             op,
			SerializedBytes:       packetLen,
			RemovedPolicyAccounts: depositKeyStrings(removedSlice),
			Stage:                 "remove_retired",
			cost:                  rotationCost{refundLamports: refundOf(removedSlice)},
		})
	}

	// Last policy change on purpose: once this lands the engine may pull USDC
	// again, and the pulled USDC needs the new pair to reach Earn. Until it
	// lands the policy still names a retired key, so an interrupted rotation
	// comes back to it.
	if autodeposit != nil {
		policy := autodeposit.policy.String()
		txs = append(txs, EarnPolicyRotateTransaction{
			Operation:             depositWireOperationWithoutDiagnostics(depositExecuteSettingsOperation, account.Wallet, autodeposit.instruction),
			SerializedBytes:       autodeposit.packetLength,
			RemovedPolicyAccounts: []string{},
			UpdatedPolicyAccount:  &policy,
			Stage:                 "update_autodeposit",
			cost:                  autodeposit.cost,
		})
	}

	pairComplete := finalRoutePolicy != nil && finalSetupPolicy != nil && finalSetupSeed == finalRouteSeed+1
	var persistence *EarnPolicyPersistence
	if pairComplete {
		target, err := depositEarnTargetFor(account.Cluster)
		if err != nil {
			return nil, err
		}
		universe, err := depositEarnUniverseFor(account.Cluster)
		if err != nil {
			return nil, err
		}
		routeSeedText := strconv.FormatUint(finalRouteSeed, 10)
		setupSeedText := strconv.FormatUint(finalSetupSeed, 10)
		persistence = &EarnPolicyPersistence{
			Cluster:              string(account.Cluster),
			WalletAddress:        account.Wallet.String(),
			DelegatedSigner:      policySigner.String(),
			Settings:             account.Settings.String(),
			VaultIndex:           earnprep.EarnVaultIndex,
			VaultPubkey:          account.Vault.String(),
			PolicyID:             routeSeedText,
			PolicyAccount:        finalRoutePolicy.String(),
			PolicySeed:           routeSeedText,
			SetupPolicyID:        setupSeedText,
			SetupPolicyAccount:   finalSetupPolicy.String(),
			SetupPolicySeed:      setupSeedText,
			TargetReserve:        target.Reserve.String(),
			Market:               target.Market.String(),
			LiquidityMint:        target.LiquidityMint.String(),
			RiskProfile:          depositEarnRiskProfile,
			UniversePreset:       depositEarnUniversePreset,
			RouteModes:           []string{"same_mint_kamino"},
			StableMints:          depositKeyStrings(universe.StableMints),
			KaminoMarkets:        depositKeyStrings(universe.Markets),
			KaminoLiquidityMints: depositKeyStrings(universe.StableMints),
			SwapLanes:            []EarnPolicySwapLanePersistence{},
			Threshold:            1,
		}
	}

	allRetiredRemoved := len(txs) > 0 && len(txs[0].RemovedPolicyAccounts) == len(retiredKeys)
	atomicSingleTx := len(txs) == 1 && allRetiredRemoved && pairComplete
	return &EarnPolicyRotatePrepareResponse{
		SettingsPda:             account.Settings.String(),
		VaultIndex:              earnprep.EarnVaultIndex,
		VaultPubkey:             account.Vault.String(),
		RetiredSigner:           primaryRetiredSigner,
		RetiredSigners:          retiredSigners,
		NewPolicySigner:         policySigner.String(),
		RetiredPolicyAddresses:  retiredAddresses,
		EstimatedRefundLamports: estimatedRefund,
		AtomicSingleTx:          atomicSingleTx,
		Prepared:                txs[0].Operation,
		FinalizePrepared:        finalizeOp,
		AdditionalRemovals:      additionalRemovals,
		Transactions:            txs,
		Persistence:             persistence,
	}, nil
}

// packPolicyApplyWithRemovals greedily packs the largest prefix of candidates
// into apply.Replace whose compiled V0 Solana packet fits within 1232 bytes.
func packPolicyApplyWithRemovals(wallet solana.PublicKey, apply squads.PolicyApply, candidates []solana.PublicKey) (squads.Instruction, int, int, error) {
	// Cap search upper bound at 16 removals since each adds ~66 bytes on wire.
	maxTry := min(len(candidates), 16)
	for count := maxTry; count >= 0; count-- {
		attempt := apply
		attempt.Replace = candidates[:count]
		ix, err := attempt.Instruction()
		if err != nil {
			return squads.Instruction{}, 0, 0, err
		}
		packetLen, err := depositPacketLength(wallet, ix)
		if err != nil {
			continue
		}
		if !depositPacketOverLimit(packetLen) {
			return ix, count, packetLen, nil
		}
	}
	return squads.Instruction{}, 0, 0, errDepositPacketUnserializable
}

// packRemoveOnlyChunk greedily packs the largest non-empty prefix of candidates
// into earnprep.WithdrawPolicyRemoveSync within Solana's 1232-byte limit.
func packRemoveOnlyChunk(settings, wallet solana.PublicKey, candidates []solana.PublicKey) (squads.Instruction, int, int, error) {
	maxTry := min(len(candidates), 16)
	for count := maxTry; count >= 1; count-- {
		ix, err := earnprep.WithdrawPolicyRemoveSync(settings, wallet, wallet, candidates[:count])
		if err != nil {
			return squads.Instruction{}, 0, 0, err
		}
		packetLen, err := depositPacketLength(wallet, ix)
		if err != nil {
			continue
		}
		if !depositPacketOverLimit(packetLen) {
			return ix, count, packetLen, nil
		}
	}
	return squads.Instruction{}, 0, 0, errDepositPacketUnserializable
}

func depositWireOperationWithoutDiagnostics(operation string, payer solana.PublicKey, ix squads.Instruction) DepositWirePreparedOperation {
	keys := make([]DepositWireAccountKey, 0, len(ix.Accounts))
	for _, account := range ix.Accounts {
		keys = append(keys, DepositWireAccountKey{
			IsSigner:   account.IsSigner,
			IsWritable: account.IsWritable,
			Pubkey:     account.PublicKey.String(),
		})
	}
	return DepositWirePreparedOperation{
		Instructions: []DepositWireInstruction{{
			DataBase64: base64.StdEncoding.EncodeToString(ix.Data),
			Keys:       keys,
			ProgramID:  ix.ProgramID.String(),
		}},
		LookupTableAccounts:  []DepositWireLookupTableAccount{},
		Operation:            operation,
		Payer:                payer.String(),
		ProgramID:            squads.ProgramID.String(),
		RequiresConfirmation: false,
	}
}
