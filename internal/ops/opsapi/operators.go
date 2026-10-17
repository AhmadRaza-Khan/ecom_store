package opsapi

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sooquna/sooquna/internal/ops/pki"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// ---------- session ----------

func (s *Service) httpMe(_ http.ResponseWriter, _ *http.Request, o Operator) (any, error) {
	return map[string]any{"operator": o, "permissions": PermsOf(o.Role), "idle_timeout": int(s.cfg.IdleTTL.Seconds())}, nil
}

func (s *Service) httpLogout(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	return nil, s.Logout(r.Context(), o)
}

func (s *Service) httpReauthBegin(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	var in struct {
		Action string `json:"action"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	dev, _ := deviceFrom(r.Context())
	opts, id, err := s.BeginReauth(r.Context(), o, dev, in.Action)
	if err != nil {
		return nil, err
	}
	return map[string]any{"ceremony": id, "options": opts}, nil
}

func (s *Service) httpReauthFinish(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	var in struct {
		Ceremony  string          `json:"ceremony"`
		Assertion json.RawMessage `json:"assertion"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	dev, _ := deviceFrom(r.Context())
	token, action, err := s.FinishReauth(r.Context(), o, dev, in.Ceremony, in.Assertion)
	if err != nil {
		return nil, err
	}
	return map[string]any{"token": token, "action": action, "expires_in": int(s.cfg.ReauthTTL.Seconds())}, nil
}

// ---------- operators ----------

type opsOperator struct {
	ID          uuid.UUID  `json:"id"`
	Email       string     `json:"email"`
	Name        string     `json:"name"`
	Role        string     `json:"role"`
	Status      string     `json:"status"`
	Keys        int        `json:"security_keys"`
	Devices     int        `json:"devices"`
	CreatedAt   time.Time  `json:"created_at"`
	LastLoginAt *time.Time `json:"last_login_at"`
	Version     int        `json:"version"`
}

func (s *Service) httpOperators(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	rows, err := s.d.Platform.Query(r.Context(), `SELECT u.id, u.email::text, u.name, u.role, u.status,
		(SELECT count(*) FROM ops_webauthn_credentials c WHERE c.ops_user_id = u.id),
		(SELECT count(*) FROM ops_devices d WHERE d.ops_user_id = u.id AND d.status = 'active'),
		u.created_at, u.last_login_at, u.version FROM ops_users u ORDER BY u.created_at`)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (opsOperator, error) {
		var o opsOperator
		return o, r.Scan(&o.ID, &o.Email, &o.Name, &o.Role, &o.Status, &o.Keys, &o.Devices, &o.CreatedAt, &o.LastLoginAt, &o.Version)
	})
	return map[string]any{"data": list, "roles": Roles()}, err
}

// newSetupCode issues the one-time code that registers an operator's
// first security key (shown once, valid 24 hours).
func newSetupCode() (string, []byte) {
	// 20 characters from an alphabet without look-alikes (no 0/O, 1/I/L): ~98 bits.
	const alphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	var b strings.Builder
	one := make([]byte, 1)
	for n := 0; n < 20; {
		if _, err := rand.Read(one); err != nil {
			panic(err) // crypto/rand never fails on supported platforms
		}
		if int(one[0]) >= 256/len(alphabet)*len(alphabet) {
			continue // rejection sampling: every character equally likely
		}
		if n > 0 && n%5 == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(alphabet[int(one[0])%len(alphabet)])
		n++
	}
	code := b.String()
	return code, crypto.HashToken(code)
}

// CreateOperator adds an operator (opsctl bootstrap uses it for the first).
func CreateOperator(ctx context.Context, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, email, name, role string, createdBy *uuid.UUID) (uuid.UUID, string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if !strings.Contains(email, "@") || strings.TrimSpace(name) == "" || !ValidRole(role) {
		return uuid.Nil, "", errs.Invalid("invalid_operator", "Give an email, a name and a role.")
	}
	id := ids.New()
	code, hash := newSetupCode()
	_, err := q.Exec(ctx, `INSERT INTO ops_users (id, email, name, role, setup_code_hash, setup_expires_at, created_by)
		VALUES ($1, $2, $3, $4, $5, now() + interval '24 hours', $6)`, id, email, strings.TrimSpace(name), role, hash, createdBy)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return uuid.Nil, "", errs.Conflict("operator_exists", "An operator with this email exists.")
	}
	return id, code, err
}

