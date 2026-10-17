package adminapi

import (
	"context"
	"net/http"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/controls"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Support sessions (specs 31): the owner's opt-in, read-only by default,
// the activity log names Sooquna support, step-up changes stay with the
// merchant, and the admin learns it's a support session (banner).
func TestSupportSessions(t *testing.T) {
	e := newEnv(t)
	e.storeSettings()
	owner := plain(e.ownerID)
	session := func(mode string, ttl time.Duration) as {
		return as{user: e.ownerID, amr: "hwk mfa", support: &authz.Support{SessionID: uuid.New(), Operator: "Mona", Mode: mode, ExpiresAt: time.Now().Add(ttl)}}
	}
	read, write := session("read", 30*time.Minute), session("write", 30*time.Minute)

	// An active (paid) store: the default doesn't allow support.
	status, acc := e.do(owner, http.MethodGet, e.store("/support-access"), nil)
	require.Equal(t, http.StatusOK, status, "%v", acc)
	assert.Equal(t, "default", acc["setting"])
	assert.Equal(t, false, acc["allowed"])
	status, out := e.do(read, http.MethodGet, e.store("/summary"), nil)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, "support_access_denied", out["code"])

	// Only the owner, with a fresh second factor, opens the door.
	status, out = e.do(owner, http.MethodPut, e.store("/support-access"), map[string]any{"setting": "allowed"})
	assert.Contains(t, []string{"step_up_required", "mfa_required"}, out["code"], "%d %v", status, out)
	status, acc = e.do(stepped(e.ownerID), http.MethodPut, e.store("/support-access"), map[string]any{"setting": "allowed"})
	require.Equal(t, http.StatusOK, status, "%v", acc)
	assert.Equal(t, true, acc["allowed"])
	assert.Equal(t, 1, e.auditCount("store.support_access_changed"))

	// Read-only: browsing works, changes don't; the admin knows.
	status, sum := e.do(read, http.MethodGet, e.store("/summary"), nil)
	require.Equal(t, http.StatusOK, status, "%v", sum)
	sup := sum["me"].(map[string]any)["support"].(map[string]any)
	assert.Equal(t, "Mona", sup["operator"])
	assert.Equal(t, "read", sup["mode"])
	status, _ = e.do(read, http.MethodGet, e.store("/products"), nil)
	assert.Equal(t, http.StatusOK, status)
	status, out = e.do(read, http.MethodPost, e.store("/products"), tshirt("Support Tee"))
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, "support_read_only", out["code"])

	// Approved for writing: changes go through, signed as Sooquna support.
	status, p := e.do(write, http.MethodPost, e.store("/products"), tshirt("Support Tee"))
	require.Equal(t, http.StatusCreated, status, "%v", p)
	var actorType, actorName string
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT actor_type, actor_name_snapshot FROM audit_events
		WHERE store_id = $1 AND action = 'product.created' ORDER BY occurred_at DESC LIMIT 1`, e.storeID).Scan(&actorType, &actorName))
	assert.Equal(t, "ops", actorType)
	assert.Contains(t, actorName, "Sooquna support (Mona)")

	// Step-up changes (staff, payments, apps, ownership) stay with the merchant.
	status, out = e.do(write, http.MethodPost, e.store("/staff/invitations"), map[string]any{"email": "x@example.com", "role_key": "support"})
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, "support_not_allowed", out["code"])
	status, out = e.do(write, http.MethodPut, e.store("/support-access"), map[string]any{"setting": "allowed"})
	assert.Equal(t, http.StatusForbidden, status, "%v", out)

	// Sessions end on time, and when the owner withdraws access.
	status, out = e.do(session("read", -time.Minute), http.MethodGet, e.store("/summary"), nil)
	assert.Equal(t, "support_access_denied", out["code"], "%d", status)
	status, _ = e.do(stepped(e.ownerID), http.MethodPut, e.store("/support-access"), map[string]any{"setting": "denied"})
	require.Equal(t, http.StatusOK, status)
	status, out = e.do(read, http.MethodGet, e.store("/products"), nil)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Equal(t, "support_access_denied", out["code"])

	// The default allows support on trial and development stores.
	assert.True(t, authz.SupportAccessAllowedFor("default", tenancy.StatusTrial, false))
	assert.True(t, authz.SupportAccessAllowedFor("default", tenancy.StatusActive, true))
	assert.False(t, authz.SupportAccessAllowedFor("default", tenancy.StatusActive, false))
	assert.False(t, authz.SupportAccessAllowedFor("denied", tenancy.StatusTrial, false))
}

func TestFeatureFlagsAndAnnouncements(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := plain(e.ownerID)
	other := uuid.New()
	_, err := e.owner.Exec(ctx, `INSERT INTO feature_flags (key, enabled, rules) VALUES
		('global_on', true, '{}'), ('grow_only', false, '{"plans": ["grow"]}'), ('basic_only', false, '{"plans": ["basic"]}'),
		('excluded', true, jsonb_build_object('exclude', jsonb_build_array($1::text))), ('listed', false, jsonb_build_object('stores', jsonb_build_array($1::text))),
		('qatar_half', false, '{"countries": ["qa"], "percentage": 50}'), ('nobody', false, '{}')`, e.storeID)
	require.NoError(t, err)
	e.svc.Controls.InvalidateCache()
	status, flags := e.do(owner, http.MethodGet, e.store("/feature-flags"), nil)
	require.Equal(t, http.StatusOK, status, "%v", flags)
	got := flags["enabled"].([]any)
	assert.Contains(t, got, "global_on")
	assert.Contains(t, got, "grow_only")
	assert.Contains(t, got, "listed")
	assert.NotContains(t, got, "basic_only")
	assert.NotContains(t, got, "excluded")
	assert.NotContains(t, got, "nobody")

	// Percentage rollouts are stable per store and roughly the share asked for.
	half := controls.Flag{Key: "half", Rules: controls.Rules{Percentage: 50}}
	on := 0
	for range 2000 {
		if half.Evaluate(controls.Target{StoreID: uuid.New()}) {
			on++
		}
	}
	assert.InDelta(t, 1000, on, 120)
	store := controls.Target{StoreID: other}
	assert.Equal(t, half.Evaluate(store), half.Evaluate(store), "stable")

	// Announcements: targeted, current, dismissible per user.
	banner, feed, basic, old, sticky := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	_, err = e.owner.Exec(ctx, `INSERT INTO announcements (id, title, placement, audience, starts_at, ends_at, dismissible) VALUES
		($1, 'New payment methods', 'banner', '{"plans": ["grow"]}', now() - interval '1 hour', NULL, true),
		($2, 'Release notes', 'feed', '{}', now() - interval '1 hour', NULL, true),
		($3, 'Basic only', 'banner', '{"plans": ["basic"]}', now() - interval '1 hour', NULL, true),
		($4, 'Over', 'banner', '{}', now() - interval '2 days', now() - interval '1 day', true),
		($5, 'Scheduled maintenance tonight', 'banner', '{"countries": ["QA"]}', now() - interval '1 hour', NULL, false)`,
		banner, feed, basic, old, sticky)
	require.NoError(t, err)
	status, list := e.do(owner, http.MethodGet, e.store("/announcements"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	titles := func(l map[string]any) []string {
		var out []string
		for _, a := range l["data"].([]any) {
			out = append(out, a.(map[string]any)["title"].(string))
		}
		return out
	}
	assert.ElementsMatch(t, []string{"New payment methods", "Release notes", "Scheduled maintenance tonight"}, titles(list))
	status, _ = e.do(owner, http.MethodPost, e.store("/announcements/"+banner.String()+"/dismiss"), nil)
	require.Equal(t, http.StatusNoContent, status)
	status, _ = e.do(owner, http.MethodPost, e.store("/announcements/"+sticky.String()+"/dismiss"), nil)
	assert.Equal(t, http.StatusNotFound, status, "not dismissible")
	_, list = e.do(owner, http.MethodGet, e.store("/announcements"), nil)
	assert.ElementsMatch(t, []string{"Release notes", "Scheduled maintenance tonight"}, titles(list))
	staff := e.addStaff("news@example.com", map[string]any{"role_key": "support"})
	_, list = e.do(plain(staff), http.MethodGet, e.store("/announcements"), nil)
	assert.Contains(t, titles(list), "New payment methods", "dismissed for the owner only")
}

func TestMaintenanceAndScreening(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	owner := plain(e.ownerID)

	// Admin maintenance: reads go on, changes wait.
	_, err := e.owner.Exec(ctx, `INSERT INTO platform_settings (key, value) VALUES ('maintenance', '{"admin": true, "message": "Database upgrade"}')`)
	require.NoError(t, err)
	e.svc.Controls.InvalidateCache()
	status, _ := e.do(owner, http.MethodGet, e.store("/products"), nil)
	assert.Equal(t, http.StatusOK, status)
	status, out := e.do(owner, http.MethodPost, e.store("/products"), tshirt("Blocked Tee"))
	assert.Equal(t, http.StatusServiceUnavailable, status, "%v", out)
	assert.Equal(t, "maintenance", out["code"])
	_, list := e.do(owner, http.MethodGet, e.store("/announcements"), nil)
	assert.Equal(t, "Database upgrade", list["maintenance"].(map[string]any)["message"])
	_, err = e.owner.Exec(ctx, `UPDATE platform_settings SET value = '{"storefront": true}' WHERE key = 'maintenance'`)
	require.NoError(t, err)
	e.svc.Controls.InvalidateCache()
	status, _ = e.do(owner, http.MethodPost, e.store("/products"), tshirt("Allowed Tee"))
	assert.Equal(t, http.StatusCreated, status)
	_, err = e.owner.Exec(ctx, `DELETE FROM platform_settings WHERE key = 'maintenance'`)
	require.NoError(t, err)
	e.svc.Controls.InvalidateCache()

	// Signup blocklists: email, email domain (and its subdomains), IP.
	_, err = e.owner.Exec(ctx, `INSERT INTO blocklist_entries (id, kind, value) VALUES
		($1, 'email_domain', 'spam.example'), ($2, 'email', 'fraud@example.com'), ($3, 'ip', '198.51.100.7'), ($4, 'domain', 'counterfeit.example')`,
		uuid.New(), uuid.New(), uuid.New(), uuid.New())
	require.NoError(t, err)
	e.ids.SetScreener(e.svc.Controls)
	signup := func(email, ip string) error {
		_, err := e.ids.Signup(ctx, identity.SignupInput{Email: email, Password: pw, Name: "X"}, identity.Client{IP: netip.MustParseAddr(ip)})
		return err
	}
	assert.ErrorIs(t, signup("a@spam.example", "203.0.113.9"), controls.ErrBlocked)
	assert.ErrorIs(t, signup("a@mail.spam.example", "203.0.113.9"), controls.ErrBlocked)
	assert.ErrorIs(t, signup("Fraud@Example.com", "203.0.113.9"), controls.ErrBlocked)
	assert.ErrorIs(t, signup("fine@example.com", "198.51.100.7"), controls.ErrBlocked)
	assert.NoError(t, signup("fine@example.com", "203.0.113.9"))

	// Blocklisted domains can't be connected.
	status, out = e.do(owner, http.MethodPost, e.store("/domains"), map[string]any{"hostname": "shop.counterfeit.example"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	// Keyword scan: products with prohibited keywords flag their store.
	_, err = e.owner.Exec(ctx, `INSERT INTO platform_settings (key, value) VALUES ('prohibited_keywords', '{"keywords": ["replica", "Counterfeit"]}')`)
	require.NoError(t, err)
	e.svc.Controls.InvalidateCache()
	e.createProduct(tshirt("Replica Designer Watch"))
	e.createProduct(tshirt("Plain Shirt"))
	w := &controls.KeywordScanWorker{Controls: e.svc.Controls}
	require.NoError(t, w.Work(ctx, &river.Job[controls.KeywordScanArgs]{}))
	require.NoError(t, w.Work(ctx, &river.Job[controls.KeywordScanArgs]{}), "again: one open flag, higher score")
	var flags, score int
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*), max(score) FROM trust_flags WHERE store_id = $1 AND source = 'prohibited_products'`,
		e.storeID).Scan(&flags, &score))
	assert.Equal(t, 1, flags)
	assert.Greater(t, score, 40)

	// New stores named with a prohibited keyword are flagged, not blocked.
	e.svc.Controls.ScreenNewStore(ctx, e.storeID, "Counterfeit Corner", "owner@example.com")
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT count(*) FROM trust_flags WHERE store_id = $1 AND source = 'signup_keywords'`, e.storeID).Scan(&flags))
	assert.Equal(t, 1, flags)
}
