package customers

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/catalog"
	"github.com/ecom-platform/ecom/internal/customers/customersdb"
	"github.com/ecom-platform/ecom/internal/customers/segmentql"
	"github.com/ecom-platform/ecom/internal/identity"
	"github.com/ecom-platform/ecom/internal/media"
	"github.com/ecom-platform/ecom/internal/notify"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/platform/jobs"
	"github.com/ecom-platform/ecom/internal/platform/storage"
	"github.com/ecom-platform/ecom/internal/store"
	"github.com/ecom-platform/ecom/internal/store/storedb"
	"github.com/ecom-platform/ecom/internal/tenancy"
	"github.com/ecom-platform/ecom/internal/testutil/pgtest"
	"github.com/ecom-platform/ecom/internal/testutil/s3test"
	"github.com/ecom-platform/ecom/internal/testutil/valkeytest"
)

type env struct {
	t     *testing.T
	s     *Service
	owner *pgx.Conn
	media *media.Service
	store uuid.UUID
	ctx   context.Context // staff with every permission
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	pg := pgtest.New(t)
	app, err := db.Connect(ctx, pg.AppURL, db.Options{})
	require.NoError(t, err)
	t.Cleanup(app.Close)
	platform, err := db.Connect(ctx, pg.PlatformURL, db.Options{})
	require.NoError(t, err)
	t.Cleanup(platform.Close)
	owner, err := pgx.Connect(ctx, pg.OwnerURL)
	require.NoError(t, err)
	t.Cleanup(func() { owner.Close(ctx) })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rc := valkeytest.New(t)
	jc, err := jobs.NewInsertClient(app, log)
	require.NoError(t, err)
	tdb := db.NewTenantDB(app)
	ms := media.NewService(tdb, storage.New(s3test.New(t)), jc, rc, nil, log)
	cat := catalog.NewService(tdb, app, jc, rc, ms, log)
	n := notify.NewService(tdb, platform, jc, rc, nil, nil, log)
	s := NewService(Config{StorefrontURL: func(h string) string { return "https://" + h + ".myecom.test" }, Argon2: identity.FastArgon2},
		tdb, platform, jc, rc, cat, ms, n, nil, log)

	e := &env{t: t, s: s, owner: owner, media: ms}
	e.store, e.ctx = e.newStore("acme")
	return e
}

// newStore creates a provisioned store and a staff context for it.
func (e *env) newStore(handle string) (uuid.UUID, context.Context) {
	ctx := context.Background()
	id := ids.New()
	_, err := e.owner.Exec(ctx, `INSERT INTO stores (id, handle, name, status, country, currency, timezone) VALUES ($1, $2, $3, 'active', 'QA', 'QAR', 'Asia/Qatar')`,
		id, handle, strings.ToUpper(handle))
	require.NoError(e.t, err)
	require.NoError(e.t, e.s.ProvisioningStep().Run(ctx, storedb.Store{ID: id}, store.ProvisionParams{}))
	sc := tenancy.StoreContext{ID: id, Handle: handle, Name: strings.ToUpper(handle), Status: tenancy.StatusActive, Currency: "QAR",
		Country: "QA", Timezone: "Asia/Qatar"}
	c := tenancy.NewContext(ctx, sc)
	c = authz.WithEffective(c, authz.Effective{StoreID: id, UserID: uuid.New(), Kind: "owner", Permissions: authz.All()})
	return id, audit.WithActor(c, audit.Actor{Type: "user", ID: "staff-1", Name: "Sara"})
}

// limited is a staff context without the given permissions.
func (e *env) limited(drop ...authz.Permission) context.Context {
	var perms []authz.Permission
	for _, p := range authz.All() {
		keep := true
		for _, d := range drop {
			keep = keep && p != d
		}
		if keep {
			perms = append(perms, p)
		}
	}
	return authz.WithEffective(e.ctx, authz.Effective{StoreID: e.store, UserID: uuid.New(), Kind: "staff", Permissions: perms})
}

// storefront is a buyer's context (no staff permissions).
func storefront(staff context.Context) context.Context {
	sc, _ := tenancy.FromContext(staff)
	return tenancy.NewContext(context.Background(), sc)
}

func sp(s string) *string { return &s }

