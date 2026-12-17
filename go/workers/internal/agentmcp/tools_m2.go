package agentmcp

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"

	"github.com/google/uuid"
	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/agentmcp/txguard"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/bridge"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

// BridgeQuoter is the narrow subset of *bridge.Relay used by send_or_bridge and
// get_request_status.
type BridgeQuoter interface {
	QuoteOut(ctx context.Context, req bridge.OutRequest) (bridge.OutQuote, error)
	Status(ctx context.Context, requestID string) (bridge.Status, error)
}

var _ BridgeQuoter = (*bridge.Relay)(nil)

type sendOrBridgeQuoteData struct {
	Chain            string                  `json:"chain"`
	Asset            string                  `json:"asset"`
	Mint             string                  `json:"mint"`
	Decimals         uint8                   `json:"decimals"`
	TokenProgram     string                  `json:"tokenProgram"`
	Recipient        string                  `json:"recipient"`
	RecipientLabel   string                  `json:"recipientLabel,omitempty"`
	IsNewAddress     bool                    `json:"isNewAddress"`
	AmountRaw        string                  `json:"amountRaw"`
	AmountFormatted  string                  `json:"amountFormatted"`
	OutAmountRaw     string                  `json:"outAmountRaw,omitempty"`
	OutAmountUSD     string                  `json:"outAmountUsd,omitempty"`
	FeeLabel         string                  `json:"feeLabel"`
	ArrivalLabel     string                  `json:"arrivalLabel"`
	RelayRequestID   string                  `json:"relayRequestId,omitempty"`
	LookupTables     []string                `json:"lookupTables,omitempty"`
	Inner            []SerializedInstruction `json:"inner"`
}

type swapQuoteData struct {
	FromSymbol    string       `json:"fromSymbol"`
	FromMint      string       `json:"fromMint"`
	FromDecimals  uint8        `json:"fromDecimals"`
	ToSymbol      string       `json:"toSymbol"`
	ToName        string       `json:"toName"`
	ToMint        string       `json:"toMint"`
	ToDecimals    uint8        `json:"toDecimals"`
	ToVerified    bool         `json:"toVerified"`
	ToCategory    string       `json:"toCategory"`
	InAmountRaw   string       `json:"inAmountRaw"`
	InFormatted   string       `json:"inFormatted"`
	OutAmountRaw  string       `json:"outAmountRaw"`
	OutFormatted  string       `json:"outFormatted"`
	MinOutRaw     string       `json:"minOutRaw"`
	MinOutFormat  string       `json:"minOutFormatted"`
	SlippageBps   int          `json:"slippageBps"`
	PriceImpact   string       `json:"priceImpactPct"`
	JupiterQuote  JupiterQuote `json:"jupiterQuote"`
}

func (s *Service) vaultAddresses(settingsStr string) (settings, v0, v1, v2 solana.PublicKey, err error) {
	settings, err = solana.PublicKeyFromBase58(strings.TrimSpace(settingsStr))
	if err != nil {
		return solana.PublicKey{}, solana.PublicKey{}, solana.PublicKey{}, solana.PublicKey{}, fmt.Errorf("invalid smart account settings PDA")
	}
	v0, _, err = squads.SmartAccountAddress(settings, 0)
	if err != nil {
		return solana.PublicKey{}, solana.PublicKey{}, solana.PublicKey{}, solana.PublicKey{}, err
	}
	v1, _, err = squads.SmartAccountAddress(settings, 1)
	if err != nil {
		return solana.PublicKey{}, solana.PublicKey{}, solana.PublicKey{}, solana.PublicKey{}, err
	}
	v2, _, err = squads.SmartAccountAddress(settings, 2)
	if err != nil {
		return solana.PublicKey{}, solana.PublicKey{}, solana.PublicKey{}, solana.PublicKey{}, err
	}
	return settings, v0, v1, v2, nil
}

func (s *Service) filterAndSimulateVault0(
	ctx context.Context,
	ac AuthContext,
	toolName string,
	inner []squads.Instruction,
	fallbackDeltas []txguard.BalanceDelta,
) (txguard.FilterResult, txguard.SimulationReport, error) {
	settings, v0, v1, v2, err := s.vaultAddresses(ac.SettingsPDA)
	if err != nil {
		return txguard.FilterResult{}, txguard.SimulationReport{}, err
	}
	userSigner, err := solana.PublicKeyFromBase58(ac.WalletAddress)
	if err != nil {
		return txguard.FilterResult{}, txguard.SimulationReport{}, fmt.Errorf("invalid wallet address")
	}

	fc := txguard.FilterContext{
		SettingsPDA: settings,
		Vault0:      v0,
		Vault1:      v1,
		Vault2:      v2,
	}
	if !s.cfg.FeePayer.IsZero() {
		fc.AllowedExtraSigner = s.cfg.FeePayer
	}

	filterRes, err := txguard.ValidateVault0Instructions(fc, inner)
	if err != nil {
		gid := ac.Grant.ID
		rejCode := "filter_rejected"
		var rej *txguard.RejectionError
		if errors.As(err, &rej) {
			rejCode = rej.Code
		}
		s.metrics.IncTxFilterBlocked(rejCode)
		_ = s.store.AppendAuditEvent(ctx, AuditEvent{
			GrantID:       &gid,
			WalletAddress: ac.WalletAddress,
			Assistant:     ac.Grant.Assistant,
			EventKind:     "tx_blocked",
			ToolName:      toolName,
			Outcome:       "blocked",
			Detail:        map[string]any{"code": rejCode, "reason": err.Error()},
		})
		return txguard.FilterResult{}, txguard.SimulationReport{}, err
	}

	feePayer := s.cfg.FeePayer
	if feePayer.IsZero() {
		feePayer = userSigner
	}
	wrapIn := txguard.WrapInput{
		SettingsPDA: settings,
		UserSigner:  userSigner,
		FeePayer:    feePayer,
		Vault0:      v0,
		Inner:       inner,
	}

	if s.cfg.RPC != nil {
		report, simErr := txguard.SimulateVault0(ctx, s.cfg.RPC, wrapIn)
		if simErr != nil {
			return filterRes, txguard.SimulationReport{}, fmt.Errorf("Loyal RPC simulation failed: %w", simErr)
		}
		return filterRes, report, nil
	}

	// Offline / no-RPC mode (unit tests or dry-run dev): still wrap into real
	// Squads ExecuteVaultSyncV2 wire bytes and attach computed fallback deltas.
	wrapped, wErr := txguard.WrapVault0Transaction(wrapIn)
	if wErr != nil {
		return filterRes, txguard.SimulationReport{}, wErr
	}
	return filterRes, txguard.SimulationReport{
		Deltas:       fallbackDeltas,
		WrappedTxB64: wrapped.UnsignedTxBase64,
	}, nil
}

