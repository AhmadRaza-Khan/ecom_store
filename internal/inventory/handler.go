package inventory

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/idempotency"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/httpx"
	"github.com/ecom-platform/ecom/internal/platform/storage"
)

func (s *Service) StoreRoutes(rt *authz.Router) {
	view, adjust := authz.Decl{Permission: authz.InventoryView}, authz.Decl{Permission: authz.InventoryAdjust}
	settings := authz.Decl{Permission: authz.SettingsGeneral}
	transfer, purchasing := authz.Decl{Permission: authz.InventoryTransfer}, authz.Decl{Permission: authz.PurchaseOrdersManage}
	idem := func(h http.HandlerFunc) http.HandlerFunc { return idempotency.Wrap(s.tdb, true, h) }

	rt.Get("/inventory", view, s.httpList)
	rt.Get("/inventory/levels", view, s.httpLevels)
	rt.Get("/inventory/export", view, s.httpExport)
	rt.Post("/inventory/imports", adjust, s.httpImport)
	rt.Post("/inventory/adjust", adjust, idem(s.httpAdjust))
	rt.Post("/inventory/move", adjust, idem(s.httpMove))
	rt.Patch("/inventory/items/{id}", adjust, s.httpUpdateItem)
	rt.Get("/inventory/items/{id}/history", view, s.httpHistory)
	rt.Get("/inventory/settings", view, s.httpSettings)
	rt.Patch("/inventory/settings", settings, s.httpUpdateSettings)

	rt.Get("/locations", authz.Decl{AnyMember: true}, s.httpLocations) // permission checked in the service
	rt.Post("/locations", settings, s.httpCreateLocation)
	rt.Get("/locations/{id}", authz.Decl{AnyMember: true}, s.httpLocation)
	rt.Patch("/locations/{id}", settings, s.httpUpdateLocation)
	rt.Post("/locations/{id}/activate", settings, s.httpLocationActive(true))
	rt.Post("/locations/{id}/deactivate", settings, s.httpLocationActive(false))
	rt.Delete("/locations/{id}", settings, s.httpDeleteLocation)

	rt.Get("/inventory-transfers", view, s.httpTransfers)
	rt.Post("/inventory-transfers", transfer, s.httpCreateTransfer)
	rt.Get("/inventory-transfers/{id}", view, s.httpTransfer)
	rt.Put("/inventory-transfers/{id}", transfer, s.httpUpdateTransfer)
	rt.Delete("/inventory-transfers/{id}", transfer, s.httpDeleteTransfer)
	rt.Post("/inventory-transfers/{id}/ship", transfer, idem(s.httpTransferAction(s.ShipTransfer)))
	rt.Post("/inventory-transfers/{id}/receive", transfer, idem(s.httpReceiveTransfer))
	rt.Post("/inventory-transfers/{id}/cancel", transfer, s.httpTransferAction(s.CancelTransfer))

	rt.Get("/suppliers", purchasing, s.httpSuppliers)
	rt.Post("/suppliers", purchasing, s.httpSaveSupplier(false))
	rt.Put("/suppliers/{id}", purchasing, s.httpSaveSupplier(true))
	rt.Delete("/suppliers/{id}", purchasing, s.httpDeleteSupplier)

	rt.Get("/purchase-orders", purchasing, s.httpPurchaseOrders)
	rt.Post("/purchase-orders", purchasing, s.httpCreatePO)
	rt.Get("/purchase-orders/{id}", purchasing, s.httpPO)
	rt.Put("/purchase-orders/{id}", purchasing, s.httpUpdatePO)
	rt.Delete("/purchase-orders/{id}", purchasing, s.httpDeletePO)
	rt.Get("/purchase-orders/{id}/pdf", purchasing, s.httpPOPDF)
	rt.Post("/purchase-orders/{id}/order", purchasing, idem(s.httpPOAction(s.MarkOrdered)))
	rt.Post("/purchase-orders/{id}/receive", purchasing, idem(s.httpReceivePO))
	rt.Post("/purchase-orders/{id}/close", purchasing, s.httpPOAction(s.ClosePurchaseOrder))

	rt.Get("/stock-counts", view, s.httpCounts)
	rt.Post("/stock-counts", adjust, s.httpCreateCount)
	rt.Get("/stock-counts/{id}", view, s.httpCount)
	countEntry := authz.Decl{Permission: authz.InventoryAdjust, NoAudit: true, Why: "count entries; applying the count is audited"}
	rt.Post("/stock-counts/{id}/counts", countEntry, s.httpRecordCounts)
	rt.Post("/stock-counts/{id}/scan", countEntry, s.httpScan)
	rt.Post("/stock-counts/{id}/apply", adjust, s.httpCountAction(s.ApplyCount))
	rt.Post("/stock-counts/{id}/cancel", adjust, s.httpCountAction(s.CancelCount))
}

