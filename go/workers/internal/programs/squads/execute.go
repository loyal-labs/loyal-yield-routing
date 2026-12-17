package squads

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"

	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/anchor"
)

type Instruction struct {
	ProgramID solana.PublicKey
	Accounts  []solana.AccountMeta
	Data      []byte
}

func InstructionOf(ix solana.Instruction) (Instruction, error) {
	data, err := ix.Data()
	if err != nil {
		return Instruction{}, err
	}
	out := Instruction{ProgramID: ix.ProgramID(), Data: data}
	for _, meta := range ix.Accounts() {
		if meta == nil {
			return Instruction{}, errors.New("instruction has a nil account")
		}
		out.Accounts = append(out.Accounts, *meta)
	}
	return out, nil
}

type ExecuteSync struct {
	Policy, Signer    solana.PublicKey
	AccountIndex      uint8
	ConstraintIndexes []byte
	Inner             []Instruction
}

// ExecuteTransactionSyncV2 builds execute_transaction_sync_v2 with one signer
// and SyncPayload::Policy(ProgramInteraction(SyncTransaction)). Accounts are
// [policy (w), program, signer (s), transaction accounts...]; the transaction
// accounts are each inner instruction's accounts then its program, merged by
// key, with signer flags cleared (the smart account signs by CPI).
// ConstraintIndexes[i] names the policy constraint that authorizes Inner[i].
func ExecuteTransactionSyncV2(e ExecuteSync) (Instruction, error) {
	if len(e.Inner) == 0 || len(e.Inner) > math.MaxUint8 || len(e.Inner) != len(e.ConstraintIndexes) {
		return Instruction{}, errors.New("squads sync execution needs one constraint index per inner instruction")
	}
	var accounts []solana.AccountMeta
	push := func(meta solana.AccountMeta) (uint8, error) {
		for i := range accounts {
			if accounts[i].PublicKey == meta.PublicKey {
				accounts[i].IsSigner = accounts[i].IsSigner || meta.IsSigner
				accounts[i].IsWritable = accounts[i].IsWritable || meta.IsWritable
				return uint8(i), nil
			}
		}
		if len(accounts) > math.MaxUint8 {
			return 0, errors.New("squads sync transaction exceeds 256 accounts")
		}
		accounts = append(accounts, meta)
		return uint8(len(accounts) - 1), nil
	}
	compiled := []byte{uint8(len(e.Inner))}
	for _, ix := range e.Inner {
		if len(ix.Accounts) > math.MaxUint8 || len(ix.Data) > math.MaxUint16 {
			return Instruction{}, errors.New("squads sync inner instruction overflows its compact encoding")
		}
		indexes := make([]byte, 0, len(ix.Accounts))
		for _, meta := range ix.Accounts {
			index, err := push(meta)
			if err != nil {
				return Instruction{}, err
			}
			indexes = append(indexes, index)
		}
		program, err := push(solana.AccountMeta{PublicKey: ix.ProgramID})
		if err != nil {
			return Instruction{}, err
		}
		compiled = append(compiled, program, uint8(len(indexes)))
		compiled = append(compiled, indexes...)
		compiled = binary.LittleEndian.AppendUint16(compiled, uint16(len(ix.Data)))
		compiled = append(compiled, ix.Data...)
	}
	for i := range accounts {
		accounts[i].IsSigner = false
	}
	data := append([]byte(nil), ExecuteTransactionSyncV2Discriminator[:]...)
	data = append(data, e.AccountIndex, syncSignerCount, syncPayloadPolicy, policyPayloadProgramInteraction, anchor.OptionSomeTag)
	data = binary.LittleEndian.AppendUint32(data, uint32(len(e.ConstraintIndexes)))
	data = append(data, e.ConstraintIndexes...)
	data = append(data, transactionPayloadSyncTransaction, e.AccountIndex)
	data = binary.LittleEndian.AppendUint32(data, uint32(len(compiled)))
	data = append(data, compiled...)
	metas := make([]solana.AccountMeta, 0, 3+len(accounts))
	metas = append(metas, solana.AccountMeta{PublicKey: e.Policy, IsWritable: true}, solana.AccountMeta{PublicKey: ProgramID}, solana.AccountMeta{PublicKey: e.Signer, IsSigner: true})
	return Instruction{ProgramID: ProgramID, Accounts: append(metas, accounts...), Data: data}, nil
}