func isTrustedRecipient(g Grant, recipient, chain string) (bool, string) {
	for _, d := range g.Guardrails.TrustedDestinations {
		if strings.EqualFold(d.Address, recipient) && (d.Network == "" || strings.EqualFold(d.Network, chain)) {
			return true, d.Label
		}
	}
	return false, ""
}

// ---------- Tool: send_or_bridge ----------

type sendOrBridgeArgs struct {
	Mode           string `json:"mode"`                      // preview | execute
	Chain          string `json:"chain,omitempty"`           // solana | tron | ethereum | base | arbitrum | optimism | polygon | bsc | avalanche | ...
	Asset          string `json:"asset,omitempty"`           // default: USDC (or USDT on tron)
	Amount         string `json:"amount,omitempty"`          // human decimal, e.g. "300" or "25.50"
	Recipient      string `json:"recipient,omitempty"`       // Solana / EVM / Tron address
	QuoteID        string `json:"quote_id,omitempty"`        // required in execute mode
	IdempotencyKey string `json:"idempotency_key,omitempty"` // required in execute mode
	Note           string `json:"note,omitempty"`            // optional AI note displayed as unverified summary
}

func (s *Service) handleToolSendOrBridge(ctx context.Context, ac AuthContext, rawArgs json.RawMessage) (any, string, error) {
	var args sendOrBridgeArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, "", fmt.Errorf("invalid send_or_bridge arguments: %w", err)
	}
	mode := strings.ToLower(strings.TrimSpace(args.Mode))
	if mode == "" {
		mode = "preview"
	}

	switch mode {
	case "preview":
		return s.sendOrBridgePreview(ctx, ac, args)
	case "execute":
		if !ac.Grant.HasScope(ScopeWithdrawApprove) && !ac.Grant.HasScope(ScopeWithdrawAuto) {
			return nil, "", fmt.Errorf("insufficient scope: withdraw:approve required")
		}
		return s.sendOrBridgeExecute(ctx, ac, args)
	default:
		return nil, "", fmt.Errorf("mode must be preview or execute")
	}
}

