package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakeBotMessageRow struct {
	id               string
	createdAt        time.Time
	encryptedContent []byte
}

type fakeMessageDB struct {
	mu          sync.Mutex
	rows        []fakeBotMessageRow
	updateCalls int
	beforeExec  func(db *fakeMessageDB, id string)
}

func (db *fakeMessageDB) insert(id string, createdAt time.Time, payload any) {
	db.mu.Lock()
	defer db.mu.Unlock()
	raw, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	db.rows = append(db.rows, fakeBotMessageRow{
		id:               id,
		createdAt:        createdAt.UTC(),
		encryptedContent: raw,
	})
}

func (db *fakeMessageDB) get(id string) (fakeBotMessageRow, bool) {
	db.mu.Lock()
	defer db.mu.Unlock()
	for _, r := range db.rows {
		if r.id == id {
			return fakeBotMessageRow{
				id:               r.id,
				createdAt:        r.createdAt,
				encryptedContent: bytes.Clone(r.encryptedContent),
			}, true
		}
	}
	return fakeBotMessageRow{}, false
}

func (db *fakeMessageDB) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	sorted := make([]fakeBotMessageRow, len(db.rows))
	copy(sorted, db.rows)
	sort.Slice(sorted, func(i, j int) bool {
		if !sorted[i].createdAt.Equal(sorted[j].createdAt) {
			return sorted[i].createdAt.Before(sorted[j].createdAt)
		}
		return sorted[i].id < sorted[j].id
	})

	var filtered []fakeBotMessageRow
	var limit int
	if strings.Contains(sql, "WHERE (created_at, id) > ($1, $2::uuid)") {
		afterTime := args[0].(time.Time).UTC()
		afterID := args[1].(string)
		limit = args[2].(int)
		for _, r := range sorted {
			if r.createdAt.After(afterTime) || (r.createdAt.Equal(afterTime) && r.id > afterID) {
				filtered = append(filtered, r)
			}
		}
	} else {
		limit = args[0].(int)
		filtered = sorted
	}
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}
	out := make([]fakeBotMessageRow, len(filtered))
	for i, r := range filtered {
		out[i] = fakeBotMessageRow{
			id:               r.id,
			createdAt:        r.createdAt,
			encryptedContent: bytes.Clone(r.encryptedContent),
		}
	}
	return &fakeRows{rows: out, idx: -1}, nil
}

func (db *fakeMessageDB) QueryRow(_ context.Context, _ string, args ...any) pgx.Row {
	id := args[0].(string)
	row, ok := db.get(id)
	if !ok {
		return fakeSingleRow{err: pgx.ErrNoRows}
	}
	return fakeSingleRow{raw: row.encryptedContent}
}

func (db *fakeMessageDB) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if !strings.Contains(sql, "WHERE id = $1::uuid AND encrypted_content = $3::jsonb") {
		return pgconn.CommandTag{}, fmt.Errorf("unexpected SQL: %s", sql)
	}
	id := args[0].(string)
	newContent := []byte(args[1].(string))
	expectedContent := []byte(args[2].(string))

	if db.beforeExec != nil {
		db.beforeExec(db, id)
	}

	db.mu.Lock()
	defer db.mu.Unlock()
	db.updateCalls++
	for i := range db.rows {
		if db.rows[i].id == id {
			if jsonEqual(db.rows[i].encryptedContent, expectedContent) {
				db.rows[i].encryptedContent = bytes.Clone(newContent)
				return pgconn.NewCommandTag("UPDATE 1"), nil
			}
			return pgconn.NewCommandTag("UPDATE 0"), nil
		}
	}
	return pgconn.NewCommandTag("UPDATE 0"), nil
}

func jsonEqual(a, b []byte) bool {
	var va, vb any
	decA := json.NewDecoder(bytes.NewReader(a))
	decA.UseNumber()
	if err := decA.Decode(&va); err != nil {
		return false
	}
	decB := json.NewDecoder(bytes.NewReader(b))
	decB.UseNumber()
	if err := decB.Decode(&vb); err != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}

type fakeSingleRow struct {
	raw []byte
	err error
}

