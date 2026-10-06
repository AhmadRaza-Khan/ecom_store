package customers

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/customers/customersdb"
	"github.com/ecom-platform/ecom/internal/platform/csvx"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/jobs"
	"github.com/ecom-platform/ecom/internal/platform/storage"
	"github.com/ecom-platform/ecom/internal/shell"
	"github.com/ecom-platform/ecom/internal/shell/shelldb"
	"github.com/ecom-platform/ecom/internal/tenancy"
)

const (
	maxImportRows = 100_000
	previewRows   = 10
	// Exports above this size need a recent sign-in (specs 10 §7).
	stepUpExportRows = 1000
)

// csvFields maps Shopify customer CSV headers (normalized) to fields.
var csvFields = map[string]string{
	"first name": "first_name", "last name": "last_name", "email": "email", "phone": "phone",
	"accepts email marketing": "accepts_email", "accepts marketing": "accepts_email", "accepts sms marketing": "accepts_sms",
	"default address company": "company", "company": "company",
	"default address address1": "address1", "address1": "address1", "default address address2": "address2", "address2": "address2",
	"default address city": "city", "city": "city",
	"default address province code": "province", "province code": "province",
	"default address country code": "country", "country code": "country",
	"default address zip": "zip", "zip": "zip", "default address phone": "address_phone",
	"tags": "tags", "note": "note", "tax exempt": "tax_exempt", "language": "locale", "locale": "locale",
	"customer id": "customer_id",
}

var exportHeader = []string{"Customer ID", "First Name", "Last Name", "Email", "Accepts Email Marketing", "Default Address Company",
	"Default Address Address1", "Default Address Address2", "Default Address City", "Default Address Province Code",
	"Default Address Country Code", "Default Address Zip", "Default Address Phone", "Phone", "Accepts SMS Marketing",
	"Total Spent", "Total Orders", "Note", "Tax Exempt", "Tags"}

func (s *Service) openUpload(ctx context.Context, assetID uuid.UUID) (io.ReadCloser, error) {
	var rc io.ReadCloser
	err := s.inStore(ctx, func(tx db.TenantTx, _ *customersdb.Queries) error {
		r, a, err := s.media.Open(ctx, tx, assetID)
		if err != nil {
			return err
		}
		if !strings.Contains(a.ContentType, "csv") && !strings.HasSuffix(strings.ToLower(a.Filename), ".csv") && a.ContentType != "text/plain" {
			_ = r.Close()
			return errs.Invalid("not_csv", "Upload a .csv file.")
		}
		rc = r
		return nil
	})
	return rc, err
}

type ColumnMapping struct {
	Header string `json:"header"`
	Field  string `json:"field"` // "" = ignored
}

type ImportPreview struct {
	AssetID  uuid.UUID       `json:"asset_id"`
	Columns  []ColumnMapping `json:"columns"`
	Rows     [][]string      `json:"rows"`
	Total    int             `json:"total"`
	Problems []string        `json:"problems"`
}

func importAccess(ctx context.Context) error {
	if err := authz.Require(ctx, authz.CustomersEdit); err != nil {
		return err
	}
	if !authz.CanSeePII(ctx) {
		return ErrPIIRequired
	}
	return nil
}

// PreviewImport checks a customers CSV before importing.
func (s *Service) PreviewImport(ctx context.Context, assetID uuid.UUID) (ImportPreview, error) {
	if err := importAccess(ctx); err != nil {
		return ImportPreview{}, err
	}
	rc, err := s.openUpload(ctx, assetID)
	if err != nil {
		return ImportPreview{}, err
	}
	defer rc.Close()
	cr, err := csvx.NewReader(rc)
	if errors.Is(err, csvx.ErrEncoding) {
		return ImportPreview{}, errs.Invalid("bad_encoding", "Save the file as UTF-8 CSV and upload it again.")
	}
	if err != nil {
		return ImportPreview{}, err
	}
	header, err := cr.Read()
	if err != nil {
		return ImportPreview{}, errs.Invalid("empty_file", "The file is empty or not a CSV.")
	}
	out := ImportPreview{AssetID: assetID, Rows: [][]string{}, Problems: []string{}}
	has := map[string]bool{}
	for _, h := range header {
		f := csvFields[csvx.NormHeader(h)]
		out.Columns = append(out.Columns, ColumnMapping{Header: h, Field: f})
		has[f] = true
	}
	if !has["email"] && !has["phone"] {
		out.Problems = append(out.Problems, "The file needs an Email or Phone column.")
	}
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			out.Problems = append(out.Problems, fmt.Sprintf("Row %d: %v", out.Total+2, err))
			break
		}
		out.Total++
		if out.Total > maxImportRows {
			out.Problems = append(out.Problems, fmt.Sprintf("Files can have at most %d rows.", maxImportRows))
			break
		}
		if len(out.Rows) < previewRows {
			out.Rows = append(out.Rows, rec)
		}
	}
	return out, nil
}

