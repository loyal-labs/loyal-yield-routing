package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/backyard"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/chain"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/engine"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/observer/stream"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/programs/jupiter"
)

func runBackyard(ctx context.Context, owner string, facts *engine.Facts, metrics engine.Lane) error {
	vault := os.Getenv("BACKYARD_VAULT")
	if _, err := backyard.RouteKey(vault); err != nil {
		return fmt.Errorf("BACKYARD_VAULT must explicitly select rwa or looping: %w", err)
	}
	cfg, err := backyardRuntimeConfig()
	if err != nil {
		return err
	}
	budget, closeBudget, err := openJupiterBudget(ctx, cfg.DatabaseURL, facts)
	if err != nil {
		return err
	}
	defer closeBudget()
	if err := cfg.Jupiter.SetBudget(budget); err != nil {
		return err
	}
	material, err := engine.Credential("BACKYARD_POLICY_KEYPAIR")
	if err != nil {
		return err
	}
	credentials, err := backyard.ParseCredentials(material)
	if err != nil {
		return err
	}
	selector, err := backyardSelectorMode()
	if err != nil {
		return err
	}
	laserstream := stream.GRPCConnector{Endpoint: strings.TrimSpace(os.Getenv("BACKYARD_LASERSTREAM_ENDPOINT"))}
	if laserstream.Endpoint == "" {
		return errors.New("BACKYARD_LASERSTREAM_ENDPOINT is required")
	}
	if laserstream.APIKey, err = engine.Credential("BACKYARD_HELIUS_API_KEY"); err != nil {
		return err
	}
	database, err := backyard.OpenDatabase(ctx, engine.DirectDSN(cfg.DatabaseURL), vault)
	if err != nil {
		return err
	}
	defer database.Close()
	cluster, err := chain.New(cfg.RPCURL, 15*time.Second)
	if err != nil {
		return err
	}
	view, err := backyard.OpenViewForDelegate(ctx, cluster, laserstream, vault, credentials.DelegatePublicKey())
	if err != nil {
		return err
	}
	lane, err := backyard.NewEngine(backyard.EngineConfig{
		Vault:    vault,
		Database: database, RPC: cluster, View: view, Credentials: credentials, Config: backyard.DefaultConfig(), Owner: owner,
		Out: os.Stdout, Logger: slog.Default(), Facts: facts, Jupiter: cfg.Jupiter,
		Selector: selector,
	})
	if err != nil {
		return err
	}
	return engine.Run(ctx, lane, metrics)
}

func backyardRuntimeConfig() (backyard.RuntimeConfig, error) {
	var cfg backyard.RuntimeConfig
	var err error
	if cfg.DatabaseURL, err = engine.Credential("BACKYARD_DATABASE_URL"); err != nil {
		return cfg, err
	}
	if cfg.RPCURL, err = engine.Credential("BACKYARD_SOLANA_RPC_URL"); err != nil {
		return cfg, err
	}
	cfg.Jupiter = backyardJupiter(optionalCredential("JUPITER_API_KEY"))
	return cfg, cfg.Validate()
}

// backyardJupiter uses the keyed API when a key is configured. The keyless
// lite endpoint allows too few requests for one selector round (about 18
// parallel quote calls; 2026-09-25). Both serve the same swap/v1 API.
func backyardJupiter(key string) *jupiter.Client {
	base, key := jupiter.LiteBase, strings.TrimSpace(key)
	if key != "" {
		base = jupiter.KeyedBase
	}
	client, _ := jupiter.NewClient(base, key, &http.Client{Timeout: 20 * time.Second})
	return client
}

func optionalCredential(name string) string {
	value, err := engine.Credential(name)
	if err != nil {
		return ""
	}
	return value
}

func backyardSelectorMode() (backyard.SelectorMode, error) {
	switch os.Getenv("BACKYARD_RWA_SELECTOR_LIVE") {
	case "", "0":
		return backyard.SelectorOff, nil
	case "1":
		return backyard.SelectorLive, nil
	}
	return "", errors.New("BACKYARD_RWA_SELECTOR_LIVE must be 0 or 1")
}

