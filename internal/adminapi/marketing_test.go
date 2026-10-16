package adminapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/marketing"
	"github.com/sooquna/sooquna/internal/platform/mailer"
)

type fakeMail struct {
	mu   sync.Mutex
	sent []mailer.Message
}

func (f *fakeMail) Send(_ context.Context, m mailer.Message) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, m)
	return uuid.NewString(), nil
}

func (f *fakeMail) to(addr string) []mailer.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []mailer.Message
	for _, m := range f.sent {
		if m.To == addr {
			out = append(out, m)
		}
	}
	return out
}

// sendMarketing runs the queued marketing send jobs like the worker would.
func (e *env) sendMarketing() {
	e.t.Helper()
	ctx := context.Background()
	w := &marketing.SendWorker{Marketing: e.svc.Marketing}
	for range 20 {
		var id int64
		var raw []byte
		err := e.owner.QueryRow(ctx, `SELECT id, args FROM river_job WHERE kind = 'marketing.send' ORDER BY id LIMIT 1`).Scan(&id, &raw)
		if err != nil {
			return
		}
		var a marketing.SendArgs
		require.NoError(e.t, jsonUnmarshal(raw, &a))
		_, err = e.owner.Exec(ctx, `DELETE FROM river_job WHERE id = $1`, id)
		require.NoError(e.t, err)
		require.NoError(e.t, w.Work(ctx, &river.Job[marketing.SendArgs]{Args: a}))
	}
}

func jsonUnmarshal(raw []byte, v any) error { return json.Unmarshal(raw, v) }

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

var mTokenRe = regexp.MustCompile(`/\.sooquna/m/u/([A-Za-z0-9_\-]+)`)