func (s *Service) sendOrBridgePreview(ctx context.Context, ac AuthContext, args sendOrBridgeArgs) (any, string, error) {
	chainName := strings.ToLower(strings.TrimSpace(args.Chain))
	if chainName == "" {
		chainName = "solana"
	}
	recipient := strings.TrimSpace(args.Recipient)
	if recipient == "" {
		return nil, "", fmt.Errorf("recipient is required")
	}
	_, v0, _, _, err := s.vaultAddresses(ac.SettingsPDA)
	if err != nil {
		return nil, "", err
	}

	trusted, trustedLabel := isTrustedRecipient(ac.Grant, recipient, chainName)
	if !trusted {
		if savedDests, dErr := s.store.ListTrustedDestinationsByWallet(ctx, ac.WalletAddress); dErr == nil {
			for _, d := range savedDests {
				if strings.EqualFold(d.Address, recipient) && (d.Network == "" || strings.EqualFold(d.Network, chainName)) {
					trusted = true
					trustedLabel = d.Label
					break
				}
			}
		}
	}
	now := s.nowUTC()

	if chainName == "solana" {
		assetQuery := strings.TrimSpace(args.Asset)
		if assetQuery == "" {
			assetQuery = "USDC"
		}
		tok, err := txguard.ResolveToken(assetQuery, false)
		if err != nil {
			return nil, "", err
		}
		destOwner, err := solana.PublicKeyFromBase58(recipient)
		if err != nil {
			return nil, "", fmt.Errorf("invalid Solana recipient address")
		}
		amountRaw, err := txguard.ParseDecimalToRaw(args.Amount, tok.Decimals)
		if err != nil {
			return nil, "", err
		}
		srcATA, err := txguard.DeriveATA(v0, tok.Mint, tok.TokenProgram)
		if err != nil {
			return nil, "", err
		}
		dstATA, err := txguard.DeriveATA(destOwner, tok.Mint, tok.TokenProgram)
		if err != nil {
			return nil, "", err
		}

		inner := []squads.Instruction{
			txguard.BuildCreateATAIdempotentInstruction(v0, dstATA, destOwner, tok.Mint, tok.TokenProgram),
			txguard.BuildSPLTransferInstruction(srcATA, tok.Mint, dstATA, v0, tok.TokenProgram, amountRaw, tok.Decimals),
		}
		formatted := txguard.FormatRawAmount(amountRaw, tok.Decimals)
		qd := sendOrBridgeQuoteData{
			Chain:           "solana",
			Asset:           tok.Symbol,
			Mint:            tok.Mint.String(),
			Decimals:        tok.Decimals,
			TokenProgram:    tok.TokenProgram.String(),
			Recipient:       destOwner.String(),
			RecipientLabel:  trustedLabel,
			IsNewAddress:    !trusted,
			AmountRaw:       fmt.Sprintf("%d", amountRaw),
			AmountFormatted: formatted,
			FeeLabel:        "Sponsored by Loyal (~$0.00)",
			ArrivalLabel:    "~2 seconds on Solana",
			Inner:           SerializeInstructions(inner),
		}
		qBytes, _ := json.Marshal(qd)
		quote, err := s.store.CreateQuote(ctx, AgentQuote{
			GrantID:       ac.Grant.ID,
			WalletAddress: ac.WalletAddress,
			SettingsPDA:   ac.SettingsPDA,
			Kind:          "withdraw",
			QuoteJSON:     qBytes,
			ExpiresAt:     now.Add(QuoteTTL),
			CreatedAt:     now,
		})
		if err != nil {
			return nil, "", err
		}
		match, fallbackReason := s.matchAutonomousSpendingPolicy(ctx, ac, qd, amountRaw, now)
		requiresApproval := match == nil
		execPath := "human_approval_screen"
		if match != nil {
			if match.PolicyKind == PolicyKindTrustedDestinations {
				execPath = "autonomous_trusted_destination"
			} else {
				execPath = "autonomous_open_cap"
			}
			// Check whether remaining 24h budget is currently enough
			usedRaw, _ := s.store.SumActiveSpendingUsage24h(ctx, ac.WalletAddress, match.Policy.PolicyPDA, now)
			if usedRaw+amountRaw > match.DailyCapRaw {
				requiresApproval = true
				execPath = "human_approval_screen"
				fallbackReason = "daily_spending_cap_exhausted"
			}
		}
		resp := map[string]any{
			"quote_id":          quote.ID,
			"kind":              "withdraw",
			"chain":             "solana",
			"asset":             tok.Symbol,
			"amount":            formatted,
			"recipient":         destOwner.String(),
			"is_new_address":    !trusted,
			"fee":               qd.FeeLabel,
			"estimated_eta":     qd.ArrivalLabel,
			"execution_path":    execPath,
			"requires_approval": requiresApproval,
			"expires_at":        quote.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z"),
		}
		if fallbackReason != "" {
			resp["fallback_reason"] = fallbackReason
		}
		summary := fmt.Sprintf("Previewed sending %s %s on Solana to %s (quote_id=%s, expires in 90s). Execution path: %s.", formatted, tok.Symbol, destOwner.String(), quote.ID, execPath)
		return resp, summary, nil
	}

	// Cross-chain bridge via Loyal's Relay bridge package (Tron, Ethereum, Base, Arbitrum, etc.)
	dest, ok := bridge.LookupDestination(bridge.Chain(chainName))
	if !ok {
		return nil, "", fmt.Errorf("unsupported destination chain %q (supported: solana, tron, ethereum, base, arbitrum, optimism, polygon, bsc, avalanche, monad, tempo, robinhood, megaeth, plasma)", chainName)
	}
	assetName := strings.ToLower(strings.TrimSpace(args.Asset))
	if assetName == "" {
		if dest.Chain == bridge.Tron.Chain {
			assetName = string(bridge.USDT)
		} else {
			assetName = string(bridge.USDC)
		}
	}
	destTok, ok := dest.Token(bridge.Asset(assetName))
	if !ok {
		return nil, "", fmt.Errorf("%s does not support destination asset %q", dest.Name, assetName)
	}
	canonicalRecipient, err := bridge.ParseRecipient(dest.Kind, recipient)
	if err != nil {
		return nil, "", fmt.Errorf("invalid %s recipient address: %w", dest.Name, err)
	}
	amountRaw, err := txguard.ParseDecimalToRaw(args.Amount, 6) // Outbound bridge sends Solana USDC (6 dec)
	if err != nil {
		return nil, "", err
	}
	if s.cfg.Bridge == nil {
		return nil, "", fmt.Errorf("cross-chain bridge quoter is not configured on this server")
	}

	outQuote, err := s.cfg.Bridge.QuoteOut(ctx, bridge.OutRequest{
		Chain:     dest.Chain,
		Asset:     destTok.Asset,
		AmountRaw: new(big.Int).SetUint64(amountRaw),
		Sender:    v0,
		Recipient: canonicalRecipient,
	})
	if err != nil {
		return nil, "", fmt.Errorf("bridge quote failed: %w", err)
	}

	inner, err := decodeBridgeOutInstructions(outQuote.Instructions)
	if err != nil {
		return nil, "", fmt.Errorf("bridge instructions invalid: %w", err)
	}

	etaLabel := "~1-3 minutes"
	if outQuote.ETASeconds != nil && *outQuote.ETASeconds > 0 {
		etaLabel = fmt.Sprintf("~%d seconds", *outQuote.ETASeconds)
	}
	feeLabel := "0.40% bridge fee"
	if outQuote.NetworkFeeUSD != "" {
		feeLabel = fmt.Sprintf("~$%s network + 0.40%% bridge fee", outQuote.NetworkFeeUSD)
	}
	formattedIn := txguard.FormatRawAmount(amountRaw, 6)
	outFormatted := ""
	if outQuote.AmountOutRaw != nil {
		outFormatted = txguard.FormatRawAmount(outQuote.AmountOutRaw.Uint64(), destTok.Decimals)
	}

	qd := sendOrBridgeQuoteData{
		Chain:           string(dest.Chain),
		Asset:           strings.ToUpper(assetName),
		Mint:            txguard.USDCMint.String(),
		Decimals:        6,
		TokenProgram:    txguard.SPLTokenProgramID.String(),
		Recipient:       canonicalRecipient,
		RecipientLabel:  trustedLabel,
		IsNewAddress:    !trusted,
		AmountRaw:       fmt.Sprintf("%d", amountRaw),
		AmountFormatted: formattedIn,
		OutAmountRaw:    outFormatted,
		OutAmountUSD:    outQuote.AmountOutUSD,
		FeeLabel:        feeLabel,
		ArrivalLabel:    etaLabel,
		RelayRequestID:  outQuote.RequestID,
		LookupTables:    outQuote.LookupTables,
		Inner:           SerializeInstructions(inner),
	}
	qBytes, _ := json.Marshal(qd)
	quote, err := s.store.CreateQuote(ctx, AgentQuote{
		GrantID:       ac.Grant.ID,
		WalletAddress: ac.WalletAddress,
		SettingsPDA:   ac.SettingsPDA,
		Kind:          "bridge",
		QuoteJSON:     qBytes,
		ExpiresAt:     now.Add(QuoteTTL),
		CreatedAt:     now,
	})
	if err != nil {
		return nil, "", err
	}

	resp := map[string]any{
		"quote_id":           quote.ID,
		"kind":               "bridge",
		"chain":              dest.Chain,
		"chain_name":         dest.Name,
		"input_asset":        "USDC",
		"input_amount":       formattedIn,
		"destination_asset":  strings.ToUpper(assetName),
		"estimated_receive":  outFormatted,
		"recipient":          canonicalRecipient,
		"is_new_address":     !trusted,
		"fee":                feeLabel,
		"estimated_eta":      etaLabel,
		"relay_request_id":   outQuote.RequestID,
		"requires_approval":  true,
		"expires_at":         quote.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z"),
	}
	summary := fmt.Sprintf("Previewed bridging %s USDC to %s %s on %s (%s). quote_id=%s (expires in 90s). Human approval required.", formattedIn, outFormatted, strings.ToUpper(assetName), dest.Name, canonicalRecipient, quote.ID)
	return resp, summary, nil
}

func decodeBridgeOutInstructions(in []bridge.OutInstruction) ([]squads.Instruction, error) {
	out := make([]squads.Instruction, 0, len(in))
	for _, ix := range in {
		pid, err := solana.PublicKeyFromBase58(ix.ProgramID)
		if err != nil {
			return nil, err
		}
		data, err := hex.DecodeString(strings.TrimPrefix(ix.Data, "0x"))
		if err != nil {
			return nil, err
		}
		accs := make([]solana.AccountMeta, 0, len(ix.Keys))
		for _, k := range ix.Keys {
			pk, err := solana.PublicKeyFromBase58(k.Pubkey)
			if err != nil {
				return nil, err
			}
			accs = append(accs, solana.AccountMeta{
				PublicKey:  pk,
				IsSigner:   k.IsSigner,
				IsWritable: k.IsWritable,
			})
		}
		out = append(out, squads.Instruction{ProgramID: pid, Accounts: accs, Data: data})
	}
	return out, nil
}

