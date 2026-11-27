package orders

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/idempotency"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes mounts orders, fulfillment, refunds and draft orders under
// /admin/v1/stores/{store_id} (specs 13 §9).
func (s *Service) StoreRoutes(rt *authz.Router) {
	view := authz.Decl{Permission: authz.OrdersView}
	edit := authz.Decl{Permission: authz.OrdersEdit}
	fulfil := authz.Decl{Permission: authz.OrdersFulfill}
	refund := authz.Decl{Permission: authz.OrdersRefund}
	create := authz.Decl{Permission: authz.OrdersCreate}
	idem := func(h http.HandlerFunc) http.HandlerFunc { return idempotency.Wrap(s.tdb, false, h) }

	rt.Get("/orders", view, s.httpList)
	// Customers' own changes (specs-v2/60): Settings > Checkout > Order changes.
	rt.Get("/settings/order-changes", authz.Decl{Permission: authz.SettingsCheckout}, s.httpChangeSettings)
	rt.Put("/settings/order-changes", authz.Decl{Permission: authz.SettingsCheckout}, s.httpUpdateChangeSettings)
	rt.Get("/orders/count", view, s.httpCount)
	rt.Post("/orders", create, idem(s.httpCreate))
	rt.Get("/orders/counts", view, s.httpCounts)
	rt.Get("/orders/carriers", view, s.httpCarriers)
	rt.Get("/orders/{id}", view, s.httpGet)
	rt.Get("/orders/{id}/transactions", view, s.httpTransactions)
	rt.Patch("/orders/{id}", edit, s.httpUpdate)
	rt.Get("/orders/{id}/timeline", view, s.httpTimeline)
	rt.Post("/orders/{id}/comments", view, s.httpComment)
	rt.Delete("/orders/{id}/comments/{event_id}", view, s.httpDeleteComment)
	rt.Post("/orders/{id}/mark-paid", edit, idem(s.httpMarkPaid))
	rt.Post("/orders/{id}/transactions", edit, idem(s.httpRecordTransaction))
	rt.Post("/orders/{id}/edits", edit, idem(s.httpEdit(false)))
	rt.Post("/orders/{id}/edits/calculate", authz.Decl{Permission: authz.OrdersEdit, NoAudit: true, Why: "read-only dry run"}, s.httpEdit(true))
	rt.Post("/orders/{id}/cancel", authz.Decl{Permission: authz.OrdersCancel}, idem(s.httpCancel))
	rt.Post("/orders/{id}/close", edit, s.httpArchive(true))
	rt.Post("/orders/{id}/reopen", edit, s.httpArchive(false))
	rt.Post("/orders/{id}/duplicate", create, s.httpDuplicate)
	rt.Post("/orders/{id}/fulfillments", fulfil, idem(s.httpFulfil))
	rt.Patch("/orders/{id}/fulfillments/{fulfillment_id}", fulfil, s.httpUpdateFulfillment)
	rt.Post("/orders/{id}/fulfillments/{fulfillment_id}/cancel", fulfil, s.httpCancelFulfillment)
	rt.Post("/orders/{id}/fulfillment-orders/{fo_id}/hold", fulfil, s.httpHold)
	rt.Post("/orders/{id}/fulfillment-orders/{fo_id}/release-hold", fulfil, s.httpReleaseHold)
	rt.Post("/orders/{id}/fulfillment-orders/{fo_id}/ready-for-pickup", fulfil, s.httpReadyForPickup)
	rt.Post("/orders/{id}/refunds/calculate", authz.Decl{Permission: authz.OrdersRefund, NoAudit: true, Why: "read-only dry run"}, s.httpCalculateRefund)
	rt.Post("/orders/{id}/refunds", refund, idem(s.httpRefund))

	rt.Get("/draft-orders", view, s.httpListDrafts)
	rt.Post("/draft-orders", create, idem(s.httpCreateDraft))
	rt.Post("/draft-orders/calculate", authz.Decl{Permission: authz.OrdersCreate, NoAudit: true, Why: "read-only price preview"}, s.httpCalculateDraft)
	rt.Get("/draft-orders/{id}", view, s.httpGetDraft)
	rt.Put("/draft-orders/{id}", create, s.httpUpdateDraft)
	rt.Delete("/draft-orders/{id}", create, s.httpDeleteDraft)
	rt.Post("/draft-orders/{id}/complete", create, idem(s.httpCompleteDraft))
	rt.Post("/draft-orders/{id}/payment-link", create, s.httpDraftPaymentLink)
	rt.Post("/draft-orders/{id}/send-invoice", create, s.httpSendDraftInvoice)
}

