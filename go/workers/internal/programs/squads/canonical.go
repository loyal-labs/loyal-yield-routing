package squads

import (
	"bytes"
	"encoding/binary"
	"errors"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/solana-foundation/solana-go/v2"
)

type PolicyAccountView struct {
	Settings        solana.PublicKey
	PolicySeed      uint64
	PolicyAccount   solana.PublicKey
	DelegatedSigner solana.PublicKey
	Threshold       uint16
	Payload         PolicyPayloadView
}

var ErrNotCanonical = errors.New("policy account is not a canonical ProgramInteraction policy")

func DecodeCanonicalPolicy(account *chain.Account) (*PolicyAccountView, error) {
	if account == nil || account.Owner != ProgramID || account.Executable {
		return nil, errors.New("policy account is absent or not owned by Squads")
	}
	data := account.Data
	if len(data) > 64<<10 {
		return nil, errors.New("policy account exceeds payload limit")
	}
	h, offset, err := decodeHeader(data)
	if err != nil {
		return nil, err
	}
	if h.Kind != policyKindProgramInteraction {
		return nil, ErrNotCanonical
	}
	var candidates []FullPayload
	for _, compact := range []bool{false, true} {
		if candidate, err := decodePayload(data, offset, h.VaultIndex, compact); err == nil {
			candidates = append(candidates, candidate)
		}
	}
	policyAccount, expectedBump, err := PolicyAddress(h.Settings, h.PolicySeed)
	if err != nil {
		return nil, err
	}
	if len(h.Signers) != 1 || h.Permissions[0] != FullPermissions || h.Threshold != 1 || h.TimeLock != 0 || h.StaleTransactionIndex > h.TransactionIndex || h.Bump != expectedBump {
		return nil, ErrNotCanonical
	}
	var valid []PolicyPayloadView
	for _, candidate := range candidates {
		if !candidate.PreHook && !candidate.PostHook && candidate.Start >= 0 && !candidate.HasExpiration && compactPubkeyTableIsTight(candidate.Payload) {
			valid = append(valid, candidate.Payload)
		}
	}
	if len(valid) == 0 {
		return nil, ErrNotCanonical
	}
	for _, candidate := range valid[1:] {
		if !candidate.Policy.Equal(valid[0].Policy) {
			return nil, errors.New("ambiguous ProgramInteraction account encoding")
		}
	}
	return &PolicyAccountView{Settings: h.Settings, PolicySeed: h.PolicySeed, PolicyAccount: policyAccount, DelegatedSigner: h.Signers[0], Threshold: h.Threshold, Payload: valid[0]}, nil
}

func compactPubkeyTableIsTight(payload PolicyPayloadView) bool {
	if len(payload.PubkeyTable) == 0 {
		return true
	}
	seen := map[solana.PublicKey]struct{}{}
	for _, key := range payload.PubkeyTable {
		seen[key] = struct{}{}
	}
	referenced := map[solana.PublicKey]struct{}{}
	for _, constraint := range payload.Constraints {
		referenced[constraint.ProgramID] = struct{}{}
		for _, account := range constraint.AccountConstraints {
			if account.Owner != nil {
				referenced[*account.Owner] = struct{}{}
			}
			for _, key := range account.Pubkeys {
				referenced[key] = struct{}{}
			}
		}
	}
	for _, limit := range payload.SpendingLimits {
		referenced[limit.Mint] = struct{}{}
	}
	return len(referenced) == len(seen)
}

func ConstraintsEqual(left, right []InstructionConstraintView) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index].ProgramID != right[index].ProgramID || !accountConstraintsEqual(left[index].AccountConstraints, right[index].AccountConstraints) || !dataConstraintsEqual(left[index].DataConstraints, right[index].DataConstraints) {
			return false
		}
	}
	return true
}

// SpendingLimitsEqual compares spending limits by what they allow: mint,
// period, amount per period and per use, accumulation, exact quantity and
// expiration. Start is set when the policy is created and Squads re-windows
// it, so a literal cannot state it.
func SpendingLimitsEqual(left, right []SpendingLimitView) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		l, r := left[index], right[index]
		if l.Mint != r.Mint || l.Period != r.Period || l.CustomPeriod != r.CustomPeriod || l.MaxPerPeriod != r.MaxPerPeriod ||
			l.Accumulate != r.Accumulate || l.MaxPerUse != r.MaxPerUse || l.ExactQuantity != r.ExactQuantity ||
			(l.Expiration == nil) != (r.Expiration == nil) || l.Expiration != nil && *l.Expiration != *r.Expiration {
			return false
		}
	}
	return true
}

func accountConstraintsEqual(left, right []AccountConstraintView) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		l, r := left[index], right[index]
		if l.AccountIndex != r.AccountIndex || (l.Owner == nil) != (r.Owner == nil) || l.Owner != nil && *l.Owner != *r.Owner || len(l.Pubkeys) != len(r.Pubkeys) || !dataConstraintsEqual(l.AccountData, r.AccountData) {
			return false
		}
		for i := range l.Pubkeys {
			if l.Pubkeys[i] != r.Pubkeys[i] {
				return false
			}
		}
	}
	return true
}

