package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/db"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/engine"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/r2"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/telegram"
	"github.com/loyal-labs/loyal-yield-routing/go/workers/internal/webserve"
)

var webhookSecretFormat = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func r2Config() (*r2.Config, error) {
	id, err := engine.OptionalCredential("R2_ACCESS_KEY_ID")
	if err != nil {
		return nil, err
	}
	secret, err := engine.OptionalCredential("R2_SECRET_ACCESS_KEY")
	if err != nil {
		return nil, err
	}
	bucket, endpoint, cdnBase := os.Getenv("LOYAL_TELEGRAM_R2_BUCKET"), os.Getenv("LOYAL_TELEGRAM_R2_ENDPOINT"), os.Getenv("LOYAL_TELEGRAM_CDN_BASE_URL")
	if id == "" || secret == "" || bucket == "" || endpoint == "" || cdnBase == "" {
		return nil, nil
	}
	cfg, err := r2.New(id, secret, bucket, endpoint, cdnBase, os.Getenv("LOYAL_TELEGRAM_R2_PREFIX"))
	if err != nil {
		return nil, fmt.Errorf("LOYAL_TELEGRAM_R2_*: %w", err)
	}
	return cfg, nil
}

func publicBase() (*url.URL, error) {
	raw := os.Getenv("LOYAL_TELEGRAM_PUBLIC_URL")
	if raw == "" {
		return nil, nil
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, errors.New("LOYAL_TELEGRAM_PUBLIC_URL: want an absolute URL")
	}
	return parsed, nil
}

func summaryConfig() (telegram.SummaryConfig, error) {
	cfg := telegram.SummaryConfig{
		Model:       envOr("AX_SUMMARY_MODEL_DEFAULT", envOr("SUMMARY_AX_MODEL", "z-ai/glm-4.7")),
		MaxAttempts: 3,
	}
	var err error
	if raw := os.Getenv("AX_SUMMARY_MAX_ATTEMPTS"); raw != "" {
		if cfg.MaxAttempts, err = strconv.Atoi(raw); err != nil || cfg.MaxAttempts < 1 {
			return cfg, errors.New("AX_SUMMARY_MAX_ATTEMPTS: want a positive integer")
		}
	}
	from, to := os.Getenv("TELEGRAM_SUMMARY_PEER_OVERRIDE_FROM"), os.Getenv("TELEGRAM_SUMMARY_PEER_OVERRIDE_TO")
	if (from == "") != (to == "") {
		return cfg, errors.New("TELEGRAM_SUMMARY_PEER_OVERRIDE_FROM and _TO: set both or neither")
	}
	if from != "" {
		a, errA := strconv.ParseInt(from, 10, 64)
		b, errB := strconv.ParseInt(to, 10, 64)
		if errA != nil || errB != nil {
			return cfg, errors.New("TELEGRAM_SUMMARY_PEER_OVERRIDE_FROM and _TO: want chat ids")
		}
		cfg.PeerOverride = &[2]int64{a, b}
	}
	return cfg, nil
}

