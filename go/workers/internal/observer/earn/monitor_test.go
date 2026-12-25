package earn

import (
	"slices"
	"testing"

	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

// The security update creates a policy and removes old ones in one instruction.
// Both must be reported, the new policy first: closing the old route while the
// vault still points at it would switch the vault off.
func TestPolicyReplacedInOneInstructionIsReportedAsRemoved(t *testing.T) {
	sweep := goldenSweepCreate(t)
	router := solana.NewWallet().PublicKey()
	old := []solana.PublicKey{solana.NewWallet().PublicKey(), solana.NewWallet().PublicKey()}
	instruction, err := squads.PolicyApply{Settings: sweep.Settings, RentPayer: sweep.Authority, Signer: sweep.Authority, Delegate: router,
		Seed: sweep.PolicySeed, VaultIndex: sweep.Payload.VaultIndex, Constraints: sweep.Payload.Constraints, Replace: old}.Instruction()
	if err != nil {
		t.Fatal(err)
	}
	monitor := &PolicyMonitor{cluster: "mainnet-beta", delegate: router}
	events := monitor.events("rotation", 7, instruction)
	if len(events) != 3 || events[0].sweep == nil {
		t.Fatalf("got %d events, want the new policy and then two removals", len(events))
	}
	var removed []string
	for _, event := range events[1:] {
		if event.removal == nil || event.removal.Settings != sweep.Settings.String() || event.removal.Authority != sweep.Authority.String() || event.removal.Slot != 7 {
			t.Fatalf("not a removal of this account's policy: %+v", event)
		}
		removed = append(removed, event.removal.PolicyAccount)
	}
	if want := []string{old[0].String(), old[1].String()}; !slices.Equal(removed, want) {
		t.Fatalf("removed %v, want %v", removed, want)
	}
}
