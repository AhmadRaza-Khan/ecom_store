package apps

// Bulk operations (30 §3): export a whole resource without paging through
// the rate limit. The export reads the public list endpoint as the app (same
// shapes, same scopes) and writes one JSON object per line to a private
// file; the result carries a signed download URL valid for 7 days.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/storage"
)

// bulkResources: list endpoint and the scope it needs.
var bulkResources = map[string]struct {
	path, scope string
	params      []string // filters the list endpoint takes
}{
	"products":     {"/products", "products", []string{"status", "vendor", "product_type", "q", "collection_id"}},
	"collections":  {"/collections", "products", []string{"q"}},
	"customers":    {"/customers", "customers", []string{"q", "segment_id"}},
	"orders":       {"/orders", "orders", []string{"q", "financial_status", "fulfillment_status", "state", "processed_at_min", "processed_at_max"}},
	"draft_orders": {"/draft-orders", "draft_orders", []string{"status", "q"}},
	"discounts":    {"/discounts", "discounts", []string{"q", "method", "status"}},
	"gift_cards":   {"/gift-cards", "gift_cards", []string{"q", "status"}},
	"returns":      {"/returns", "returns", []string{"status"}},
	"inventory":    {"/inventory", "inventory", []string{"location_id", "q"}},
}

const bulkURLTTL = 7 * 24 * time.Hour

type BulkOperation struct {
	ID          uuid.UUID         `json:"id"`
	Resource    string            `json:"resource"`
	Query       map[string]string `json:"query"`
	Status      string            `json:"status"`
	ObjectCount int               `json:"object_count"`
	FileSize    *int64            `json:"file_size"`
	URL         string            `json:"url,omitempty"`
	Error       string            `json:"error,omitempty"`
	CreatedAt   time.Time         `json:"created_at"`
	CompletedAt *time.Time        `json:"completed_at"`
}

type BulkInput struct {
	Resource string            `json:"resource"`
	Query    map[string]string `json:"query"`
}

func (s *Service) bulkView(ctx context.Context, op BulkOperation, key *string) BulkOperation {
	if op.Status == "completed" && key != nil && s.storage != nil && op.CompletedAt != nil && s.now().Sub(*op.CompletedAt) < bulkURLTTL {
		if u, err := s.storage.PresignGet(ctx, false, *key, op.Resource+".jsonl", bulkURLTTL-s.now().Sub(*op.CompletedAt)); err == nil {
			op.URL = u
		}
	}
	return op
}

const bulkCols = `id, resource, query, status, object_count, file_size, error, created_at, completed_at, file_key`

func (s *Service) scanBulk(ctx context.Context) func(r pgx.CollectableRow) (BulkOperation, error) {
	return func(r pgx.CollectableRow) (BulkOperation, error) {
		var op BulkOperation
		var key *string
		err := r.Scan(&op.ID, &op.Resource, &op.Query, &op.Status, &op.ObjectCount, &op.FileSize, &op.Error, &op.CreatedAt, &op.CompletedAt, &key)
		return s.bulkView(ctx, op, key), err
	}
}

// caller is who's asking: an app, or staff in admin (their own exports).
func appOf(ctx context.Context) *uuid.UUID {
	if c, ok := CallerFrom(ctx); ok && c.AppID != uuid.Nil {
		return &c.AppID
	}
	return nil
}

func (s *Service) StartBulk(ctx context.Context, in BulkInput) (BulkOperation, error) {
	res, ok := bulkResources[in.Resource]
	if !ok {
		return BulkOperation{}, fieldErr("resource", "invalid", "Unknown resource.")
	}
	c, isApp := CallerFrom(ctx)
	if !isApp || c.AppID == uuid.Nil {
		return BulkOperation{}, errs.Forbidden("apps_only", "Bulk operations are for apps.")
	}
	if !authz.HasScope(c.Scopes, res.scope, false) {
		return BulkOperation{}, errScope
	}
	query := map[string]string{}
	for k, v := range in.Query {
		if !slices.Contains(res.params, k) {
			return BulkOperation{}, fieldErr("query."+k, "invalid", "Unknown filter "+k+".")
		}
		query[k] = v
	}
	return s.startBulk(ctx, c, in.Resource, query)
}

func (s *Service) startBulk(ctx context.Context, c Caller, resource string, query map[string]string) (BulkOperation, error) {
	var op BulkOperation
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var running bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bulk_operations WHERE app_id = $1 AND status IN ('created', 'running'))`, c.AppID).
			Scan(&running); err != nil {
			return err
		}
		if running {
			return errs.Conflict("bulk_running", "A bulk operation is already running for this app. Wait for it or cancel it.")
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO bulk_operations (store_id, id, app_id, resource, query) VALUES ($1, $2, $3, $4, $5)`,
			tx.StoreID(), id, c.AppID, resource, query); err != nil {
			return err
		}
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, BulkArgs{Store: jobs.Store{ID: tx.StoreID()}, OperationID: id}, nil); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "bulk_operation.created", ResourceType: "bulk_operation", ResourceID: id.String(),
			Metadata: map[string]any{"resource": resource}}); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+bulkCols+` FROM bulk_operations WHERE id = $1`, id)
		if err != nil {
			return err
		}
		op, err = pgx.CollectExactlyOneRow(rows, s.scanBulk(ctx))
		return err
	})
	return op, err
}

