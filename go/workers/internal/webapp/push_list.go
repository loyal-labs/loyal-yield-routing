package webapp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/solana-foundation/solana-go/v2"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/earnprep"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/squads"
)

// PushList is one private file: a message about a policy update and the wallets
// that get it. The text and the wallets live only in the file, never in this
// repository.
type PushList struct {
	Campaign string `json:"campaign"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	Route    string `json:"route"`
	// MinVaultRaw is the idle USDC an owner's vault must still hold.
	MinVaultRaw int64 `json:"minVaultRaw"`
	// LabelledDevices sends to the phones the app labelled with the wallet in
	// OneSignal instead of the registered ones. The label is not proof, so the
	// text must be safe for a stranger to read.
	LabelledDevices bool             `json:"labelledDevices,omitempty"`
	Wallets         []PushListWallet `json:"wallets"`
}

type PushListWallet struct {
	Wallet   string `json:"wallet"`
	Settings string `json:"settings"`

	account EarnAccount
}

// ParsePushList refuses a list with anything unclear in it, before any wallet is touched.
func ParsePushList(raw []byte, cluster LoyalCluster) (PushList, error) {
	var list PushList
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&list); err != nil {
		return PushList{}, fmt.Errorf("push list: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return PushList{}, errors.New("push list: more than one JSON value")
	}
	if list.Campaign == "" || list.Title == "" || list.Body == "" || list.Route == "" || list.MinVaultRaw <= 0 || len(list.Wallets) == 0 {
		return PushList{}, errors.New("push list: campaign, title, body, route, minVaultRaw and wallets are required")
	}
	seen := map[string]bool{}
	for i := range list.Wallets {
		entry := &list.Wallets[i]
		wallet, walletErr := solana.PublicKeyFromBase58(entry.Wallet)
		settings, settingsErr := solana.PublicKeyFromBase58(entry.Settings)
		if walletErr != nil || settingsErr != nil {
			return PushList{}, fmt.Errorf("push list: entry %d has an invalid address", i+1)
		}
		if seen[entry.Wallet] {
			return PushList{}, fmt.Errorf("push list: entry %d repeats a wallet", i+1)
		}
		seen[entry.Wallet] = true
		vault, _, err := squads.SmartAccountAddress(settings, earnprep.EarnVaultIndex)
		if err != nil {
			return PushList{}, fmt.Errorf("push list: entry %d: %w", i+1, err)
		}
		entry.account = EarnAccount{Principal: Principal{Wallet: wallet, Settings: settings, SmartAccount: vault}, Vault: vault, Cluster: cluster}
	}
	return list, nil
}

const (
	pushListSent      = "sent"
	pushListWouldSend = "would_send"
	// pushListNoDevice leaves the wallet unclaimed, so a later run can still message it.
	pushListNoDevice    = "no_device"
	pushListAlreadySent = "already_sent"
	// The chain no longer matches what the message says.
	pushListUpdated     = "already_updated"
	pushListVaultLow    = "vault_below_minimum"
	pushListCheckFailed = "check_failed"
	// The provider answered and accepted no device.
	pushListUndelivered = "undelivered"
	// The send failed or its result is unknown. The claim stays, so it is never repeated.
	pushListFailed = "failed"
)

type PushListOutcome struct {
	Wallet string `json:"wallet"`
	Status string `json:"status"`
	// NotificationID is OneSignal's; Expo sends have none.
	NotificationID string `json:"notificationId,omitempty"`
}

type PushListSummary struct {
	Campaign string            `json:"campaign"`
	DryRun   bool              `json:"dryRun"`
	Counts   map[string]int    `json:"counts"`
	NotRun   int               `json:"notRun"`
	Outcomes []PushListOutcome `json:"outcomes"`
}

// PushList messages each wallet at most once per campaign, after checking on
// chain that the message is still true. limit bounds the sends of one run; 0
// means all. A dry run makes the same checks, and claims and sends nothing. The
// first failed send ends the run: a rerun goes on with the wallets not claimed.
func (c Crons) PushList(ctx context.Context, list PushList, limit int, dryRun bool) (PushListSummary, error) {
	summary := PushListSummary{Campaign: list.Campaign, DryRun: dryRun, Counts: map[string]int{}, NotRun: len(list.Wallets), Outcomes: []PushListOutcome{}}
	if c.h.CampaignPush == nil || c.h.YieldDB == nil || c.h.Chain == nil {
		return summary, errors.New("push-list needs the wallet push sender, the Yield database and a Solana RPC")
	}
	if missing, err := MissingGrants(ctx, c.h.YieldDB, pushCampaignYieldGrants); err != nil {
		return summary, err
	} else if len(missing) != 0 {
		return summary, fmt.Errorf("push-list grants missing: %v", missing)
	}
	task := func(ctx context.Context) error {
		sends := 0
		for _, entry := range list.Wallets {
			if err := ctx.Err(); err != nil {
				return err
			}
			if limit > 0 && sends == limit {
				return nil
			}
			outcome, err := c.pushListEntry(ctx, list, entry, dryRun)
			if outcome.Status != "" {
				summary.Outcomes = append(summary.Outcomes, outcome)
				summary.Counts[outcome.Status]++
				summary.NotRun--
			}
			if err != nil {
				return err
			}
			if outcome.Status == pushListSent || outcome.Status == pushListWouldSend || outcome.Status == pushListUndelivered {
				sends++
			}
		}
		return nil
	}
	if dryRun {
		err := task(ctx)
		return summary, err
	}
	acquired, err := withRunLock(ctx, c.h.appDB, "push-list", task)
	if err == nil && !acquired {
		err = errCronRunning
	}
	return summary, err
}

// pushListEntry returns an error only when the run must stop.
func (c Crons) pushListEntry(ctx context.Context, list PushList, entry PushListWallet, dryRun bool) (PushListOutcome, error) {
	outcome := PushListOutcome{Wallet: entry.Wallet}
	finish := func(status string, err error) (PushListOutcome, error) {
		outcome.Status = status
		return outcome, err
	}
	var claimed bool
	if err := c.h.YieldDB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM loyal_yield.push_campaign_sends WHERE wallet_address = $1 AND campaign = $2)`,
		entry.Wallet, list.Campaign).Scan(&claimed); err != nil {
		return finish("", fmt.Errorf("read push claims: %w", err))
	}
	if claimed {
		return finish(pushListAlreadySent, nil)
	}
	var labelled []string
	var reachable bool
	var err error
	if list.LabelledDevices {
		if labelled, err = c.h.CampaignPush.labelledDevices(ctx, entry.Wallet); err != nil {
			return finish(pushListCheckFailed, nil)
		}
		reachable = len(labelled) > 0
	} else if reachable, err = c.h.CampaignPush.registered(ctx, entry.Wallet); err != nil {
		return finish("", err)
	}
	if !reachable {
		return finish(pushListNoDevice, nil)
	}
	if status := c.pushListStillTrue(ctx, entry.account, list.MinVaultRaw); status != "" {
		return finish(status, nil)
	}
	if dryRun {
		return finish(pushListWouldSend, nil)
	}
	if claimed, err = claimPushCampaignSend(ctx, c.h.YieldDB, entry.Wallet, list.Campaign, nil); err != nil {
		return finish("", fmt.Errorf("claim push: %w", err))
	} else if !claimed {
		return finish(pushListAlreadySent, nil)
	}
	sendCtx, cancel := context.WithTimeout(ctx, autodepositPushSendTimeout)
	defer cancel()
	message := autodepositWalletPush{
		Title: list.Title, Body: list.Body, Route: list.Route,
		IdempotencyName: "list:" + list.Campaign + ":" + entry.Wallet,
	}
	var sent bool
	if list.LabelledDevices {
		outcome.NotificationID, sent, err = c.h.CampaignPush.deliverOneSignal(sendCtx, labelled, message, nil)
	} else {
		outcome.NotificationID, sent, err = c.h.CampaignPush.deliver(sendCtx, entry.Wallet, message, nil)
	}
	switch {
	case sent:
		// Expo can accept one device and refuse another; the wallet has its message.
		return finish(pushListSent, nil)
	case err != nil:
		return finish(pushListFailed, fmt.Errorf("push send: %w", err))
	default:
		return finish(pushListUndelivered, nil)
	}
}

// pushListStillTrue returns why the wallet must not get the message, or "".
func (c Crons) pushListStillTrue(ctx context.Context, account EarnAccount, minVaultRaw int64) string {
	state, err := c.h.resolveEarnPolicyRotationState(ctx, account)
	if err != nil || !slices.ContainsFunc(state.settings.Signers, func(signer squads.Signer) bool { return signer.Key == account.Wallet }) {
		return pushListCheckFailed
	}
	if len(state.retired) == 0 {
		return pushListUpdated
	}
	idle, err := c.h.idleVault(ctx, account)
	if err != nil {
		return pushListCheckFailed
	}
	if usdc := idle.usdc(account); usdc == nil || usdc.AmountRaw < minVaultRaw {
		return pushListVaultLow
	}
	return ""
}
