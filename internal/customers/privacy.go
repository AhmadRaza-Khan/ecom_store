package customers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/customers/customersdb"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Download links for exports live 24 hours (specs 10 §9).
const exportLinkTTL = 24 * time.Hour

var ErrPrivacyRequestNotFound = errs.NotFound("privacy_request_not_found", "Request not found.")

type PrivacyRequest struct {
	ID           uuid.UUID  `json:"id"`
	CustomerID   uuid.UUID  `json:"customer_id"`
	CustomerName string     `json:"customer_name,omitempty"`
	Kind         string     `json:"kind"`   // export | erase
	Status       string     `json:"status"` // pending | processing | completed | cancelled | failed
	Source       string     `json:"source"` // customer | merchant
	HasFile      bool       `json:"has_file"`
	Error        string     `json:"error,omitempty"`
	RequestedAt  time.Time  `json:"requested_at"`
	CompletedAt  *time.Time `json:"completed_at"`
	result       map[string]any
}

func privacyView(r customersdb.PrivacyRequest) PrivacyRequest {
	out := PrivacyRequest{ID: r.ID, CustomerID: r.CustomerID, Kind: r.Kind, Status: r.Status, Source: r.Source,
		RequestedAt: r.RequestedAt, CompletedAt: r.CompletedAt}
	_ = json.Unmarshal(r.Result, &out.result)
	_, out.HasFile = out.result["file"].(string)
	out.Error, _ = out.result["error"].(string)
	return out
}

func (s *Service) newPrivacyRequest(ctx context.Context, tx db.TenantTx, q *customersdb.Queries, customerID uuid.UUID, kind, source, status string) (PrivacyRequest, error) {
	r, err := q.InsertPrivacyRequest(ctx, customersdb.InsertPrivacyRequestParams{StoreID: tx.StoreID(), ID: ids.New(), CustomerID: customerID,
		Kind: kind, Status: status, Source: source})
	if err != nil {
		return PrivacyRequest{}, err
	}
	if err := s.record(ctx, tx, customerID, "privacy."+kind+"_requested", map[string]any{"source": source}); err != nil {
		return PrivacyRequest{}, err
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: "privacy_request.created", ResourceType: "privacy_request", ResourceID: r.ID.String(),
		Metadata: map[string]any{"kind": kind, "source": source, "customer_id": customerID.String()}}); err != nil {
		return PrivacyRequest{}, err
	}
	return privacyView(r), nil
}

// Subscribe registers the worker-side reactions to customer events.
func (s *Service) Subscribe(bus *outbox.Bus) {
	// A buyer asked about their data: tell the store owner (email + admin).
	bus.Subscribe("customers.privacy_notify", "customer.data_requested", func(ctx context.Context, _ db.TenantTx, e outbox.Event) error {
		var d struct {
			Kind         string `json:"kind"`
			CustomerName string `json:"customer_name"`
		}
		if err := json.Unmarshal(e.Data, &d); err != nil || (d.Kind != "export" && d.Kind != "erase") {
			return nil //nolint:nilerr // malformed event: nothing to notify
		}
		return s.notify.NotifyOwner(ctx, e.StoreID, "customer_privacy_"+d.Kind, map[string]string{"customer": d.CustomerName})
	})
}

// PrivacyRequests lists requests (newest first).
func (s *Service) PrivacyRequests(ctx context.Context, status string, customerID *uuid.UUID) ([]PrivacyRequest, error) {
	if err := authz.Require(ctx, authz.CustomersView); err != nil {
		return nil, err
	}
	out := []PrivacyRequest{}
	err := s.inStore(ctx, func(_ db.TenantTx, q *customersdb.Queries) error {
		var st *string
		if status != "" {
			st = &status
		}
		rows, err := q.ListPrivacyRequests(ctx, customersdb.ListPrivacyRequestsParams{Status: st, CustomerID: customerID})
		if err != nil {
			return err
		}
		pii := authz.CanSeePII(ctx)
		for _, r := range rows {
			v := privacyView(r)
			if c, err := q.GetCustomerAny(ctx, r.CustomerID); err == nil {
				v.CustomerName = displayName(c.FirstName, c.LastName, c.Email, c.Phone)
				if !pii && joinName(c.FirstName, c.LastName) == "" {
					v.CustomerName = "•••"
				}
			}
			out = append(out, v)
		}
		return nil
	})
	return out, err
}

