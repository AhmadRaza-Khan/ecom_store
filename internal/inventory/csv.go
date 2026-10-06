package inventory

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/inventory/inventorydb"
	"github.com/ecom-platform/ecom/internal/platform/csvx"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/jobs"
	"github.com/ecom-platform/ecom/internal/shell"
	"github.com/ecom-platform/ecom/internal/tenancy"
)

// Quantities CSV (specs 09 §5): one row per item per location, matched by
// SKU (or barcode) and location name. The export imports back unchanged.
var exportHeader = []string{"SKU", "Barcode", "Product", "Variant", "Location", "Available", "On hand", "Committed", "Incoming", "Damaged"}

var importFields = map[string]string{
	"sku": "sku", "variant sku": "sku", "barcode": "barcode", "variant barcode": "barcode", "location": "location",
	"available": "available", "quantity": "available", "qty": "available", "variant inventory qty": "available",
}

// ExportCSV streams quantities (all locations, or one) as CSV with a BOM so
// Excel shows Arabic product names correctly.
func (s *Service) ExportCSV(ctx context.Context, w io.Writer, locationID *uuid.UUID) error {
	if err := authz.Require(ctx, authz.InventoryView); err != nil {
		return err
	}
	if locationID != nil {
		if err := requireLocation(ctx, *locationID); err != nil {
			return err
		}
	}
	return s.inStore(ctx, func(tx db.TenantTx, _ *inventorydb.Queries) error {
		args := []any{}
		where := "loc.is_active AND p.deleted_at IS NULL"
		if locationID != nil {
			args = append(args, *locationID)
			where += " AND loc.id = $1"
		} else if scope := authz.LocationScope(ctx); scope != nil {
			args = append(args, scope)
			where += " AND loc.id = ANY($1)"
		}
		rows, err := tx.Query(ctx, `SELECT v.sku, v.barcode, p.title, v.title, loc.name, l.available,
			l.available + l.committed + l.reserved + l.damaged + l.safety_stock + l.quality_control, l.committed, l.incoming, l.damaged
			FROM inventory_levels l
			JOIN inventory_items i ON i.store_id = l.store_id AND i.id = l.inventory_item_id AND i.tracked
			JOIN variants v ON v.store_id = i.store_id AND v.id = i.variant_id
			JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
			JOIN locations loc ON loc.store_id = l.store_id AND loc.id = l.location_id
			WHERE `+where+` ORDER BY lower(p.title), v.position, loc.position`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		if _, err := io.WriteString(w, "\ufeff"); err != nil {
			return err
		}
		cw := csv.NewWriter(w)
		if err := cw.Write(exportHeader); err != nil {
			return err
		}
		for rows.Next() {
			var sku, barcode, product, variant, loc string
			var available, onHand, committed, incoming, damaged int
			if err := rows.Scan(&sku, &barcode, &product, &variant, &loc, &available, &onHand, &committed, &incoming, &damaged); err != nil {
				return err
			}
			if variant == "Default Title" {
				variant = ""
			}
			if err := cw.Write([]string{sku, barcode, product, variant, loc, strconv.Itoa(available), strconv.Itoa(onHand),
				strconv.Itoa(committed), strconv.Itoa(incoming), strconv.Itoa(damaged)}); err != nil {
				return err
			}
		}
		cw.Flush()
		if err := cw.Error(); err != nil {
			return err
		}
		return rows.Err()
	})
}

// ---------- import ----------

type ImportInput struct {
	AssetID uuid.UUID `json:"asset_id"`
	Mode    string    `json:"mode"` // set (default) | adjust
}

type ImportArgs struct {
	jobs.Store
	JobID     uuid.UUID       `json:"job_id"`
	Input     ImportInput     `json:"input"`
	Actor     audit.Actor     `json:"actor"`
	Effective authz.Effective `json:"effective"`
}

func (ImportArgs) Kind() string { return "inventory.import" }
func (ImportArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1}
}

type rowError struct {
	Row     int    `json:"row"`
	Code    string `json:"sku"`
	Message string `json:"message"`
}