func (s *Service) httpCreateOperator(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	var in struct {
		Email string `json:"email"`
		Name  string `json:"name"`
		Role  string `json:"role"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	id, code, err := CreateOperator(r.Context(), s.d.Platform, in.Email, in.Name, in.Role, &o.UserID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "setup_code": code, "setup_code_expires_in": 86400}, nil
}

func (s *Service) httpUpdateOperator(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Role    *string `json:"role"`
		Status  *string `json:"status"`
		Version int     `json:"version"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Role != nil && !ValidRole(*in.Role) {
		return nil, errs.Invalid("invalid_role", "Unknown role.")
	}
	if in.Status != nil && *in.Status != "active" && *in.Status != "disabled" {
		return nil, errs.Invalid("invalid_status", "Status is active or disabled.")
	}
	if id == o.UserID && ((in.Status != nil && *in.Status == "disabled") || (in.Role != nil && *in.Role != "superadmin")) {
		return nil, errs.Invalid("self_lockout", "You can't demote or disable yourself; ask another superadmin.")
	}
	err = pgx.BeginFunc(ctx, s.d.Platform, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE ops_users SET role = coalesce($2, role), status = coalesce($3, status), version = version + 1
			WHERE id = $1 AND version = $4`, id, in.Role, in.Status, in.Version)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.Conflict("version_conflict", "Someone changed this operator. Reload and try again.")
		}
		// At least one active superadmin always remains.
		var supers int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM ops_users WHERE role = 'superadmin' AND status = 'active'`).Scan(&supers); err != nil {
			return err
		}
		if supers == 0 {
			return errs.Invalid("last_superadmin", "Keep at least one active superadmin.")
		}
		if in.Status != nil && *in.Status == "disabled" {
			// A disabled operator's sessions end now.
			if _, err := tx.Exec(ctx, `UPDATE ops_sessions SET revoked_at = now() WHERE ops_user_id = $1 AND revoked_at IS NULL`, id); err != nil {
				return err
			}
		}
		return nil
	})
	s.forgetDevices()
	return nil, err
}

func (s *Service) httpSetupCode(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	code, err := IssueSetupCode(r.Context(), s.d.Platform, id)
	if err != nil {
		return nil, err
	}
	return map[string]any{"setup_code": code, "setup_code_expires_in": 86400}, nil
}

// IssueSetupCode replaces an operator's setup code (another security key, or
// a lost one); opsctl uses it when no superadmin can sign in.
func IssueSetupCode(ctx context.Context, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, userID uuid.UUID) (string, error) {
	code, hash := newSetupCode()
	tag, err := q.Exec(ctx, `UPDATE ops_users SET setup_code_hash = $2, setup_expires_at = now() + interval '24 hours'
		WHERE id = $1 AND status <> 'disabled'`, userID, hash)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() == 0 {
		return "", errs.NotFound("not_found", "Operator not found.")
	}
	return code, nil
}

// ---------- devices ----------

type opsDevice struct {
	ID          uuid.UUID  `json:"id"`
	OpsUserID   uuid.UUID  `json:"ops_user_id"`
	Operator    string     `json:"operator"`
	Name        string     `json:"name"`
	OS          string     `json:"os"`
	Fingerprint string     `json:"fingerprint"`
	Status      string     `json:"status"`
	Serial      *string    `json:"client_cert_serial"`
	NotAfter    *time.Time `json:"cert_not_after"`
	RequestedAt time.Time  `json:"requested_at"`
	EnrolledAt  *time.Time `json:"enrolled_at"`
	LastSeenAt  *time.Time `json:"last_seen_at"`
}