type ImportInput struct {
	AssetID        uuid.UUID `json:"asset_id"`
	UpdateExisting bool      `json:"update_existing"` // match by email, then phone
}

type ImportArgs struct {
	jobs.Store
	JobID     uuid.UUID       `json:"job_id"`
	Input     ImportInput     `json:"input"`
	Actor     audit.Actor     `json:"actor"`
	Effective authz.Effective `json:"effective"`
}

func (ImportArgs) Kind() string { return "customers.import" }
func (ImportArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1} // not safely repeatable mid-way; the merchant re-runs it
}

func (s *Service) StartImport(ctx context.Context, in ImportInput) (uuid.UUID, error) {
	if err := importAccess(ctx); err != nil {
		return uuid.Nil, err
	}
	p, err := s.PreviewImport(ctx, in.AssetID)
	if err != nil {
		return uuid.Nil, err
	}
	if len(p.Problems) > 0 {
		return uuid.Nil, errs.Invalid("invalid_file", strings.Join(p.Problems, " "))
	}
	e, _ := authz.FromContext(ctx)
	var jobID uuid.UUID
	err = s.inStore(ctx, func(tx db.TenantTx, _ *customersdb.Queries) error {
		var err error
		if jobID, err = shell.StartJob(ctx, tx, "customers.import", p.Total, in); err != nil {
			return err
		}
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, ImportArgs{Store: jobs.Store{ID: tx.StoreID()}, JobID: jobID, Input: in,
			Actor: audit.ActorFrom(ctx), Effective: e}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "customer.import_started", ResourceType: "bulk_job", ResourceID: jobID.String(),
			Metadata: map[string]any{"asset_id": in.AssetID.String(), "rows": p.Total}})
	})
	return jobID, err
}

type rowError struct {
	Row     int    `json:"row"`
	Key     string `json:"key"` // email or phone
	Message string `json:"message"`
}

type ImportResult struct {
	Created int        `json:"created"`
	Updated int        `json:"updated"`
	Skipped int        `json:"skipped"`
	Failed  int        `json:"failed"`
	Errors  []rowError `json:"errors"` // first 50 (failures and skipped addresses)
}

type ImportWorker struct {
	river.WorkerDefaults[ImportArgs]
	Customers *Service
	Runner    shell.Runner
	Stores    *tenancy.Resolver
}

func (w *ImportWorker) Timeout(*river.Job[ImportArgs]) time.Duration { return time.Hour }

func (w *ImportWorker) Work(ctx context.Context, job *river.Job[ImportArgs]) error {
	s, a := w.Customers, job.Args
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
	res, err := s.runImport(ctx, a, func(done int) error { return w.Runner.Progress(ctx, a.ID, a.JobID, done) })
	if errors.Is(err, shell.ErrCancelled) {
		return nil
	}
	return w.Runner.Finish(ctx, a.ID, a.JobID, res, err)
}

func yes(v string) *bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "yes", "true", "1", "y", "subscribed", "نعم":
		b := true
		return &b
	case "no", "false", "0", "n", "not_subscribed", "unsubscribed", "لا":
		b := false
		return &b
	}
	return nil
}

func (s *Service) runImport(ctx context.Context, a ImportArgs, progress func(int) error) (ImportResult, error) {
	res := ImportResult{Errors: []rowError{}}
	rc, err := s.openUpload(ctx, a.Input.AssetID)
	if err != nil {
		return res, err
	}
	defer rc.Close()
	cr, err := csvx.NewReader(rc)
	if err != nil {
		return res, err
	}
	header, err := cr.Read()
	if err != nil {
		return res, errs.Invalid("empty_file", "The file is empty or not a CSV.")
	}
	cols := csvx.Columns(header, csvFields)
	get := func(rec []string, f string) string {
		i, ok := cols[f]
		if !ok {
			return ""
		}
		return csvx.Cell(rec, i)
	}
	fail := func(row int, key, msg string) {
		if len(res.Errors) < 50 {
			res.Errors = append(res.Errors, rowError{Row: row, Key: key, Message: msg})
		}
	}
	for row := 2; ; row++ {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return res, err
		}
		in, addr := csvCustomer(rec, get)
		key := str(in.Email)
		if key == "" {
			key = str(in.Phone)
		}
		created, updated, addrErr, err := s.importRow(ctx, in, addr, a.Input.UpdateExisting)
		switch {
		case err != nil:
			res.Failed++
			fail(row, key, errMessage(err))
		case created:
			res.Created++
		case updated:
			res.Updated++
		default:
			res.Skipped++
		}
		if addrErr != nil && err == nil {
			fail(row, key, "Address skipped: "+errMessage(addrErr))
		}
		if (row-1)%100 == 0 {
			if err := progress(row - 1); err != nil {
				return res, err
			}
		}
	}
	return res, nil
}

