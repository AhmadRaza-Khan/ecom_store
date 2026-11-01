package opsapi

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/storage"
)

// keptOnPurge are store-linked records Sooquna keeps after deleting a store:
// billing and partner accounting, trust & safety history (repeat offenders),
// the ops trail, and the store row itself as a tombstone (its handle stays
// reserved, so nobody can reuse it to impersonate the old store).
var keptOnPurge = []string{
	"stores", "subscriptions", "billing_credits", "partner_earnings", "partner_referrals", "store_transfers", "collaborator_requests",
	"platform_invoices", "platform_payments", "billing_checkouts", "billing_events",
	"trust_flags", "aup_enforcements", "impersonation_sessions", "store_notes", "store_deletions",
}

// appendOnly lists store tables nobody may delete from (the store's own
// activity log): they expire with their own retention instead.
func appendOnly(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT c.relname FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace AND n.nspname = 'public'
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'store_id' AND NOT a.attisdropped
		WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition AND NOT has_table_privilege(c.oid, 'DELETE') ORDER BY c.relname`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// storeTables lists every table holding the store's data that can be
// purged, children before parents (by foreign keys), so they can be deleted
// in order.
func storeTables(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT c.relname FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace AND n.nspname = 'public'
		JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'store_id' AND NOT a.attisdropped
		WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition AND has_table_privilege(c.oid, 'DELETE') ORDER BY c.relname`)
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	tables := slices.DeleteFunc(all, func(t string) bool { return slices.Contains(keptOnPurge, t) })
	// child -> parents it references (among the tables being purged)
	rows, err = tx.Query(ctx, `SELECT ch.relname, pa.relname FROM pg_constraint k
		JOIN pg_class ch ON ch.oid = k.conrelid JOIN pg_class pa ON pa.oid = k.confrelid
		WHERE k.contype = 'f' AND ch.oid <> pa.oid`)
	if err != nil {
		return nil, err
	}
	deps := map[string][]string{}
	for rows.Next() {
		var child, parent string
		if err := rows.Scan(&child, &parent); err != nil {
			rows.Close()
			return nil, err
		}
		if slices.Contains(tables, child) && slices.Contains(tables, parent) {
			deps[parent] = append(deps[parent], child)
		}
	}
	rows.Close()
	// Depth-first: a table is emitted only after every table referencing it.
	var out []string
	state := map[string]int{} // 1 visiting, 2 done
	var visit func(t string) error
	visit = func(t string) error {
		switch state[t] {
		case 2:
			return nil
		case 1:
			return fmt.Errorf("foreign key cycle at %s", t)
		}
		state[t] = 1
		for _, c := range deps[t] {
			if err := visit(c); err != nil {
				return err
			}
		}
		state[t] = 2
		out = append(out, t)
		return nil
	}
	for _, t := range tables {
		if err := visit(t); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Service) exportPath(storeID uuid.UUID) string {
	return filepath.Join(s.cfg.ExportDir, storeID.String()+".jsonl.gz")
}

// ---------- handlers ----------

func (s *Service) httpScheduleDeletion(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var closedAt *time.Time
	if err := s.d.Platform.QueryRow(ctx, `SELECT closed_at FROM stores WHERE id = $1 AND status = 'closed'`, id).Scan(&closedAt); err != nil {
		return nil, errs.Conflict("not_closed", "Close the store first; deletion follows the retention period.")
	}
	purge := s.now().Add(s.cfg.StoreRetention)
	if closedAt != nil {
		purge = closedAt.Add(s.cfg.StoreRetention)
	}
	_, err = s.d.Platform.Exec(ctx, `INSERT INTO store_deletions (store_id, status, purge_after, requested_by) VALUES ($1, 'scheduled', $2, $3)
		ON CONFLICT (store_id) DO UPDATE SET status = 'scheduled', purge_after = excluded.purge_after, requested_by = excluded.requested_by,
		  approved_by = NULL, error = '', updated_at = now()
		WHERE store_deletions.status IN ('cancelled', 'failed')`, id, purge, o.UserID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"purge_after": purge}, nil
}

func (s *Service) httpDeletions(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	list, err := s.rows(r, `SELECT d.store_id, st.handle::text AS handle, st.name AS store, d.status, d.purge_after, d.export_bytes, d.report, d.error,
		ru.name AS requested_by, au.name AS approved_by, d.created_at, d.updated_at
		FROM store_deletions d JOIN stores st ON st.id = d.store_id LEFT JOIN ops_users ru ON ru.id = d.requested_by
		LEFT JOIN ops_users au ON au.id = d.approved_by ORDER BY d.purge_after`)
	return map[string]any{"data": list}, err
}