func (s *Service) sendOrBridgeExecute(ctx context.Context, ac AuthContext, args sendOrBridgeArgs) (any, string, error) {
	idemp := strings.TrimSpace(args.IdempotencyKey)
	if idemp == "" {
		return nil, "", fmt.Errorf("idempotency_key is required in execute mode")
	}
	quoteID := strings.TrimSpace(args.QuoteID)
	if quoteID == "" {
		return nil, "", fmt.Errorf("quote_id from preview mode is required in execute mode")
	}

	// Deterministic idempotency check across BOTH prior autonomous spending
	// reservations and prior human approval intents before consuming a quote.
	if existingRes, lookupErr := s.store.GetSpendingReservationByIdempotency(ctx, ac.Grant.ID, idemp); lookupErr == nil {
		r, sum := s.formatSpendingReservationResponse(ctx, existingRes)
		return r, sum, nil
	}
	if existing, found := s.findIntentByIdempotency(ctx, ac.Grant.ID, ac.WalletAddress, idemp); found {
		return s.formatIntentToolResponse(existing)
	}

	now := s.nowUTC()
	quote, err := s.store.ConsumeQuote(ctx, ac.Grant.ID, quoteID, now)
	if err != nil {
		if errors.Is(err, ErrExpired) {
			return nil, "", fmt.Errorf("quote expired (90s TTL); call send_or_bridge with mode=preview again")
		}
		if errors.Is(err, ErrAlreadyConsumed) {
			return nil, "", fmt.Errorf("quote already used; request a fresh preview quote")
		}
		return nil, "", fmt.Errorf("quote not found")
	}
	if quote.Kind != "withdraw" && quote.Kind != "bridge" {
		return nil, "", fmt.Errorf("quote %s is for %s, not send_or_bridge", quote.ID, quote.Kind)
	}

	var qd sendOrBridgeQuoteData
	if err := json.Unmarshal(quote.QuoteJSON, &qd); err != nil {
		return nil, "", fmt.Errorf("corrupt quote payload")
	}

	// Milestone 4: Attempt autonomous Vault 0 SpendingLimit execution (Policy C2
	// trusted destination or Policy C1 open daily cap). If over-cap, non-allowlisted,
	// cross-chain, or missing withdraw:auto scope, fall through seamlessly to the
	// M2 human Approval Screen.
	autoResp, autoSummary, handled, fallbackReason, autoErr := s.tryAutonomousSpendingLimitSend(ctx, ac, qd, idemp, now)
	if autoErr != nil {
		return nil, "", autoErr
	}
	if handled {
		return autoResp, autoSummary, nil
	}

	inner, err := DeserializeInstructions(qd.Inner)
	if err != nil {
		return nil, "", err
	}

	fallbackDeltas := []txguard.BalanceDelta{
		{
			Direction:       "out",
			Mint:            qd.Mint,
			Symbol:          "USDC",
			AmountRaw:       qd.AmountRaw,
			Decimals:        qd.Decimals,
			FormattedAmount: "-" + qd.AmountFormatted,
			VerifiedMint:    true,
		},
	}
	if qd.Chain == "solana" && qd.Asset != "" {
		fallbackDeltas[0].Symbol = qd.Asset
	}

	filterRes, simReport, err := s.filterAndSimulateVault0(ctx, ac, "send_or_bridge", inner, fallbackDeltas)
	if err != nil {
		return nil, "", err
	}

	actionTitle := fmt.Sprintf("Send %s %s", qd.AmountFormatted, qd.Asset)
	if quote.Kind == "bridge" {
		chainLabel := qd.Chain
		if dest, ok := bridge.LookupDestination(bridge.Chain(qd.Chain)); ok {
			chainLabel = dest.Name
		}
		actionTitle = fmt.Sprintf("Bridge %s USDC to %s (%s)", qd.AmountFormatted, strings.ToUpper(qd.Asset), chainLabel)
	}
	note := strings.TrimSpace(args.Note)
	if note == "" {
		note = actionTitle
	}
	qid := quote.ID
	intent := ApprovalIntent{
		ID:                  uuid.NewString(),
		GrantID:             ac.Grant.ID,
		WalletAddress:       ac.WalletAddress,
		SettingsPDA:         ac.SettingsPDA,
		Assistant:           ac.Grant.Assistant,
		AgentName:           ac.Grant.Name,
		IdempotencyKey:      idemp,
		QuoteID:             &qid,
		Kind:                quote.Kind,
		Status:              "awaiting_user_approval",
		ActionTitle:         actionTitle,
		AISummaryNote:       note,
		Metadata: IntentMetadata{
			RecipientLabel:    qd.RecipientLabel,
			RecipientAddress:  qd.Recipient,
			TargetChain:       qd.Chain,
			IsNewAddress:      qd.IsNewAddress,
			FeeLabel:          qd.FeeLabel,
			ArrivalLabel:      qd.ArrivalLabel,
			RelayRequestID:    qd.RelayRequestID,
			LookupTables:      qd.LookupTables,
			InnerInstructions: qd.Inner,
			VaultSource:       "Cash (Vault 0)",
		},
		WrappedTxBase64:     simReport.WrappedTxB64,
		SimDiff:             simReport.Deltas,
		VerifiedPrograms:    filterRes.Programs,
		AllProgramsVerified: filterRes.AllProgramsVerified,
		DeliveryChannels:    []string{"chat_link"},
		ExpiresAt:           now.Add(ApprovalIntentTTL),
		CreatedAt:           now,
		UpdatedAt:           now,
	}

	saved, created, err := s.store.CreateOrGetApprovalIntent(ctx, intent)
	if err != nil {
		return nil, "", err
	}
	if created {
		channels := s.dispatchApprovalAlert(ctx, saved)
		saved.DeliveryChannels = channels
		_ = s.store.UpdateApprovalIntentChannels(ctx, saved.ID, channels)
	}
	resp, summary, fErr := s.formatIntentToolResponse(saved)
	if fErr == nil && fallbackReason != "" {
		if m, ok := resp.(map[string]any); ok {
			m["fallback_reason"] = fallbackReason
		}
	}
	return resp, summary, fErr
}

// ---------- Tool: swap_tokens ----------