// ---------- erasure ----------

// Erase anonymizes a customer (specs 10 §5): contact details, addresses,
// notes, tags, metafields, sign-in data and timeline text go; the row stays
// so orders keep their customer for accounting, with personal data
// redacted (orders redact their own copies when module 13 lands).
func (s *Service) Erase(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.CustomersDelete); err != nil {
		return err
	}
	if s.ids != nil {
		if err := authz.RequireStepUp(ctx, s.ids); err != nil {
			return err
		}
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		c, err := mustGet(ctx, q, id)
		if err != nil {
			return err
		}
		if c.ErasedAt != nil {
			return errs.Conflict("customer_erased", "This customer's data was already erased.")
		}
		if err := s.erase(ctx, tx, q, id); err != nil {
			return err
		}
		// Close any open request; record the merchant's own otherwise.
		if r, err := q.PendingPrivacyRequest(ctx, customersdb.PendingPrivacyRequestParams{CustomerID: id, Kind: "erase"}); err == nil {
			if _, err := q.FinishPrivacyRequest(ctx, customersdb.FinishPrivacyRequestParams{ID: r.ID, Status: "completed", Result: []byte("{}")}); err != nil {
				return err
			}
		} else {
			r, err := q.InsertPrivacyRequest(ctx, customersdb.InsertPrivacyRequestParams{StoreID: tx.StoreID(), ID: ids.New(), CustomerID: id,
				Kind: "erase", Status: "completed", Source: "merchant"})
			if err != nil {
				return err
			}
			if _, err := q.FinishPrivacyRequest(ctx, customersdb.FinishPrivacyRequestParams{ID: r.ID, Status: "completed", Result: []byte("{}")}); err != nil {
				return err
			}
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "customer.erased", ResourceType: resourceCustomer, ResourceID: id.String()}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "customer.erased", id, nil)
	})
}

func (s *Service) erase(ctx context.Context, tx db.TenantTx, q *customersdb.Queries, id uuid.UUID) error {
	if err := s.revokeSessions(ctx, tx, q, id); err != nil {
		return err
	}
	for _, sql := range []string{
		"DELETE FROM customer_credentials WHERE customer_id = $1",
		"DELETE FROM customer_identities WHERE customer_id = $1",
		"DELETE FROM customer_tokens WHERE customer_id = $1",
		"DELETE FROM customer_tags WHERE customer_id = $1",
		"DELETE FROM segment_members WHERE customer_id = $1",
		// WhatsApp inbox (specs-v2/58): the chats with this customer.
		"UPDATE orders SET conversation_id = NULL WHERE conversation_id IN (SELECT id FROM conversations WHERE customer_id = $1)",
		"DELETE FROM conversation_messages WHERE conversation_id IN (SELECT id FROM conversations WHERE customer_id = $1)",
		"DELETE FROM conversations WHERE customer_id = $1",
	} {
		if _, err := tx.Exec(ctx, sql, id); err != nil {
			return err
		}
	}
	if err := q.DeleteAllAddresses(ctx, id); err != nil {
		return err
	}
	if err := q.BlankConsentIPs(ctx, id); err != nil {
		return err
	}
	if err := q.EraseEventText(ctx, id); err != nil {
		return err
	}
	if s.catalog != nil {
		if err := s.catalog.DeleteOwnerMetafields(ctx, tx, "customer", id); err != nil {
			return err
		}
	}
	if err := q.EraseCustomer(ctx, id); err != nil {
		return err
	}
	return s.record(ctx, tx, id, "privacy.erased", nil)
}

// ---------- data export ----------

