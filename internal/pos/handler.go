package pos

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// The POS API (/pos/v1). A device sends its device token in X-POS-Device;
// signed-in staff also send their session token as a bearer token.
const DeviceHeader = "X-POS-Device"

func reply(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if v == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	httpx.WriteJSON(w, status, v)
}

func decode(r *http.Request, v any) error {
	if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 2<<20)).Decode(v); err != nil {
		return errs.Invalid("invalid_json", "The request body isn't valid JSON.")
	}
	return nil
}

func idParam(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return id, ErrNotFound
	}
	return id, nil
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}

// DeviceRoutes: pairing and signing in (the device token alone).
func (s *Service) DeviceRoutes(rt *authz.Router) {
	public := authz.Decl{Public: true}
	rt.Post("/devices/register", public, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Code       string `json:"code"`
			Platform   string `json:"platform"`
			AppVersion string `json:"app_version"`
		}
		if err := decode(r, &in); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.Register(r.Context(), in.Code, in.Platform, in.AppVersion)
		reply(w, r, http.StatusCreated, out, err)
	})
	rt.Get("/staff", public, func(w http.ResponseWriter, r *http.Request) {
		d, err := s.device(r.Context(), r.Header.Get(DeviceHeader))
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		list, err := s.SignInList(r.Context(), d)
		reply(w, r, http.StatusOK, map[string]any{"device": d, "data": list}, err)
	})
	rt.Post("/session", authz.Decl{Public: true, NoAudit: true, Why: "a successful sign-in is audited; a wrong PIN only counts against the PIN"},
		func(w http.ResponseWriter, r *http.Request) {
			d, err := s.device(r.Context(), r.Header.Get(DeviceHeader))
			if err != nil {
				reply(w, r, 0, nil, err)
				return
			}
			var in struct {
				UserID uuid.UUID `json:"user_id"`
				PIN    string    `json:"pin"`
			}
			if err := decode(r, &in); err != nil {
				reply(w, r, 0, nil, err)
				return
			}
			out, err := s.StartSession(r.Context(), d, in.UserID, in.PIN)
			reply(w, r, http.StatusCreated, out, err)
		})
}

// Middleware signs the request in as the staff member on the device.
func (s *Service) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d, err := s.device(r.Context(), r.Header.Get(DeviceHeader))
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		st, err := s.session(r.Context(), d, bearer(r))
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		ctx, err := s.staffContext(r.Context(), d, st)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// TillRoutes: selling, signed in on a device.
func (s *Service) TillRoutes(rt *authz.Router) {
	till := authz.Decl{Permission: authz.PosAccess}
	read := authz.Decl{Permission: authz.PosAccess, NoAudit: true, Why: "read-only"}
	rt.Delete("/session", till, func(w http.ResponseWriter, r *http.Request) { reply(w, r, 0, nil, s.EndSession(r.Context())) })
	rt.Get("/me", till, func(w http.ResponseWriter, r *http.Request) {
		d, _ := DeviceFrom(r.Context())
		st, _ := StaffFrom(r.Context())
		e, _ := authz.FromContext(r.Context())
		shift, err := s.CurrentShift(r.Context())
		reply(w, r, http.StatusOK, map[string]any{"device": d, "staff": st, "permissions": e.Permissions, "shift": shift}, err)
	})
	rt.Get("/catalog", till, func(w http.ResponseWriter, r *http.Request) {
		var since *time.Time
		if v := r.URL.Query().Get("since"); v != "" {
			t, err := time.Parse(time.RFC3339Nano, v)
			if err != nil {
				reply(w, r, 0, nil, fieldErr("since", "invalid", "since must be RFC 3339."))
				return
			}
			since = &t
		}
		out, err := s.Catalog(r.Context(), since)
		reply(w, r, http.StatusOK, out, err)
	})
	rt.Get("/customers", till, func(w http.ResponseWriter, r *http.Request) {
		list, err := s.Customers(r.Context(), r.URL.Query().Get("q"))
		reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
	})
	rt.Post("/customers", authz.Decl{Permission: authz.CustomersEdit}, func(w http.ResponseWriter, r *http.Request) {
		var in customers.CustomerInput
		if err := decode(r, &in); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.CreateCustomer(r.Context(), in)
		reply(w, r, http.StatusCreated, out, err)
	})
	rt.Post("/carts/price", read, func(w http.ResponseWriter, r *http.Request) {
		var in SaleInput
		if err := decode(r, &in); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.Price(r.Context(), in)
		reply(w, r, http.StatusOK, out, err)
	})
	rt.Post("/orders", authz.Decl{Permission: authz.PosAccess, NoAudit: true, Why: "each new sale is audited; the same sale sent again changes nothing"},
		func(w http.ResponseWriter, r *http.Request) {
			var in SaleInput
			if err := decode(r, &in); err != nil {
				reply(w, r, 0, nil, err)
				return
			}
			out, err := s.Sell(r.Context(), in)
			status := http.StatusCreated
			if out.Duplicate {
				status = http.StatusOK
			}
			reply(w, r, status, out, err)
		})
	rt.Post("/offline-sales/batch", authz.Decl{Permission: authz.PosAccess, NoAudit: true, Why: "each sale it records is audited"},
		func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Sales []SaleInput `json:"sales"`
			}
			if err := decode(r, &in); err != nil {
				reply(w, r, 0, nil, err)
				return
			}
			out, err := s.SyncOffline(r.Context(), in.Sales)
			reply(w, r, http.StatusOK, map[string]any{"results": out}, err)
		})
	rt.Get("/orders", till, func(w http.ResponseWriter, r *http.Request) {
		list, err := s.FindOrders(r.Context(), r.URL.Query().Get("q"))
		reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
	})
	rt.Get("/orders/{id}/receipt", till, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.Receipt(r.Context(), id)
		reply(w, r, http.StatusOK, out, err)
	})
	rt.Post("/orders/{id}/receipt/send", till, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		var in struct {
			Email string `json:"email"`
			Phone string `json:"phone"`
		}
		if err := decode(r, &in); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		reply(w, r, 0, nil, s.SendReceipt(r.Context(), id, in.Email, in.Phone))
	})
	rt.Post("/orders/{id}/returns", authz.Decl{Permission: authz.PosRefund}, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		var in ReturnInput
		if err := decode(r, &in); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.Return(r.Context(), id, in)
		reply(w, r, http.StatusOK, out, err)
	})
	rt.Get("/shifts/current", till, func(w http.ResponseWriter, r *http.Request) {
		out, err := s.CurrentShift(r.Context())
		reply(w, r, http.StatusOK, map[string]any{"shift": out}, err)
	})
	rt.Post("/shifts", till, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			OpeningFloat string `json:"opening_float"`
		}
		if err := decode(r, &in); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.OpenShift(r.Context(), in.OpeningFloat)
		reply(w, r, http.StatusCreated, out, err)
	})
	rt.Post("/shifts/current/cash", authz.Decl{Permission: authz.PosCashManage}, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Kind   string `json:"kind"`
			Amount string `json:"amount"`
			Reason string `json:"reason"`
		}
		if err := decode(r, &in); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.MoveCash(r.Context(), in.Kind, in.Amount, in.Reason)
		reply(w, r, http.StatusOK, out, err)
	})
	rt.Post("/shifts/current/close", till, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			CountedCash string `json:"counted_cash"`
			Notes       string `json:"notes"`
		}
		if err := decode(r, &in); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.CloseShift(r.Context(), in.CountedCash, in.Notes)
		reply(w, r, http.StatusOK, out, err)
	})
	rt.Get("/shifts/{id}", till, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.Shift(r.Context(), id)
		reply(w, r, http.StatusOK, out, err)
	})
}