type ImportResult struct {
	Updated int        `json:"updated"`
	Failed  int        `json:"failed"`
	Errors  []rowError `json:"errors"`
}

func (s *Service) StartImport(ctx context.Context, in ImportInput) (uuid.UUID, error) {
	if err := authz.Require(ctx, authz.InventoryAdjust); err != nil {
		return uuid.Nil, err
	}
	if in.Mode == "" {
		in.Mode = "set"
	}
	if in.Mode != "set" && in.Mode != "adjust" {
		return uuid.Nil, fieldErr("mode", "invalid", "Mode must be set or adjust.")
	}
	e, _ := authz.FromContext(ctx)
	var jobID uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx, _ *inventorydb.Queries) error {
		// Validate the file is readable before queueing.
		rc, _, err := s.media.Open(ctx, tx, in.AssetID)
		if err != nil {
			return err
		}
		cr, err := csvx.NewReader(rc)
		if err != nil {
			rc.Close()
			return errs.Invalid("invalid_encoding", "Save the file as CSV UTF-8.")
		}
		header, err := cr.Read()
		rc.Close()
		if err != nil {
			return errs.Invalid("empty_file", "The file is empty or not a CSV.")
		}
		cols := csvx.Columns(header, importFields)
		if _, ok := cols["available"]; !ok {
			return errs.Invalid("missing_column", "The file needs an Available (or Quantity) column.")
		}
		if _, ok := cols["sku"]; !ok {
			if _, ok := cols["barcode"]; !ok {
				return errs.Invalid("missing_column", "The file needs a SKU or Barcode column.")
			}
		}
		if jobID, err = shell.StartJob(ctx, tx, "inventory.import", 0, in); err != nil {
			return err
		}
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, ImportArgs{Store: jobs.Store{ID: tx.StoreID()}, JobID: jobID, Input: in,
			Actor: audit.ActorFrom(ctx), Effective: e}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "inventory.import_started", ResourceType: "bulk_job", ResourceID: jobID.String(),
			Metadata: map[string]any{"asset_id": in.AssetID.String(), "mode": in.Mode}})
	})
	return jobID, err
}

type ImportWorker struct {
	river.WorkerDefaults[ImportArgs]
	Inventory *Service
	Runner    shell.Runner
	Stores    *tenancy.Resolver
}

func (w *ImportWorker) Timeout(*river.Job[ImportArgs]) time.Duration { return time.Hour }

func (w *ImportWorker) Work(ctx context.Context, job *river.Job[ImportArgs]) error {
	a := job.Args
	sc, err := w.Stores.ByID(ctx, a.ID)
	if err != nil {
		return err
	}
	ctx = tenancy.NewContext(audit.WithActor(authz.WithEffective(ctx, a.Effective), a.Actor), sc)
	if err := w.Runner.Begin(ctx, a.ID, a.JobID); err != nil {
		if errors.Is(err, shell.ErrCancelled) {
			return nil
		}
		return err
	}
	res, err := w.Inventory.runImport(ctx, a, func(done int) error { return w.Runner.Progress(ctx, a.ID, a.JobID, done) })
	if errors.Is(err, shell.ErrCancelled) {
		return nil
	}
	return w.Runner.Finish(ctx, a.ID, a.JobID, res, err)
}

type importRow struct {
	row    int
	code   string
	change Change
}