func (e *env) create(in CustomerInput) Customer {
	e.t.Helper()
	c, err := e.s.Create(e.ctx, in)
	require.NoError(e.t, err)
	return c
}

func code(t *testing.T, err error) string {
	t.Helper()
	require.Error(t, err)
	return errs.As(err).Code
}

func TestCreatePhoneAndPII(t *testing.T) {
	e := newEnv(t)
	c := e.create(CustomerInput{Phone: sp("5555 1234"), FirstName: sp(" Noor "), Tags: &[]string{"VIP", "vip", "wholesale"}})
	assert.Equal(t, "+97455551234", *c.Phone, "local number read in the store's country")
	assert.Nil(t, c.Email)
	assert.Equal(t, "Noor", c.DisplayName)
	assert.Equal(t, []string{"VIP", "wholesale"}, c.Tags, "tags deduplicated case-insensitively")

	_, err := e.s.Create(e.ctx, CustomerInput{FirstName: sp("Nobody")})
	assert.Equal(t, "invalid_required", code(t, err), "email or phone required")
	_, err = e.s.Create(e.ctx, CustomerInput{Phone: sp("+974 5555-1234")})
	assert.Equal(t, "invalid_taken", code(t, err), "same phone, other format")

	a := e.create(CustomerInput{Email: sp("Ali@Example.COM"), FirstName: sp("Ali")})
	assert.Equal(t, "ali@example.com", *a.Email)

	// Staff without customers.view_pii see masked contact details and can't change them.
	noPII := e.limited(authz.CustomersViewPII)
	got, err := e.s.Get(noPII, a.ID)
	require.NoError(t, err)
	assert.True(t, got.PIIMasked)
	assert.Equal(t, "a***@example.com", *got.Email)
	list, _, err := e.s.List(noPII, Filter{Query: "ali@example"})
	require.NoError(t, err)
	assert.Empty(t, list, "no searching by email without PII access")
	list, _, err = e.s.List(noPII, Filter{Query: "ali"})
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, "a***@example.com", *list[0].Email)
	_, err = e.s.Update(noPII, a.ID, CustomerInput{Email: sp("x@example.com")})
	assert.Equal(t, "pii_required", code(t, err))
	_, err = e.s.Update(noPII, a.ID, CustomerInput{Note: sp("Prefers delivery after 6pm")})
	assert.NoError(t, err, "non-PII edits are fine")

	// Optimistic concurrency.
	_, err = e.s.Update(e.ctx, a.ID, CustomerInput{FirstName: sp("Ali B"), Version: a.Version})
	assert.Equal(t, "version_conflict", code(t, err), "the note edit bumped the version")

	// Phone search by digits.
	list, _, err = e.s.List(e.ctx, Filter{Query: "5555 1234"})
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, c.ID, list[0].ID)
}

func TestAddressesFollowCountrySchema(t *testing.T) {
	e := newEnv(t)
	c := e.create(CustomerInput{Email: sp("a@example.com")})
	_, err := e.s.AddAddress(e.ctx, c.ID, AddressInput{})
	require.Error(t, err)
	assert.Len(t, errs.As(err).Fields, 4, "Qatar needs zone, street, building and municipality")

	qa := AddressInput{}
	qa.City, qa.Extra = "Doha", map[string]string{"zone": "66", "street": "950", "building": "12"}
	first, err := e.s.AddAddress(e.ctx, c.ID, qa)
	require.NoError(t, err)
	assert.True(t, first.IsDefault, "the first address is the default")
	assert.Equal(t, "QA", first.CountryCode, "country defaults to the store's")

	sa := AddressInput{Default: true}
	sa.CountryCode, sa.Address1, sa.City, sa.Zip = "SA", "King Fahd Rd", "Riyadh", "12345"
	sa.Extra = map[string]string{"building_number": "2929", "district": "Al Olaya"}
	second, err := e.s.AddAddress(e.ctx, c.ID, sa)
	require.NoError(t, err)
	assert.True(t, second.IsDefault)

	got, err := e.s.Get(e.ctx, c.ID)
	require.NoError(t, err)
	require.Len(t, got.Addresses, 2)
	assert.Equal(t, second.ID, got.DefaultAddress.ID)

	require.NoError(t, e.s.DeleteAddress(e.ctx, c.ID, second.ID))
	got, _ = e.s.Get(e.ctx, c.ID)
	assert.Equal(t, first.ID, got.DefaultAddress.ID, "the remaining address becomes default")

	masked, err := e.s.Get(e.limited(authz.CustomersViewPII), c.ID)
	require.NoError(t, err)
	assert.Equal(t, "Doha", masked.DefaultAddress.City, "city stays visible")
	assert.Equal(t, "•••", masked.DefaultAddress.Extra["building"])
	_, err = e.s.AddAddress(e.limited(authz.CustomersViewPII), c.ID, qa)
	assert.Equal(t, "pii_required", code(t, err))
}