func errMessage(err error) string {
	var e *errs.Error
	if errors.As(err, &e) {
		if len(e.Fields) > 0 {
			return e.Fields[0].Message
		}
		return e.Message
	}
	return "Unexpected error."
}

func csvCustomer(rec []string, get func([]string, string) string) (CustomerInput, *AddressInput) {
	opt := func(f string) *string {
		v := get(rec, f)
		return &v
	}
	in := CustomerInput{Email: opt("email"), Phone: opt("phone"), FirstName: opt("first_name"), LastName: opt("last_name"), Source: "import"}
	if v := get(rec, "note"); v != "" {
		in.Note = &v
	}
	if v := get(rec, "locale"); v != "" {
		in.Locale = &v
	}
	if v := get(rec, "tags"); v != "" {
		tags := strings.Split(v, ",")
		in.Tags = &tags
	}
	if b := yes(get(rec, "tax_exempt")); b != nil {
		in.TaxExempt = b
	}
	if b := yes(get(rec, "accepts_email")); b != nil && *b {
		in.EmailMarketing = &ConsentInput{State: "subscribed", OptInLevel: "unknown"}
	}
	if b := yes(get(rec, "accepts_sms")); b != nil && *b {
		in.SMSMarketing = &ConsentInput{State: "subscribed", OptInLevel: "unknown"}
	}
	var addr *AddressInput
	if get(rec, "address1") != "" || get(rec, "city") != "" {
		addr = &AddressInput{Default: true}
		addr.FirstName, addr.LastName = str(in.FirstName), str(in.LastName)
		addr.Company, addr.Address1, addr.Address2 = get(rec, "company"), get(rec, "address1"), get(rec, "address2")
		addr.City, addr.ProvinceCode, addr.CountryCode = get(rec, "city"), get(rec, "province"), get(rec, "country")
		addr.Zip, addr.Phone = get(rec, "zip"), get(rec, "address_phone")
	}
	return in, addr
}