func (r fakeSingleRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	p := dest[0].(*[]byte)
	*p = bytes.Clone(r.raw)
	return nil
}

type fakeRows struct {
	rows   []fakeBotMessageRow
	idx    int
	closed bool
}

func (r *fakeRows) Close()                                       { r.closed = true }
func (r *fakeRows) Err() error                                   { return nil }
func (r *fakeRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *fakeRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *fakeRows) Values() ([]any, error)                       { return nil, nil }
func (r *fakeRows) RawValues() [][]byte                          { return nil }
func (r *fakeRows) Conn() *pgx.Conn                              { return nil }

func (r *fakeRows) Next() bool {
	if r.closed {
		return false
	}
	r.idx++
	if r.idx >= len(r.rows) {
		r.closed = true
		return false
	}
	return true
}

func (r *fakeRows) Scan(dest ...any) error {
	if r.idx < 0 || r.idx >= len(r.rows) {
		return errors.New("scan out of range")
	}
	cur := r.rows[r.idx]
	*(dest[0].(*string)) = cur.id
	*(dest[1].(*time.Time)) = cur.createdAt
	*(dest[2].(*[]byte)) = bytes.Clone(cur.encryptedContent)
	return nil
}

func sealPayloadMap(c *MessageCipher, msgType string, plaintext string, extra map[string]any) map[string]any {
	box := c.seal([]byte(plaintext))
	out := map[string]any{
		"type":       msgType,
		"ciphertext": box.Ciphertext,
		"iv":         box.IV,
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func TestReencryptBotMessagesIdempotentAndPreservesFields(t *testing.T) {
	oldKey := testKeyBase64(t)
	newKey := testKeyBase64(t)

	oldCipher, err := NewMessageCipher(oldKey)
	if err != nil {
		t.Fatal(err)
	}
	newCipher, err := NewMessageCipher(newKey)
	if err != nil {
		t.Fatal(err)
	}
	dualCipher, err := NewMessageCipherWithFallbacks(newKey, oldKey)
	if err != nil {
		t.Fatal(err)
	}

	db := &fakeMessageDB{}
	baseTime := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	// Two rows share baseTime to exercise (created_at, id) tie-breaker keyset pagination.
	id1 := "00000000-0000-0000-0000-000000000001"
	id2 := "00000000-0000-0000-0000-000000000002"
	id3 := "00000000-0000-0000-0000-000000000003"
	id4 := "00000000-0000-0000-0000-000000000004"
	id5 := "00000000-0000-0000-0000-000000000005"

	db.insert(id2, baseTime, sealPayloadMap(oldCipher, "image", `{"type":"image","text":"p2"}`, map[string]any{
		"metadata": map[string]any{"fileName": "cat.png", "duration": json.Number("12")},
		"version":  json.Number("2"),
	}))
	db.insert(id1, baseTime, sealPayloadMap(newCipher, "text", `{"type":"text","text":"already primary"}`, nil))
	db.insert(id3, baseTime.Add(time.Second), sealPayloadMap(oldCipher, "text", `{"type":"text","text":"msg3"}`, nil))
	db.insert(id4, baseTime.Add(2*time.Second), sealPayloadMap(oldCipher, "voice", `{"type":"voice","text":"msg4"}`, map[string]any{
		"tag": "a&b<c>",
	}))
	db.insert(id5, baseTime.Add(3*time.Second), sealPayloadMap(oldCipher, "text", `{"type":"text","text":"msg5"}`, nil))

	origRow1, _ := db.get(id1)

	// Dry run leaves DB unchanged and reports remaining_fallback=4.
	dryReport, err := ReencryptBotMessages(context.Background(), db, dualCipher, 2, true)
	if err != nil {
		t.Fatalf("dry run failed: %v", err)
	}
	wantDry := ReencryptReport{
		Scanned:           5,
		AlreadyPrimary:    1,
		Reencrypted:       0,
		SkippedConflict:   0,
		Failed:            0,
		RemainingFallback: 4,
	}
	if dryReport != wantDry {
		t.Fatalf("dryReport = %+v, want %+v", dryReport, wantDry)
	}
	if db.updateCalls != 0 {
		t.Fatalf("expected 0 updates in dry run, got %d", db.updateCalls)
	}

	// Real run rotates all 4 fallback rows across 3 batches (batchSize=2).
	report, err := ReencryptBotMessages(context.Background(), db, dualCipher, 2, false)
	if err != nil {
		t.Fatalf("reencrypt failed: %v", err)
	}
	want := ReencryptReport{
		Scanned:           5,
		AlreadyPrimary:    1,
		Reencrypted:       4,
		SkippedConflict:   0,
		Failed:            0,
		RemainingFallback: 0,
	}
	if report != want {
		t.Fatalf("report = %+v, want %+v", report, want)
	}

	// Primary row must be completely untouched.
	afterRow1, _ := db.get(id1)
	if !bytes.Equal(origRow1.encryptedContent, afterRow1.encryptedContent) {
		t.Fatalf("primary row modified: got %s, want %s", afterRow1.encryptedContent, origRow1.encryptedContent)
	}

	// All 5 rows must now decrypt with the single new primary key alone.
	for _, id := range []string{id1, id2, id3, id4, id5} {
		row, ok := db.get(id)
		if !ok {
			t.Fatalf("missing row %s", id)
		}
		fields, box, err := parseEncryptedPayload(row.encryptedContent)
		if err != nil {
			t.Fatalf("row %s parse: %v", id, err)
		}
		if _, err := newCipher.open(box); err != nil {
			t.Fatalf("row %s failed single-key decrypt after re-encryption: %v", id, err)
		}
		if _, err := oldCipher.open(box); err == nil {
			t.Fatalf("row %s still decryptable by old key", id)
		}
		if id == id2 {
			if fields["type"] != "image" || fields["version"] != json.Number("2") {
				t.Fatalf("row %s lost extra JSONB fields: %+v", id, fields)
			}
			meta, ok := fields["metadata"].(map[string]any)
			if !ok || meta["fileName"] != "cat.png" {
				t.Fatalf("row %s lost nested metadata: %+v", id, fields["metadata"])
			}
		}
		if id == id4 && fields["tag"] != "a&b<c>" {
			t.Fatalf("row %s escaped or lost tag: %v", id, fields["tag"])
		}
	}

	// Verify exact JSON report keys.
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]int
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"scanned", "already_primary", "reencrypted", "skipped_conflict", "failed", "remaining_fallback"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("missing JSON field %q in %s", key, encoded)
		}
	}

	// Second pass is idempotent: zero updates, all rows already_primary.
	db.updateCalls = 0
	secondReport, err := ReencryptBotMessages(context.Background(), db, dualCipher, 2, false)
	if err != nil {
		t.Fatalf("second pass failed: %v", err)
	}
	wantSecond := ReencryptReport{
		Scanned:           5,
		AlreadyPrimary:    5,
		Reencrypted:       0,
		SkippedConflict:   0,
		Failed:            0,
		RemainingFallback: 0,
	}
	if secondReport != wantSecond {
		t.Fatalf("secondReport = %+v, want %+v", secondReport, wantSecond)
	}
	if db.updateCalls != 0 {
		t.Fatalf("expected 0 updates on idempotent re-run, got %d", db.updateCalls)
	}
}