func (s *Service) httpDevices(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	rows, err := s.d.Platform.Query(r.Context(), `SELECT d.id, d.ops_user_id, u.name, d.name, d.os, d.device_fingerprint, d.status,
		d.client_cert_serial, d.cert_not_after, d.requested_at, d.enrolled_at, d.last_seen_at
		FROM ops_devices d JOIN ops_users u ON u.id = d.ops_user_id ORDER BY d.requested_at DESC`)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (opsDevice, error) {
		var d opsDevice
		return d, r.Scan(&d.ID, &d.OpsUserID, &d.Operator, &d.Name, &d.OS, &d.Fingerprint, &d.Status, &d.Serial, &d.NotAfter, &d.RequestedAt,
			&d.EnrolledAt, &d.LastSeenAt)
	})
	return map[string]any{"data": list}, err
}

// RequestDevice records a new device's CSR (sent out of band by its operator).
func RequestDevice(ctx context.Context, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, opsUserID uuid.UUID, name, osName, csrPEM string) (uuid.UUID, pki.CSR, error) {
	csr, err := pki.ParseCSR([]byte(csrPEM))
	if err != nil {
		return uuid.Nil, csr, errs.Invalid("invalid_csr", "That isn't a valid device certificate request: "+err.Error())
	}
	if strings.TrimSpace(name) == "" {
		name = "Ops device"
	}
	id := ids.New()
	_, err = q.Exec(ctx, `INSERT INTO ops_devices (id, ops_user_id, name, os, device_fingerprint, csr_pem) VALUES ($1, $2, $3, $4, $5, $6)`,
		id, opsUserID, strings.TrimSpace(name), osName, csr.Fingerprint, csrPEM)
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.Code == "23505" {
		return uuid.Nil, csr, errs.Conflict("device_exists", "This device key is already enrolled or requested.")
	}
	return id, csr, err
}

func (s *Service) httpRequestDevice(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	var in struct {
		OpsUserID uuid.UUID `json:"ops_user_id"`
		Name      string    `json:"name"`
		OS        string    `json:"os"`
		CSR       string    `json:"csr_pem"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	id, csr, err := RequestDevice(r.Context(), s.d.Platform, in.OpsUserID, in.Name, in.OS, in.CSR)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "fingerprint": csr.Fingerprint}, nil
}

// ApproveDevice signs the device's CSR: its certificate is then accepted
// in the TLS handshake. Returns the certificate and the CA (both PEM).
func (s *Service) ApproveDevice(ctx context.Context, q pgx.Tx, id uuid.UUID, approver *uuid.UUID) (string, error) {
	var csrPEM, status string
	if err := q.QueryRow(ctx, `SELECT csr_pem, status FROM ops_devices WHERE id = $1 FOR UPDATE`, id).Scan(&csrPEM, &status); err != nil {
		return "", errs.NotFound("not_found", "Device not found.")
	}
	if status != "pending" {
		return "", errs.Conflict("device_not_pending", "Only pending devices can be approved.")
	}
	csr, err := pki.ParseCSR([]byte(csrPEM))
	if err != nil {
		return "", err
	}
	certPEM, serial, notAfter, err := s.d.CA.SignClient(csr, id.String(), s.now())
	if err != nil {
		return "", err
	}
	_, err = q.Exec(ctx, `UPDATE ops_devices SET status = 'active', client_cert_serial = $2, cert_not_after = $3, enrolled_by = $4,
		enrolled_at = now(), version = version + 1 WHERE id = $1`, id, serial, notAfter, approver)
	return string(certPEM), err
}

func (s *Service) httpApproveDevice(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var cert string
	err = pgx.BeginFunc(ctx, s.d.Platform, func(tx pgx.Tx) error {
		var err error
		cert, err = s.ApproveDevice(ctx, tx, id, &o.UserID)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.forgetDevices()
	return map[string]any{"certificate_pem": cert, "ca_pem": string(s.d.CA.PEM)}, nil
}

func (s *Service) httpRevokeDevice(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	err = pgx.BeginFunc(ctx, s.d.Platform, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE ops_devices SET status = CASE WHEN status = 'pending' THEN 'rejected' ELSE 'revoked' END,
			revoked_by = $2, revoked_at = now(), version = version + 1 WHERE id = $1 AND status IN ('pending', 'active')`, id, o.UserID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.NotFound("not_found", "No pending or active device with this id.")
		}
		_, err = tx.Exec(ctx, `UPDATE ops_sessions SET revoked_at = now() WHERE device_id = $1 AND revoked_at IS NULL`, id)
		return err
	})
	s.forgetDevices()
	return nil, err
}