// PrivacyExportArgs builds a customer's data file in the background.
type PrivacyExportArgs struct {
	jobs.Store
	RequestID uuid.UUID   `json:"request_id"`
	Actor     audit.Actor `json:"actor"`
}

func (PrivacyExportArgs) Kind() string { return "customers.privacy_export" }

// RequestExport prepares a customer's data file (merchant-initiated, or
// approving a buyer's request).
func (s *Service) RequestExport(ctx context.Context, customerID uuid.UUID) (PrivacyRequest, error) {
	if err := authz.Require(ctx, authz.CustomersExport); err != nil {
		return PrivacyRequest{}, err
	}
	if !authz.CanSeePII(ctx) {
		return PrivacyRequest{}, ErrPIIRequired
	}
	var out PrivacyRequest
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		if _, err := mustGet(ctx, q, customerID); err != nil {
			return err
		}
		r, err := q.PendingPrivacyRequest(ctx, customersdb.PendingPrivacyRequestParams{CustomerID: customerID, Kind: "export"})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			out, err = s.newPrivacyRequest(ctx, tx, q, customerID, "export", "merchant", "processing")
			if err != nil {
				return err
			}
		case err != nil:
			return err
		default:
			if _, err := q.FinishPrivacyRequest(ctx, customersdb.FinishPrivacyRequestParams{ID: r.ID, Status: "processing", Result: []byte("{}")}); err != nil {
				return err
			}
			out = privacyView(r)
			out.Status = "processing"
		}
		_, err = jobs.InsertForStore(ctx, s.jobs, tx, PrivacyExportArgs{Store: jobs.Store{ID: tx.StoreID()}, RequestID: out.ID, Actor: audit.ActorFrom(ctx)}, nil)
		return err
	})
	return out, err
}

// ResolvePrivacyRequest handles a buyer's request: approve runs it (erase
// needs customers.delete and a recent sign-in), cancel closes it.
func (s *Service) ResolvePrivacyRequest(ctx context.Context, id uuid.UUID, approve bool) (PrivacyRequest, error) {
	if err := authz.Require(ctx, authz.CustomersEdit); err != nil {
		return PrivacyRequest{}, err
	}
	var r customersdb.PrivacyRequest
	err := s.inStore(ctx, func(_ db.TenantTx, q *customersdb.Queries) error {
		var err error
		r, err = q.GetPrivacyRequest(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPrivacyRequestNotFound
		}
		if err == nil && r.Status != "pending" {
			return errs.Conflict("request_closed", "This request was already handled.")
		}
		return err
	})
	if err != nil {
		return PrivacyRequest{}, err
	}
	switch {
	case !approve:
		err = s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
			if r, err = q.FinishPrivacyRequest(ctx, customersdb.FinishPrivacyRequestParams{ID: id, Status: "cancelled", Result: []byte("{}")}); err != nil {
				return err
			}
			return audit.Write(ctx, tx, audit.Entry{Action: "privacy_request.cancelled", ResourceType: "privacy_request", ResourceID: id.String()})
		})
		return privacyView(r), err
	case r.Kind == "erase":
		if err := s.Erase(ctx, r.CustomerID); err != nil {
			return PrivacyRequest{}, err
		}
	default:
		if _, err := s.RequestExport(ctx, r.CustomerID); err != nil {
			return PrivacyRequest{}, err
		}
	}
	err = s.inStore(ctx, func(_ db.TenantTx, q *customersdb.Queries) error {
		r, err = q.GetPrivacyRequest(ctx, id)
		return err
	})
	return privacyView(r), err
}

// PrivacyExportWorker writes the export file and completes the request.
type PrivacyExportWorker struct {
	river.WorkerDefaults[PrivacyExportArgs]
	Customers *Service
	Stores    *tenancy.Resolver
}

