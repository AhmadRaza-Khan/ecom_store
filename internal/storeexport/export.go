// Package storeexport builds a merchant's full store export (specs 34 §5,
// 02 lifecycle): one zip with every table of the store's own data as JSON
// lines and as CSV. Credentials, Sooquna's platform records and transient
// state stay out (tables), and so do secret columns of exported tables.
package storeexport

import (
	"archive/zip"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/shell"
	"github.com/sooquna/sooquna/internal/shell/shelldb"
	"github.com/sooquna/sooquna/internal/tenancy"
)

type Service struct {
	tdb   *db.TenantDB
	jobs  *jobs.Client
	store *storage.Store
	log   *slog.Logger
}

func NewService(tdb *db.TenantDB, jc *jobs.Client, st *storage.Store, log *slog.Logger) *Service {
	return &Service{tdb: tdb, jobs: jc, store: st, log: log}
}

// SetStorage replaces the file store (tests).
func (s *Service) SetStorage(st *storage.Store) { s.store = st }

func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Post("/store-exports", authz.Decl{Permission: authz.StoreExport}, s.httpStart)
	rt.Get("/store-exports/{id}/download", authz.Decl{Permission: authz.StoreExport}, s.httpDownload)
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

type Args struct {
	jobs.Store
	JobID uuid.UUID   `json:"job_id"`
	Actor audit.Actor `json:"actor"`
}

func (Args) Kind() string { return "store.export" }

// Result is the job's result: the file and what's in it.
type Result struct {
	File   string `json:"file"`
	Tables int    `json:"tables"`
	Rows   int64  `json:"rows"`
	Bytes  int64  `json:"bytes"`
}

// Start queues an export of the current store.
func (s *Service) Start(ctx context.Context) (uuid.UUID, error) {
	if err := authz.Require(ctx, authz.StoreExport); err != nil {
		return uuid.Nil, err
	}
	var jobID uuid.UUID
	err := s.tdb.WithStore(ctx, current(ctx).ID, func(tx db.TenantTx) error {
		var err error
		if jobID, err = shell.StartJob(ctx, tx, "store.export", len(Exported()), nil); err != nil {
			return err
		}
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, Args{Store: jobs.Store{ID: tx.StoreID()}, JobID: jobID, Actor: audit.ActorFrom(ctx)}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "store.export_started", ResourceType: "bulk_job", ResourceID: jobID.String()})
	})
	return jobID, err
}

// FileURL is a short-lived download link for a finished export.
func (s *Service) FileURL(ctx context.Context, jobID uuid.UUID) (string, error) {
	if err := authz.Require(ctx, authz.StoreExport); err != nil {
		return "", err
	}
	var key string
	err := s.tdb.WithStore(ctx, current(ctx).ID, func(tx db.TenantTx) error {
		j, err := shelldb.New(tx).GetBulkJob(ctx, jobID)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && j.Kind != "store.export" {
			return errs.NotFound("job_not_found", "Export not found.")
		}
		if err != nil {
			return err
		}
		var r Result
		_ = json.Unmarshal(j.Result, &r)
		key = r.File
		return audit.Write(ctx, tx, audit.Entry{Action: "store.export_downloaded", ResourceType: "bulk_job", ResourceID: jobID.String()})
	})
	if err != nil {
		return "", err
	}
	if key == "" || !strings.HasPrefix(key, "exports/"+current(ctx).ID.String()+"/") {
		return "", errs.NotFound("file_not_found", "This export has no file yet.")
	}
	return s.store.PresignGet(ctx, false, key, "store-export-"+time.Now().UTC().Format("2006-01-02")+".zip", 5*time.Minute)
}

type Worker struct {
	river.WorkerDefaults[Args]
	Export *Service
	Runner shell.Runner
	Stores *tenancy.Resolver
}

func (w *Worker) Timeout(*river.Job[Args]) time.Duration { return time.Hour }

func (w *Worker) Work(ctx context.Context, job *river.Job[Args]) error {
	a := job.Args
	sc, err := w.Stores.ByID(ctx, a.ID)
	if err != nil {
		return err
	}
	ctx = tenancy.NewContext(audit.WithActor(ctx, a.Actor), sc)
	if err := w.Runner.Begin(ctx, a.ID, a.JobID); err != nil {
		if errors.Is(err, shell.ErrCancelled) {
			return nil
		}
		return err
	}
	res, err := w.Export.Build(ctx, a.ID, a.JobID, func(done int) error { return w.Runner.Progress(ctx, a.ID, a.JobID, done) })
	if errors.Is(err, shell.ErrCancelled) {
		return nil
	}
	return w.Runner.Finish(ctx, a.ID, a.JobID, res, err)
}