func TestSegmentsAgainstPostgres(t *testing.T) {
	e := newEnv(t)
	list, err := e.s.Segments(e.ctx)
	require.NoError(t, err)
	require.Len(t, list, len(DefaultSegments), "defaults seeded at provisioning")

	vip := e.create(CustomerInput{Email: sp("vip@example.com"), Tags: &[]string{"VIP"},
		EmailMarketing: &ConsentInput{State: "subscribed"}})
	_ = e.create(CustomerInput{Email: sp("b@example.com")})
	_ = e.create(CustomerInput{Phone: sp("+966501234567")})
	// Order stats arrive from orders (module 13); set them directly here.
	require.NoError(t, e.s.tdb.WithStore(e.ctx, e.store, func(tx db.TenantTx) error {
		return e.s.AddOrderStats(e.ctx, tx, vip.ID, 3, 150000, time.Now().AddDate(0, 0, -100))
	}))
	qa := AddressInput{}
	qa.City, qa.Extra = "Doha", map[string]string{"zone": "1", "street": "2", "building": "3"}
	_, err = e.s.AddAddress(e.ctx, vip.ID, qa)
	require.NoError(t, err)

	for q, want := range map[string]int64{
		"number_of_orders >= 3":                                               1,
		"amount_spent > 1499.99 AND amount_spent < 1500.01":                   1,
		"amount_spent_percentile >= 90":                                       1,
		"number_of_orders >= 1 AND last_order_date < -90d":                    1,
		"customer_tags CONTAINS 'vip'":                                        1,
		"customer_tags NOT CONTAINS 'vip'":                                    2,
		"customer_cities CONTAINS 'doha'":                                     1,
		"customer_countries CONTAINS 'QA'":                                    1,
		"email_subscription_status = 'SUBSCRIBED'":                            1,
		"customer_account_status = 'ENABLED'":                                 3,
		"customer_email_domain = 'example.com'":                               2,
		"customer_email_domain != 'example.com'":                              0,
		"last_order_date IS NULL":                                             2,
		"NOT last_order_date > -30d":                                          3,
		"customer_added_date > -1d AND tax_exempt = false":                    3,
		"customer_added_date BETWEEN -1d AND 2099-01-01":                      3,
		"abandoned_checkout_date > -30d":                                      0,
		"products_purchased(id: '01a10c9a-cb76-722c-85e0-000000000001')":      0,
		"customer_language = 'en' OR sms_subscription_status != 'SUBSCRIBED'": 3,
	} {
		p, err := e.s.PreviewSegment(e.ctx, q)
		require.NoError(t, err, q)
		require.True(t, p.Valid, "%s: %v", q, p.Error)
		assert.Equal(t, want, p.Count, q)
		assert.Equal(t, int64(3), p.Total)
	}

	p, err := e.s.PreviewSegment(e.ctx, "number_of_order > 1")
	require.NoError(t, err, "invalid queries are a normal preview result")
	assert.False(t, p.Valid)
	assert.Contains(t, p.Error.Msg, "Did you mean number_of_orders?")

	g, err := e.s.CreateSegment(e.ctx, SegmentInput{Name: "Doha VIPs", Query: "customer_tags contains 'vip' and customer_cities contains 'Doha'"})
	require.NoError(t, err)
	assert.Equal(t, "customer_tags CONTAINS 'vip' AND customer_cities CONTAINS 'Doha'", g.Query, "stored normalized")
	require.NotNil(t, g.Count)
	assert.Equal(t, 1, *g.Count)
	members, _, err := e.s.List(e.ctx, Filter{SegmentID: &g.ID})
	require.NoError(t, err)
	require.Len(t, members, 1)
	assert.Equal(t, vip.ID, members[0].ID)
	_, err = e.s.CreateSegment(e.ctx, SegmentInput{Name: "Doha VIPs", Query: "tax_exempt = true"})
	assert.Equal(t, "invalid_taken", code(t, err))

	// Nightly snapshot for large segments, read by campaigns.
	require.NoError(t, e.s.tdb.WithStore(e.ctx, e.store, func(tx db.TenantTx) error {
		row, err := customersdb.New(tx).GetSegment(e.ctx, g.ID)
		if err != nil {
			return err
		}
		if err := e.s.materialize(e.ctx, tx, row); err != nil {
			return err
		}
		got, err := e.s.SegmentMemberIDs(e.ctx, tx, g.ID)
		assert.Equal(t, []uuid.UUID{vip.ID}, got)
		return err
	}))
}