// StoreRoutes: the admin's POS settings and reports.
func (s *Service) StoreRoutes(rt *authz.Router) {
	m := authz.Decl{Permission: authz.PosManage}
	rt.Post("/pos/pairing-codes", m, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			LocationID uuid.UUID `json:"location_id"`
			Name       string    `json:"name"`
		}
		if err := decode(r, &in); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.CreatePairingCode(r.Context(), in.LocationID, in.Name)
		reply(w, r, http.StatusCreated, out, err)
	})
	rt.Get("/pos/devices", m, func(w http.ResponseWriter, r *http.Request) {
		list, err := s.Devices(r.Context())
		reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
	})
	rt.Patch("/pos/devices/{id}", m, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		var in DeviceInput
		if err := decode(r, &in); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		reply(w, r, 0, nil, s.UpdateDevice(r.Context(), id, in))
	})
	rt.Post("/pos/devices/{id}/revoke", m, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		reply(w, r, 0, nil, s.RevokeDevice(r.Context(), id))
	})
	rt.Get("/pos/pins", m, func(w http.ResponseWriter, r *http.Request) {
		list, err := s.PINs(r.Context())
		reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
	})
	// Staff set their own PIN; pos.manage sets anyone's (checked in SetPIN).
	rt.Put("/pos/pins/{user_id}", authz.Decl{AnyMember: true}, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "user_id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		var in struct {
			PIN string `json:"pin"`
		}
		if err := decode(r, &in); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		reply(w, r, 0, nil, s.SetPIN(r.Context(), id, in.PIN))
	})
	rt.Delete("/pos/pins/{user_id}", m, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "user_id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		reply(w, r, 0, nil, s.RemovePIN(r.Context(), id))
	})
	rt.Get("/pos/receipt-templates/{location_id}", m, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "location_id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.ReceiptTemplateFor(r.Context(), id)
		reply(w, r, http.StatusOK, out, err)
	})
	rt.Put("/pos/receipt-templates/{location_id}", m, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "location_id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		var in ReceiptTemplate
		if err := decode(r, &in); err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		in.LocationID = id
		out, err := s.SaveReceiptTemplate(r.Context(), in)
		reply(w, r, http.StatusOK, out, err)
	})
	reports := authz.Decl{Permission: authz.PosViewShiftReports}
	rt.Get("/pos/shifts", reports, func(w http.ResponseWriter, r *http.Request) {
		var loc *uuid.UUID
		if v := r.URL.Query().Get("location_id"); v != "" {
			if id, err := uuid.Parse(v); err == nil {
				loc = &id
			}
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		list, err := s.Shifts(r.Context(), loc, limit)
		reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
	})
	rt.Get("/pos/shifts/{id}", reports, func(w http.ResponseWriter, r *http.Request) {
		id, err := idParam(r, "id")
		if err != nil {
			reply(w, r, 0, nil, err)
			return
		}
		out, err := s.Shift(r.Context(), id)
		reply(w, r, http.StatusOK, out, err)
	})
	rt.Get("/pos/offline-sales", m, func(w http.ResponseWriter, r *http.Request) {
		list, err := s.FailedOffline(r.Context())
		reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
	})
}