func dataConstraintsEqual(left, right []DataConstraintView) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		l, r := left[index].DataValue, right[index].DataValue
		if left[index].DataOffset != right[index].DataOffset || left[index].Operator != right[index].Operator || l.Kind != r.Kind {
			return false
		}
		switch l.Kind {
		case ValueU8:
			if l.U8 != r.U8 {
				return false
			}
		case ValueU16:
			if l.U16 != r.U16 {
				return false
			}
		case ValueU32:
			if l.U32 != r.U32 {
				return false
			}
		case ValueU64:
			if l.U64 != r.U64 {
				return false
			}
		case ValueU128:
			if l.U128 != r.U128 {
				return false
			}
		case ValueBytes:
			if !bytes.Equal(l.Bytes, r.Bytes) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func appendLegacyPolicyCreate(out []byte, seed uint64, accountIndex uint8, constraints []InstructionConstraintView, limits []SpendingLimitView, delegate solana.PublicKey) ([]byte, error) {
	out = append(out, settingsActionPolicyCreate)
	out = binary.LittleEndian.AppendUint64(out, seed)
	out, err := appendLegacyPolicyPayload(out, accountIndex, constraints, limits)
	if err != nil {
		return nil, err
	}
	return append(appendLegacyPolicyAccess(out, delegate), noStartTimestamp, noExpirationArgs), nil
}

func appendLegacyPolicyUpdate(out []byte, policy solana.PublicKey, accountIndex uint8, constraints []InstructionConstraintView, delegate solana.PublicKey) ([]byte, error) {
	out = append(append(out, settingsActionPolicyUpdate), policy[:]...)
	out, err := appendLegacyPolicyPayload(appendLegacyPolicyAccess(out, delegate), accountIndex, constraints, nil)
	if err != nil {
		return nil, err
	}
	return append(out, noExpirationArgs), nil
}

func appendLegacyPolicyAccess(out []byte, delegate solana.PublicKey) []byte {
	out = binary.LittleEndian.AppendUint32(out, legacyPolicySignerCount)
	out = append(append(out, delegate[:]...), FullPermissions)
	out = binary.LittleEndian.AppendUint16(out, legacyPolicyThreshold)
	return binary.LittleEndian.AppendUint32(out, legacyPolicyTimeLock)
}

func appendLegacyPolicyPayload(out []byte, accountIndex uint8, constraints []InstructionConstraintView, limits []SpendingLimitView) ([]byte, error) {
	out = append(out, policyCreationLegacyProgramInteraction, accountIndex)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(constraints)))
	for _, constraint := range constraints {
		out = append(out, constraint.ProgramID[:]...)
		out = binary.LittleEndian.AppendUint32(out, uint32(len(constraint.AccountConstraints)))
		for _, account := range constraint.AccountConstraints {
			out = append(out, account.AccountIndex)
			if account.Pubkeys != nil {
				out = append(out, 0)
				out = binary.LittleEndian.AppendUint32(out, uint32(len(account.Pubkeys)))
				for _, key := range account.Pubkeys {
					out = append(out, key[:]...)
				}
			} else {
				out = append(out, 1)
				var err error
				if out, err = appendDataConstraints(out, account.AccountData); err != nil {
					return nil, err
				}
			}
			if account.Owner == nil {
				out = append(out, 0)
			} else {
				out = append(append(out, 1), account.Owner[:]...)
			}
		}
		var err error
		if out, err = appendDataConstraints(out, constraint.DataConstraints); err != nil {
			return nil, err
		}
	}
	out = append(out, noPreHook, noPostHook)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(limits)))
	for _, limit := range limits {
		if limit.Accumulate || limit.MaxPerUse != 0 || limit.ExactQuantity || limit.Period > PeriodCustom {
			return nil, errors.New("a policy's spending limit states only its mint, window and amount per period")
		}
		out = append(out, limit.Mint[:]...)
		out = binary.LittleEndian.AppendUint64(out, uint64(limit.Start))
		if limit.Expiration == nil {
			out = append(out, 0)
		} else {
			out = binary.LittleEndian.AppendUint64(append(out, 1), uint64(*limit.Expiration))
		}
		out = append(out, limit.Period)
		if limit.Period == PeriodCustom {
			out = binary.LittleEndian.AppendUint64(out, uint64(limit.CustomPeriod))
		}
		out = binary.LittleEndian.AppendUint64(out, limit.MaxPerPeriod)
	}
	return out, nil
}

func appendDataConstraints(out []byte, constraints []DataConstraintView) ([]byte, error) {
	out = binary.LittleEndian.AppendUint32(out, uint32(len(constraints)))
	for _, constraint := range constraints {
		out = binary.LittleEndian.AppendUint64(out, constraint.DataOffset)
		value := constraint.DataValue
		out = append(out, value.Kind)
		switch value.Kind {
		case ValueU8:
			out = append(out, value.U8)
		case ValueU16:
			out = binary.LittleEndian.AppendUint16(out, value.U16)
		case ValueU32:
			out = binary.LittleEndian.AppendUint32(out, value.U32)
		case ValueU64:
			out = binary.LittleEndian.AppendUint64(out, value.U64)
		case ValueU128:
			out = append(out, value.U128[:]...)
		case ValueBytes:
			out = binary.LittleEndian.AppendUint32(out, uint32(len(value.Bytes)))
			out = append(out, value.Bytes...)
		default:
			return nil, errors.New("unknown policy data value kind")
		}
		out = append(out, uint8(constraint.Operator))
	}
	return out, nil
}