// GraphQL bulk operations (specs-v2/56): the query is checked and run by
// the GraphQL package (SetGraphQLBulk), one at a time per app like exports.
type graphqlBulk struct {
	validate func(query string) error
	run      func(ctx context.Context, query string, emit func(line []byte) error) (int, error)
}

// SetGraphQLBulk connects the Admin GraphQL schema's bulk runner.
func (s *Service) SetGraphQLBulk(validate func(string) error, run func(context.Context, string, func([]byte) error) (int, error)) {
	s.gqlBulk = &graphqlBulk{validate: validate, run: run}
}

// StartGraphQLBulk queues a bulk query (bulkOperationRunQuery).
func (s *Service) StartGraphQLBulk(ctx context.Context, query string) (BulkOperation, error) {
	c, isApp := CallerFrom(ctx)
	if !isApp || c.AppID == uuid.Nil {
		return BulkOperation{}, errs.Forbidden("apps_only", "Bulk operations are for apps.")
	}
	if s.gqlBulk == nil {
		return BulkOperation{}, errs.Unavailable("bulk_unavailable", "Bulk queries aren't available.", nil)
	}
	if len(query) > 20_000 {
		return BulkOperation{}, fieldErr("query", "too_long", "The query is too long.")
	}
	if err := s.gqlBulk.validate(query); err != nil {
		return BulkOperation{}, err
	}
	return s.startBulk(ctx, c, "graphql", map[string]string{"graphql": query})
}

func (s *Service) BulkOperations(ctx context.Context) ([]BulkOperation, error) {
	app := appOf(ctx)
	if app == nil {
		return nil, errs.Forbidden("apps_only", "Bulk operations are for apps.")
	}
	var out []BulkOperation
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+bulkCols+` FROM bulk_operations WHERE app_id = $1 ORDER BY created_at DESC LIMIT 50`, *app)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, s.scanBulk(ctx))
		return err
	})
	if out == nil {
		out = []BulkOperation{}
	}
	return out, err
}

func (s *Service) BulkOperation(ctx context.Context, id uuid.UUID) (BulkOperation, error) {
	app := appOf(ctx)
	if app == nil {
		return BulkOperation{}, errs.Forbidden("apps_only", "Bulk operations are for apps.")
	}
	var op BulkOperation
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+bulkCols+` FROM bulk_operations WHERE id = $1 AND app_id = $2`, id, *app)
		if err != nil {
			return err
		}
		op, err = pgx.CollectExactlyOneRow(rows, s.scanBulk(ctx))
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("bulk_operation_not_found", "Bulk operation not found.")
		}
		return err
	})
	return op, err
}