// importRow creates or updates one customer in its own transaction (a bad
// row never undoes the others). An invalid address is skipped, not fatal:
// spreadsheets rarely carry Qatar or KSA address parts.
func (s *Service) importRow(ctx context.Context, in CustomerInput, addr *AddressInput, update bool) (created, updated bool, addrErr, err error) {
	var id uuid.UUID
	err = s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		email, ph, err := contact(ctx, in.Email, in.Phone)
		if err != nil {
			return err
		}
		var existing *customersdb.Customer
		if email != nil {
			if c, err := q.CustomerByEmail(ctx, email); err == nil {
				existing = &c
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		if existing == nil && ph != nil {
			if c, err := q.CustomerByPhone(ctx, ph); err == nil {
				existing = &c
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		switch {
		case existing == nil:
			c, err := s.create(ctx, tx, q, in)
			if err != nil {
				return err
			}
			id, created = c.ID, true
		case !update:
			return nil // skipped
		default:
			id, updated = existing.ID, true
		}
		if addr != nil {
			if err := s.checkAddress(ctx, addr); err != nil {
				addrErr = err
			} else if _, err := s.addAddress(ctx, tx, q, id, *addr); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil && updated {
		in.Email, in.Phone = nil, nil // matched on them; keep the stored values
		if in.FirstName != nil && *in.FirstName == "" {
			in.FirstName = nil
		}
		if in.LastName != nil && *in.LastName == "" {
			in.LastName = nil
		}
		_, err = s.Update(ctx, id, in)
	}
	return created, updated, addrErr, err
}

// ---------- export ----------

type ExportInput struct {
	IDs       []uuid.UUID `json:"ids,omitempty"`
	Query     string      `json:"q,omitempty"`
	Tag       string      `json:"tag,omitempty"`
	SegmentID *uuid.UUID  `json:"segment_id,omitempty"`
	Excel     bool        `json:"excel"` // UTF-8 BOM so Excel shows Arabic correctly
}

func (in ExportInput) filter() Filter {
	return Filter{IDs: in.IDs, Query: in.Query, Tag: in.Tag, SegmentID: in.SegmentID}
}

type ExportArgs struct {
	jobs.Store
	JobID     uuid.UUID       `json:"job_id"`
	Input     ExportInput     `json:"input"`
	Actor     audit.Actor     `json:"actor"`
	Effective authz.Effective `json:"effective"`
}

func (ExportArgs) Kind() string { return "customers.export" }

// StartExport queues a CSV export. Without customers.view_pii the file has
// masked contact details; more than 1,000 rows needs a recent sign-in.
func (s *Service) StartExport(ctx context.Context, in ExportInput) (uuid.UUID, error) {
	if err := authz.Require(ctx, authz.CustomersExport); err != nil {
		return uuid.Nil, err
	}
	e, _ := authz.FromContext(ctx)
	var jobID uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx, _ *customersdb.Queries) error {
		total, err := s.count(ctx, tx, in.filter())
		if err != nil {
			return err
		}
		if total > stepUpExportRows && s.ids != nil {
			if err := authz.RequireStepUp(ctx, s.ids); err != nil {
				return err
			}
		}
		if jobID, err = shell.StartJob(ctx, tx, "customers.export", int(total), in); err != nil {
			return err
		}
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, ExportArgs{Store: jobs.Store{ID: tx.StoreID()}, JobID: jobID, Input: in,
			Actor: audit.ActorFrom(ctx), Effective: e}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "customer.export_started", ResourceType: "bulk_job", ResourceID: jobID.String(),
			Metadata: map[string]any{"customers": total, "pii": authz.CanSeePII(ctx)}})
	})
	return jobID, err
}

type ExportWorker struct {
	river.WorkerDefaults[ExportArgs]
	Customers *Service
	Runner    shell.Runner
	Stores    *tenancy.Resolver
}

func (w *ExportWorker) Timeout(*river.Job[ExportArgs]) time.Duration { return 30 * time.Minute }

func (w *ExportWorker) Work(ctx context.Context, job *river.Job[ExportArgs]) error {
	s, a := w.Customers, job.Args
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
	res, err := s.runExport(ctx, a, func(done int) error { return w.Runner.Progress(ctx, a.ID, a.JobID, done) })
	if errors.Is(err, shell.ErrCancelled) {
		return nil
	}
	return w.Runner.Finish(ctx, a.ID, a.JobID, res, err)
}

type ExportResult struct {
	Customers int    `json:"customers"`
	File      string `json:"file"`
}

func exportRow(c Customer) []string {
	b := func(v bool) string {
		if v {
			return "yes"
		}
		return "no"
	}
	row := []string{c.ID.String(), c.FirstName, c.LastName, str(c.Email), b(c.AcceptsEmailMarketing), "", "", "", "", "", "", "", "",
		str(c.Phone), b(c.AcceptsSMSMarketing), c.AmountSpent, fmt.Sprint(c.OrdersCount), c.Note, b(c.TaxExempt), strings.Join(c.Tags, ", ")}
	if a := c.DefaultAddress; a != nil {
		copy(row[5:13], []string{a.Company, a.Address1, a.Address2, a.City, a.ProvinceCode, a.CountryCode, a.Zip, a.Phone})
	}
	return row
}

func (s *Service) runExport(ctx context.Context, a ExportArgs, progress func(int) error) (ExportResult, error) {
	var buf bytes.Buffer
	if a.Input.Excel {
		buf.WriteString("\ufeff")
	}
	w := csv.NewWriter(&buf)
	_ = w.Write(exportHeader)
	res := ExportResult{}
	f := a.Input.filter()
	f.Sort, f.Limit = "created_at", 250
	for {
		page, info, err := s.List(ctx, f)
		if err != nil {
			return res, err
		}
		for _, c := range page {
			_ = w.Write(exportRow(c))
		}
		res.Customers += len(page)
		if err := progress(res.Customers); err != nil {
			return res, err
		}
		if !info.HasNextPage {
			break
		}
		f.After = info.EndCursor
	}
	w.Flush()
	res.File = fmt.Sprintf("exports/%s/customers-%s.csv", a.ID, a.JobID)
	if err := s.media.Storage().Put(ctx, false, res.File, bytes.NewReader(buf.Bytes()), int64(buf.Len()),
		storage.PutOptions{ContentType: "text/csv; charset=utf-8"}); err != nil {
		return res, err
	}
	return res, nil
}

// FileURL returns a link to an export (24 hours) or an import's errors.
func (s *Service) FileURL(ctx context.Context, jobID uuid.UUID) (string, error) {
	if err := authz.Require(ctx, authz.CustomersExport); err != nil {
		return "", err
	}
	var key string
	err := s.inStore(ctx, func(tx db.TenantTx, _ *customersdb.Queries) error {
		j, err := shelldb.New(tx).GetBulkJob(ctx, jobID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("job_not_found", "Job not found.")
		}
		if err != nil {
			return err
		}
		var r map[string]any
		_ = json.Unmarshal(j.Result, &r)
		key, _ = r["file"].(string)
		if key == "" || !strings.HasPrefix(key, "exports/"+tx.StoreID().String()+"/customers-") {
			return errs.NotFound("file_not_found", "This job has no file.")
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "customer.export_downloaded", ResourceType: "bulk_job", ResourceID: jobID.String()})
	})
	if err != nil {
		return "", err
	}
	return s.media.Storage().PresignGet(ctx, false, key, "customers.csv", exportLinkTTL)
}