func TestAbandonedCheckoutRecovery(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock()
	owner := plain(e.ownerID)
	ctx := context.Background()
	e.setFeature("abandoned_cart", nil, map[string]any{"discount_percent": 10, "discount_step": 1})

	s := e.storefront()
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	res, _ := s.do(http.MethodGet, "/checkout", "", nil)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	status, _ := s.api(http.MethodPatch, token, "", map[string]any{"email": "late@example.com",
		"shipping_address": map[string]any{"country_code": "QA", "first_name": "Late", "last_name": "Buyer", "city": "Doha", "address1": "Zone 66"}})
	require.Equal(t, http.StatusOK, status)

	// Abandoned for two hours: the first reminder goes out with a code.
	_, err := e.owner.Exec(ctx, `UPDATE checkouts SET last_activity_at = now() - interval '2 hours' WHERE token = $1`, token)
	require.NoError(t, err)
	require.NoError(t, (&checkout.SweepWorker{Pool: e.plat}).Work(ctx, nil))
	sweep := &marketing.SweepWorker{Marketing: e.svc.Marketing, Pool: e.plat}
	require.NoError(t, sweep.Work(ctx, nil))
	emails := e.queuedEmails("abandoned_checkout_discount")
	require.Len(t, emails, 1)
	link := emails[0]["link"].(string)
	assert.Contains(t, link, "/checkouts/"+token+"?")
	u, err := url.Parse(link)
	require.NoError(t, err)
	code := u.Query().Get("discount")
	assert.True(t, strings.HasPrefix(code, "BACK"), code)
	assert.Equal(t, "1", u.Query().Get("recover"))
	assert.Equal(t, "10", emails[0]["vars"].(map[string]any)["percent"])
	assert.NotEmpty(t, emails[0]["summary"].(map[string]any)["lines"])

	// Nothing more until the next step is due.
	require.NoError(t, sweep.Work(ctx, nil))
	assert.Len(t, e.queuedEmails("abandoned_checkout_discount"), 1)
	_, err = e.owner.Exec(ctx, `UPDATE checkouts SET last_activity_at = now() - interval '25 hours' WHERE token = $1`, token)
	require.NoError(t, err)
	require.NoError(t, sweep.Work(ctx, nil))
	emails = e.queuedEmails("abandoned_checkout_discount")
	require.Len(t, emails, 2)
	assert.Contains(t, emails[1]["link"], "discount="+code, "the same code again")

	status, list := e.do(owner, http.MethodGet, e.store("/abandoned-checkouts"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	row := list["data"].([]any)[0].(map[string]any)
	assert.Equal(t, float64(2), row["recovery_steps"])
	assert.NotNil(t, row["recovery_sent_at"])

	// Sent a moment ago: the manual reminder waits.
	status, out := e.do(owner, http.MethodPost, e.store("/abandoned-checkouts/"+row["id"].(string)+"/send-recovery"), nil)
	assert.Equal(t, http.StatusConflict, status, "%v", out)
	_, err = e.owner.Exec(ctx, `UPDATE checkouts SET recovery_sent_at = now() - interval '1 hour' WHERE token = $1`, token)
	require.NoError(t, err)
	status, out = e.do(owner, http.MethodPost, e.store("/abandoned-checkouts/"+row["id"].(string)+"/send-recovery"), nil)
	require.Equal(t, http.StatusNoContent, status, "%v", out)
	assert.Len(t, e.queuedEmails("abandoned_checkout_discount"), 3)

	// The buyer comes back from the email: the click is recorded and the code applied.
	res, _ = s.do(http.MethodGet, "/checkouts/"+token+"?"+u.RawQuery, "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	var clicked bool
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT recovery_clicked_at IS NOT NULL FROM checkouts WHERE token = $1`, token).Scan(&clicked))
	assert.True(t, clicked)
	status, view := s.api(http.MethodGet, token, "", nil)
	require.Equal(t, http.StatusOK, status, "%v", view)
	assert.Contains(t, strings.ToUpper(jsonString(view)), code)

	// The report counts it.
	status, rep := e.do(owner, http.MethodGet, e.store("/analytics/reports/abandoned_recovery"), nil)
	require.Equal(t, http.StatusOK, status, "%v", rep)
}

func TestCampaignsAutomationsFeedsSEO(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock()
	owner := plain(e.ownerID)
	ctx := context.Background()
	mail := &fakeMail{}
	e.svc.Marketing.SetMailer(mail)
	s := e.storefront()
	var productID, handle string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT p.id::text, p.handle FROM variants v JOIN products p ON p.id = v.product_id WHERE v.id = $1`,
		variant).Scan(&productID, &handle))

	// Customers: one subscribed, one not.
	status, sub := e.do(owner, http.MethodPost, e.store("/customers"), map[string]any{"first_name": "Noor", "email": "noor@example.com",
		"email_marketing": map[string]any{"state": "subscribed"}})
	require.Equal(t, http.StatusCreated, status, "%v", sub)
	status, out := e.do(owner, http.MethodPost, e.store("/customers"), map[string]any{"first_name": "Sam", "email": "sam@example.com"})
	require.Equal(t, http.StatusCreated, status, "%v", out)

	// ---- campaign ----
	content := map[string]any{"blocks": []any{
		map[string]any{"type": "header"},
		map[string]any{"type": "heading", "text": "Hello {{first_name}}"},
		map[string]any{"type": "text", "text": "New arrivals are here."},
		map[string]any{"type": "products", "product_ids": []string{productID}, "columns": 2},
		map[string]any{"type": "button", "text": "Shop now", "url": "/collections/all"},
	}}
	status, c := e.do(owner, http.MethodPost, e.store("/campaigns"), map[string]any{"name": "Spring sale", "subject": "Spring is here, {{first_name}}",
		"content": content})
	require.Equal(t, http.StatusCreated, status, "%v", c)
	cid := c["id"].(string)
	status, out = e.do(owner, http.MethodPost, e.store("/campaigns"), map[string]any{"name": "Bad", "content": map[string]any{"blocks": []any{
		map[string]any{"type": "button", "text": "x", "url": "javascript:alert(1)"}}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, aud := e.do(owner, http.MethodGet, e.store("/marketing/audience"), nil)
	require.Equal(t, http.StatusOK, status, "%v", aud)
	assert.Equal(t, float64(1), aud["count"], "only subscribers")
	status, pv := e.do(owner, http.MethodPost, e.store("/marketing/email-preview"), map[string]any{"subject": "x", "content": content})
	require.Equal(t, http.StatusOK, status, "%v", pv)
	assert.Contains(t, pv["html"], "Hello Noor")

	status, c = e.do(owner, http.MethodPost, e.store("/campaigns/"+cid+"/schedule"), map[string]any{"version": c["version"]})
	require.Equal(t, http.StatusOK, status, "%v", c)
	assert.Equal(t, "sending", c["status"])
	e.sendMarketing()
	got := mail.to("noor@example.com")
	require.Len(t, got, 1)
	assert.Empty(t, mail.to("sam@example.com"), "not subscribed")
	m := got[0]
	assert.Equal(t, "Spring is here, Noor", m.Subject)
	assert.Equal(t, "List-Unsubscribe=One-Click", m.Headers["List-Unsubscribe-Post"])
	assert.Contains(t, m.HTML, "Hello Noor")
	mtoken := mTokenRe.FindStringSubmatch(m.Headers["List-Unsubscribe"])[1]
	status, c = e.do(owner, http.MethodGet, e.store("/campaigns/"+cid), nil)
	require.Equal(t, http.StatusOK, status, "%v", c)
	assert.Equal(t, "sent", c["status"])
	assert.Equal(t, float64(1), c["stats"].(map[string]any)["sent"])

	// Opens and clicks come back through the store; the click leads to the product with UTM.
	res, _ := s.do(http.MethodGet, "/.sooquna/m/o/"+mtoken, "", nil)
	assert.Equal(t, "image/gif", res.Header.Get("Content-Type"))
	res, _ = s.do(http.MethodGet, "/.sooquna/m/c/"+mtoken+"?b=3&i=0", "", nil)
	require.Equal(t, http.StatusFound, res.StatusCode)
	loc := res.Header.Get("Location")
	assert.Contains(t, loc, "/products/"+handle)
	assert.Contains(t, loc, "utm_campaign=spring-sale")
	assert.Contains(t, loc, "utm_medium=email")

	// An order within 5 days of the click is attributed.
	order := e.codOrder(variant, 1)
	e.drainEvents()
	status, c = e.do(owner, http.MethodGet, e.store("/campaigns/"+cid), nil)
	require.Equal(t, http.StatusOK, status)
	st := c["stats"].(map[string]any)
	assert.Equal(t, float64(1), st["opened"])
	assert.Equal(t, float64(1), st["clicked"])
	assert.Equal(t, float64(1), st["orders"], "order %v", order["name"])
	assert.Positive(t, st["sales"])

	// One-click unsubscribe (RFC 8058).
	_, page := s.page("/.sooquna/m/u/" + mtoken)
	assert.Contains(t, page, "Unsubscribe")
	res, _ = s.do(http.MethodPost, "/.sooquna/m/u/"+mtoken, "application/x-www-form-urlencoded", strings.NewReader("List-Unsubscribe=One-Click"))
	require.Equal(t, http.StatusOK, res.StatusCode)
	var state string
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT email_marketing_state FROM customers WHERE email = 'noor@example.com'`).Scan(&state))
	assert.Equal(t, "unsubscribed", state)
	status, c = e.do(owner, http.MethodPut, e.store("/campaigns/"+cid), map[string]any{"name": "x", "version": c["version"], "content": content})
	assert.Equal(t, http.StatusConflict, status, "sent campaigns are final: %v", c)

	// ---- automation: welcome series ----
	status, recipes := e.do(owner, http.MethodGet, e.store("/marketing/flows/recipes"), nil)
	require.Equal(t, http.StatusOK, status, "%v", recipes)
	assert.GreaterOrEqual(t, len(recipes["data"].([]any)), 4)
	status, f := e.do(owner, http.MethodPost, e.store("/marketing/flows"), map[string]any{"recipe": "welcome"})
	require.Equal(t, http.StatusCreated, status, "%v", f)
	assert.Equal(t, "draft", f["status"])
	status, f = e.do(owner, http.MethodPost, e.store("/marketing/flows/"+f["id"].(string)+"/status"), map[string]any{"status": "active", "version": f["version"]})
	require.Equal(t, http.StatusOK, status, "%v", f)
	status, out = e.do(owner, http.MethodPost, e.store("/customers"), map[string]any{"first_name": "Lina", "email": "lina@example.com",
		"email_marketing": map[string]any{"state": "subscribed"}})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	e.drainEvents()
	require.NoError(t, e.svc.Marketing.RunFlowsNow(ctx, e.storeID))
	e.sendMarketing()
	welcome := mail.to("lina@example.com")
	require.Len(t, welcome, 1)
	assert.Contains(t, welcome[0].Subject, "10% off")
	var codeShown bool
	var next time.Time
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT r.next_run_at, position(dc.code IN $2) > 0 FROM marketing_flow_runs r
		JOIN discount_codes dc ON dc.store_id = r.store_id AND dc.code = r.context->>'discount_code' WHERE r.flow_id = $1`, f["id"], welcome[0].HTML).
		Scan(&next, &codeShown))
	assert.True(t, codeShown, "the issued code is in the email")
	assert.True(t, next.After(time.Now().Add(71*time.Hour)), "waits three days")
	// Once per customer: running again sends nothing new.
	require.NoError(t, e.svc.Marketing.RunFlowsNow(ctx, e.storeID))
	e.sendMarketing()
	assert.Len(t, mail.to("lina@example.com"), 1)
	status, flows := e.do(owner, http.MethodGet, e.store("/marketing/flows"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, float64(1), flows["data"].([]any)[0].(map[string]any)["stats"].(map[string]any)["sent"])

	// ---- product feeds ----
	status, feed := e.do(owner, http.MethodPost, e.store("/feeds"), map[string]any{"channel": "google", "name": "Google Shopping", "locale": "en"})
	require.Equal(t, http.StatusCreated, status, "%v", feed)
	feedURL, err := url.Parse(feed["url"].(string))
	require.NoError(t, err)
	res, body := s.do(http.MethodGet, feedURL.Path, "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode, "%s", body)
	xmlBody := string(body)
	assert.Contains(t, xmlBody, `xmlns:g="http://base.google.com/ns/1.0"`)
	assert.Contains(t, xmlBody, "<g:id>"+variant+"</g:id>")
	assert.Contains(t, xmlBody, "<g:availability>in_stock</g:availability>")
	assert.Contains(t, xmlBody, "/products/"+handle)
	res, body = s.do(http.MethodGet, strings.TrimSuffix(feedURL.Path, ".xml")+".tsv", "", nil)
	require.Equal(t, http.StatusOK, res.StatusCode)
	assert.True(t, strings.HasPrefix(string(body), "id\titem_group_id\ttitle"))
	res, _ = s.do(http.MethodGet, "/.sooquna/feeds/"+strings.Repeat("x", 30)+".xml", "", nil)
	assert.Equal(t, http.StatusNotFound, res.StatusCode)
	status, check := e.do(owner, http.MethodGet, e.store("/feeds/"+feed["id"].(string)+"/check"), nil)
	require.Equal(t, http.StatusOK, status, "%v", check)
	assert.Positive(t, check["items"])
	status, rotated := e.do(owner, http.MethodPost, e.store("/feeds/"+feed["id"].(string)+"/rotate"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.NotEqual(t, feed["url"], rotated["url"])

	// ---- SEO tools ----
	status, seo := e.do(owner, http.MethodGet, e.store("/seo/products?filter=missing_any"), nil)
	require.Equal(t, http.StatusOK, status, "%v", seo)
	require.NotEmpty(t, seo["data"])
	status, out = e.do(owner, http.MethodPut, e.store("/seo/products"), map[string]any{"products": []any{
		map[string]any{"id": productID, "seo_title": "Linen shirt | Sahil", "seo_description": "Breathable linen."}}})
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Equal(t, float64(1), out["updated"])
	_, page = s.page("/products/" + handle)
	assert.Contains(t, page, "Linen shirt | Sahil")
	status, out = e.do(owner, http.MethodPut, e.store("/seo/products"), map[string]any{"products": []any{
		map[string]any{"id": productID, "seo_title": strings.Repeat("x", 71)}}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)
	status, out = e.do(owner, http.MethodGet, e.store("/seo/alt-text"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(owner, http.MethodGet, e.store("/seo/structured-data"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	assert.Positive(t, out["products"])

	// Broken links: a menu link to a page that doesn't exist.
	status, menu := e.do(owner, http.MethodPost, e.store("/menus"), map[string]any{"title": "Promo", "handle": "promo",
		"items": []any{map[string]any{"title": "Gone", "type": "url", "url": "/pages/does-not-exist"},
			map[string]any{"title": "Shirt", "type": "url", "url": "/products/" + handle}}})
	require.Equal(t, http.StatusCreated, status, "%v", menu)
	status, links := e.do(owner, http.MethodPost, e.store("/seo/link-check"), nil)
	require.Equal(t, http.StatusOK, status, "%v", links)
	broken := jsonString(links["broken"])
	assert.Contains(t, broken, "/pages/does-not-exist")
	assert.NotContains(t, broken, "/products/"+handle)

	// Search engine verification tags on the home page.
	status, prefs := e.do(owner, http.MethodGet, e.store("/online-store/preferences"), nil)
	require.Equal(t, http.StatusOK, status)
	status, prefs = e.do(owner, http.MethodPut, e.store("/online-store/preferences"), map[string]any{"version": prefs["version"],
		"spam_protection": true, "blocked_countries": []string{}, "password_enabled": false,
		"verification_tags": map[string]any{"google": `<meta name="google-site-verification" content="abc123XYZ_-" />`}})
	require.Equal(t, http.StatusOK, status, "%v", prefs)
	assert.Equal(t, "abc123XYZ_-", prefs["verification_tags"].(map[string]any)["google"])
	_, page = s.page("/")
	assert.Contains(t, page, `<meta name="google-site-verification" content="abc123XYZ_-">`)

	// A test email to staff.
	status, out = e.do(owner, http.MethodPost, e.store("/marketing/email-test"), map[string]any{"subject": "Hi", "content": content, "to": []string{"staff@example.com"}})
	require.Equal(t, http.StatusNoContent, status, "%v", out)

	// Marketing overview.
	status, ov := e.do(owner, http.MethodGet, e.store("/marketing/overview"), nil)
	require.Equal(t, http.StatusOK, status, "%v", ov)
	assert.Equal(t, float64(2), ov["email"].(map[string]any)["sent"])
}