type ExecuteVaultSync struct {
	Settings, Signer, Vault solana.PublicKey
	AccountIndex            uint8
	Inner                   []Instruction
}

// ExecuteVaultSyncV2 builds execute_transaction_sync_v2 with one root settings
// authority signer and SyncPayload::Transaction(compiled_instructions).
// Accounts are [settings (w), program, signer (s), transaction accounts...].
func ExecuteVaultSyncV2(e ExecuteVaultSync) (Instruction, error) {
	if len(e.Inner) == 0 || len(e.Inner) > math.MaxUint8 {
		return Instruction{}, errors.New("squads vault sync execution needs between 1 and 255 inner instructions")
	}
	var accounts []solana.AccountMeta
	push := func(meta solana.AccountMeta) (uint8, error) {
		for i := range accounts {
			if accounts[i].PublicKey == meta.PublicKey {
				accounts[i].IsSigner = accounts[i].IsSigner || meta.IsSigner
				accounts[i].IsWritable = accounts[i].IsWritable || meta.IsWritable
				return uint8(i), nil
			}
		}
		if len(accounts) > math.MaxUint8 {
			return 0, errors.New("squads sync transaction exceeds 256 accounts")
		}
		accounts = append(accounts, meta)
		return uint8(len(accounts) - 1), nil
	}
	compiled := []byte{uint8(len(e.Inner))}
	for _, ix := range e.Inner {
		if len(ix.Accounts) > math.MaxUint8 || len(ix.Data) > math.MaxUint16 {
			return Instruction{}, errors.New("squads sync inner instruction overflows its compact encoding")
		}
		indexes := make([]byte, 0, len(ix.Accounts))
		for _, meta := range ix.Accounts {
			index, err := push(meta)
			if err != nil {
				return Instruction{}, err
			}
			indexes = append(indexes, index)
		}
		program, err := push(solana.AccountMeta{PublicKey: ix.ProgramID})
		if err != nil {
			return Instruction{}, err
		}
		compiled = append(compiled, program, uint8(len(indexes)))
		compiled = append(compiled, indexes...)
		compiled = binary.LittleEndian.AppendUint16(compiled, uint16(len(ix.Data)))
		compiled = append(compiled, ix.Data...)
	}
	for i := range accounts {
		if e.Vault.IsZero() || accounts[i].PublicKey == e.Vault {
			accounts[i].IsSigner = false
		}
	}
	data := append([]byte(nil), ExecuteTransactionSyncV2Discriminator[:]...)
	data = append(data, e.AccountIndex, syncSignerCount, syncPayloadTransaction)
	data = binary.LittleEndian.AppendUint32(data, uint32(len(compiled)))
	data = append(data, compiled...)
	metas := make([]solana.AccountMeta, 0, 3+len(accounts))
	metas = append(metas,
		solana.AccountMeta{PublicKey: e.Settings, IsWritable: true},
		solana.AccountMeta{PublicKey: ProgramID},
		solana.AccountMeta{PublicKey: e.Signer, IsSigner: true},
	)
	return Instruction{ProgramID: ProgramID, Accounts: append(metas, accounts...), Data: data}, nil
}

