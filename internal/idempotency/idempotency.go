// Package idempotency makes retried POSTs safe (specs 00 §7): a request with
// an Idempotency-Key runs once per store and key; retries within 24h replay
// the stored response. Same key with a different request is refused.
package idempotency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
	"github.com/ecom-platform/ecom/internal/tenancy"
)

const (
	Header  = "Idempotency-Key"
	maxBody = 4 << 20
)

var (
	ErrKeyRequired = errs.Invalid("idempotency_key_required", "Send an Idempotency-Key header with this request.")
	ErrKeyReused   = errs.Invalid("idempotency_key_reused", "This Idempotency-Key was used for a different request.")
	ErrInFlight    = errs.Conflict("idempotency_in_flight", "A request with this Idempotency-Key is still being processed.")
)

type recorder struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (r *recorder) WriteHeader(code int) { r.status = code; r.ResponseWriter.WriteHeader(code) }
func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	r.body.Write(b)
	return r.ResponseWriter.Write(b)
}

// Wrap guards a store-scoped handler. required: requests without a key are
// rejected (money- or stock-moving endpoints).
func Wrap(tdb *db.TenantDB, required bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get(Header)
		if key == "" {
			if required {
				httpx.WriteError(w, r, ErrKeyRequired)
				return
			}
			next(w, r)
			return
		}
		if len(key) > 255 {
			httpx.WriteError(w, r, errs.Invalid("invalid_idempotency_key", "Idempotency-Key is too long (max 255)."))
			return
		}
		sc, ok := tenancy.FromContext(r.Context())
		if !ok {
			httpx.WriteError(w, r, errs.Internal(errors.New("idempotency: no store in context")))
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || len(body) > maxBody {
			httpx.WriteError(w, r, errs.Invalid("body_too_large", "The request body is too large."))
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		sum := sha256.Sum256(append([]byte(r.Method+" "+r.URL.Path+"\n"), body...))
		ctx := r.Context()

		var replay *stored
		err = tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
			tag, err := tx.Exec(ctx, `INSERT INTO idempotency_keys (store_id, key, request_hash) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
				sc.ID, key, sum[:])
			if err != nil || tag.RowsAffected() == 1 {
				return err
			}
			var hash []byte
			var code *int
			var resp []byte
			if err := tx.QueryRow(ctx, `SELECT request_hash, response_code, response_body FROM idempotency_keys WHERE key = $1 AND expires_at > now()`, key).
				Scan(&hash, &code, &resp); errors.Is(err, pgx.ErrNoRows) {
				// Expired: start over with this request.
				_, err = tx.Exec(ctx, `UPDATE idempotency_keys SET request_hash = $2, response_code = NULL, response_body = NULL,
					created_at = now(), expires_at = now() + interval '24 hours' WHERE key = $1`, key, sum[:])
				return err
			} else if err != nil {
				return err
			}
			switch {
			case !bytes.Equal(hash, sum[:]):
				return ErrKeyReused
			case code == nil:
				return ErrInFlight
			}
			replay = &stored{code: *code, body: resp}
			return nil
		})
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if replay != nil {
			audit.Replayed(ctx) // the original request was audited
			w.Header().Set("Idempotent-Replayed", "true")
			if len(replay.body) > 0 && string(replay.body) != "null" {
				w.Header().Set("Content-Type", "application/json")
			}
			w.WriteHeader(replay.code)
			if string(replay.body) != "null" {
				_, _ = w.Write(replay.body)
			}
			return
		}

		rec := &recorder{ResponseWriter: w}
		next(rec, r)
		// Store the outcome. Server errors free the key so the client can retry.
		save := context.WithoutCancel(ctx)
		_ = tdb.WithStore(save, sc.ID, func(tx db.TenantTx) error {
			if rec.status >= 500 || rec.status == 0 {
				_, err := tx.Exec(save, `DELETE FROM idempotency_keys WHERE key = $1`, key)
				return err
			}
			var resp any
			if rec.body.Len() > 0 && json.Valid(rec.body.Bytes()) {
				resp = json.RawMessage(rec.body.Bytes())
			}
			_, err := tx.Exec(save, `UPDATE idempotency_keys SET response_code = $2, response_body = $3 WHERE key = $1`, key, rec.status, resp)
			return err
		})
	}
}

type stored struct {
	code int
	body []byte
}

// ---------- cleanup ----------

type CleanupArgs struct{}

func (CleanupArgs) Kind() string { return "idempotency.cleanup" }

type CleanupWorker struct {
	river.WorkerDefaults[CleanupArgs]
	Pool *pgxpool.Pool // ecom_platform
}

func (w *CleanupWorker) Work(ctx context.Context, _ *river.Job[CleanupArgs]) error {
	_, err := w.Pool.Exec(ctx, `DELETE FROM idempotency_keys WHERE expires_at < now() - interval '1 hour'`)
	return err
}

func CleanupJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return CleanupArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}
