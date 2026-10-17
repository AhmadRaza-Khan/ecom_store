package opsapi

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

var errUserNotFound = errs.NotFound("user_not_found", "User not found.")

func (s *Service) httpSearchUsers(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(q)) + "%"
	rows, err := s.d.Platform.Query(r.Context(), `SELECT u.id, u.email::text, u.name, u.status::text, u.created_at, u.email_verified_at IS NOT NULL AS verified,
		(SELECT count(*) FROM store_members m WHERE m.user_id = u.id AND m.status = 'active') AS stores
		FROM users u WHERE $1 = '' OR lower(u.email::text) LIKE $2 OR lower(u.name) LIKE $2 OR u.id::text = $1
		ORDER BY u.created_at DESC LIMIT 50`, q, like)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToMap)
	if list == nil {
		list = []map[string]any{}
	}
	return map[string]any{"data": list}, err
}

func (s *Service) httpUser(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	pool := s.d.Platform
	one := func(q string, args ...any) (map[string]any, error) {
		rows, err := pool.Query(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectExactlyOneRow(rows, pgx.RowToMap)
	}
	many := func(q string, args ...any) []map[string]any {
		rows, err := pool.Query(ctx, q, args...)
		if err != nil {
			return []map[string]any{}
		}
		out, _ := pgx.CollectRows(rows, pgx.RowToMap)
		if out == nil {
			out = []map[string]any{}
		}
		return out
	}
	u, err := one(`SELECT u.id, u.email::text AS email, u.name, u.status::text AS status, u.locale, u.timezone, u.created_at,
		u.email_verified_at, EXISTS (SELECT 1 FROM user_passwords p WHERE p.user_id = u.id) AS has_password,
		EXISTS (SELECT 1 FROM user_mfa_totp t WHERE t.user_id = u.id AND t.confirmed_at IS NOT NULL) AS totp,
		(SELECT count(*) FROM user_webauthn_credentials w WHERE w.user_id = u.id) AS security_keys,
		(SELECT count(*) FROM user_recovery_codes c WHERE c.user_id = u.id AND c.used_at IS NULL) AS recovery_codes
		FROM users u WHERE u.id = $1`, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errUserNotFound
	}
	if err != nil {
		return nil, err
	}
	u["identities"] = many(`SELECT provider, email, created_at FROM user_identities WHERE user_id = $1`, id)
	u["sessions"] = many(`SELECT id, created_at, last_seen_at, absolute_expires_at AS expires_at, ip::text AS ip, user_agent, amr, revoked_at
		FROM user_sessions WHERE user_id = $1 ORDER BY created_at DESC LIMIT 50`, id)
	u["memberships"] = many(`SELECT st.id AS store_id, st.handle::text AS handle, st.name, st.status::text AS store_status, m.kind::text AS kind,
		coalesce(m.role_key, '') AS role, m.status::text AS status FROM store_members m JOIN stores st ON st.id = m.store_id
		WHERE m.user_id = $1 ORDER BY st.name`, id)
	u["organizations"] = many(`SELECT o.id, o.name, o.type::text AS type, om.role FROM organization_members om JOIN organizations o ON o.id = om.org_id
		WHERE om.user_id = $1`, id)
	u["login_attempts"] = many(`SELECT created_at, success, reason, ip::text AS ip FROM login_attempts WHERE lower(email) = lower($1)
		ORDER BY created_at DESC LIMIT 20`, u["email"])
	return u, nil
}

func opsClient(r *http.Request) identity.Client {
	ip, _ := netip.ParseAddr(clientIP(r))
	return identity.Client{IP: ip, UserAgent: "sooquna-ops"}
}

func (s *Service) httpRevokeUserSessions(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	if _, err := s.d.Identity.UserByID(r.Context(), id); err != nil {
		return nil, errUserNotFound
	}
	// uuid.Nil keeps nothing: every session ends, refresh tokens included.
	return nil, s.d.Identity.RevokeOtherSessions(r.Context(), id, uuid.Nil, "ops", opsClient(r))
}

// httpForcePasswordReset ends every session and emails a reset link; the
// old password stops working once the user picks a new one.
func (s *Service) httpForcePasswordReset(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	u, err := s.d.Identity.UserByID(ctx, id)
	if err != nil {
		return nil, errUserNotFound
	}
	if err := s.d.Identity.RevokeOtherSessions(ctx, id, uuid.Nil, "ops_password_reset", opsClient(r)); err != nil {
		return nil, err
	}
	if _, err := s.d.Platform.Exec(ctx, `DELETE FROM user_passwords WHERE user_id = $1`, id); err != nil {
		return nil, err
	}
	return nil, s.d.Identity.RequestPasswordReset(ctx, u.Email, opsClient(r))
}

func (s *Service) httpSetUserStatus(status string) handlerFunc {
	return func(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
		ctx := r.Context()
		id, err := uuidArg(r, "id")
		if err != nil {
			return nil, err
		}
		tag, err := s.d.Platform.Exec(ctx, `UPDATE users SET status = $2::user_status, version = version + 1 WHERE id = $1 AND status <> 'deleted'`, id, status)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() == 0 {
			return nil, errUserNotFound
		}
		if status == "suspended" {
			return nil, s.d.Identity.RevokeOtherSessions(ctx, id, uuid.Nil, "ops_disabled", opsClient(r))
		}
		return nil, nil
	}
}

// httpMergeUsers moves a duplicate account's store and organization
// memberships into the account the person keeps, then suspends the duplicate.
func (s *Service) httpMergeUsers(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ctx := r.Context()
	from, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Into uuid.UUID `json:"into_user_id"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Into == from || in.Into == uuid.Nil {
		return nil, errs.Invalid("invalid_target", "Pick the other account to keep.")
	}
	moved := map[string]int64{}
	err = pgx.BeginFunc(ctx, s.d.Platform, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM users WHERE id IN ($1, $2) AND status <> 'deleted'`, from, in.Into).Scan(&n); err != nil {
			return err
		}
		if n != 2 {
			return errUserNotFound
		}
		// Store memberships: keep the target's where both are members.
		tag, err := tx.Exec(ctx, `UPDATE store_members m SET user_id = $2 WHERE m.user_id = $1
			AND NOT EXISTS (SELECT 1 FROM store_members t WHERE t.store_id = m.store_id AND t.user_id = $2)`, from, in.Into)
		if err != nil {
			return err
		}
		moved["store_memberships"] = tag.RowsAffected()
		tag, err = tx.Exec(ctx, `UPDATE organization_members m SET user_id = $2 WHERE m.user_id = $1
			AND NOT EXISTS (SELECT 1 FROM organization_members t WHERE t.org_id = m.org_id AND t.user_id = $2)`, from, in.Into)
		if err != nil {
			return err
		}
		moved["organization_memberships"] = tag.RowsAffected()
		_, err = tx.Exec(ctx, `UPDATE users SET status = 'suspended', version = version + 1 WHERE id = $1`, from)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := s.d.Identity.RevokeOtherSessions(ctx, from, uuid.Nil, "ops_merged", opsClient(r)); err != nil {
		return nil, err
	}
	// Member permissions are cached per store: drop them.
	if err := s.invalidateMemberships(ctx, in.Into); err != nil {
		return nil, err
	}
	return map[string]any{"moved": moved}, nil
}

func (s *Service) invalidateMemberships(ctx context.Context, user uuid.UUID) error {
	rows, err := s.d.Platform.Query(ctx, `SELECT store_id FROM store_members WHERE user_id = $1`, user)
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range stores {
		s.d.Services.Authz.Invalidate(ctx, id)
	}
	return nil
}
