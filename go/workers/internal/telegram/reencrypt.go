package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// MessageDB captures the pgxpool.Pool methods needed to scan and CAS-update bot_messages.
type MessageDB interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// ReencryptReport summarizes an offline bot_messages key-rotation pass.
type ReencryptReport struct {
	Scanned           int `json:"scanned"`
	AlreadyPrimary    int `json:"already_primary"`
	Reencrypted       int `json:"reencrypted"`
	SkippedConflict   int `json:"skipped_conflict"`
	Failed            int `json:"failed"`
	RemainingFallback int `json:"remaining_fallback"`
}

type messageCursor struct {
	createdAt time.Time
	id        string
	valid     bool
}

type storedBotMessage struct {
	id        string
	createdAt time.Time
	raw       []byte
}

// ReencryptBotMessages scans public.bot_messages in (created_at, id) keyset order,
// leaves rows already readable by the primary key untouched, and re-seals fallback
// rows under a compare-and-swap predicate while preserving extra JSONB fields.
func ReencryptBotMessages(ctx context.Context, db MessageDB, cipher *MessageCipher, batchSize int, dryRun bool) (ReencryptReport, error) {
	var report ReencryptReport
	if db == nil {
		return report, errors.New("db is required")
	}
	if cipher == nil {
		return report, errors.New("cipher is required")
	}
	if batchSize <= 0 {
		return report, fmt.Errorf("batchSize must be positive, got %d", batchSize)
	}

	var cursor messageCursor
	for {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		batch, err := fetchMessageBatch(ctx, db, cursor, batchSize)
		if err != nil {
			return report, err
		}
		if len(batch) == 0 {
			break
		}
		for _, row := range batch {
			report.Scanned++
			if err := processMessageRow(ctx, db, cipher, row, dryRun, &report); err != nil {
				return report, err
			}
		}
		last := batch[len(batch)-1]
		cursor = messageCursor{createdAt: last.createdAt, id: last.id, valid: true}
		if len(batch) < batchSize {
			break
		}
	}

	if report.Failed > 0 {
		return report, fmt.Errorf("reencrypt-messages: %d undecryptable row(s)", report.Failed)
	}
	return report, nil
}

func processMessageRow(ctx context.Context, db MessageDB, cipher *MessageCipher, row storedBotMessage, dryRun bool, report *ReencryptReport) error {
	fields, box, err := parseEncryptedPayload(row.raw)
	if err != nil {
		report.Failed++
		slog.Error("bot message payload invalid", "message_id", row.id, "error", err)
		return nil
	}
	plaintext, status, err := cipher.openWithKeyStatus(box)
	if err != nil {
		report.Failed++
		slog.Error("bot message decryption failed", "message_id", row.id, "error", err)
		return nil
	}
	if status == keyStatusPrimary {
		report.AlreadyPrimary++
		return nil
	}
	if dryRun {
		report.RemainingFallback++
		return nil
	}

	reSealed := cipher.seal(plaintext)
	fields["ciphertext"] = reSealed.Ciphertext
	fields["iv"] = reSealed.IV
	updatedJSON, err := encodeJSONNoEscape(fields)
	if err != nil {
		return fmt.Errorf("marshal bot_messages %s: %w", row.id, err)
	}

	tag, err := db.Exec(ctx, `
		UPDATE public.bot_messages
		SET encrypted_content = $2::jsonb
		WHERE id = $1::uuid AND encrypted_content = $3::jsonb`,
		row.id, string(updatedJSON), string(row.raw))
	if err != nil {
		return fmt.Errorf("update bot_messages %s: %w", row.id, err)
	}
	if tag.RowsAffected() == 1 {
		report.Reencrypted++
		return nil
	}

	report.SkippedConflict++
	return classifyConflictedRow(ctx, db, cipher, row.id, report)
}

func classifyConflictedRow(ctx context.Context, db MessageDB, cipher *MessageCipher, id string, report *ReencryptReport) error {
	var currentRaw []byte
	err := db.QueryRow(ctx, `SELECT encrypted_content FROM public.bot_messages WHERE id = $1::uuid`, id).Scan(&currentRaw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("recheck conflicted bot_messages %s: %w", id, err)
	}
	_, box, err := parseEncryptedPayload(currentRaw)
	if err != nil {
		report.Failed++
		slog.Error("conflicted bot message payload invalid", "message_id", id, "error", err)
		return nil
	}
	_, status, err := cipher.openWithKeyStatus(box)
	if err != nil {
		report.Failed++
		slog.Error("conflicted bot message decryption failed", "message_id", id, "error", err)
		return nil
	}
	if status == keyStatusFallback {
		report.RemainingFallback++
	}
	return nil
}

func fetchMessageBatch(ctx context.Context, db MessageDB, cursor messageCursor, batchSize int) ([]storedBotMessage, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if !cursor.valid {
		rows, err = db.Query(ctx, `
			SELECT id::text, created_at, encrypted_content
			FROM public.bot_messages
			ORDER BY created_at ASC, id ASC
			LIMIT $1`, batchSize)
	} else {
		rows, err = db.Query(ctx, `
			SELECT id::text, created_at, encrypted_content
			FROM public.bot_messages
			WHERE (created_at, id) > ($1, $2::uuid)
			ORDER BY created_at ASC, id ASC
			LIMIT $3`, cursor.createdAt, cursor.id, batchSize)
	}
	if err != nil {
		return nil, fmt.Errorf("scan bot_messages: %w", err)
	}
	defer rows.Close()

	var batch []storedBotMessage
	for rows.Next() {
		var msg storedBotMessage
		var raw []byte
		if err := rows.Scan(&msg.id, &msg.createdAt, &raw); err != nil {
			return nil, fmt.Errorf("scan bot_messages row: %w", err)
		}
		msg.raw = bytes.Clone(raw)
		batch = append(batch, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate bot_messages: %w", err)
	}
	return batch, nil
}

func parseEncryptedPayload(raw []byte) (map[string]any, sealed, error) {
	var fields map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&fields); err != nil || fields == nil {
		if err == nil {
			err = errors.New("encrypted_content must be a JSON object")
		}
		return nil, sealed{}, err
	}
	ct, okCT := fields["ciphertext"].(string)
	iv, okIV := fields["iv"].(string)
	if !okCT || !okIV {
		return nil, sealed{}, errors.New("encrypted_content missing string ciphertext or iv")
	}
	return fields, sealed{Ciphertext: ct, IV: iv}, nil
}

func encodeJSONNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}