// Build writes the zip to a temporary file (exports can be large), then
// stores it privately under exports/{store}/.
func (s *Service) Build(ctx context.Context, storeID, jobID uuid.UUID, progress func(int) error) (Result, error) {
	f, err := os.CreateTemp("", "store-export-*.zip")
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	defer f.Close()

	res := Result{File: fmt.Sprintf("exports/%s/store-%s.zip", storeID, jobID)}
	zw := zip.NewWriter(f)
	readme, err := zw.Create("README.txt")
	if err != nil {
		return res, err
	}
	_, _ = io.WriteString(readme, readmeText(time.Now().UTC()))
	// One read-only snapshot: every file describes the same moment.
	err = s.tdb.WithStoreTx(ctx, storeID, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx db.TenantTx) error {
		for i, t := range Exported() {
			n, err := exportTable(ctx, tx, zw, t, tables[t].redact)
			if err != nil {
				return fmt.Errorf("%s: %w", t, err)
			}
			res.Tables++
			res.Rows += n
			if err := progress(i + 1); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	if err := zw.Close(); err != nil {
		return res, err
	}
	if res.Bytes, err = f.Seek(0, io.SeekEnd); err != nil {
		return res, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return res, err
	}
	err = s.store.Put(ctx, false, res.File, f, res.Bytes, storage.PutOptions{ContentType: "application/zip"})
	return res, err
}

// exportTable writes data/{table}.jsonl and csv/{table}.csv. A zip takes one
// file at a time: the JSON lines stream in, the CSV goes to a temporary file
// and is copied in after. row_to_json gives every column on every row, so the
// first row is the header.
func exportTable(ctx context.Context, tx db.TenantTx, zw *zip.Writer, table string, redact []string) (int64, error) {
	rows, err := tx.Query(ctx, `SELECT row_to_json(x) FROM `+pgx.Identifier{table}.Sanitize()+` x`) // nosemgrep: sql-string-concat -- table from the tables policy, sanitized
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	jw, err := zw.Create("data/" + table + ".jsonl")
	if err != nil {
		return 0, err
	}
	tmp, err := os.CreateTemp("", "export-*.csv")
	if err != nil {
		return 0, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	defer tmp.Close()
	cw := csv.NewWriter(tmp)
	var cols, rec []string
	var n int64
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return n, err
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(raw, &m); err != nil {
			return n, err
		}
		delete(m, "store_id")
		for _, c := range redact {
			delete(m, c)
		}
		line, err := json.Marshal(m)
		if err != nil {
			return n, err
		}
		if _, err := jw.Write(append(line, '\n')); err != nil {
			return n, err
		}
		if cols == nil {
			for c := range m {
				cols = append(cols, c)
			}
			slices.Sort(cols)
			rec = make([]string, len(cols))
			_ = cw.Write(cols)
		}
		for i, c := range cols {
			rec[i] = csvValue(m[c])
		}
		_ = cw.Write(rec)
		n++
	}
	if err := rows.Err(); err != nil {
		return n, err
	}
	cw.Flush()
	if err := cw.Error(); err != nil || n == 0 {
		return n, err
	}
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return n, err
	}
	cf, err := zw.Create("csv/" + table + ".csv")
	if err != nil {
		return n, err
	}
	_, err = io.Copy(cf, tmp)
	return n, err
}

// csvValue: strings unquoted, null empty, numbers and booleans as written,
// objects and arrays as JSON.
func csvValue(v json.RawMessage) string {
	if len(v) == 0 || string(v) == "null" {
		return ""
	}
	if v[0] == '"' {
		var s string
		if json.Unmarshal(v, &s) == nil {
			return s
		}
	}
	return string(v)
}

func readmeText(at time.Time) string {
	return `Sooquna store export, ` + at.Format(time.RFC1123) + `

data/<table>.jsonl  one JSON object per line: the complete record.
csv/<table>.csv     the same records as a spreadsheet (nested values as JSON).

Money is in minor units (e.g. 1050 = 10.50). Times are UTC (ISO 8601).
Product images and files are linked by their asset ids (data/assets.jsonl).
Passwords, access tokens, payment provider keys and other credentials are
not included. Your theme files download from Online store > Themes.
`
}

func (s *Service) httpStart(w http.ResponseWriter, r *http.Request) {
	id, err := s.Start(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"job_id": id})
}

func (s *Service) httpDownload(w http.ResponseWriter, r *http.Request) {
	jid, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, errs.NotFound("job_not_found", "Export not found."))
		return
	}
	u, err := s.FileURL(r.Context(), jid)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]string{"url": u})
}