// TestSegmentFuzzCorpusExecutes runs generated queries against Postgres:
// whatever compiles must also execute (no SQL errors, no injection).
func TestSegmentFuzzCorpusExecutes(t *testing.T) {
	e := newEnv(t)
	e.create(CustomerInput{Email: sp("x@example.com"), Tags: &[]string{"o'brien"}})
	values := map[string][]string{
		"number": {"0", "3", "999999999"}, "money": {"0", "12.5", "100000"}, "percent": {"0", "50", "100"},
		"date": {"-1d", "+2w", "-6m", "-1y", "2026-02-28", "1999-12-31"}, "boolean": {"true", "false"},
		"list": {"'vip'", "'o''brien'", "'%_\\\\'", "'; DROP TABLE customers; --'"}, "text": {"'ar'", "'\"x\"'", "'%'"},
	}
	n := 0
	for _, f := range segmentql.Fields() {
		if f.Function {
			continue
		}
		vals := values[f.Type]
		if f.Type == "enum" {
			vals = []string{"'" + f.Values[0] + "'"}
		}
		for _, op := range f.Operators {
			for _, v := range vals {
				var q string
				switch op {
				case "is_null":
					q = f.Name + " IS NULL"
				case "is_not_null":
					q = f.Name + " IS NOT NULL"
				case "between":
					q = f.Name + " BETWEEN " + v + " AND " + v
				case "contains":
					q = f.Name + " CONTAINS " + v
				case "not_contains":
					q = f.Name + " NOT CONTAINS " + v
				default:
					q = f.Name + " " + op + " " + v
				}
				q = "NOT (" + q + ") OR (" + q + ")" // every row matches: exercises NOT and NULLs
				p, err := e.s.PreviewSegment(e.ctx, q)
				require.NoError(t, err, q)
				require.True(t, p.Valid, "%s: %v", q, p.Error)
				n++
			}
		}
	}
	assert.Greater(t, n, 100)
	var count int
	require.NoError(t, e.owner.QueryRow(context.Background(), "SELECT count(*) FROM customers").Scan(&count))
	assert.Equal(t, 1, count, "nothing was dropped")
}