func TestReencryptBotMessagesCASConflict(t *testing.T) {
	oldKey := testKeyBase64(t)
	newKey := testKeyBase64(t)

	oldCipher, _ := NewMessageCipher(oldKey)
	newCipher, _ := NewMessageCipher(newKey)
	dualCipher, _ := NewMessageCipherWithFallbacks(newKey, oldKey)

	db := &fakeMessageDB{}
	t0 := time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC)

	idPrimaryConflict := "00000000-0000-0000-0000-000000000011"
	idFallbackConflict := "00000000-0000-0000-0000-000000000012"
	idNormal := "00000000-0000-0000-0000-000000000013"

	db.insert(idPrimaryConflict, t0, sealPayloadMap(oldCipher, "text", `{"type":"text","text":"r1"}`, nil))
	db.insert(idFallbackConflict, t0.Add(time.Second), sealPayloadMap(oldCipher, "text", `{"type":"text","text":"r2"}`, nil))
	db.insert(idNormal, t0.Add(2*time.Second), sealPayloadMap(oldCipher, "text", `{"type":"text","text":"r3"}`, nil))

	concurrentPrimaryRaw, _ := json.Marshal(sealPayloadMap(newCipher, "text", `{"type":"text","text":"r1 concurrent primary"}`, nil))
	concurrentFallbackRaw, _ := json.Marshal(sealPayloadMap(oldCipher, "text", `{"type":"text","text":"r2 concurrent fallback"}`, nil))

	db.beforeExec = func(d *fakeMessageDB, id string) {
		d.mu.Lock()
		defer d.mu.Unlock()
		for i := range d.rows {
			switch {
			case d.rows[i].id == id && id == idPrimaryConflict:
				d.rows[i].encryptedContent = bytes.Clone(concurrentPrimaryRaw)
			case d.rows[i].id == id && id == idFallbackConflict:
				d.rows[i].encryptedContent = bytes.Clone(concurrentFallbackRaw)
			}
		}
	}

	report, err := ReencryptBotMessages(context.Background(), db, dualCipher, 2, false)
	if err != nil {
		t.Fatalf("unexpected error on CAS conflicts: %v", err)
	}
	want := ReencryptReport{
		Scanned:           3,
		AlreadyPrimary:    0,
		Reencrypted:       1,
		SkippedConflict:   2,
		Failed:            0,
		RemainingFallback: 1,
	}
	if report != want {
		t.Fatalf("report = %+v, want %+v", report, want)
	}

	r1, _ := db.get(idPrimaryConflict)
	if !bytes.Equal(r1.encryptedContent, concurrentPrimaryRaw) {
		t.Fatalf("conflicted row 1 was overwritten: %s", r1.encryptedContent)
	}
	r2, _ := db.get(idFallbackConflict)
	if !bytes.Equal(r2.encryptedContent, concurrentFallbackRaw) {
		t.Fatalf("conflicted row 2 was overwritten: %s", r2.encryptedContent)
	}
}

