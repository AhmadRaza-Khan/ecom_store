package oauth

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// The sooquna CLI (specs-v2/47) is a public client signing in through the
// browser to a loopback address (RFC 8252), with PKCE. Each computer it
// runs on registers itself, so the user can see their CLI sessions and sign
// one out (its tokens are revoked).

// CLIClientID is the CLI's OAuth client.
const CLIClientID = "sooquna-cli"

// CLIClient registers the CLI: any loopback port (fosite matches loopback
// redirects by host and path, ignoring the port).
func CLIClient(apiURL string) ClientSpec {
	return ClientSpec{ID: CLIClientID, Name: "Sooquna CLI", Public: true, RedirectURIs: []string{"http://127.0.0.1/callback"},
		GrantTypes: []string{"authorization_code", "refresh_token"}, Scopes: FirstPartyScopes, Audience: []string{apiURL}, FirstParty: true}
}

type CLIDevice struct {
	ID         uuid.UUID `json:"id"`
	Name       string    `json:"name"`
	Current    bool      `json:"current"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
}

var errNotCLI = errs.Forbidden("cli_only", "Only the sooquna CLI registers devices.")

// RegisterCLIDevice records the signed-in CLI (the access token's session).
func (s *Server) RegisterCLIDevice(ctx context.Context, name string) (CLIDevice, error) {
	p, ok := PrincipalFrom(ctx)
	if !ok || p.UserID == uuid.Nil {
		return CLIDevice{}, errs.Unauthenticated("missing_token", "Authentication required.")
	}
	if p.ClientID != CLIClientID {
		return CLIDevice{}, errNotCLI
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return CLIDevice{}, errs.Invalid("invalid_name", "Name the computer (up to 100 characters).")
	}
	var d CLIDevice
	err := s.pool.QueryRow(ctx, `INSERT INTO cli_devices (user_id, id, name, session_id) VALUES ($1, $2, $3, $4)
		ON CONFLICT (user_id, session_id) DO UPDATE SET name = $3, last_used_at = now()
		RETURNING id, name, created_at, last_used_at`, p.UserID, ids.New(), name, p.SessionID).Scan(&d.ID, &d.Name, &d.CreatedAt, &d.LastUsedAt)
	if err != nil {
		return d, err
	}
	d.Current = true
	s.audit.Record(ctx, audit.Event{Action: "cli.device_registered", ActorType: "user", ActorID: p.UserID.String(),
		Resource: "cli_device:" + d.ID.String(), Data: map[string]any{"name": name}})
	return d, nil
}

// TouchCLIDevice marks the device as used (the CLI calls it once a day).
func (s *Server) TouchCLIDevice(ctx context.Context, id uuid.UUID) error {
	p, ok := PrincipalFrom(ctx)
	if !ok || p.ClientID != CLIClientID {
		return errNotCLI
	}
	_, err := s.pool.Exec(ctx, `UPDATE cli_devices SET last_used_at = now() WHERE user_id = $1 AND id = $2 AND session_id = $3`, p.UserID, id, p.SessionID)
	return err
}

func (s *Server) CLIDevices(ctx context.Context) ([]CLIDevice, error) {
	p, ok := PrincipalFrom(ctx)
	if !ok || p.UserID == uuid.Nil {
		return nil, errs.Unauthenticated("missing_token", "Authentication required.")
	}
	rows, err := s.pool.Query(ctx, `SELECT id, name, created_at, last_used_at, session_id = $2 FROM cli_devices WHERE user_id = $1
		ORDER BY last_used_at DESC`, p.UserID, p.SessionID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (CLIDevice, error) {
		var d CLIDevice
		return d, r.Scan(&d.ID, &d.Name, &d.CreatedAt, &d.LastUsedAt, &d.Current)
	})
	if out == nil {
		out = []CLIDevice{}
	}
	return out, err
}

// SignOutCLIDevice revokes a device's tokens and forgets it.
func (s *Server) SignOutCLIDevice(ctx context.Context, id uuid.UUID) error {
	p, ok := PrincipalFrom(ctx)
	if !ok || p.UserID == uuid.Nil {
		return errs.Unauthenticated("missing_token", "Authentication required.")
	}
	var session uuid.UUID
	err := s.pool.QueryRow(ctx, `DELETE FROM cli_devices WHERE user_id = $1 AND id = $2 RETURNING session_id`, p.UserID, id).Scan(&session)
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.NotFound("device_not_found", "That device isn't signed in.")
	}
	if err != nil {
		return err
	}
	// Only the CLI's tokens: the browser session it signed in through also
	// holds the admin's, which stay signed in.
	rows, err := s.pool.Query(ctx, `UPDATE oauth_refresh_tokens SET active = false, revoked_at = coalesce(revoked_at, now())
		WHERE session_id = $1 AND client_id = $2 AND revoked_at IS NULL RETURNING request_id`, session, CLIClientID)
	if err != nil {
		return err
	}
	families, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM oauth_access_tokens WHERE request_id = ANY($1)`, families); err != nil {
		return err
	}
	s.audit.Record(ctx, audit.Event{Action: "cli.device_signed_out", ActorType: "user", ActorID: p.UserID.String(), Resource: "cli_device:" + id.String()})
	return nil
}