func DecodeExecuteVaultSyncV2(ix Instruction) (ExecuteVaultSync, error) {
	var out ExecuteVaultSync
	bad := errors.New("instruction is not a canonical Squads vault sync execution")
	d := ix.Data
	if ix.ProgramID != ProgramID || len(ix.Accounts) < 3 || ix.Accounts[1].PublicKey != ProgramID || len(d) < 15 ||
		!bytes.Equal(d[:8], ExecuteTransactionSyncV2Discriminator[:]) || d[9] != syncSignerCount || d[10] != syncPayloadTransaction {
		return out, bad
	}
	out.Settings, out.Signer, out.AccountIndex = ix.Accounts[0].PublicKey, ix.Accounts[2].PublicKey, d[8]
	compiledLen := int(binary.LittleEndian.Uint32(d[11:15]))
	if compiledLen != len(d)-15 || compiledLen < 1 {
		return out, bad
	}
	compiled, transaction := d[15:], ix.Accounts[3:]
	count := int(compiled[0])
	if count == 0 {
		return out, bad
	}
	offset := 1
	for range count {
		if offset+2 > len(compiled) {
			return out, bad
		}
		program, accCount := int(compiled[offset]), int(compiled[offset+1])
		offset += 2
		if program >= len(transaction) || offset+accCount+2 > len(compiled) {
			return out, bad
		}
		inner := Instruction{ProgramID: transaction[program].PublicKey}
		for _, index := range compiled[offset : offset+accCount] {
			if int(index) >= len(transaction) {
				return out, bad
			}
			inner.Accounts = append(inner.Accounts, transaction[index])
		}
		offset += accCount
		size := int(binary.LittleEndian.Uint16(compiled[offset:]))
		offset += 2
		if offset+size > len(compiled) {
			return out, bad
		}
		inner.Data = bytes.Clone(compiled[offset : offset+size])
		offset += size
		out.Inner = append(out.Inner, inner)
	}
	if offset != len(compiled) {
		return out, bad
	}
	return out, nil
}

func DecodeExecuteTransactionSyncV2(ix Instruction) (ExecuteSync, error) {
	var out ExecuteSync
	bad := errors.New("instruction is not a canonical Squads sync policy execution")
	d := ix.Data
	if ix.ProgramID != ProgramID || len(ix.Accounts) < 3 || ix.Accounts[1].PublicKey != ProgramID || len(d) < 17 ||
		!bytes.Equal(d[:8], ExecuteTransactionSyncV2Discriminator[:]) || !bytes.Equal(d[9:13], []byte{syncSignerCount, syncPayloadPolicy, policyPayloadProgramInteraction, anchor.OptionSomeTag}) {
		return out, bad
	}
	out.Policy, out.Signer, out.AccountIndex = ix.Accounts[0].PublicKey, ix.Accounts[2].PublicKey, d[8]
	count := int(binary.LittleEndian.Uint32(d[13:17]))
	if count == 0 || count > math.MaxUint8 || len(d) < 17+count+2+4 {
		return out, bad
	}
	out.ConstraintIndexes = bytes.Clone(d[17 : 17+count])
	rest := d[17+count:]
	if rest[0] != 1 || rest[1] != out.AccountIndex || int(binary.LittleEndian.Uint32(rest[2:6])) != len(rest)-6 {
		return out, bad
	}
	compiled, transaction := rest[6:], ix.Accounts[3:]
	if len(compiled) < 1 || int(compiled[0]) != count {
		return out, bad
	}
	offset := 1
	for range count {
		if offset+2 > len(compiled) {
			return out, bad
		}
		program, accounts := int(compiled[offset]), int(compiled[offset+1])
		offset += 2
		if program >= len(transaction) || offset+accounts+2 > len(compiled) {
			return out, bad
		}
		inner := Instruction{ProgramID: transaction[program].PublicKey}
		for _, index := range compiled[offset : offset+accounts] {
			if int(index) >= len(transaction) {
				return out, bad
			}
			inner.Accounts = append(inner.Accounts, transaction[index])
		}
		offset += accounts
		size := int(binary.LittleEndian.Uint16(compiled[offset:]))
		offset += 2
		if offset+size > len(compiled) {
			return out, bad
		}
		inner.Data = bytes.Clone(compiled[offset : offset+size])
		offset += size
		out.Inner = append(out.Inner, inner)
	}
	if offset != len(compiled) {
		return out, bad
	}
	return out, nil
}