func TestMergeAndRedirect(t *testing.T) {
	e := newEnv(t)
	target := e.create(CustomerInput{Phone: sp("+97455550001"), FirstName: sp("Fatima"), Note: sp("Prefers WhatsApp"),
		Tags: &[]string{"vip"}})
	source := e.create(CustomerInput{Email: sp("fatima@example.com"), FirstName: sp("Fatma"), LastName: sp("Al-Thani"),
		Note: sp("Gift wrap"), Tags: &[]string{"wholesale"}, EmailMarketing: &ConsentInput{State: "subscribed"}})
	qa := AddressInput{}
	qa.City, qa.Extra = "Doha", map[string]string{"zone": "1", "street": "2", "building": "3"}
	_, err := e.s.AddAddress(e.ctx, source.ID, qa)
	require.NoError(t, err)
	require.NoError(t, e.s.tdb.WithStore(e.ctx, e.store, func(tx db.TenantTx) error {
		return e.s.AddOrderStats(e.ctx, tx, source.ID, 2, 30000, time.Now())
	}))

	p, err := e.s.PreviewMerge(e.ctx, target.ID, source.ID)
	require.NoError(t, err)
	require.Len(t, p.Conflicts, 1)
	assert.Equal(t, "first_name", p.Conflicts[0].Field)

	_, err = e.s.Merge(e.limited(authz.CustomersDelete), target.ID, MergeInput{SourceID: source.ID})
	assert.Equal(t, "permission_denied", code(t, err), "merging removes a customer")

	m, err := e.s.Merge(e.ctx, target.ID, MergeInput{SourceID: source.ID, Keep: map[string]string{"first_name": "target"}})
	require.NoError(t, err)
	assert.Equal(t, "Fatima", m.FirstName)
	assert.Equal(t, "Al-Thani", m.LastName, "blank filled from the source")
	assert.Equal(t, "fatima@example.com", *m.Email, "email moved over")
	assert.Equal(t, "Prefers WhatsApp\n\nGift wrap", m.Note)
	assert.ElementsMatch(t, []string{"vip", "wholesale"}, m.Tags)
	assert.Len(t, m.Addresses, 1)
	assert.True(t, m.Addresses[0].IsDefault)
	assert.Equal(t, 2, m.OrdersCount)
	assert.Equal(t, "300.00", m.AmountSpent)
	assert.True(t, m.AcceptsEmailMarketing, "consent given is kept")

	again, err := e.s.Get(e.ctx, source.ID)
	require.NoError(t, err)
	assert.Equal(t, target.ID, again.ID, "the merged id redirects")
	consents, err := e.s.Consents(e.ctx, target.ID)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(consents), 2, "history of both customers")
	timeline, _, err := e.s.Timeline(e.ctx, target.ID, "", 50)
	require.NoError(t, err)
	assert.Equal(t, "customer.merged", timeline[0].Verb)
}

func TestDuplicates(t *testing.T) {
	e := newEnv(t)
	a := e.create(CustomerInput{Email: sp("mariam.k@gmail.com"), FirstName: sp("Mariam")})
	b := e.create(CustomerInput{Email: sp("mariamk+shop@googlemail.com")})
	c := e.create(CustomerInput{Phone: sp("+97455551234")})
	d := e.create(CustomerInput{Phone: sp("+971555551234")})                           // same last 8 digits, other country code
	e.create(CustomerInput{Email: sp("someone@example.com"), FirstName: sp("Mariam")}) // name alone is too weak
	dups, err := e.s.Duplicates(e.ctx, a.ID)
	require.NoError(t, err)
	require.Len(t, dups, 1)
	assert.Equal(t, b.ID, dups[0].ID)
	assert.Equal(t, []string{"same_email"}, dups[0].Reasons)
	dups, err = e.s.Duplicates(e.ctx, c.ID)
	require.NoError(t, err)
	require.Len(t, dups, 1)
	assert.Equal(t, d.ID, dups[0].ID)
}

func TestEraseKeepsRowWithoutPII(t *testing.T) {
	e := newEnv(t)
	c := e.create(CustomerInput{Email: sp("erase@example.com"), FirstName: sp("Omar"), Note: sp("VIP"), Tags: &[]string{"vip"}})
	qa := AddressInput{}
	qa.City, qa.Extra = "Doha", map[string]string{"zone": "1", "street": "2", "building": "3"}
	_, err := e.s.AddAddress(e.ctx, c.ID, qa)
	require.NoError(t, err)
	_, err = e.s.AddComment(e.ctx, c.ID, "Called about refund")
	require.NoError(t, err)

	require.NoError(t, e.s.Erase(e.ctx, c.ID))
	got, err := e.s.Get(e.ctx, c.ID)
	require.NoError(t, err, "the row stays for orders")
	assert.Nil(t, got.Email)
	assert.Empty(t, got.FirstName+got.Note)
	assert.Empty(t, got.Tags)
	assert.Empty(t, got.Addresses)
	assert.NotNil(t, got.ErasedAt)
	tl, _, err := e.s.Timeline(e.ctx, c.ID, "", 50)
	require.NoError(t, err)
	for _, entry := range tl {
		assert.Empty(t, entry.Message, "timeline text erased")
	}
	reqs, err := e.s.PrivacyRequests(e.ctx, "", &c.ID)
	require.NoError(t, err)
	require.Len(t, reqs, 1)
	assert.Equal(t, "completed", reqs[0].Status)
	// The email is free again.
	e.create(CustomerInput{Email: sp("erase@example.com")})
}