type swapTokensArgs struct {
	Mode            string `json:"mode"`                      // preview | execute
	FromToken       string `json:"from_token,omitempty"`      // default: USDC
	ToToken         string `json:"to_token,omitempty"`        // symbol (e.g. NVDAx, SOL) or base58 mint
	Amount          string `json:"amount,omitempty"`          // human decimal amount of from_token
	SlippageBps     int    `json:"slippage_bps,omitempty"`    // default: 50 (0.5%)
	AllowUnverified bool   `json:"allow_unverified,omitempty"`
	QuoteID         string `json:"quote_id,omitempty"`
	IdempotencyKey  string `json:"idempotency_key,omitempty"`
	Note            string `json:"note,omitempty"`
}

func (s *Service) handleToolSwapTokens(ctx context.Context, ac AuthContext, rawArgs json.RawMessage) (any, string, error) {
	var args swapTokensArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, "", fmt.Errorf("invalid swap_tokens arguments: %w", err)
	}
	mode := strings.ToLower(strings.TrimSpace(args.Mode))
	if mode == "" {
		mode = "preview"
	}
	switch mode {
	case "preview":
		return s.swapTokensPreview(ctx, ac, args)
	case "execute":
		if !ac.Grant.HasScope(ScopeWeb3Swap) {
			return nil, "", fmt.Errorf("insufficient scope: web3:swap required")
		}
		return s.swapTokensExecute(ctx, ac, args)
	default:
		return nil, "", fmt.Errorf("mode must be preview or execute")
	}
}

func (s *Service) swapTokensPreview(ctx context.Context, ac AuthContext, args swapTokensArgs) (any, string, error) {
	fromQuery := strings.TrimSpace(args.FromToken)
	if fromQuery == "" {
		fromQuery = "USDC"
	}
	fromTok, err := txguard.ResolveToken(fromQuery, false)
	if err != nil {
		return nil, "", fmt.Errorf("from_token: %w", err)
	}
	toTok, err := txguard.ResolveToken(args.ToToken, args.AllowUnverified)
	if err != nil {
		return nil, "", fmt.Errorf("to_token: %w", err)
	}
	if fromTok.Mint == toTok.Mint {
		return nil, "", fmt.Errorf("from_token and to_token must be different mints")
	}
	inRaw, err := txguard.ParseDecimalToRaw(args.Amount, fromTok.Decimals)
	if err != nil {
		return nil, "", err
	}
	if s.cfg.Jupiter == nil {
		return nil, "", fmt.Errorf("Jupiter swap router is not configured on this server")
	}
	slippage := args.SlippageBps
	if slippage <= 0 || slippage > 500 {
		slippage = 50
	}

	jQuote, err := s.cfg.Jupiter.Quote(ctx, fromTok.Mint.String(), toTok.Mint.String(), inRaw, slippage)
	if err != nil {
		return nil, "", err
	}

	outBig, ok := new(big.Int).SetString(jQuote.OutAmount, 10)
	if !ok || outBig.Sign() <= 0 {
		return nil, "", fmt.Errorf("invalid Jupiter output amount")
	}
	minBig, ok := new(big.Int).SetString(jQuote.OtherAmountThreshold, 10)
	if !ok || minBig.Sign() <= 0 {
		minBig = outBig
	}
	inFormatted := txguard.FormatRawAmount(inRaw, fromTok.Decimals)
	outFormatted := txguard.FormatRawAmount(outBig.Uint64(), toTok.Decimals)
	minFormatted := txguard.FormatRawAmount(minBig.Uint64(), toTok.Decimals)

	qd := swapQuoteData{
		FromSymbol:   fromTok.Symbol,
		FromMint:     fromTok.Mint.String(),
		FromDecimals: fromTok.Decimals,
		ToSymbol:     toTok.Symbol,
		ToName:       toTok.Name,
		ToMint:       toTok.Mint.String(),
		ToDecimals:   toTok.Decimals,
		ToVerified:   toTok.Verified,
		ToCategory:   toTok.Category,
		InAmountRaw:  fmt.Sprintf("%d", inRaw),
		InFormatted:  inFormatted,
		OutAmountRaw: jQuote.OutAmount,
		OutFormatted: outFormatted,
		MinOutRaw:    minBig.String(),
		MinOutFormat: minFormatted,
		SlippageBps:  slippage,
		PriceImpact:  jQuote.PriceImpactPct,
		JupiterQuote: jQuote,
	}
	qBytes, _ := json.Marshal(qd)
	now := s.nowUTC()
	quote, err := s.store.CreateQuote(ctx, AgentQuote{
		GrantID:       ac.Grant.ID,
		WalletAddress: ac.WalletAddress,
		SettingsPDA:   ac.SettingsPDA,
		Kind:          "swap",
		QuoteJSON:     qBytes,
		ExpiresAt:     now.Add(QuoteTTL),
		CreatedAt:     now,
	})
	if err != nil {
		return nil, "", err
	}

	var warnings []string
	if !toTok.Verified {
		warnings = append(warnings, "Unverified token mint — verify the contract address carefully before signing.")
	}
	resp := map[string]any{
		"quote_id":         quote.ID,
		"kind":             "swap",
		"from_symbol":      fromTok.Symbol,
		"from_mint":        fromTok.Mint.String(),
		"input_amount":     inFormatted,
		"to_symbol":        toTok.Symbol,
		"to_name":          toTok.Name,
		"to_mint":          toTok.Mint.String(),
		"to_verified":      toTok.Verified,
		"to_category":      toTok.Category,
		"expected_output":  outFormatted,
		"minimum_output":   minFormatted,
		"slippage_bps":     slippage,
		"price_impact_pct": jQuote.PriceImpactPct,
		"warnings":         warnings,
		"requires_approval": true,
		"expires_at":       quote.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z"),
	}
	summary := fmt.Sprintf("Previewed swapping %s %s -> ~%s %s (%s) via Jupiter (quote_id=%s, expires in 90s). Human approval required.", inFormatted, fromTok.Symbol, outFormatted, toTok.Symbol, toTok.Mint.String(), quote.ID)
	return resp, summary, nil
}

