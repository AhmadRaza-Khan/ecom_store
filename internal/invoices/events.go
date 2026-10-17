package invoices

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// Subscribe issues invoices and credit notes as orders change (paid,
// fulfilled, refunded).
func (s *Service) Subscribe(bus *outbox.Bus) {
	bus.Subscribe("invoices.sync", "order.*", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		if e.Resource.Type != "order" {
			return nil
		}
		if isSample, err := e.SampleWork(ctx, tx); err != nil || isSample {
			return err // sample data has no outside effects (specs 32)
		}
		id, perr := uuid.Parse(e.Resource.ID)
		if perr != nil {
			return nil //nolint:nilerr // not an order id: nothing to invoice
		}
		ctx, err := s.forStore(ctx, e.StoreID)
		if err != nil {
			return err
		}
		return s.Sync(ctx, tx, id)
	})
}

// ---------- e-invoicing ----------

type SubmitArgs struct{}

func (SubmitArgs) Kind() string { return "invoices.einvoice_submit" }

// SubmitWorker sends pending documents to the tax authority of countries
// with an e-invoicing provider (rejected ones wait for the merchant).
type SubmitWorker struct {
	river.WorkerDefaults[SubmitArgs]
	Invoices *Service
	Pool     *pgxpool.Pool // sooquna_platform
	Log      *slog.Logger
}

func (w *SubmitWorker) Work(ctx context.Context, _ *river.Job[SubmitArgs]) error {
	if len(w.Invoices.providers) == 0 {
		return nil
	}
	rows, err := w.Pool.Query(ctx, `SELECT store_id, id FROM invoices WHERE einvoice_status = 'pending' ORDER BY issued_at LIMIT 200`)
	if err != nil {
		return err
	}
	type due struct{ store, id uuid.UUID }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (due, error) {
		var d due
		return d, r.Scan(&d.store, &d.id)
	})
	if err != nil {
		return err
	}
	for _, d := range list {
		if err := w.Invoices.submit(ctx, d.store, d.id); err != nil {
			w.Log.WarnContext(ctx, "e-invoice submission failed", "store_id", d.store, "invoice_id", d.id, "error", err)
		}
	}
	return nil
}

func (s *Service) submit(ctx context.Context, storeID, id uuid.UUID) error {
	var inv Invoice
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		inv, err = scanInvoice(tx.QueryRow(ctx, `SELECT `+invoiceCols+invoiceFrom+` WHERE i.id = $1`, id))
		return err
	}); err != nil {
		return err
	}
	p, ok := s.providers[inv.Seller.Country]
	if !ok {
		return nil
	}
	ref, accepted, problems, err := p.Submit(ctx, inv)
	status := "rejected"
	switch {
	case err != nil:
		status = "error"
		problems = append(problems, err.Error())
	case accepted:
		status = "accepted"
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		errsJSON, _ := json.Marshal(problems)
		if _, err := tx.Exec(ctx, `INSERT INTO einvoice_submissions (store_id, id, invoice_id, provider, status, errors) VALUES ($1, $2, $3, $4, $5, $6)`,
			storeID, ids.New(), id, p.Name(), status, errsJSON); err != nil {
			return err
		}
		next := status
		if status == "error" {
			next = "pending" // retried on the next run
		}
		_, err := tx.Exec(ctx, `UPDATE invoices SET einvoice_status = $2, einvoice_ref = $3 WHERE id = $1`, id, next, ref)
		return err
	})
}

func SubmitJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(5*time.Minute),
		func() (river.JobArgs, *river.InsertOpts) { return SubmitArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}