// lastEmail returns the newest queued email of a type (vars + link).
func (e *env) lastEmail(typ string) (map[string]string, string) {
	e.t.Helper()
	var raw []byte
	require.NoError(e.t, e.owner.QueryRow(e.t.Context(),
		`SELECT args FROM river_job WHERE kind = 'notify.send' AND args->>'type' = $1 ORDER BY id DESC LIMIT 1`, typ).Scan(&raw))
	var a notify.SendArgs
	require.NoError(e.t, json.Unmarshal(raw, &a))
	return a.Vars, a.Link
}

var buyer = Client{IP: netip.MustParseAddr("203.0.113.9"), UserAgent: "test"}

func TestPasswordlessSignInAndSessions(t *testing.T) {
	e := newEnv(t)
	sf := storefront(e.ctx)
	require.NoError(t, e.s.RequestCode(sf, "Layla@Example.com", buyer))
	vars, _ := e.lastEmail("customer_login_code")
	require.Len(t, vars["code"], 6)

	_, err := e.s.VerifyCode(sf, "layla@example.com", "000000", buyer)
	if vars["code"] != "000000" {
		assert.ErrorIs(t, err, ErrInvalidCode)
	}
	sess, err := e.s.VerifyCode(sf, "layla@example.com", vars["code"], buyer)
	require.NoError(t, err)
	require.NotEmpty(t, sess.Token)
	_, err = e.s.VerifyCode(sf, "layla@example.com", vars["code"], buyer)
	assert.ErrorIs(t, err, ErrInvalidCode, "codes work once")

	me, err := e.s.Me(sf, sess)
	require.NoError(t, err)
	assert.Equal(t, "layla@example.com", *me.Email, "first sign-in creates the customer")
	got, err := e.s.SessionFor(sf, sess.Token)
	require.NoError(t, err)
	assert.Equal(t, me.ID, got.CustomerID)

	// A session cookie from store A is rejected on store B (specs 01 §9).
	_, other := e.newStore("other")
	_, err = e.s.SessionFor(storefront(other), sess.Token)
	assert.ErrorIs(t, err, ErrSignedOut)

	// Five wrong guesses burn the code.
	require.NoError(t, e.s.RequestCode(sf, "layla@example.com", Client{IP: netip.MustParseAddr("203.0.113.10")}))
	vars, _ = e.lastEmail("customer_login_code")
	for i := range 5 {
		_, err := e.s.VerifyCode(sf, "layla@example.com", "99999"+string(rune('0'+i)), Client{IP: netip.MustParseAddr("203.0.113.1" + string(rune('0'+i)))})
		require.Error(t, err)
	}
	_, err = e.s.VerifyCode(sf, "layla@example.com", vars["code"], Client{IP: netip.MustParseAddr("198.51.100.1")})
	assert.ErrorIs(t, err, ErrInvalidCode)

	// Disabling the customer ends their sessions.
	_, err = e.s.Update(e.ctx, me.ID, CustomerInput{State: sp("disabled")})
	require.NoError(t, err)
	_, err = e.s.SessionFor(sf, sess.Token)
	assert.ErrorIs(t, err, ErrSignedOut)
	require.NoError(t, e.s.RequestCode(sf, "layla@example.com", Client{IP: netip.MustParseAddr("198.51.100.2")}))
	vars, _ = e.lastEmail("customer_login_code")
	_, err = e.s.VerifyCode(sf, "layla@example.com", vars["code"], Client{IP: netip.MustParseAddr("198.51.100.2")})
	assert.ErrorIs(t, err, ErrAccountDisabled)
}