func (s *Service) swapTokensExecute(ctx context.Context, ac AuthContext, args swapTokensArgs) (any, string, error) {
	idemp := strings.TrimSpace(args.IdempotencyKey)
	if idemp == "" {
		return nil, "", fmt.Errorf("idempotency_key is required in execute mode")
	}
	quoteID := strings.TrimSpace(args.QuoteID)
	if quoteID == "" {
		return nil, "", fmt.Errorf("quote_id from preview mode is required in execute mode")
	}
	if existing, found := s.findIntentByIdempotency(ctx, ac.Grant.ID, ac.WalletAddress, idemp); found {
		return s.formatIntentToolResponse(existing)
	}

	now := s.nowUTC()
	quote, err := s.store.ConsumeQuote(ctx, ac.Grant.ID, quoteID, now)
	if err != nil {
		if errors.Is(err, ErrExpired) {
			return nil, "", fmt.Errorf("swap quote expired; call swap_tokens with mode=preview again")
		}
		if errors.Is(err, ErrAlreadyConsumed) {
			return nil, "", fmt.Errorf("swap quote already used")
		}
		return nil, "", fmt.Errorf("swap quote not found")
	}
	if quote.Kind != "swap" {
		return nil, "", fmt.Errorf("quote %s is for %s, not swap", quote.ID, quote.Kind)
	}

	var qd swapQuoteData
	if err := json.Unmarshal(quote.QuoteJSON, &qd); err != nil {
		return nil, "", fmt.Errorf("corrupt swap quote")
	}
	_, v0, _, _, err := s.vaultAddresses(ac.SettingsPDA)
	if err != nil {
		return nil, "", err
	}
	if s.cfg.Jupiter == nil {
		return nil, "", fmt.Errorf("Jupiter swap router is not configured on this server")
	}

	plan, err := s.cfg.Jupiter.SwapInstructions(ctx, qd.JupiterQuote, v0)
	if err != nil {
		return nil, "", err
	}

	fallbackDeltas := []txguard.BalanceDelta{
		{
			Direction:       "out",
			Mint:            qd.FromMint,
			Symbol:          qd.FromSymbol,
			AmountRaw:       qd.InAmountRaw,
			Decimals:        qd.FromDecimals,
			FormattedAmount: "-" + qd.InFormatted,
			VerifiedMint:    true,
		},
		{
			Direction:       "in",
			Mint:            qd.ToMint,
			Symbol:          qd.ToSymbol,
			AmountRaw:       qd.OutAmountRaw,
			Decimals:        qd.ToDecimals,
			FormattedAmount: "+" + qd.OutFormatted,
			VerifiedMint:    qd.ToVerified,
		},
	}

	filterRes, simReport, err := s.filterAndSimulateVault0(ctx, ac, "swap_tokens", plan.Instructions, fallbackDeltas)
	if err != nil {
		return nil, "", err
	}

	actionTitle := fmt.Sprintf("Swap %s %s to %s", qd.InFormatted, qd.FromSymbol, qd.ToSymbol)
	note := strings.TrimSpace(args.Note)
	if note == "" {
		note = fmt.Sprintf("Swap %s %s for ~%s %s (%s) via Jupiter.", qd.InFormatted, qd.FromSymbol, qd.OutFormatted, qd.ToSymbol, qd.ToName)
	}
	qid := quote.ID
	intent := ApprovalIntent{
		ID:                  uuid.NewString(),
		GrantID:             ac.Grant.ID,
		WalletAddress:       ac.WalletAddress,
		SettingsPDA:         ac.SettingsPDA,
		Assistant:           ac.Grant.Assistant,
		AgentName:           ac.Grant.Name,
		IdempotencyKey:      idemp,
		QuoteID:             &qid,
		Kind:                "swap",
		Status:              "awaiting_user_approval",
		ActionTitle:         actionTitle,
		AISummaryNote:       note,
		Metadata: IntentMetadata{
			TargetChain:       "solana",
			FeeLabel:          fmt.Sprintf("Slippage cap %.2f%% · Loyal sponsors gas", float64(qd.SlippageBps)/100),
			ArrivalLabel:      "~2 seconds on Solana",
			LookupTables:      plan.LookupTables,
			InnerInstructions: SerializeInstructions(plan.Instructions),
			VaultSource:       "Cash (Vault 0)",
		},
		WrappedTxBase64:     simReport.WrappedTxB64,
		SimDiff:             simReport.Deltas,
		VerifiedPrograms:    filterRes.Programs,
		AllProgramsVerified: filterRes.AllProgramsVerified,
		DeliveryChannels:    []string{"chat_link"},
		ExpiresAt:           now.Add(ApprovalIntentTTL),
		CreatedAt:           now,
		UpdatedAt:           now,
	}

	saved, created, err := s.store.CreateOrGetApprovalIntent(ctx, intent)
	if err != nil {
		return nil, "", err
	}
	if created {
		channels := s.dispatchApprovalAlert(ctx, saved)
		saved.DeliveryChannels = channels
		_ = s.store.UpdateApprovalIntentChannels(ctx, saved.ID, channels)
	}
	return s.formatIntentToolResponse(saved)
}

// ---------- Tool: request_transaction_signature ----------

type requestTxSigArgs struct {
	Title          string                  `json:"title"`
	Summary        string                  `json:"summary"`
	Instructions   []SerializedInstruction `json:"instructions"`
	LookupTables   []string                `json:"lookup_tables,omitempty"`
	IdempotencyKey string                  `json:"idempotency_key"`
}

func (s *Service) handleToolRequestTransactionSignature(ctx context.Context, ac AuthContext, rawArgs json.RawMessage) (any, string, error) {
	if !ac.Grant.HasScope(ScopeWeb3Sign) {
		return nil, "", fmt.Errorf("insufficient scope: web3:sign required")
	}
	var args requestTxSigArgs
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, "", fmt.Errorf("invalid request_transaction_signature arguments: %w", err)
	}
	idemp := strings.TrimSpace(args.IdempotencyKey)
	if idemp == "" {
		return nil, "", fmt.Errorf("idempotency_key is required")
	}
	if existing, found := s.findIntentByIdempotency(ctx, ac.Grant.ID, ac.WalletAddress, idemp); found {
		return s.formatIntentToolResponse(existing)
	}

	inner, err := DeserializeInstructions(args.Instructions)
	if err != nil {
		return nil, "", err
	}

	filterRes, simReport, err := s.filterAndSimulateVault0(ctx, ac, "request_transaction_signature", inner, []txguard.BalanceDelta{})
	if err != nil {
		return nil, "", err
	}

	title := strings.TrimSpace(args.Title)
	if title == "" {
		title = "Custom Vault 0 Solana transaction"
	}
	if len(title) > 100 {
		title = title[:100]
	}
	note := strings.TrimSpace(args.Summary)
	if note == "" {
		note = "Assistant submitted custom Vault 0 instructions for review."
	}
	if len(note) > 400 {
		note = note[:400]
	}

	now := s.nowUTC()
	intent := ApprovalIntent{
		ID:                  uuid.NewString(),
		GrantID:             ac.Grant.ID,
		WalletAddress:       ac.WalletAddress,
		SettingsPDA:         ac.SettingsPDA,
		Assistant:           ac.Grant.Assistant,
		AgentName:           ac.Grant.Name,
		IdempotencyKey:      idemp,
		Kind:                "custom_tx",
		Status:              "awaiting_user_approval",
		ActionTitle:         title,
		AISummaryNote:       note,
		Metadata: IntentMetadata{
			TargetChain:       "solana",
			FeeLabel:          "Sponsored by Loyal (~$0.00)",
			LookupTables:      args.LookupTables,
			InnerInstructions: SerializeInstructions(inner),
			VaultSource:       "Cash (Vault 0)",
		},
		WrappedTxBase64:     simReport.WrappedTxB64,
		SimDiff:             simReport.Deltas,
		VerifiedPrograms:    filterRes.Programs,
		AllProgramsVerified: filterRes.AllProgramsVerified,
		DeliveryChannels:    []string{"chat_link"},
		ExpiresAt:           now.Add(ApprovalIntentTTL),
		CreatedAt:           now,
		UpdatedAt:           now,
	}

	saved, created, err := s.store.CreateOrGetApprovalIntent(ctx, intent)
	if err != nil {
		return nil, "", err
	}
	if created {
		channels := s.dispatchApprovalAlert(ctx, saved)
		saved.DeliveryChannels = channels
		_ = s.store.UpdateApprovalIntentChannels(ctx, saved.ID, channels)
	}
	return s.formatIntentToolResponse(saved)
}