func (w *PrivacyExportWorker) Work(ctx context.Context, job *river.Job[PrivacyExportArgs]) error {
	s, a := w.Customers, job.Args
	sc, err := w.Stores.ByID(ctx, a.ID)
	if err != nil {
		return err
	}
	ctx = tenancy.NewContext(audit.WithActor(ctx, a.Actor), sc)
	key, buildErr := s.buildExport(ctx, a.RequestID)
	return s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		status, result := "completed", map[string]any{"file": key}
		if buildErr != nil {
			if job.Attempt < job.MaxAttempts {
				return buildErr // retried
			}
			status, result = "failed", map[string]any{"error": "The export could not be built. Try again."}
		}
		raw, _ := json.Marshal(result)
		r, err := q.FinishPrivacyRequest(ctx, customersdb.FinishPrivacyRequestParams{ID: a.RequestID, Status: status, Result: raw})
		if err != nil {
			return err
		}
		if err := s.record(ctx, tx, r.CustomerID, "privacy.export_"+status, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "privacy_request." + status, ResourceType: "privacy_request", ResourceID: r.ID.String()})
	})
}

// buildExport collects everything stored about a customer into JSON.
func (s *Service) buildExport(ctx context.Context, requestID uuid.UUID) (string, error) {
	doc := map[string]any{"generated_at": time.Now().UTC(), "store": current(ctx).Name}
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		r, err := q.GetPrivacyRequest(ctx, requestID)
		if err != nil {
			return err
		}
		c, err := q.GetCustomerAny(ctx, r.CustomerID)
		if err != nil {
			return err
		}
		tags, err := q.CustomerTags(ctx, c.ID)
		if err != nil {
			return err
		}
		addrs, err := q.ListAddresses(ctx, c.ID)
		if err != nil {
			return err
		}
		consents, err := q.ListConsents(ctx, c.ID)
		if err != nil {
			return err
		}
		events, err := q.ListEvents(ctx, customersdb.ListEventsParams{CustomerID: c.ID, Lim: 1000})
		if err != nil {
			return err
		}
		view := customerView(c, tags, nil, true)
		view.Addresses = make([]Address, len(addrs))
		for i, a := range addrs {
			view.Addresses[i] = addressView(a, true)
		}
		doc["customer"] = view
		doc["marketing_consents"] = consents
		timeline := make([]map[string]any, 0, len(events))
		for _, e := range events {
			if e.Kind == "comment" {
				continue // staff notes about the customer are the store's records
			}
			timeline = append(timeline, map[string]any{"event": e.Verb, "at": e.CreatedAt})
		}
		doc["activity"] = timeline
		doc["orders"] = []any{} // module 13
		if s.catalog != nil {
			mf, err := s.catalog.OwnerMetafieldValues(ctx, tx, "customer", c.ID)
			if err != nil {
				return err
			}
			doc["metafields"] = mf
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	body, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return "", err
	}
	key := fmt.Sprintf("exports/%s/privacy-%s.json", current(ctx).ID, requestID)
	return key, s.media.Storage().Put(ctx, false, key, bytes.NewReader(body), int64(len(body)), storage.PutOptions{ContentType: "application/json"})
}

// PrivacyFileURL returns a 24-hour link to an export.
func (s *Service) PrivacyFileURL(ctx context.Context, id uuid.UUID) (string, error) {
	if err := authz.Require(ctx, authz.CustomersExport); err != nil {
		return "", err
	}
	if !authz.CanSeePII(ctx) {
		return "", ErrPIIRequired
	}
	var key string
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		r, err := q.GetPrivacyRequest(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPrivacyRequestNotFound
		}
		if err != nil {
			return err
		}
		v := privacyView(r)
		key, _ = v.result["file"].(string)
		if key == "" || !strings.HasPrefix(key, "exports/"+tx.StoreID().String()+"/") {
			return errs.NotFound("file_not_found", "This request has no file.")
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "privacy_request.downloaded", ResourceType: "privacy_request", ResourceID: id.String()})
	})
	if err != nil {
		return "", err
	}
	return s.media.Storage().PresignGet(ctx, false, key, "customer-data.json", exportLinkTTL)
}