func TestNoAccessToAnotherCustomersAddress(t *testing.T) {
	e := newEnv(t)
	sf := storefront(e.ctx)
	signIn := func(email string) Session {
		require.NoError(t, e.s.RequestCode(sf, email, buyer))
		vars, _ := e.lastEmail("customer_login_code") //nolint:contextcheck // reads the test DB with t.Context()
		s, err := e.s.VerifyCode(sf, email, vars["code"], buyer)
		require.NoError(t, err)
		return s
	}
	alice, bob := signIn("alice@example.com"), signIn("bob@example.com")
	in := AddressInput{}
	in.City, in.Extra = "Doha", map[string]string{"zone": "1", "street": "2", "building": "3"}
	addr, err := e.s.AddMyAddress(sf, alice, in)
	require.NoError(t, err)

	in.City = "Al Wakrah"
	_, err = e.s.UpdateMyAddress(sf, bob, addr.ID, in)
	assert.ErrorIs(t, err, ErrAddressNotFound, "bob tampering with alice's address id")
	assert.ErrorIs(t, e.s.DeleteMyAddress(sf, bob, addr.ID), ErrAddressNotFound)
	assert.ErrorIs(t, e.s.SetMyDefaultAddress(sf, bob, addr.ID), ErrAddressNotFound)
	me, err := e.s.Me(sf, alice)
	require.NoError(t, err)
	require.Len(t, me.Addresses, 1)
	assert.Equal(t, "Doha", me.Addresses[0].City)
}

func TestClassicAccountsAndInvites(t *testing.T) {
	e := newEnv(t)
	sf := storefront(e.ctx)
	_, err := e.s.UpdateAccountSettings(e.ctx, AccountSettings{Accounts: "optional", LoginMethod: "classic", Version: 1})
	require.NoError(t, err)

	sess, emailed, err := e.s.Register(sf, RegisterInput{Email: "new@example.com", Password: "correct horse", FirstName: "Hamad", AcceptsMarketing: true}, buyer)
	require.NoError(t, err)
	assert.False(t, emailed)
	me, err := e.s.Me(sf, sess)
	require.NoError(t, err)
	assert.True(t, me.AcceptsEmailMarketing)
	_, err = e.s.Login(sf, "new@example.com", "wrong password", buyer)
	assert.ErrorIs(t, err, ErrInvalidLogin)
	_, err = e.s.Login(sf, "new@example.com", "correct horse", buyer)
	require.NoError(t, err)

	// A customer the store added can't be claimed by registering: they get an email.
	guest := e.create(CustomerInput{Email: sp("guest@example.com"), FirstName: sp("Guest")})
	_, emailed, err = e.s.Register(sf, RegisterInput{Email: "guest@example.com", Password: "attacker pass"}, buyer)
	require.NoError(t, err)
	assert.True(t, emailed)
	_, err = e.s.Login(sf, "guest@example.com", "attacker pass", buyer)
	assert.ErrorIs(t, err, ErrInvalidLogin)

	// Admin invite -> activation link -> password -> signed in.
	require.NoError(t, e.s.SendInvite(e.ctx, guest.ID))
	got, _ := e.s.Get(e.ctx, guest.ID)
	assert.Equal(t, "invited", got.State)
	_, link := e.lastEmail("customer_account_invite")
	u, err := url.Parse(link)
	require.NoError(t, err)
	assert.Equal(t, "acme.myecom.test", u.Host)
	_, err = e.s.Activate(sf, u.Query().Get("token"), "short", buyer)
	assert.Equal(t, "invalid_too_short", code(t, err))
	_, err = e.s.Activate(sf, u.Query().Get("token"), "guest's own pass", buyer)
	require.NoError(t, err)
	got, _ = e.s.Get(e.ctx, guest.ID)
	assert.Equal(t, "enabled", got.State)
	assert.Equal(t, "account_exists", code(t, e.s.SendInvite(e.ctx, guest.ID)))

	// Password reset revokes other sessions.
	require.NoError(t, e.s.RequestPasswordReset(sf, "new@example.com", buyer))
	_, link = e.lastEmail("customer_password_reset")
	u, _ = url.Parse(link)
	_, err = e.s.ResetPassword(sf, u.Query().Get("token"), "brand new pass", buyer)
	require.NoError(t, err)
	_, err = e.s.SessionFor(sf, sess.Token)
	assert.ErrorIs(t, err, ErrSignedOut)

	_, err = e.s.UpdateAccountSettings(e.ctx, AccountSettings{Accounts: "disabled", LoginMethod: "classic", Version: 2})
	require.NoError(t, err)
	_, err = e.s.Login(sf, "new@example.com", "brand new pass", buyer)
	assert.ErrorIs(t, err, ErrAccountsDisabled)
}