func (s *Service) findIntentByIdempotency(ctx context.Context, grantID, wallet, idemp string) (ApprovalIntent, bool) {
	list, err := s.store.ListApprovalIntentsByWallet(ctx, wallet, "", 50)
	if err != nil {
		return ApprovalIntent{}, false
	}
	for _, it := range list {
		if it.GrantID == grantID && it.IdempotencyKey == idemp {
			return it, true
		}
	}
	return ApprovalIntent{}, false
}

func (s *Service) dispatchApprovalAlert(ctx context.Context, intent ApprovalIntent) []string {
	if s.cfg.Alerts == nil {
		return []string{"chat_link"}
	}
	return s.cfg.Alerts.SendApprovalAlert(ctx, buildApprovalAlertPayload(s.appOrigin(), intent))
}

func (s *Service) formatIntentToolResponse(intent ApprovalIntent) (any, string, error) {
	approvalURL := s.appOrigin() + "/app/agent-approve/" + intent.ID
	resp := map[string]any{
		"request_id":            intent.ID,
		"status":                intent.Status,
		"kind":                  intent.Kind,
		"action_title":          intent.ActionTitle,
		"approval_url":          approvalURL,
		"expires_at":            intent.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z"),
		"balance_deltas":        intent.SimDiff,
		"programs":              intent.VerifiedPrograms,
		"all_programs_verified": intent.AllProgramsVerified,
		"delivery_channels":     intent.DeliveryChannels,
	}
	if intent.TxSignature != nil {
		resp["tx_signature"] = *intent.TxSignature
	}
	summary := fmt.Sprintf("Approval request created (%s). Share this clickable Loyal approval link with the user: %s (expires %s). Poll with get_request_status(request_id=%q).",
		intent.ActionTitle, approvalURL, intent.ExpiresAt.UTC().Format("15:04:05 UTC"), intent.ID)
	return resp, summary, nil
}

// ---------- Human Approval Screen Service Methods (called by loyal-web) ----------

func (s *Service) ListIntentsForUser(ctx context.Context, wallet, statusFilter string) ([]ApprovalIntent, error) {
	list, err := s.store.ListApprovalIntentsByWallet(ctx, wallet, statusFilter, 25)
	if err != nil {
		return nil, err
	}
	now := s.nowUTC()
	for i := range list {
		if list[i].Status == "awaiting_user_approval" && !now.Before(list[i].ExpiresAt) {
			list[i].Status = "expired"
		}
	}
	if list == nil {
		list = []ApprovalIntent{}
	}
	return list, nil
}

// InspectIntentForUser loads an approval intent strictly scoped to the
// authenticated user's wallet (zero auth in URL), marks expired intents, and
// runs a fresh Loyal RPC re-simulation when pending to detect balance drift.
func (s *Service) InspectIntentForUser(ctx context.Context, wallet, intentID string) (ApprovalIntent, error) {
	intent, err := s.store.GetApprovalIntent(ctx, strings.TrimSpace(intentID))
	if err != nil {
		return ApprovalIntent{}, err
	}
	if intent.WalletAddress != wallet {
		return ApprovalIntent{}, ErrNotFound
	}
	now := s.nowUTC()
	if intent.Status == "awaiting_user_approval" && !now.Before(intent.ExpiresAt) {
		updated, uErr := s.store.UpdateApprovalIntentStatus(ctx, wallet, intent.ID, "expired", nil, nil, now)
		if uErr == nil {
			intent = updated
		} else {
			intent.Status = "expired"
		}
		return intent, nil
	}

	// Fresh re-simulation on open when RPC is configured and inner instructions are present
	if intent.Status == "awaiting_user_approval" && s.cfg.RPC != nil && len(intent.Metadata.InnerInstructions) > 0 {
		if inner, dErr := DeserializeInstructions(intent.Metadata.InnerInstructions); dErr == nil {
			if settings, v0, _, _, vErr := s.vaultAddresses(intent.SettingsPDA); vErr == nil {
				if userSigner, wErr := solana.PublicKeyFromBase58(intent.WalletAddress); wErr == nil {
					feePayer := s.cfg.FeePayer
					if feePayer.IsZero() {
						feePayer = userSigner
					}
					if sim, sErr := txguard.SimulateVault0(ctx, s.cfg.RPC, txguard.WrapInput{
						SettingsPDA: settings,
						UserSigner:  userSigner,
						FeePayer:    feePayer,
						Vault0:      v0,
						Inner:       inner,
					}); sErr == nil {
						drifted := txguard.HasSimulationDrifted(intent.SimDiff, sim.Deltas, 50)
						if updated, uErr := s.store.UpdateApprovalIntentSimulation(ctx, intent.ID, sim.Deltas, drifted, sim.WrappedTxB64, now); uErr == nil {
							intent = updated
						}
					}
				}
			}
		}
	}
	return intent, nil
}