func pathID(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return id, errs.NotFound("not_found", "Not found.")
	}
	return id, nil
}

func respond(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, wrap(err))
		return
	}
	if v == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	httpx.WriteJSON(w, status, v)
}

func decode[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var in T
	err := httpx.DecodeJSON(w, r, &in, 2<<20)
	return in, err
}

func optUUID(r *http.Request, name string) (*uuid.UUID, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return nil, nil
	}
	id, err := uuid.Parse(v)
	if err != nil {
		return nil, errs.Invalid("invalid_"+name, name+" must be a UUID.")
	}
	return &id, nil
}

func levelsJSON(m map[key]Level) map[string]any {
	out := make([]Level, 0, len(m))
	for _, l := range m {
		out = append(out, l)
	}
	return map[string]any{"levels": out}
}

// ---------- inventory ----------

func (s *Service) httpList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	loc, err := optUUID(r, "location_id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	f := ListFilter{LocationID: loc, Query: q.Get("q"), LowStock: q.Get("low_stock") == "true", OutOfStock: q.Get("out_of_stock") == "true",
		Vendor: q.Get("vendor"), ProductType: q.Get("product_type"), Limit: limit, After: q.Get("after")}
	rows, info, err := s.List(r.Context(), f)
	respond(w, r, http.StatusOK, map[string]any{"data": rows, "page_info": info}, err)
}