func TestDataRequestFromBuyer(t *testing.T) {
	e := newEnv(t)
	sf := storefront(e.ctx)
	require.NoError(t, e.s.RequestCode(sf, "d@example.com", buyer))
	vars, _ := e.lastEmail("customer_login_code")
	sess, err := e.s.VerifyCode(sf, "d@example.com", vars["code"], buyer)
	require.NoError(t, err)
	r, err := e.s.RequestMyData(sf, sess, "export")
	require.NoError(t, err)
	assert.Equal(t, "pending", r.Status)
	_, err = e.s.RequestMyData(sf, sess, "export")
	assert.Equal(t, "request_pending", code(t, err))

	r, err = e.s.ResolvePrivacyRequest(e.ctx, r.ID, true)
	require.NoError(t, err)
	assert.Equal(t, "processing", r.Status)
	key, err := e.s.buildExport(e.ctx, r.ID)
	require.NoError(t, err)
	assert.Contains(t, key, "/privacy-")
}

func TestCSVImportExport(t *testing.T) {
	e := newEnv(t)
	upload := func(data string) uuid.UUID {
		ticket, err := e.media.CreateUpload(e.ctx, media.UploadRequest{Filename: "c.csv", ContentType: "text/csv", Size: int64(len(data)), Purpose: "import"})
		require.NoError(t, err)
		req, _ := http.NewRequestWithContext(t.Context(), ticket.Method, ticket.URL, strings.NewReader(data))
		for k, v := range ticket.Headers {
			req.Header.Set(k, v)
		}
		req.ContentLength = int64(len(data))
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		a, err := e.media.CompleteUpload(e.ctx, ticket.UploadID)
		require.NoError(t, err)
		return a.ID
	}
	e.create(CustomerInput{Email: sp("existing@example.com"), FirstName: sp("Old")})
	data := "\ufeffFirst Name,Last Name,Email,Phone,Accepts Email Marketing,Default Address Address1,Default Address City,Default Address Country Code,Tags,Note\n" +
		"Huda,Saleh,huda@example.com,+97455559999,yes,Villa 7,Doha,QA,\"vip, wholesale\",Likes oud\n" +
		"New,Name,existing@example.com,,no,,,,,\n" +
		",,,,,,,,,\n" +
		"Ali,,ali@example.com,,,1 High St,London,GB,,\n"
	res, err := e.s.runImport(e.ctx, ImportArgs{Input: ImportInput{AssetID: upload(data), UpdateExisting: true}}, func(int) error { return nil })
	require.NoError(t, err)
	assert.Equal(t, 2, res.Created)
	assert.Equal(t, 1, res.Updated)
	assert.Equal(t, 1, res.Failed, "a row without email or phone")
	require.Len(t, res.Errors, 2)
	assert.Contains(t, res.Errors[0].Message, "Address skipped", "Qatar rows need zone/street/building")

	list, _, err := e.s.List(e.ctx, Filter{Query: "huda"})
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.True(t, list[0].AcceptsEmailMarketing)
	assert.Equal(t, []string{"vip", "wholesale"}, list[0].Tags)
	upd, _, _ := e.s.List(e.ctx, Filter{Query: "existing@"})
	assert.Equal(t, "New", upd[0].FirstName)

	// Export without PII access masks contact details.
	jobID := ids.New()
	out, err := e.s.runExport(e.limited(authz.CustomersViewPII), ExportArgs{JobID: jobID, Input: ExportInput{}}, func(int) error { return nil })
	require.NoError(t, err)
	assert.Equal(t, 3, out.Customers)
	rc, err := e.media.Storage().Get(e.ctx, false, out.File)
	require.NoError(t, err)
	body, _ := io.ReadAll(rc)
	rc.Close()
	recs, err := csv.NewReader(bytes.NewReader(body)).ReadAll()
	require.NoError(t, err)
	assert.Equal(t, exportHeader, recs[0])
	assert.NotContains(t, string(body), "huda@example.com")
	assert.Contains(t, string(body), "h***@example.com")
}