func run(ctx context.Context, once bool) error {
	address := envOr("LOYAL_TELEGRAM_ADDRESS", "127.0.0.1:10083")
	apiBase := envOr("LOYAL_TELEGRAM_BOT_API", "https://api.telegram.org")
	redpillBase := envOr("LOYAL_TELEGRAM_REDPILL_API", "https://api.redpill.ai/v1")
	jupiterSearch := os.Getenv("LOYAL_TELEGRAM_JUPITER_SEARCH")
	dsn, err := engine.Credential("TELEGRAM_APP_DATABASE_URL")
	if err != nil {
		return err
	}
	token, err := engine.Credential("TELEGRAM_BOT_TOKEN")
	if err != nil {
		return err
	}
	secret, err := engine.Credential("TELEGRAM_WEBHOOK_SECRET")
	if err != nil {
		return err
	}
	if !webhookSecretFormat.MatchString(secret) {
		return errors.New("TELEGRAM_WEBHOOK_SECRET: want 1-256 characters of A-Z, a-z, 0-9, _ and -")
	}
	redpillKey, err := engine.Credential("REDPILL_AI_API_KEY")
	if err != nil {
		return err
	}
	messageCipher, err := loadMessageCipher()
	if err != nil {
		return err
	}
	uploadToken, err := engine.OptionalCredential("LIBRARY_UPLOAD_TOKEN")
	if err != nil {
		return err
	}
	storage, err := r2Config()
	if err != nil {
		return err
	}
	base, err := publicBase()
	if err != nil {
		return err
	}
	summaries, err := summaryConfig()
	if err != nil {
		return err
	}
	pool, err := db.OpenLazy(ctx, dsn, 8)
	if err != nil {
		return fmt.Errorf("TELEGRAM_APP_DATABASE_URL: %w", err)
	}
	defer pool.Close()

	api := telegram.NewBotAPI(apiBase, token)
	meCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	me, err := api.GetMe(meCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("getMe: %w", err)
	}
	bot := telegram.New(telegram.Config{
		DB: pool, API: api, BotUsername: me.Username, WebhookSecret: secret,
		BotID: me.ID, R2: storage, LibraryUploadToken: uploadToken, PublicBase: base,
		JupiterSearch: jupiterSearch, Summaries: summaries,
		Redpill: telegram.NewRedpill(redpillBase, redpillKey), Cipher: messageCipher,
	})
	if once {
		report, err := bot.RunSummaries(ctx, time.Now())
		if err != nil {
			return err
		}
		if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
			return err
		}
		if len(report.Errors) > 0 {
			return fmt.Errorf("summaries: %d errors", len(report.Errors))
		}
		return nil
	}
	defer bot.DrainDirectChats()

	server := &http.Server{
		Addr:              address,
		Handler:           bot.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	cleanupCtx, stopCleanup := context.WithCancel(ctx)
	var cleanup sync.WaitGroup
	cleanup.Go(func() { bot.RunHelperCleanup(cleanupCtx) })
	if os.Getenv("LOYAL_TELEGRAM_SUMMARIES") == "on" {
		cleanup.Go(func() { bot.RunDailySummaries(cleanupCtx) })
	} else {
		slog.Warn("daily summaries off", "reason", "LOYAL_TELEGRAM_SUMMARIES is not on")
	}
	defer func() {
		stopCleanup()
		cleanup.Wait()
	}()

	failed := make(chan error, 1)
	go func() { failed <- server.ListenAndServe() }()
	slog.Info("loyal-telegram listening", "address", address, "bot", me.Username, "release", webserve.Release())
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	shutdown, cancelShutdown := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancelShutdown()
	if err := server.Shutdown(shutdown); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-failed; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

type cliUsageError struct{ err error }

func (e *cliUsageError) Error() string { return e.err.Error() }
func (e *cliUsageError) Unwrap() error { return e.err }

func loadMessageCipher() (*telegram.MessageCipher, error) {
	encryptionKey, err := engine.Credential("MESSAGE_ENCRYPTION_KEY")
	if err != nil {
		return nil, err
	}
	prevEncryptionKey, err := engine.OptionalCredential("MESSAGE_ENCRYPTION_KEY_PREV")
	if err != nil {
		return nil, err
	}
	if prevEncryptionKey != "" {
		return telegram.NewMessageCipherWithFallbacks(encryptionKey, prevEncryptionKey)
	}
	return telegram.NewMessageCipherWithFallbacks(encryptionKey)
}

func parseReencryptFlags(args []string, errOut io.Writer) (batchSize int, dryRun bool, err error) {
	flags := flag.NewFlagSet("reencrypt-messages", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	batch := flags.Int("batch-size", 500, "number of bot_messages rows per keyset batch")
	dry := flags.Bool("dry-run", false, "scan and report without updating bot_messages")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) && errOut != nil {
			flags.SetOutput(errOut)
			flags.Usage()
		}
		return 0, false, &cliUsageError{err: err}
	}
	if flags.NArg() != 0 {
		return 0, false, &cliUsageError{err: errors.New("reencrypt-messages: unexpected positional arguments")}
	}
	if *batch <= 0 {
		return 0, false, &cliUsageError{err: fmt.Errorf("reencrypt-messages: --batch-size must be positive, got %d", *batch)}
	}
	return *batch, *dry, nil
}

func emitReencryptReport(out io.Writer, report telegram.ReencryptReport, runErr error) error {
	if runErr == nil || errors.Is(runErr, telegram.ErrUndecryptableMessages) {
		if writeErr := json.NewEncoder(out).Encode(report); writeErr != nil {
			if runErr != nil {
				return runErr
			}
			return writeErr
		}
	}
	return runErr
}

func runReencrypt(ctx context.Context, args []string, out io.Writer) error {
	batchSize, dryRun, err := parseReencryptFlags(args, os.Stderr)
	if err != nil {
		return err
	}
	dsn, err := engine.Credential("TELEGRAM_APP_DATABASE_URL")
	if err != nil {
		return err
	}
	messageCipher, err := loadMessageCipher()
	if err != nil {
		return err
	}
	pool, err := db.Open(ctx, dsn, 2)
	if err != nil {
		return fmt.Errorf("TELEGRAM_APP_DATABASE_URL: %w", err)
	}
	defer pool.Close()

	report, runErr := telegram.ReencryptBotMessages(ctx, pool, messageCipher, batchSize, dryRun)
	return emitReencryptReport(out, report, runErr)
}

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) > 1 && os.Args[1] == "reencrypt-messages" {
		slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
		if err := runReencrypt(ctx, os.Args[2:], os.Stdout); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				os.Exit(2)
			}
			var usageErr *cliUsageError
			if errors.As(err, &usageErr) {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				os.Exit(2)
			}
			slog.Error("loyal-telegram reencrypt-messages stopped", "error", err)
			os.Exit(1)
		}
		return
	}
	once := len(os.Args) == 2 && os.Args[1] == "summaries-once"
	if len(os.Args) != 1 && !once {
		fmt.Fprintln(os.Stderr, "usage: loyal-telegram [summaries-once | reencrypt-messages [--batch-size 500] [--dry-run]]")
		os.Exit(2)
	}
	if err := run(ctx, once); err != nil {
		slog.Error("loyal-telegram stopped", "error", err)
		os.Exit(1)
	}
}