func (s *Service) RejectIntentForUser(ctx context.Context, wallet, intentID string) (ApprovalIntent, error) {
	now := s.nowUTC()
	intent, err := s.store.GetApprovalIntent(ctx, strings.TrimSpace(intentID))
	if err != nil || intent.WalletAddress != wallet {
		return ApprovalIntent{}, ErrNotFound
	}
	if intent.Status != "awaiting_user_approval" {
		return ApprovalIntent{}, ErrAlreadyConsumed
	}
	updated, err := s.store.UpdateApprovalIntentStatus(ctx, wallet, intent.ID, "rejected", nil, nil, now)
	if err != nil {
		return ApprovalIntent{}, err
	}
	gid := updated.GrantID
	_ = s.store.AppendAuditEvent(ctx, AuditEvent{
		GrantID:       &gid,
		WalletAddress: wallet,
		Assistant:     updated.Assistant,
		EventKind:     "approval_rejected",
		Outcome:       "rejected",
		Detail:        map[string]any{"intent_id": updated.ID, "kind": updated.Kind},
	})
	return updated, nil
}

func (s *Service) RecordSignedIntentForUser(ctx context.Context, wallet, intentID, txSignature string) (ApprovalIntent, error) {
	sig := strings.TrimSpace(txSignature)
	if sig == "" {
		return ApprovalIntent{}, ErrInvalidClient
	}
	now := s.nowUTC()
	intent, err := s.store.GetApprovalIntent(ctx, strings.TrimSpace(intentID))
	if err != nil || intent.WalletAddress != wallet {
		return ApprovalIntent{}, ErrNotFound
	}
	if !now.Before(intent.ExpiresAt) {
		_, _ = s.store.UpdateApprovalIntentStatus(ctx, wallet, intent.ID, "expired", nil, nil, now)
		return ApprovalIntent{}, ErrExpired
	}
	if intent.Status != "awaiting_user_approval" {
		return ApprovalIntent{}, ErrAlreadyConsumed
	}
	nextStatus := "completed"
	if intent.Kind == "bridge" {
		nextStatus = "submitted"
	}
	updated, err := s.store.UpdateApprovalIntentStatus(ctx, wallet, intent.ID, nextStatus, &sig, nil, now)
	if err != nil {
		return ApprovalIntent{}, err
	}
	gid := updated.GrantID
	_ = s.store.AppendAuditEvent(ctx, AuditEvent{
		GrantID:       &gid,
		WalletAddress: wallet,
		Assistant:     updated.Assistant,
		EventKind:     "approval_signed",
		Outcome:       "ok",
		Detail:        map[string]any{"intent_id": updated.ID, "kind": updated.Kind, "tx_signature": sig},
	})
	if s.cfg.Alerts != nil {
		_ = s.cfg.Alerts.SendActionReceipt(ctx, buildReceiptAlertPayload(s.appOrigin(), updated))
	}
	return updated, nil
}

// lookupRequestStatus checks approval intents (and live Relay status for
// submitted bridges) before falling back to Earn MAX claim lookup.
func (s *Service) lookupRequestStatus(ctx context.Context, wallet, settingsPDA, requestID string) (RequestStatusView, error) {
	intent, err := s.store.GetApprovalIntent(ctx, requestID)
	if err == nil && intent.WalletAddress == wallet {
		now := s.nowUTC()
		status := intent.Status
		if status == "awaiting_user_approval" && !now.Before(intent.ExpiresAt) {
			status = "expired"
		}
		detail := map[string]any{
			"action_title":          intent.ActionTitle,
			"approval_url":          s.appOrigin() + "/app/agent-approve/" + intent.ID,
			"simulation_drifted":    intent.SimulationDrifted,
			"all_programs_verified": intent.AllProgramsVerified,
			"delivery_channels":     intent.DeliveryChannels,
			"expires_at":            intent.ExpiresAt.UTC().Format("2006-01-02T15:04:05Z"),
		}
		if intent.TxSignature != nil {
			detail["tx_signature"] = *intent.TxSignature
		}
		if intent.Kind == "bridge" && intent.Metadata.RelayRequestID != "" && status == "submitted" && s.cfg.Bridge != nil {
			if st, bErr := s.cfg.Bridge.Status(ctx, intent.Metadata.RelayRequestID); bErr == nil {
				detail["bridge_state"] = st.State
				detail["bridge_tx_hashes"] = st.TxHashes
				if st.State == "success" {
					status = "completed"
				} else if st.State == "failure" || st.State == "refund" {
					status = "failed"
					detail["failure_reason"] = st.FailReason
				}
			}
		}
		return RequestStatusView{
			RequestID: intent.ID,
			Kind:      intent.Kind,
			Status:    status,
			Found:     true,
			Detail:    detail,
			CheckedAt: now.UTC().Format("2006-01-02T15:04:05Z"),
		}, nil
	}
	if mv, mErr := s.store.GetInternalMove(ctx, requestID); mErr == nil && mv.WalletAddress == wallet {
		detail := map[string]any{
			"action":          mv.Action,
			"from_vault":      mv.FromVault,
			"to_vault":        mv.ToVault,
			"amount_usdc":     txguard.FormatRawAmount(mv.AmountRaw, 6),
			"entry_fee_bps":   mv.EntryFeeBps,
			"break_even_days": mv.BreakEvenDays,
		}
		if mv.TxSignature != nil {
			detail["tx_signature"] = *mv.TxSignature
		}
		if mv.HandoffTxSignature != nil {
			detail["handoff_tx_signature"] = *mv.HandoffTxSignature
		}
		return RequestStatusView{
			RequestID: mv.ID,
			Kind:      "internal_move",
			Status:    mv.Status,
			Found:     true,
			Detail:    detail,
			CheckedAt: s.nowUTC().Format("2006-01-02T15:04:05Z"),
		}, nil
	}
	if res, rErr := s.store.GetSpendingReservation(ctx, requestID); rErr == nil && res.WalletAddress == wallet {
		status := res.Status
		if status == "confirmed" {
			status = "completed"
		}
		detail := map[string]any{
			"autonomous":  true,
			"policy_kind": res.PolicyKind,
			"policy_pda":  res.PolicyPDA,
			"destination": res.Destination,
			"chain":       res.Chain,
			"amount_usdc": txguard.FormatRawAmount(res.AmountRaw, 6),
		}
		if res.TxSignature != nil {
			detail["tx_signature"] = *res.TxSignature
		}
		return RequestStatusView{
			RequestID: res.ID,
			Kind:      "withdraw",
			Status:    status,
			Found:     true,
			Detail:    detail,
			CheckedAt: s.nowUTC().Format("2006-01-02T15:04:05Z"),
		}, nil
	}
	return s.portfolio.RequestStatus(ctx, wallet, settingsPDA, requestID)
}