func (s *Service) httpCancelDeletion(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	tag, err := s.d.Platform.Exec(r.Context(), `UPDATE store_deletions SET status = 'cancelled', updated_at = now()
		WHERE store_id = $1 AND status IN ('scheduled', 'exporting', 'exported', 'failed')`, id)
	if err == nil && tag.RowsAffected() == 0 {
		err = errs.Conflict("not_cancellable", "This deletion is already running or done.")
	}
	return nil, err
}

// httpApproveDeletion allows the purge once the export exists and the
// retention period is over.
func (s *Service) httpApproveDeletion(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	tag, err := s.d.Platform.Exec(r.Context(), `UPDATE store_deletions SET approved_by = $2, updated_at = now()
		WHERE store_id = $1 AND status IN ('scheduled', 'exporting', 'exported')`, id, o.UserID)
	if err == nil && tag.RowsAffected() == 0 {
		err = errs.Conflict("not_approvable", "Only scheduled deletions can be approved.")
	}
	return nil, err
}

func (s *Service) httpDeletionExport(w http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	f, err := os.Open(s.exportPath(id))
	if err != nil {
		return nil, errs.NotFound("no_export", "No export for this store (yet).")
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="store-`+id.String()+`.jsonl.gz"`)
	_, err = io.Copy(w, f)
	return streamed, err
}

// ---------- the pipeline (ops-api background loop) ----------

// ProcessDeletions advances one deletion: export, then (approved and past
// retention) purge and verify.
func (s *Service) ProcessDeletions(ctx context.Context) error {
	var id uuid.UUID
	var status string
	var approved bool
	var purgeAfter time.Time
	err := s.d.Platform.QueryRow(ctx, `SELECT store_id, status, approved_by IS NOT NULL, purge_after FROM store_deletions
		WHERE status = 'scheduled' OR (status = 'exported' AND approved_by IS NOT NULL AND purge_after <= now())
		ORDER BY purge_after LIMIT 1`).Scan(&id, &status, &approved, &purgeAfter)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	fail := func(err error) error {
		_, _ = s.d.Platform.Exec(ctx, `UPDATE store_deletions SET status = 'failed', error = $2, updated_at = now() WHERE store_id = $1`, id, err.Error())
		return err
	}
	switch status {
	case "scheduled":
		if !s.claim(ctx, id, "scheduled", "exporting") {
			return nil
		}
		n, err := s.exportStore(ctx, id)
		if err != nil {
			return fail(err)
		}
		_, err = s.d.Platform.Exec(ctx, `UPDATE store_deletions SET status = 'exported', export_key = $2, export_bytes = $3, updated_at = now()
			WHERE store_id = $1`, id, s.exportPath(id), n)
		return err
	case "exported":
		if !s.claim(ctx, id, "exported", "purging") {
			return nil
		}
		report, err := s.purgeStore(ctx, id)
		if err != nil {
			return fail(err)
		}
		raw, _ := json.Marshal(report)
		_, err = s.d.Platform.Exec(ctx, `UPDATE store_deletions SET status = 'purged', report = $2, updated_at = now() WHERE store_id = $1`, id, raw)
		if err == nil {
			err = s.audit.Write(ctx, AuditEvent{Action: "deletions.purged", Outcome: "succeeded", TargetType: "store", TargetID: id.String(),
				Details: map[string]any{"verified": report["verified"]}})
		}
		return err
	}
	return nil
}

func (s *Service) claim(ctx context.Context, id uuid.UUID, from, to string) bool {
	tag, err := s.d.Platform.Exec(ctx, `UPDATE store_deletions SET status = $3, updated_at = now() WHERE store_id = $1 AND status = $2`, id, from, to)
	return err == nil && tag.RowsAffected() == 1
}

// exportStore writes every row of the store as JSON lines
// ({"table": ..., "row": {...}}), gzip, owner-only.
func (s *Service) exportStore(ctx context.Context, id uuid.UUID) (int64, error) {
	if err := ensureDir(s.cfg.ExportDir); err != nil {
		return 0, err
	}
	tmp := s.exportPath(id) + ".part"
	f, err := os.OpenFile(filepath.Clean(tmp), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	gz := gzip.NewWriter(f)
	enc := json.NewEncoder(gz)
	err = pgx.BeginTxFunc(ctx, s.d.Platform, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		tables, err := storeTables(ctx, tx)
		if err != nil {
			return err
		}
		retained, err := appendOnly(ctx, tx)
		if err != nil {
			return err
		}
		for _, t := range append(append(tables, retained...), "stores") {
			col := "store_id"
			if t == "stores" {
				col = "id"
			}
			rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT row_to_json(x) FROM %s x WHERE %s = $1`, pgx.Identifier{t}.Sanitize(), col), id)
			if err != nil {
				return err
			}
			for rows.Next() {
				var row json.RawMessage
				if err := rows.Scan(&row); err != nil {
					rows.Close()
					return err
				}
				if err := enc.Encode(map[string]any{"table": t, "row": row}); err != nil {
					rows.Close()
					return err
				}
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
		}
		return nil
	})
	if cerr := gz.Close(); err == nil {
		err = cerr
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(tmp)
		return 0, err
	}
	if err := os.Rename(tmp, s.exportPath(id)); err != nil {
		return 0, err
	}
	st, err := os.Stat(s.exportPath(id))
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