func pathID(r *http.Request, name string) (uuid.UUID, error) {
	v, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return v, errs.NotFound("not_found", "Not found.")
	}
	return v, nil
}

func respond(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, status, v)
}

// withIDs parses the named path ids, then runs fn.
func withIDs(names []string, fn func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out := make([]uuid.UUID, len(names))
		for i, n := range names {
			id, err := pathID(r, n)
			if err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			out[i] = id
		}
		fn(w, r, out)
	}
}

func decode[T any](w http.ResponseWriter, r *http.Request) (T, bool) {
	var in T
	if err := httpx.DecodeJSON(w, r, &in, 256<<10); err != nil {
		httpx.WriteError(w, r, err)
		return in, false
	}
	return in, true
}

// ---------- orders ----------

func parseTime(field, v string) (*time.Time, error) {
	if v == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		if t, err = time.Parse(time.DateOnly, v); err != nil {
			return nil, fieldErr(field, "invalid", "Use a date like 2026-10-08.")
		}
	}
	return &t, nil
}

func list(v string) []string {
	if v == "" {
		return nil
	}
	return strings.Split(v, ",")
}

func (s *Service) httpList(w http.ResponseWriter, r *http.Request) {
	f, err := orderFilterFrom(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, info, err := s.List(r.Context(), f)
	respond(w, r, http.StatusOK, map[string]any{"data": out, "page_info": info}, err)
}

func (s *Service) httpCounts(w http.ResponseWriter, r *http.Request) {
	out, err := s.Counts(r.Context())
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpCarriers(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": Carriers()})
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		o, err := s.Get(r.Context(), ids[0])
		respond(w, r, http.StatusOK, o, err)
	})(w, r)
}

// httpTransactions lists an order's payments and refunds.
func (s *Service) httpTransactions(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		o, err := s.Get(r.Context(), ids[0])
		respond(w, r, http.StatusOK, map[string]any{"data": o.Transactions}, err)
	})(w, r)
}

func (s *Service) httpUpdate(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		in, ok := decode[UpdateInput](w, r)
		if !ok {
			return
		}
		o, err := s.Update(r.Context(), ids[0], in)
		respond(w, r, http.StatusOK, o, err)
	})(w, r)
}

func (s *Service) httpChangeSettings(w http.ResponseWriter, r *http.Request) {
	out, err := s.GetChangeSettings(r.Context())
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpUpdateChangeSettings(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[ChangeSettings](w, r)
	if !ok {
		return
	}
	out, err := s.UpdateChangeSettings(r.Context(), in)
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpTimeline(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		out, err := s.Timeline(r.Context(), ids[0])
		respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
	})(w, r)
}

type commentInput struct {
	Body string `json:"body"`
}

func (s *Service) httpComment(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		in, ok := decode[commentInput](w, r)
		if !ok {
			return
		}
		e, err := s.Comment(r.Context(), ids[0], in.Body)
		respond(w, r, http.StatusCreated, e, err)
	})(w, r)
}

func (s *Service) httpDeleteComment(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id", "event_id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		if err := s.DeleteComment(r.Context(), ids[0], ids[1]); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})(w, r)
}

// httpRecordTransaction records a payment received (partial or in full).
func (s *Service) httpRecordTransaction(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		in, ok := decode[TransactionInput](w, r)
		if !ok {
			return
		}
		key := ""
		if k := r.Header.Get("Idempotency-Key"); k != "" {
			key = "txn:" + ids[0].String() + ":" + k
		}
		o, err := s.RecordTransaction(r.Context(), ids[0], in, key)
		respond(w, r, http.StatusCreated, o, err)
	})(w, r)
}