func TestReencryptBotMessagesFailsClosedOnUndecryptable(t *testing.T) {
	oldKey := testKeyBase64(t)
	newKey := testKeyBase64(t)
	unknownKey := testKeyBase64(t)

	oldCipher, _ := NewMessageCipher(oldKey)
	unknownCipher, _ := NewMessageCipher(unknownKey)
	dualCipher, _ := NewMessageCipherWithFallbacks(newKey, oldKey)

	db := &fakeMessageDB{}
	t0 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	idOK := "00000000-0000-0000-0000-000000000021"
	idUnknownKey := "00000000-0000-0000-0000-000000000022"
	idMalformed := "00000000-0000-0000-0000-000000000023"

	db.insert(idOK, t0, sealPayloadMap(oldCipher, "text", `{"type":"text","text":"ok"}`, nil))
	db.insert(idUnknownKey, t0.Add(time.Second), sealPayloadMap(unknownCipher, "text", `{"type":"text","text":"bad"}`, nil))
	db.insert(idMalformed, t0.Add(2*time.Second), map[string]any{"type": "text", "ciphertext": "abc"})

	origUnknown, _ := db.get(idUnknownKey)
	origMalformed, _ := db.get(idMalformed)

	report, err := ReencryptBotMessages(context.Background(), db, dualCipher, 10, false)
	if err == nil {
		t.Fatal("expected error when undecryptable rows exist")
	}
	want := ReencryptReport{
		Scanned:           3,
		AlreadyPrimary:    0,
		Reencrypted:       1,
		SkippedConflict:   0,
		Failed:            2,
		RemainingFallback: 0,
	}
	if report != want {
		t.Fatalf("report = %+v, want %+v", report, want)
	}
	afterUnknown, _ := db.get(idUnknownKey)
	if !bytes.Equal(origUnknown.encryptedContent, afterUnknown.encryptedContent) {
		t.Fatal("undecryptable row was modified")
	}
	afterMalformed, _ := db.get(idMalformed)
	if !bytes.Equal(origMalformed.encryptedContent, afterMalformed.encryptedContent) {
		t.Fatal("malformed row was modified")
	}
}