// httpRenewSelf: a device renews its own certificate before it expires, with
// a CSR for the same key (same fingerprint) -- no other operator needed.
func (s *Service) httpRenewSelf(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	var in struct {
		CSR string `json:"csr_pem"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	csr, err := pki.ParseCSR([]byte(in.CSR))
	if err != nil {
		return nil, errs.Invalid("invalid_csr", err.Error())
	}
	var fp string
	if err := s.d.Platform.QueryRow(r.Context(), `SELECT device_fingerprint FROM ops_devices WHERE id = $1 AND status = 'active'`, o.DeviceID).Scan(&fp); err != nil {
		return nil, err
	}
	if fp != csr.Fingerprint {
		return nil, errs.Forbidden("device_key_mismatch", "Renewals must use this device's own key.")
	}
	certPEM, serial, notAfter, err := s.d.CA.SignClient(csr, o.DeviceID.String(), s.now())
	if err != nil {
		return nil, err
	}
	if _, err := s.d.Platform.Exec(r.Context(), `UPDATE ops_devices SET client_cert_serial = $2, cert_not_after = $3, version = version + 1
		WHERE id = $1`, o.DeviceID, serial, notAfter); err != nil {
		return nil, err
	}
	s.forgetDevices()
	return map[string]any{"certificate_pem": string(certPEM), "ca_pem": string(s.d.CA.PEM), "not_after": notAfter}, nil
}

// ---------- audit ----------

func (s *Service) httpAudit(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	limit = min(max(limit, 1), 500)
	before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
	rows, err := s.d.Platform.Query(r.Context(), `SELECT a.seq, a.id, a.occurred_at, a.ops_user_id, coalesce(u.name, ''), a.device_id, a.action,
		a.outcome, a.target_type, a.target_id, a.reason, a.ticket_ref, a.ip, a.details
		FROM ops_audit_events a LEFT JOIN ops_users u ON u.id = a.ops_user_id
		WHERE ($1 = 0 OR a.seq < $1) AND ($2 = '' OR a.action LIKE $2 || '%') AND ($3 = '' OR a.target_id = $3)
		  AND ($4 = '' OR a.ops_user_id::text = $4) AND ($5 = '' OR a.outcome = $5)
		ORDER BY a.seq DESC LIMIT $6`, before, q.Get("action"), q.Get("target"), q.Get("operator"), q.Get("outcome"), limit)
	if err != nil {
		return nil, err
	}
	type row struct {
		Seq        int64          `json:"seq"`
		ID         uuid.UUID      `json:"id"`
		OccurredAt time.Time      `json:"occurred_at"`
		OpsUserID  *uuid.UUID     `json:"ops_user_id"`
		Operator   string         `json:"operator"`
		DeviceID   *uuid.UUID     `json:"device_id"`
		Action     string         `json:"action"`
		Outcome    string         `json:"outcome"`
		TargetType string         `json:"target_type"`
		TargetID   string         `json:"target_id"`
		Reason     string         `json:"reason"`
		TicketRef  string         `json:"ticket_ref"`
		IP         string         `json:"ip"`
		Details    map[string]any `json:"details"`
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var x row
		var details []byte
		err := r.Scan(&x.Seq, &x.ID, &x.OccurredAt, &x.OpsUserID, &x.Operator, &x.DeviceID, &x.Action, &x.Outcome, &x.TargetType, &x.TargetID,
			&x.Reason, &x.TicketRef, &x.IP, &details)
		_ = json.Unmarshal(details, &x.Details)
		return x, err
	})
	return map[string]any{"data": list}, err
}

func (s *Service) httpAuditVerify(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	broken, n, err := s.audit.VerifyChain(r.Context())
	if err != nil {
		return nil, err
	}
	return map[string]any{"intact": broken == 0, "first_broken_seq": broken, "rows_checked": n}, nil
}