const backyardUsage = `usage: loyal-engine backyard [in-flight [--vault <vault>] | activate-performance-fee --vault looping --weekly-fee-cap-raw <micro-USDC> [--apply] | resolve-performance-fee-capital --vault looping --signature <tx> --principal-usdc-raw <amount> --effective-lp-raw <supply> --by <operator> --evidence <reference> [--apply] | simulate-step --vault <vault> --lane <lane> --dir up|down --amount-raw <n> | selector-evaluate --vault <vault> [--execute] | clear-hold --vault <vault> --reason "<text>" | exit-lane --vault <vault> --lane <lane> (--by <operator> [--equity-zero] | --clear) | release-control show|set ...]`

func backyardInFlightRoutes(args []string) ([]string, error) {
	if len(args) == 0 {
		return backyard.RouteKeys(), nil
	}
	if len(args) != 2 || args[0] != "--vault" {
		return nil, errors.New(backyardUsage)
	}
	route, err := backyard.RouteKey(args[1])
	if err != nil {
		return nil, err
	}
	return []string{route}, nil
}

func runBackyardOperator(ctx context.Context, args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "resolve-performance-fee-capital" {
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		flags.SetOutput(out)
		vault := flags.String("vault", "", "Looping vault")
		sig := flags.String("signature", "", "held transaction signature")
		principal := flags.Int64("principal-usdc-raw", -1, "outside principal in micro-USDC")
		supply := flags.Int64("effective-lp-raw", 0, "effective LP at the capital event")
		by := flags.String("by", "", "reviewing operator")
		evidence := flags.String("evidence", "", "basis calculation or review reference")
		apply := flags.Bool("apply", false, "record this receipt-specific resolution")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || *vault != "looping" || *sig == "" || *principal < 0 || *supply <= 0 || *by == "" || *evidence == "" {
			return errors.New(backyardUsage)
		}
		endpoint, err := engine.Credential("BACKYARD_SOLANA_RPC_URL")
		if err != nil {
			return err
		}
		dsn, err := engine.Credential("BACKYARD_DATABASE_URL")
		if err != nil {
			return err
		}
		return backyard.ResolvePerformanceFeeCapital(ctx, out, endpoint, dsn, *sig, *principal, *supply, *by, *evidence, *apply)
	}
	if len(args) > 0 && args[0] == "activate-performance-fee" {
		flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
		flags.SetOutput(out)
		vault := flags.String("vault", "", "Looping vault")
		cap := flags.Int64("weekly-fee-cap-raw", 0, "installed weekly cap in micro-USDC")
		apply := flags.Bool("apply", false, "initialize the worker checkpoint in the database")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 || *vault != "looping" || *cap <= 0 {
			return errors.New("usage: activate-performance-fee --vault looping --weekly-fee-cap-raw <micro-USDC> [--apply]")
		}
		endpoint, err := engine.Credential("BACKYARD_SOLANA_RPC_URL")
		if err != nil {
			return err
		}
		var dsn string
		if *apply {
			if dsn, err = engine.Credential("BACKYARD_DATABASE_URL"); err != nil {
				return err
			}
		}
		return backyard.ActivatePerformanceFee(ctx, out, endpoint, dsn, *cap, *apply)
	}
	if len(args) > 0 && args[0] == "in-flight" {
		routes, err := backyardInFlightRoutes(args[1:])
		if err != nil {
			return err
		}
		url, err := engine.Credential("BACKYARD_DATABASE_URL")
		if err != nil {
			return err
		}
		total := 0
		for _, routeKey := range routes {
			count, err := backyard.CountNonterminal(ctx, url, routeKey)
			if err != nil {
				return err
			}
			total += count
		}
		_, err = fmt.Fprintln(out, total)
		return err
	}
	if len(args) > 0 && args[0] == "release-control" {
		return runReleaseControl(ctx, args[1:], out)
	}
	if len(args) > 0 && args[0] == "simulate-step" {
		vault, lane, amount, err := parseSimulateStepFlags(args[1:])
		if err != nil {
			return err
		}
		url, err := engine.Credential("BACKYARD_SOLANA_RPC_URL")
		if err != nil {
			return err
		}
		return backyard.RunSimulateStep(ctx, out, url, backyardJupiter(optionalCredential("JUPITER_API_KEY")), vault, lane, amount)
	}
	cfg, err := backyardRuntimeConfig()
	if err != nil {
		return err
	}
	if len(args) == 0 {
		return errors.New(backyardUsage)
	}
	switch command, rest := args[0], args[1:]; {
	case command == "selector-evaluate" && len(rest) >= 2 && rest[0] == "--vault" && (len(rest) == 2 || len(rest) == 3 && rest[2] == "--execute"):
		return backyard.RunSelectorEvaluate(ctx, out, cfg, rest[1], len(rest) == 3)
	case command == "clear-hold":
		if len(rest) != 4 || rest[0] != "--vault" || rest[2] != "--reason" || rest[3] == "" {
			return errors.New(`usage: loyal-engine backyard clear-hold --vault <vault> --reason "<text>"`)
		}
		routeKey, err := backyard.RouteKey(rest[1])
		if err != nil {
			return err
		}
		result, err := backyard.ClearManualRecoveryHold(ctx, cfg.DatabaseURL, routeKey, rest[3])
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, result)
		return err
	case command == "exit-lane":
		request, err := parseExitLaneFlags(rest)
		if err != nil {
			return err
		}
		result, err := backyard.RunLaneExit(ctx, cfg.DatabaseURL, request)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(out, result)
		return err
	}
	return errors.New(backyardUsage)
}