// purgeStore deletes the store's rows (children first), files and search
// documents, scrubs the tombstone, and verifies nothing is left.
func (s *Service) purgeStore(ctx context.Context, id uuid.UUID) (map[string]any, error) {
	deleted := map[string]int64{}
	var retained []string
	err := pgx.BeginFunc(ctx, s.d.Platform, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = 0`); err != nil {
			return err
		}
		tables, err := storeTables(ctx, tx)
		if err != nil {
			return err
		}
		if retained, err = appendOnly(ctx, tx); err != nil {
			return err
		}
		for _, t := range tables {
			tag, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE store_id = $1`, pgx.Identifier{t}.Sanitize()), id)
			if err != nil {
				return fmt.Errorf("purge %s: %w", t, err)
			}
			if n := tag.RowsAffected(); n > 0 {
				deleted[t] = n
			}
		}
		_, err = tx.Exec(ctx, `UPDATE stores SET name = 'Deleted store', version = version + 1 WHERE id = $1`, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	objects := map[string]int{}
	if s.d.Storage != nil {
		for _, public := range []bool{true, false} {
			for _, p := range storage.StorePrefixes(id) {
				n, err := s.d.Storage.DeletePrefix(ctx, public, p)
				if err != nil {
					return nil, err
				}
				objects[bucketName(public)+":"+p] = n
			}
		}
	}
	if s.d.Services != nil && s.d.Services.Search != nil && s.d.Services.Search.Enabled() {
		if err := s.d.Services.Search.Indexer().DropStore(ctx, id); err != nil {
			return nil, err
		}
	}
	if err := s.invalidate(ctx, id); err != nil {
		return nil, err
	}
	// Verification: count again, everything must be zero.
	remaining := map[string]int64{}
	err = pgx.BeginTxFunc(ctx, s.d.Platform, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		tables, err := storeTables(ctx, tx)
		if err != nil {
			return err
		}
		for _, t := range tables {
			var n int64
			if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE store_id = $1`, pgx.Identifier{t}.Sanitize()), id).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				remaining[t] = n
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	leftObjects := map[string]int{}
	if s.d.Storage != nil {
		for _, public := range []bool{true, false} {
			for _, p := range storage.StorePrefixes(id) {
				n, err := s.d.Storage.CountPrefix(ctx, public, p)
				if err != nil {
					return nil, err
				}
				if n > 0 {
					leftObjects[bucketName(public)+":"+p] = n
				}
			}
		}
	}
	return map[string]any{"verified": len(remaining) == 0 && len(leftObjects) == 0, "purged_at": s.now(), "rows_deleted": deleted,
		"objects_deleted": objects, "rows_remaining": remaining, "objects_remaining": leftObjects, "kept": keptOnPurge,
		"retained_until_expiry": retained}, nil
}

func bucketName(public bool) string {
	if public {
		return "public"
	}
	return "private"
}

// RunBackground runs the ops-api's housekeeping until ctx ends: expire
// support sessions every minute, advance store deletions.
func (s *Service) RunBackground(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if err := s.ExpireImpersonations(ctx); err != nil && ctx.Err() == nil {
			s.d.Log.ErrorContext(ctx, "expire support sessions", "error", err)
		}
		if err := s.ProcessDeletions(ctx); err != nil && ctx.Err() == nil {
			s.d.Log.ErrorContext(ctx, "store deletion", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
