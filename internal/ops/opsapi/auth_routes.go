package opsapi

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// authRoutes need an enrolled device but no session yet. Every call is
// audited (failed sign-ins included).
func (s *Service) authRoutes(r chi.Router) {
	r.Get("/device", s.httpDevice)
	r.Post("/auth/login/begin", s.httpLoginBegin)
	r.Post("/auth/login/finish", s.httpLoginFinish)
	r.Post("/auth/register/begin", s.httpRegisterBegin)
	r.Post("/auth/register/finish", s.httpRegisterFinish)
}

// deviceAudit records a pre-session event for the device.
func (s *Service) deviceAudit(r *http.Request, action, outcome string, details map[string]any) error {
	dev, _ := deviceFrom(r.Context())
	if details == nil {
		details = map[string]any{}
	}
	return s.audit.Write(r.Context(), AuditEvent{OpsUserID: &dev.UserID, DeviceID: &dev.ID, Action: action, Outcome: outcome,
		TargetType: "device", TargetID: dev.ID.String(), IP: clientIP(r), Details: details})
}

func (s *Service) httpDevice(w http.ResponseWriter, r *http.Request) {
	dev, _ := deviceFrom(r.Context())
	var hasKey bool
	var status, name string
	if err := s.d.Platform.QueryRow(r.Context(), `SELECT u.status, u.name, EXISTS (SELECT 1 FROM ops_webauthn_credentials c WHERE c.ops_user_id = u.id
		AND (c.kind = $2 OR $3)) FROM ops_users u WHERE u.id = $1`, dev.UserID, keyHardware, s.cfg.AllowSoftwareKeys).Scan(&status, &name, &hasKey); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.deviceAudit(r, "device.checked_in", "succeeded", nil); err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"device_id": dev.ID, "device_name": dev.Name, "operator": name, "email": dev.UserEmail,
		"operator_status": status, "has_security_key": hasKey, "cert_expires_at": dev.NotAfter, "software_keys_allowed": s.cfg.AllowSoftwareKeys})
}

func (s *Service) httpLoginBegin(w http.ResponseWriter, r *http.Request) {
	dev, _ := deviceFrom(r.Context())
	opts, id, err := s.BeginLogin(r.Context(), dev)
	if err != nil {
		_ = s.deviceAudit(r, "auth.login", "denied", map[string]any{"error": err.Error()})
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ceremony": id, "options": opts})
}

func (s *Service) httpLoginFinish(w http.ResponseWriter, r *http.Request) {
	dev, _ := deviceFrom(r.Context())
	var in struct {
		Ceremony  string          `json:"ceremony"`
		Assertion json.RawMessage `json:"assertion"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 64<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	token, o, err := s.FinishLogin(r.Context(), dev, in.Ceremony, in.Assertion, clientIP(r))
	if err != nil {
		_ = s.deviceAudit(r, "auth.login", "denied", map[string]any{"error": err.Error()})
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.audit.Write(r.Context(), AuditEvent{OpsUserID: &o.UserID, DeviceID: &o.DeviceID, SessionID: &o.SessionID,
		Action: "auth.login", Outcome: "succeeded", TargetType: "session", TargetID: o.SessionID.String(), IP: clientIP(r)}); err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"token": token, "operator": o, "permissions": PermsOf(o.Role),
		"expires_in": int(s.cfg.SessionTTL.Seconds()), "idle_timeout": int(s.cfg.IdleTTL.Seconds())})
}

func (s *Service) httpRegisterBegin(w http.ResponseWriter, r *http.Request) {
	dev, _ := deviceFrom(r.Context())
	var in struct {
		Code string `json:"code"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	opts, id, err := s.BeginRegister(r.Context(), dev, in.Code)
	if err != nil {
		_ = s.deviceAudit(r, "auth.key_register", "denied", map[string]any{"error": err.Error()})
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"ceremony": id, "options": opts})
}

func (s *Service) httpRegisterFinish(w http.ResponseWriter, r *http.Request) {
	dev, _ := deviceFrom(r.Context())
	var in struct {
		Ceremony    string          `json:"ceremony"`
		Code        string          `json:"code"`
		Name        string          `json:"name"`
		Software    bool            `json:"software"`
		Attestation json.RawMessage `json:"attestation"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 64<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.FinishRegister(r.Context(), dev, in.Ceremony, in.Code, in.Name, in.Software, in.Attestation); err != nil {
		_ = s.deviceAudit(r, "auth.key_register", "denied", map[string]any{"error": err.Error()})
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.deviceAudit(r, "auth.key_register", "succeeded", map[string]any{"name": in.Name, "software": in.Software}); err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