const simulateStepUsage = `usage: loyal-engine backyard simulate-step --vault <vault> --lane <lane> --dir up|down --amount-raw <n>`

func parseSimulateStepFlags(args []string) (vault, lane string, step backyard.StepAmount, err error) {
	var amount uint64
	var dir backyard.SimulatedStep
	for index := 0; index < len(args); index++ {
		if index+1 >= len(args) {
			return "", "", nil, fmt.Errorf("simulate-step: %s requires a value\n%s", args[index], simulateStepUsage)
		}
		value := args[index+1]
		switch args[index] {
		case "--vault":
			vault = value
		case "--lane":
			lane = value
		case "--dir":
			dir = backyard.SimulatedStep(value)
		case "--amount-raw":
			if amount, err = strconv.ParseUint(value, 10, 64); err != nil {
				return "", "", nil, fmt.Errorf("simulate-step: --amount-raw requires an integer\n%s", simulateStepUsage)
			}
		default:
			return "", "", nil, fmt.Errorf("simulate-step: unexpected argument %q\n%s", args[index], simulateStepUsage)
		}
		index++
	}
	if vault == "" || lane == "" || (dir != backyard.SimulateUp && dir != backyard.SimulateDown) || amount == 0 {
		return "", "", nil, fmt.Errorf("simulate-step: --vault, --lane, --dir up|down and a positive --amount-raw are required\n%s", simulateStepUsage)
	}
	if dir == backyard.SimulateDown {
		return vault, lane, backyard.DownWithdraw{CollateralReceiptRaw: amount}, nil
	}
	return vault, lane, backyard.UpBorrow{DebtRaw: amount}, nil
}

const exitLaneUsage = `usage: loyal-engine backyard exit-lane --vault <vault> --lane <lane> (--by <operator> [--equity-zero] | --clear)`

func parseExitLaneFlags(args []string) (backyard.LaneExitRequest, error) {
	var request backyard.LaneExitRequest
	for index := 0; index < len(args); index++ {
		switch args[index] {
		case "--equity-zero":
			request.EquityZero = true
			continue
		case "--clear":
			request.Clear = true
			continue
		case "--vault", "--lane", "--by":
			if index+1 >= len(args) {
				return request, fmt.Errorf("exit-lane: %s requires a value\n%s", args[index], exitLaneUsage)
			}
			*map[string]*string{"--vault": &request.Vault, "--lane": &request.Lane, "--by": &request.RequestedBy}[args[index]] = args[index+1]
			index++
		default:
			return request, fmt.Errorf("exit-lane: unexpected argument %q\n%s", args[index], exitLaneUsage)
		}
	}
	if request.Vault == "" || request.Lane == "" || request.Clear == (request.RequestedBy != "") || (request.Clear && request.EquityZero) {
		return request, fmt.Errorf("exit-lane: --vault, --lane and either --by or --clear are required\n%s", exitLaneUsage)
	}
	return request, nil
}
