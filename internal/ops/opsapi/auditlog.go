package opsapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sooquna/sooquna/internal/platform/ids"
)

// AuditEvent is one ops_audit_events row.
type AuditEvent struct {
	ID         uuid.UUID      `json:"id"`
	OccurredAt time.Time      `json:"occurred_at"`
	OpsUserID  *uuid.UUID     `json:"ops_user_id"`
	DeviceID   *uuid.UUID     `json:"device_id"`
	SessionID  *uuid.UUID     `json:"session_id"`
	Action     string         `json:"action"`
	Outcome    string         `json:"outcome"` // attempt | succeeded | failed | denied
	TargetType string         `json:"target_type"`
	TargetID   string         `json:"target_id"`
	Reason     string         `json:"reason"`
	TicketRef  string         `json:"ticket_ref"`
	IP         string         `json:"ip"`
	Details    map[string]any `json:"details"`
}

// auditLog writes the append-only, hash-chained audit: Postgres first (the
// write fails the request if it fails), then a JSON line for off-box
// shipping. Each row's hash covers the previous row's hash, so a deleted or
// edited row breaks the chain (VerifyChain finds it).
type auditLog struct {
	pool *pgxpool.Pool
	path string
	log  *slog.Logger
	mu   sync.Mutex
}

// auditChainLock serialises chain writes (pg advisory lock key).
const auditChainLock = 3131_0031

func newAuditLog(pool *pgxpool.Pool, path string, log *slog.Logger) (*auditLog, error) {
	if path != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("opsapi: audit log dir: %w", err)
		}
	}
	return &auditLog{pool: pool, path: path, log: log}, nil
}

func rowHash(prev []byte, e AuditEvent) []byte {
	body, _ := json.Marshal(e)
	h := sha256.New()
	h.Write(prev)
	h.Write(body)
	return h.Sum(nil)
}

// Write appends the event; an error means the action must not proceed.
func (a *auditLog) Write(ctx context.Context, e AuditEvent) error {
	if e.ID == uuid.Nil {
		e.ID = ids.New()
	}
	if e.Details == nil {
		e.Details = map[string]any{}
	}
	// Second precision in the hash input: Postgres stores microseconds.
	e.OccurredAt = time.Now().UTC().Truncate(time.Microsecond)
	err := pgx.BeginFunc(ctx, a.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, auditChainLock); err != nil {
			return err
		}
		var prev []byte
		err := tx.QueryRow(ctx, `SELECT hash FROM ops_audit_events ORDER BY seq DESC LIMIT 1`).Scan(&prev)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		details, _ := json.Marshal(e.Details)
		_, err = tx.Exec(ctx, `INSERT INTO ops_audit_events (id, occurred_at, ops_user_id, device_id, session_id, action, outcome,
			target_type, target_id, reason, ticket_ref, ip, details, prev_hash, hash)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)`,
			e.ID, e.OccurredAt, e.OpsUserID, e.DeviceID, e.SessionID, e.Action, e.Outcome, e.TargetType, e.TargetID, e.Reason, e.TicketRef,
			e.IP, details, prev, rowHash(prev, e))
		return err
	})
	if err != nil {
		return fmt.Errorf("opsapi: audit write: %w", err)
	}
	a.ship(e)
	return nil
}

// ship appends the JSON line (best effort: Postgres is the record).
func (a *auditLog) ship(e AuditEvent) {
	if a.path == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	f, err := os.OpenFile(a.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		a.log.Error("ops audit ship", "error", err)
		return
	}
	defer f.Close()
	line, _ := json.Marshal(e)
	if _, err := f.Write(append(line, '\n')); err != nil {
		a.log.Error("ops audit ship", "error", err)
	}
}

// VerifyChain re-computes the chain; it returns the first broken seq (0: intact).
func (a *auditLog) VerifyChain(ctx context.Context) (int64, int, error) {
	rows, err := a.pool.Query(ctx, `SELECT seq, id, occurred_at, ops_user_id, device_id, session_id, action, outcome, target_type, target_id,
		reason, ticket_ref, ip, details, prev_hash, hash FROM ops_audit_events ORDER BY seq`)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	var prev []byte
	n := 0
	for rows.Next() {
		var seq int64
		var e AuditEvent
		var details, rowPrev, hash []byte
		if err := rows.Scan(&seq, &e.ID, &e.OccurredAt, &e.OpsUserID, &e.DeviceID, &e.SessionID, &e.Action, &e.Outcome, &e.TargetType,
			&e.TargetID, &e.Reason, &e.TicketRef, &e.IP, &details, &rowPrev, &hash); err != nil {
			return 0, n, err
		}
		_ = json.Unmarshal(details, &e.Details)
		e.OccurredAt = e.OccurredAt.UTC()
		if string(rowPrev) != string(prev) || string(rowHash(prev, e)) != string(hash) {
			return seq, n, nil
		}
		prev = hash
		n++
	}
	return 0, n, rows.Err()
}

// AuditWriter is the audit log for tools outside the server (opsctl):
// same table, same chain, same JSON-lines file.
type AuditWriter struct{ a *auditLog }

func NewAuditWriter(pool *pgxpool.Pool, path string, log *slog.Logger) (*AuditWriter, error) {
	a, err := newAuditLog(pool, path, log)
	return &AuditWriter{a: a}, err
}

func (w *AuditWriter) Write(ctx context.Context, e AuditEvent) error { return w.a.Write(ctx, e) }

// Verify re-checks the hash chain (first broken seq, rows checked).
func (w *AuditWriter) Verify(ctx context.Context) (int64, int, error) { return w.a.VerifyChain(ctx) }