func (s *Service) runImport(ctx context.Context, a ImportArgs, progress func(int) error) (ImportResult, error) {
	res := ImportResult{Errors: []rowError{}}
	var rows []importRow
	err := s.inStore(ctx, func(tx db.TenantTx, q *inventorydb.Queries) error {
		rc, _, err := s.media.Open(ctx, tx, a.Input.AssetID)
		if err != nil {
			return err
		}
		defer rc.Close()
		cr, err := csvx.NewReader(rc)
		if err != nil {
			return err
		}
		header, err := cr.Read()
		if err != nil {
			return err
		}
		cols := csvx.Columns(header, importFields)
		get := func(rec []string, f string) string {
			i, ok := cols[f]
			if !ok {
				return ""
			}
			return csvx.Cell(rec, i)
		}
		// Lookups: locations by name, items by SKU and barcode.
		locs, err := q.ListLocations(ctx)
		if err != nil {
			return err
		}
		locByName := map[string]uuid.UUID{}
		var firstLoc uuid.UUID
		for _, l := range locs {
			if !l.IsActive || !allowedLocation(ctx, l.ID) {
				continue
			}
			locByName[strings.ToLower(l.Name)] = l.ID
			if firstLoc == uuid.Nil {
				firstLoc = l.ID
			}
		}
		bySKU, byBarcode := map[string]uuid.UUID{}, map[string]uuid.UUID{}
		ir, err := tx.Query(ctx, `SELECT i.id, v.sku, v.barcode FROM inventory_items i JOIN variants v ON v.store_id = i.store_id AND v.id = i.variant_id
			JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id WHERE p.deleted_at IS NULL`)
		if err != nil {
			return err
		}
		for ir.Next() {
			var id uuid.UUID
			var sku, barcode string
			if err := ir.Scan(&id, &sku, &barcode); err != nil {
				ir.Close()
				return err
			}
			if sku != "" {
				bySKU[strings.ToLower(sku)] = id
			}
			if barcode != "" {
				byBarcode[barcode] = id
			}
		}
		ir.Close()
		n := 1
		for {
			rec, err := cr.Read()
			if errors.Is(err, io.EOF) {
				break
			}
			n++
			if err != nil {
				return fmt.Errorf("row %d: %w", n, err)
			}
			sku, barcode := get(rec, "sku"), get(rec, "barcode")
			code := sku
			if code == "" {
				code = barcode
			}
			fail := func(msg string) {
				res.Failed++
				if len(res.Errors) < 200 {
					res.Errors = append(res.Errors, rowError{Row: n, Code: code, Message: msg})
				}
			}
			if sku == "" && barcode == "" {
				continue // blank line
			}
			item, ok := bySKU[strings.ToLower(sku)]
			if !ok {
				item, ok = byBarcode[barcode]
			}
			if !ok {
				fail("No variant has this SKU or barcode.")
				continue
			}
			loc := firstLoc
			if name := get(rec, "location"); name != "" {
				if loc, ok = locByName[strings.ToLower(name)]; !ok {
					fail(fmt.Sprintf("Unknown or inactive location %q.", name))
					continue
				}
			}
			qty, err := strconv.Atoi(strings.ReplaceAll(get(rec, "available"), ",", ""))
			if err != nil {
				fail("Available must be a whole number.")
				continue
			}
			ch := Change{ItemID: item, LocationID: loc, State: Available, Reason: "correction", RefType: "import", RefID: a.JobID.String()}
			if a.Input.Mode == "adjust" {
				ch.Delta = qty
			} else {
				if qty < 0 {
					fail("Available can't be negative.")
					continue
				}
				ch.Set = &qty
			}
			rows = append(rows, importRow{row: n, code: code, change: ch})
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	// Apply in chunks; a failing chunk is retried row by row to isolate errors.
	const chunk = 200
	for start := 0; start < len(rows); start += chunk {
		part := rows[start:min(start+chunk, len(rows))]
		changes := make([]Change, len(part))
		for i, r := range part {
			changes[i] = r.change
		}
		err := s.inStore(ctx, func(tx db.TenantTx, _ *inventorydb.Queries) error { _, err := s.Apply(ctx, tx, changes); return err })
		if err == nil {
			res.Updated += len(part)
		} else {
			for _, r := range part {
				err := s.inStore(ctx, func(tx db.TenantTx, _ *inventorydb.Queries) error {
					_, err := s.Apply(ctx, tx, []Change{r.change})
					return err
				})
				if err != nil {
					res.Failed++
					msg := "Couldn't apply this row."
					if e := errs.As(err); e != nil {
						msg = e.Message
					}
					if len(res.Errors) < 200 {
						res.Errors = append(res.Errors, rowError{Row: r.row, Code: r.code, Message: msg})
					}
					continue
				}
				res.Updated++
			}
		}
		if err := progress(start + len(part)); err != nil {
			return res, err
		}
	}
	return res, nil
}