func (s *Service) httpLevels(w http.ResponseWriter, r *http.Request) {
	var items []uuid.UUID
	for _, p := range strings.Split(r.URL.Query().Get("item_ids"), ",") {
		if p == "" {
			continue
		}
		id, err := uuid.Parse(p)
		if err != nil {
			respond(w, r, 0, nil, errs.Invalid("invalid_item_ids", "item_ids must be UUIDs."))
			return
		}
		items = append(items, id)
	}
	if len(items) == 0 || len(items) > 2000 {
		respond(w, r, 0, nil, errs.Invalid("invalid_item_ids", "Send 1 to 2000 item ids."))
		return
	}
	out, err := s.ItemLevels(r.Context(), items)
	respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpExport(w http.ResponseWriter, r *http.Request) {
	loc, err := optUUID(r, "location_id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", storage.Attachment("inventory.csv"))
	if err := s.ExportCSV(r.Context(), w, loc); err != nil {
		s.log.WarnContext(r.Context(), "inventory export failed", "error", err)
	}
}

func (s *Service) httpImport(w http.ResponseWriter, r *http.Request) {
	in, err := decode[ImportInput](w, r)
	var job uuid.UUID
	if err == nil {
		job, err = s.StartImport(r.Context(), in)
	}
	respond(w, r, http.StatusAccepted, map[string]any{"job_id": job}, err)
}

func (s *Service) httpAdjust(w http.ResponseWriter, r *http.Request) {
	in, err := decode[struct {
		Changes []AdjustInput `json:"changes"`
	}](w, r)
	var out map[key]Level
	if err == nil {
		out, err = s.Adjust(r.Context(), in.Changes)
	}
	respond(w, r, http.StatusOK, levelsJSON(out), err)
}

func (s *Service) httpMove(w http.ResponseWriter, r *http.Request) {
	in, err := decode[MoveInput](w, r)
	var out map[key]Level
	if err == nil {
		out, err = s.Move(r.Context(), in)
	}
	respond(w, r, http.StatusOK, levelsJSON(out), err)
}

func (s *Service) httpUpdateItem(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[ItemUpdate](w, r)
	if err == nil {
		err = s.UpdateItem(r.Context(), id, in)
	}
	respond(w, r, 0, nil, err)
}

func (s *Service) httpHistory(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	loc, err := optUUID(r, "location_id")
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	rows, info, err := s.History(r.Context(), id, loc, limit, r.URL.Query().Get("after"))
	respond(w, r, http.StatusOK, map[string]any{"data": rows, "page_info": info}, err)
}

func (s *Service) httpSettings(w http.ResponseWriter, r *http.Request) {
	out, err := s.Settings(r.Context())
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpUpdateSettings(w http.ResponseWriter, r *http.Request) {
	in, err := decode[Settings](w, r)
	var out Settings
	if err == nil {
		out, err = s.UpdateSettings(r.Context(), in)
	}
	respond(w, r, http.StatusOK, out, err)
}

// ---------- locations ----------

func (s *Service) httpLocations(w http.ResponseWriter, r *http.Request) {
	out, err := s.Locations(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpLocation(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	var out Location
	if err == nil {
		out, err = s.Location(r.Context(), id)
	}
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpCreateLocation(w http.ResponseWriter, r *http.Request) {
	in, err := decode[LocationInput](w, r)
	var out Location
	if err == nil {
		out, err = s.CreateLocation(r.Context(), in)
	}
	respond(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpUpdateLocation(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[LocationInput](w, r)
	var out Location
	if err == nil {
		out, err = s.UpdateLocation(r.Context(), id, in)
	}
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpLocationActive(active bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		var out Location
		if err == nil {
			out, err = s.SetLocationActive(r.Context(), id, active)
		}
		respond(w, r, http.StatusOK, out, err)
	}
}

func (s *Service) httpDeleteLocation(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.DeleteLocation(r.Context(), id)
	}
	respond(w, r, 0, nil, err)
}

// ---------- transfers ----------

func listParams(r *http.Request) (string, int, int) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	return q.Get("status"), limit, offset
}

func (s *Service) httpTransfers(w http.ResponseWriter, r *http.Request) {
	st, limit, offset := listParams(r)
	out, err := s.ListTransfers(r.Context(), st, limit, offset)
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpCreateTransfer(w http.ResponseWriter, r *http.Request) {
	in, err := decode[TransferInput](w, r)
	var out Transfer
	if err == nil {
		out, err = s.CreateTransfer(r.Context(), in)
	}
	respond(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpTransfer(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	var out Transfer
	if err == nil {
		out, err = s.GetTransfer(r.Context(), id)
	}
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpUpdateTransfer(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[TransferInput](w, r)
	var out Transfer
	if err == nil {
		out, err = s.UpdateTransfer(r.Context(), id, in)
	}
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpDeleteTransfer(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.DeleteTransfer(r.Context(), id)
	}
	respond(w, r, 0, nil, err)
}

func (s *Service) httpTransferAction(fn func(ctx context.Context, id uuid.UUID) (Transfer, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		var out Transfer
		if err == nil {
			out, err = fn(r.Context(), id)
		}
		respond(w, r, http.StatusOK, out, err)
	}
}

func (s *Service) httpReceiveTransfer(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[struct {
		Lines []ReceiveLine `json:"lines"`
	}](w, r)
	var out Transfer
	if err == nil {
		out, err = s.ReceiveTransfer(r.Context(), id, in.Lines)
	}
	respond(w, r, http.StatusOK, out, err)
}

// ---------- suppliers & purchase orders ----------

func (s *Service) httpSuppliers(w http.ResponseWriter, r *http.Request) {
	out, err := s.Suppliers(r.Context())
	respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpSaveSupplier(update bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var id *uuid.UUID
		if update {
			pid, err := pathID(r)
			if err != nil {
				respond(w, r, 0, nil, err)
				return
			}
			id = &pid
		}
		in, err := decode[SupplierInput](w, r)
		var out Supplier
		if err == nil {
			out, err = s.SaveSupplier(r.Context(), id, in)
		}
		status := http.StatusOK
		if !update {
			status = http.StatusCreated
		}
		respond(w, r, status, out, err)
	}
}

func (s *Service) httpDeleteSupplier(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.DeleteSupplier(r.Context(), id)
	}
	respond(w, r, 0, nil, err)
}

func (s *Service) httpPurchaseOrders(w http.ResponseWriter, r *http.Request) {
	st, limit, offset := listParams(r)
	out, err := s.ListPurchaseOrders(r.Context(), st, limit, offset)
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpCreatePO(w http.ResponseWriter, r *http.Request) {
	in, err := decode[POInput](w, r)
	var out PurchaseOrder
	if err == nil {
		out, err = s.CreatePurchaseOrder(r.Context(), in)
	}
	respond(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpPO(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	var out PurchaseOrder
	if err == nil {
		out, err = s.GetPurchaseOrder(r.Context(), id)
	}
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpUpdatePO(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[POInput](w, r)
	var out PurchaseOrder
	if err == nil {
		out, err = s.UpdatePurchaseOrder(r.Context(), id, in)
	}
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpDeletePO(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err == nil {
		err = s.DeletePurchaseOrder(r.Context(), id)
	}
	respond(w, r, 0, nil, err)
}

func (s *Service) httpPOAction(fn func(ctx context.Context, id uuid.UUID) (PurchaseOrder, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		var out PurchaseOrder
		if err == nil {
			out, err = fn(r.Context(), id)
		}
		respond(w, r, http.StatusOK, out, err)
	}
}

func (s *Service) httpReceivePO(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[POReceiveInput](w, r)
	var out PurchaseOrder
	if err == nil {
		out, err = s.ReceivePurchaseOrder(r.Context(), id, in)
	}
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpPOPDF(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	var body []byte
	var name string
	if err == nil {
		body, name, err = s.PurchaseOrderPDF(r.Context(), id)
	}
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", storage.Attachment(name))
	_, _ = w.Write(body) //nolint:gosec // G705: a PDF rendered by Gotenberg, served as an attachment with nosniff
}

// ---------- counts ----------

func (s *Service) httpCounts(w http.ResponseWriter, r *http.Request) {
	_, limit, offset := listParams(r)
	out, err := s.ListCounts(r.Context(), limit, offset)
	respond(w, r, http.StatusOK, map[string]any{"data": out}, err)
}

func (s *Service) httpCreateCount(w http.ResponseWriter, r *http.Request) {
	in, err := decode[CountInput](w, r)
	var out StockCount
	if err == nil {
		out, err = s.CreateCount(r.Context(), in)
	}
	respond(w, r, http.StatusCreated, out, err)
}

func (s *Service) httpCount(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	var out StockCount
	if err == nil {
		out, err = s.GetCount(r.Context(), id)
	}
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpRecordCounts(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[struct {
		Entries []CountEntry `json:"entries"`
	}](w, r)
	var out StockCount
	if err == nil {
		out, err = s.RecordCounts(r.Context(), id, in.Entries)
	}
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpScan(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		respond(w, r, 0, nil, err)
		return
	}
	in, err := decode[struct {
		Code string `json:"code"`
	}](w, r)
	var out CountLine
	if err == nil {
		out, err = s.Scan(r.Context(), id, in.Code)
	}
	respond(w, r, http.StatusOK, out, err)
}

func (s *Service) httpCountAction(fn func(ctx context.Context, id uuid.UUID) (StockCount, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := pathID(r)
		var out StockCount
		if err == nil {
			out, err = fn(r.Context(), id)
		}
		respond(w, r, http.StatusOK, out, err)
	}
}