// httpEdit adds items or changes quantities; calculate only previews.
func (s *Service) httpEdit(preview bool) http.HandlerFunc {
	return withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		in, ok := decode[OrderEditInput](w, r)
		if !ok {
			return
		}
		o, err := s.EditOrder(r.Context(), ids[0], in, preview)
		respond(w, r, http.StatusOK, o, err)
	})
}

func (s *Service) httpMarkPaid(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		o, err := s.MarkAsPaid(r.Context(), ids[0])
		respond(w, r, http.StatusOK, o, err)
	})(w, r)
}

func (s *Service) httpCancel(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		in, ok := decode[CancelInput](w, r)
		if !ok {
			return
		}
		o, err := s.Cancel(r.Context(), ids[0], in)
		respond(w, r, http.StatusOK, o, err)
	})(w, r)
}

func (s *Service) httpArchive(archived bool) http.HandlerFunc {
	return withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		o, err := s.Archive(r.Context(), ids[0], archived)
		respond(w, r, http.StatusOK, o, err)
	})
}

func (s *Service) httpDuplicate(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		d, err := s.DuplicateAsDraft(r.Context(), ids[0])
		respond(w, r, http.StatusCreated, d, err)
	})(w, r)
}

// ---------- fulfillment ----------

func (s *Service) httpFulfil(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		in, ok := decode[FulfilInput](w, r)
		if !ok {
			return
		}
		o, err := s.Fulfil(r.Context(), ids[0], in)
		respond(w, r, http.StatusCreated, o, err)
	})(w, r)
}

func (s *Service) httpUpdateFulfillment(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id", "fulfillment_id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		in, ok := decode[ShipmentInput](w, r)
		if !ok {
			return
		}
		o, err := s.UpdateFulfillment(r.Context(), ids[0], ids[1], in)
		respond(w, r, http.StatusOK, o, err)
	})(w, r)
}

func (s *Service) httpCancelFulfillment(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id", "fulfillment_id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		o, err := s.CancelFulfillment(r.Context(), ids[0], ids[1])
		respond(w, r, http.StatusOK, o, err)
	})(w, r)
}

type holdInput struct {
	Reason string `json:"reason"`
	Note   string `json:"note"`
}

func (s *Service) httpHold(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id", "fo_id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		in, ok := decode[holdInput](w, r)
		if !ok {
			return
		}
		o, err := s.Hold(r.Context(), ids[0], ids[1], in.Reason, in.Note)
		respond(w, r, http.StatusOK, o, err)
	})(w, r)
}

func (s *Service) httpReleaseHold(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id", "fo_id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		o, err := s.ReleaseHold(r.Context(), ids[0], ids[1])
		respond(w, r, http.StatusOK, o, err)
	})(w, r)
}

type pickupInput struct {
	NotifyCustomer bool `json:"notify_customer"`
}

func (s *Service) httpReadyForPickup(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id", "fo_id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		in, ok := decode[pickupInput](w, r)
		if !ok {
			return
		}
		o, err := s.ReadyForPickup(r.Context(), ids[0], ids[1], in.NotifyCustomer)
		respond(w, r, http.StatusOK, o, err)
	})(w, r)
}

// ---------- refunds ----------

func (s *Service) httpCalculateRefund(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		in, ok := decode[RefundInput](w, r)
		if !ok {
			return
		}
		c, err := s.CalculateRefund(r.Context(), ids[0], in)
		respond(w, r, http.StatusOK, c, err)
	})(w, r)
}

func (s *Service) httpRefund(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		in, ok := decode[RefundInput](w, r)
		if !ok {
			return
		}
		if in.IdempotencyKey == "" {
			in.IdempotencyKey = r.Header.Get("Idempotency-Key")
		}
		o, err := s.CreateRefund(r.Context(), ids[0], in)
		respond(w, r, http.StatusCreated, o, err)
	})(w, r)
}

// ---------- draft orders ----------

