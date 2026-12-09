package kamino

import (
	"encoding/binary"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
	"github.com/solana-foundation/solana-go/v2"
)

var (
	UpdateObligationConfigDiscriminator  = [8]byte{0x52, 0x98, 0xd5, 0x45, 0xfa, 0x00, 0x9d, 0xbc}
	RolloverFixedTermBorrowDiscriminator = [8]byte{0x55, 0x1e, 0x9b, 0xe1, 0xe0, 0xba, 0x8d, 0x94}
)

type configMode uint8

const (
	modeRolloverEnabled configMode = 0
	modeMaxRateBPS      configMode = 1
	modeMinTermSeconds  configMode = 2
	modeWindowDays      configMode = 5
)

// ConfigWrite is one update_obligation_config write of a mode the engine
// owns; its constructors are the only way to make one.
type ConfigWrite struct {
	mode  configMode
	value []byte
}

func EnableRollover(on bool) ConfigWrite {
	v := byte(0)
	if on {
		v = 1
	}
	return ConfigWrite{modeRolloverEnabled, []byte{v}}
}

func MaxBorrowRate(bps uint32) ConfigWrite {
	return ConfigWrite{modeMaxRateBPS, binary.LittleEndian.AppendUint32(nil, bps)}
}

func MinDebtTerm(seconds uint64) ConfigWrite {
	return ConfigWrite{modeMinTermSeconds, binary.LittleEndian.AppendUint64(nil, seconds)}
}

func RolloverWindow(days uint8) ConfigWrite { return ConfigWrite{modeWindowDays, []byte{days}} }

func (w ConfigWrite) args() []byte {
	out := []byte{byte(w.mode)}
	out = binary.LittleEndian.AppendUint32(out, uint32(len(w.value)))
	return append(out, w.value...)
}

// ObligationConfig names the accounts of update_obligation_config on a borrow
// slot; KLend's optional deposit reserve is absent and takes the program ID.
type ObligationConfig[T any] struct {
	Owner, Obligation, BorrowReserve, LendingMarket T
}

func updateObligationConfigSlots[T any](a ObligationConfig[T], fixed func(solana.PublicKey) T) []squads.AccountSlot[T] {
	return []squads.AccountSlot[T]{squads.Signing(a.Owner), squads.Writable(a.Obligation), squads.ReadOnly(a.BorrowReserve),
		squads.ReadOnly(fixed(ProgramID)), squads.ReadOnly(a.LendingMarket)}
}

func UpdateObligationConfig(a ObligationConfig[solana.PublicKey], w ConfigWrite) *solana.GenericInstruction {
	return instruction(UpdateObligationConfigDiscriminator, w.args(), metas(updateObligationConfigSlots(a, same))...)
}

// UpdateObligationConfigAllowed pins all five account positions and the exact
// instruction data, vector length included.
func UpdateObligationConfigAllowed(a ObligationConfig[squads.Slot], w ConfigWrite) squads.InstructionConstraintView {
	return allow(append(UpdateObligationConfigDiscriminator[:], w.args()...), updateObligationConfigSlots(a, squads.Pinned))
}

// Rollover is rollover_fixed_term_borrow into the same reserve, so the source
// and target reserve and supply repeat.
type Rollover struct {
	Payer, Obligation, LendingMarket, LendingMarketAuthority solana.PublicKey
	Reserve, LiquidityMint, LiquiditySupply, TokenProgram    solana.PublicKey
}

func RolloverFixedTermBorrow(a Rollover) *solana.GenericInstruction {
	absent := squads.Optional(solana.PublicKey{}, true)
	return instruction(RolloverFixedTermBorrowDiscriminator, nil, metas([]squads.AccountSlot[solana.PublicKey]{
		squads.SigningWritable(a.Payer), squads.Writable(a.Obligation), squads.ReadOnly(a.LendingMarket), squads.ReadOnly(a.LendingMarketAuthority),
		squads.Writable(a.Reserve), squads.Writable(a.Reserve), squads.ReadOnly(a.LiquidityMint), squads.Writable(a.LiquiditySupply),
		squads.Writable(a.LiquiditySupply), squads.ReadOnly(a.TokenProgram),
		absent, absent, absent, absent, squads.ReadOnly(FarmsProgramID)})...)
}