func (s *Service) CancelBulk(ctx context.Context, id uuid.UUID) (BulkOperation, error) {
	app := appOf(ctx)
	if app == nil {
		return BulkOperation{}, errs.Forbidden("apps_only", "Bulk operations are for apps.")
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE bulk_operations SET status = 'canceled', completed_at = now() WHERE id = $1 AND app_id = $2
			AND status IN ('created', 'running')`, id, *app); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "bulk_operation.canceled", ResourceType: "bulk_operation", ResourceID: id.String()})
	})
	if err != nil {
		return BulkOperation{}, err
	}
	return s.BulkOperation(ctx, id)
}

// BulkArgs runs one export.
type BulkArgs struct {
	jobs.Store
	OperationID uuid.UUID `json:"operation_id"`
}

func (BulkArgs) Kind() string { return "apps.bulk" }

type BulkWorker struct {
	river.WorkerDefaults[BulkArgs]
	Apps *Service
}

func (w *BulkWorker) Timeout(*river.Job[BulkArgs]) time.Duration { return 2 * time.Hour }

func (w *BulkWorker) Work(ctx context.Context, j *river.Job[BulkArgs]) error {
	s := w.Apps
	ctx, err := s.forStore(ctx, j.Args.ID)
	if err != nil {
		return err
	}
	runErr := s.runBulk(ctx, j.Args.ID, j.Args.OperationID)
	if runErr != nil {
		_ = s.tdb.WithStore(ctx, j.Args.ID, func(tx db.TenantTx) error {
			var app *uuid.UUID
			err := tx.QueryRow(ctx, `UPDATE bulk_operations SET status = 'failed', error = $2, completed_at = now() WHERE id = $1 AND status = 'running'
				RETURNING app_id`, j.Args.OperationID, runErr.Error()).Scan(&app)
			if err != nil {
				return err
			}
			return s.bulkFinished(ctx, tx, j.Args.OperationID, app, "failed", runErr.Error())
		})
	}
	return nil
}

func (s *Service) runBulk(ctx context.Context, storeID, opID uuid.UUID) error {
	var resource string
	var query map[string]string
	var appID uuid.UUID
	var scopes []string
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		err := tx.QueryRow(ctx, `UPDATE bulk_operations b SET status = 'running' FROM apps a
			WHERE b.id = $1 AND b.status = 'created' AND a.store_id = b.store_id AND a.id = b.app_id AND a.status = 'active'
			RETURNING b.resource, b.query, b.app_id, a.scopes`, opID).Scan(&resource, &query, &appID, &scopes)
		if errors.Is(err, pgx.ErrNoRows) {
			return errSkip
		}
		return err
	})
	if errors.Is(err, errSkip) {
		return nil
	}
	if err != nil {
		return err
	}
	if s.fetch == nil || s.storage == nil {
		return errors.New("bulk operations aren't configured")
	}
	res := bulkResources[resource]
	c, eff := callerFor(storeID, subRow{AppID: &appID, Scopes: scopes}, CurrentVersion)
	ctx = WithCaller(ctx, c)
	f, err := os.CreateTemp("", "bulk-*.jsonl")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	bw := bufio.NewWriter(f)
	count, cursor := 0, ""
	if resource == "graphql" {
		if s.gqlBulk == nil {
			return errors.New("bulk queries aren't configured")
		}
		gctx := authz.WithEffective(ctx, eff)
		gctx = audit.WithActor(gctx, audit.Actor{Type: "api_client", ID: appID.String(), Name: c.AppName})
		lines := 0
		count, err = s.gqlBulk.run(gctx, query["graphql"], func(line []byte) error {
			if lines++; lines%5000 == 0 && s.canceled(ctx, storeID, opID) {
				return errBulkCanceled
			}
			_, err := bw.Write(append(line, '\n'))
			return err
		})
		if errors.Is(err, errBulkCanceled) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	for page := 0; page < 100000 && resource != "graphql"; page++ {
		if page%20 == 0 && s.canceled(ctx, storeID, opID) {
			return nil
		}
		q := url.Values{"limit": {"250"}}
		for k, v := range query {
			q.Set(k, v)
		}
		if cursor != "" {
			q.Set("after", cursor)
		}
		status, body, err := s.fetch(ctx, eff, res.path+"?"+q.Encode())
		if err != nil {
			return err
		}
		if status != http.StatusOK {
			return fmt.Errorf("reading %s: status %d", resource, status)
		}
		var pageBody struct {
			Data     []json.RawMessage `json:"data"`
			PageInfo struct {
				HasNext bool   `json:"has_next_page"`
				Cursor  string `json:"end_cursor"`
			} `json:"page_info"`
		}
		if err := json.Unmarshal(body, &pageBody); err != nil {
			return err
		}
		for _, item := range pageBody.Data {
			if _, err := bw.Write(append(item, '\n')); err != nil {
				return err
			}
			count++
		}
		if !pageBody.PageInfo.HasNext || pageBody.PageInfo.Cursor == "" || pageBody.PageInfo.Cursor == cursor {
			break
		}
		cursor = pageBody.PageInfo.Cursor
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	size, err := f.Seek(0, 1)
	if err != nil {
		return err
	}
	if _, err := f.Seek(0, 0); err != nil {
		return err
	}
	key := "stores/" + storeID.String() + "/bulk/" + opID.String() + ".jsonl"
	if err := s.storage.Put(ctx, false, key, f, size, storage.PutOptions{ContentType: "application/jsonl"}); err != nil {
		return err
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE bulk_operations SET status = 'completed', object_count = $2, file_key = $3, file_size = $4, completed_at = now()
			WHERE id = $1 AND status = 'running'`, opID, count, key, size)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return s.bulkFinished(ctx, tx, opID, &appID, "completed", "")
	})
}

var errBulkCanceled = errors.New("canceled")

// bulkFinished emits bulk_operation.finished (the bulk_operations/finish
// webhook, sent only to the app that started it).
func (s *Service) bulkFinished(ctx context.Context, tx db.TenantTx, opID uuid.UUID, app *uuid.UUID, status, errText string) error {
	data := map[string]any{"admin_graphql_api_id": "gid://sooquna/BulkOperation/" + opID.String(), "status": status,
		"completed_at": s.now().UTC(), "app_id": app}
	if errText != "" {
		data["error_code"] = "INTERNAL_SERVER_ERROR"
	}
	return s.events.Emit(ctx, tx, "bulk_operation.finished", outbox.Resource{Type: "bulk_operation", ID: opID.String()}, data)
}

var errSkip = errors.New("skip")

func (s *Service) canceled(ctx context.Context, storeID, opID uuid.UUID) bool {
	var status string
	_ = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT status FROM bulk_operations WHERE id = $1`, opID).Scan(&status)
	})
	return status == "canceled"
}