func (s *Service) httpListDrafts(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := DraftFilter{Status: q.Get("status"), Query: q.Get("q")}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	f.Offset, _ = strconv.Atoi(q.Get("offset"))
	out, total, err := s.ListDrafts(r.Context(), f)
	respond(w, r, http.StatusOK, map[string]any{"data": out, "total": total}, err)
}

func (s *Service) httpCreateDraft(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[DraftInput](w, r)
	if !ok {
		return
	}
	d, err := s.SaveDraft(r.Context(), nil, in)
	respond(w, r, http.StatusCreated, d, err)
}

func (s *Service) httpCalculateDraft(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[DraftInput](w, r)
	if !ok {
		return
	}
	d, err := s.CalculateDraft(r.Context(), in)
	respond(w, r, http.StatusOK, d, err)
}

func (s *Service) httpGetDraft(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		d, err := s.GetDraft(r.Context(), ids[0])
		respond(w, r, http.StatusOK, d, err)
	})(w, r)
}

func (s *Service) httpUpdateDraft(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		in, ok := decode[DraftInput](w, r)
		if !ok {
			return
		}
		d, err := s.SaveDraft(r.Context(), &ids[0], in)
		respond(w, r, http.StatusOK, d, err)
	})(w, r)
}

func (s *Service) httpDeleteDraft(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		if err := s.DeleteDraft(r.Context(), ids[0]); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})(w, r)
}

func (s *Service) httpCompleteDraft(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		in, ok := decode[CompleteDraftInput](w, r)
		if !ok {
			return
		}
		o, err := s.CompleteDraft(r.Context(), ids[0], in)
		respond(w, r, http.StatusOK, o, err)
	})(w, r)
}

func (s *Service) httpDraftPaymentLink(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		d, err := s.DraftPaymentLink(r.Context(), ids[0])
		respond(w, r, http.StatusOK, d, err)
	})(w, r)
}

func (s *Service) httpSendDraftInvoice(w http.ResponseWriter, r *http.Request) {
	withIDs([]string{"id"}, func(w http.ResponseWriter, r *http.Request, ids []uuid.UUID) {
		in, ok := decode[SendInvoiceInput](w, r)
		if !ok {
			return
		}
		d, err := s.SendDraftInvoice(r.Context(), ids[0], in)
		respond(w, r, http.StatusOK, d, err)
	})(w, r)
}

func (s *Service) httpCount(w http.ResponseWriter, r *http.Request) {
	f, err := orderFilterFrom(r)
	var n int64
	if err == nil {
		n, err = s.Count(r.Context(), f)
	}
	respond(w, r, http.StatusOK, map[string]int64{"count": n}, err)
}

// orderFilterFrom reads the order list's filters (the list and its count).
func orderFilterFrom(r *http.Request) (Filter, error) {
	q := r.URL.Query()
	f := Filter{Tab: q.Get("tab"), Query: q.Get("q"), FinancialStatus: list(q.Get("financial_status")), FulfillmentStatus: list(q.Get("fulfillment_status")),
		State: q.Get("state"), DeliveryMethod: q.Get("delivery_method"), PaymentMethod: q.Get("payment_method"), Tag: q.Get("tag"),
		Sort: q.Get("sort"), After: q.Get("after")}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	var err error
	for _, p := range []struct {
		name string
		dst  **uuid.UUID
	}{{"customer_id", &f.CustomerID}, {"location_id", &f.LocationID}} {
		if v := q.Get(p.name); v != "" {
			id, perr := uuid.Parse(v)
			if perr != nil {
				return f, fieldErr(p.name, "invalid", "Invalid id.")
			}
			*p.dst = &id
		}
	}
	if f.ProcessedMin, err = parseTime("processed_at_min", q.Get("processed_at_min")); err == nil {
		f.ProcessedMax, err = parseTime("processed_at_max", q.Get("processed_at_max"))
	}
	if err != nil {
		return f, err
	}
	return f, nil
}

func (s *Service) httpCreate(w http.ResponseWriter, r *http.Request) {
	in, ok := decode[OrderCreateInput](w, r)
	if !ok {
		return
	}
	o, err := s.CreateOrder(r.Context(), in)
	respond(w, r, http.StatusCreated, o, err)
}
