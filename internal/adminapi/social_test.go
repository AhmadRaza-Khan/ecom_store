package adminapi

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/marketing"
	"github.com/sooquna/sooquna/internal/marketplaces"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// fakeSocial answers like Meta's Graph API (catalog, items_batch, products)
// and Google's Merchant API (token, data sources, product inputs, products).
type fakeSocial struct {
	mu          sync.Mutex
	metaBatches [][]map[string]any
	googleIns   []map[string]any
	googleDel   []string
	rejectMeta  string // retailer id Meta rejects
	gtinIssue   string // offer id Google disapproves for a missing GTIN
	tokenOK     bool
}

func newFakeSocial(t *testing.T) (*fakeSocial, *httptest.Server) {
	f := &fakeSocial{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		reply := func(code int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			if v != nil {
				_ = json.NewEncoder(w).Encode(v)
			}
		}
		p := r.URL.Path
		switch {
		// ----- Meta -----
		case p == "/CAT1" && r.Method == http.MethodGet:
			if r.URL.Query().Get("access_token") != "EAAB-good" {
				reply(400, map[string]any{"error": map[string]any{"message": "Invalid OAuth access token.", "code": 190}})
				return
			}
			reply(200, map[string]any{"id": "CAT1", "name": "Shop catalog"})
		case p == "/CAT1/items_batch":
			_ = r.ParseForm()
			var reqs []map[string]any
			_ = json.Unmarshal([]byte(r.PostForm.Get("requests")), &reqs)
			assert.Equal(t, "PRODUCT_ITEM", r.PostForm.Get("item_type"))
			f.metaBatches = append(f.metaBatches, reqs)
			reply(200, map[string]any{"handles": []string{"h1"}, "validation_status": []any{}})
		case p == "/CAT1/products":
			var data []map[string]any
			for _, b := range f.metaBatches {
				for _, rq := range b {
					id := rq["data"].(map[string]any)["id"].(string)
					st := map[string]any{"retailer_id": id, "review_status": "approved"}
					if id == f.rejectMeta {
						st["review_status"] = "rejected"
						st["errors"] = []map[string]any{{"title": "Image too small", "description": "Use at least 500 × 500 pixels.",
							"error_type": "IMAGE_TOO_SMALL", "error_priority": "HIGH"}}
					}
					data = append(data, st)
				}
			}
			reply(200, map[string]any{"data": data, "paging": map[string]any{}})
		// ----- Google -----
		case p == "/token":
			_ = r.ParseForm()
			if r.PostForm.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" || strings.Count(r.PostForm.Get("assertion"), ".") != 2 {
				reply(400, map[string]any{"error": "invalid_grant"})
				return
			}
			f.tokenOK = true
			reply(200, map[string]any{"access_token": "ya29.token", "expires_in": 3600})
		case strings.HasPrefix(p, "/datasources/v1/accounts/123/dataSources"):
			if r.Header.Get("Authorization") != "Bearer ya29.token" {
				reply(401, map[string]any{"error": map[string]any{"message": "unauthorized", "status": "UNAUTHENTICATED"}})
				return
			}
			if r.Method == http.MethodPost {
				reply(200, map[string]any{"name": "accounts/123/dataSources/999"})
				return
			}
			reply(200, map[string]any{"dataSources": []any{}})
		case p == "/products/v1/accounts/123/productInputs:insert":
			assert.Equal(t, "accounts/123/dataSources/999", r.URL.Query().Get("dataSource"))
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.googleIns = append(f.googleIns, body)
			reply(200, body)
		case strings.HasPrefix(p, "/products/v1/accounts/123/productInputs/") && r.Method == http.MethodDelete:
			f.googleDel = append(f.googleDel, strings.TrimPrefix(p, "/products/v1/accounts/123/productInputs/"))
			reply(200, map[string]any{})
		case p == "/products/v1/accounts/123/products":
			var list []map[string]any
			seen := map[string]bool{}
			for _, in := range f.googleIns {
				id := in["offerId"].(string)
				if seen[id] {
					continue
				}
				seen[id] = true
				st := map[string]any{"destinationStatuses": []map[string]any{{"approvedCountries": []string{"QA"}}}}
				if id == f.gtinIssue {
					st = map[string]any{"destinationStatuses": []map[string]any{{"disapprovedCountries": []string{"QA"}}},
						"itemLevelIssues": []map[string]any{{"code": "missing_gtin", "severity": "DISAPPROVED", "attribute": "gtin",
							"description": "Missing value [gtin]", "detail": "Add a GTIN for this product."}}}
				}
				list = append(list, map[string]any{"offerId": id, "contentLanguage": "en", "feedLabel": "QA", "productStatus": st})
			}
			reply(200, map[string]any{"products": list})
		default:
			reply(404, map[string]any{"error": map[string]any{"message": "not found: " + p}})
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func serviceAccountJSON(t *testing.T) string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	raw, _ := json.Marshal(map[string]string{"type": "service_account", "client_email": "sooquna@shop.iam.gserviceaccount.com",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})), "token_uri": "https://oauth2.googleapis.com/token"})
	return string(raw)
}

// Meta and Google catalogs: connect (Meta checks the token; Google signs a
// JWT, finds or creates its data source), publish products, items go out
// with the store's price and stock and UTM-tagged links; a price change
// reaches both within a sync; the channels' reviews come back as statuses
// and issues with a link to fix them (and resolve once fixed); a product
// without a photo is held back with our own issue; taking a product off
// removes it. TikTok and Snapchat show as feed channels. A cart permalink
// with a discount opens checkout with the code applied.
func TestSocialCatalogs(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	owner := plain(e.ownerID)
	f, srv := newFakeSocial(t)
	mk := e.svc.Marketplaces
	meta := marketplaces.NewMeta()
	meta.BaseURL = srv.URL
	mk.SetCatalog(marketplaces.ChannelMeta, meta)
	g := marketplaces.NewGoogle()
	g.BaseURL, g.TokenURL = srv.URL, srv.URL+"/token"
	mk.SetCatalog(marketplaces.ChannelGoogle, g)
	clock := time.Now()
	mk.SetClock(func() time.Time { return clock })

	tee := e.stocked("Social Tee", "50.00", 5)
	cap := e.stocked("Social Cap", "20.00", 3)
	// Test products have no photos: the tee gets one, the cap stays without.
	real := mk.Items()
	mk.SetItems(func(ctx context.Context, tx db.TenantTx, channel, locale, country string, products []uuid.UUID) ([]marketing.FeedItem, error) {
		items, err := real(ctx, tx, channel, locale, country, products)
		for i := range items {
			if items[i].ID == tee.variant {
				items[i].Image = "https://cdn.sooquna.test/tee.jpg"
				items[i].Issues = slicesWithout(items[i].Issues, "missing_image")
			}
		}
		return items, err
	})
	productOf := func(variant string) string {
		var id string
		require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT product_id FROM variants WHERE id = $1`, variant).Scan(&id))
		return id
	}

	status, chans := e.do(owner, http.MethodGet, e.store("/channels"), nil)
	require.Equal(t, http.StatusOK, status, "%v", chans)
	byChannel := map[string]map[string]any{}
	for _, c := range chans["data"].([]any) {
		byChannel[c.(map[string]any)["channel"].(string)] = c.(map[string]any)
	}
	assert.Equal(t, true, byChannel["meta"]["available"])
	assert.Equal(t, "feed", byChannel["tiktok"]["unavailable"])
	assert.Equal(t, "feed", byChannel["snapchat"]["unavailable"])

	settings := map[string]any{"language": "en", "country": "QA"}
	status, out := e.do(owner, http.MethodPost, e.store("/channels"), map[string]any{"channel": "meta", "settings": settings,
		"credentials": map[string]any{"catalog_id": "CAT1", "access_token": "EAAB-bad"}})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "a refused token: %v", out)
	status, metaConn := e.do(owner, http.MethodPost, e.store("/channels"), map[string]any{"channel": "meta", "settings": settings,
		"credentials": map[string]any{"catalog_id": "CAT1", "access_token": "EAAB-good"}})
	require.Equal(t, http.StatusCreated, status, "%v", metaConn)
	status, googleConn := e.do(owner, http.MethodPost, e.store("/channels"), map[string]any{"channel": "google", "settings": settings,
		"credentials": map[string]any{"merchant_id": "123", "service_account_json": serviceAccountJSON(t)}})
	require.Equal(t, http.StatusCreated, status, "%v", googleConn)
	assert.True(t, f.tokenOK, "a signed JWT was exchanged")
	assert.Equal(t, "accounts/123/dataSources/999", googleConn["settings"].(map[string]any)["remote"].(map[string]any)["data_source"])
	metaID, googleID := metaConn["id"].(string), googleConn["id"].(string)

	for _, id := range []string{metaID, googleID} {
		status, pub := e.do(owner, http.MethodPost, e.store("/channels/"+id+"/listings"), map[string]any{
			"product_ids": []string{productOf(tee.variant), productOf(cap.variant)}})
		require.Equal(t, http.StatusOK, status, "%v", pub)
		assert.EqualValues(t, 2, pub["listed"], "no SKU needed for catalogs")
	}
	f.mu.Lock()
	f.rejectMeta, f.gtinIssue = "", tee.variant
	f.mu.Unlock()
	ctx := context.Background()
	require.NoError(t, mk.Sync(ctx, e.storeID))

	// Meta: the tee went out; the cap (no photo) was held back.
	require.Len(t, f.metaBatches, 1)
	require.Len(t, f.metaBatches[0], 1)
	data := f.metaBatches[0][0]["data"].(map[string]any)
	assert.Equal(t, tee.variant, data["id"])
	assert.Equal(t, "50.00 QAR", data["price"])
	assert.Equal(t, "in stock", data["availability"])
	link, _ := url.Parse(data["link"].(string))
	assert.Equal(t, "facebook", link.Query().Get("utm_source"))
	// Google: price in micros, its own availability words.
	require.Len(t, f.googleIns, 1)
	attrs := f.googleIns[0]["productAttributes"].(map[string]any)
	assert.Equal(t, "50000000", attrs["price"].(map[string]any)["amountMicros"])
	assert.Equal(t, "IN_STOCK", attrs["availability"])
	assert.Equal(t, "QA", f.googleIns[0]["feedLabel"])

	issues := func(id string) []any {
		status, out := e.do(owner, http.MethodGet, e.store("/channels/"+id+"/issues"), nil)
		require.Equal(t, http.StatusOK, status, "%v", out)
		return out["data"].([]any)
	}
	metaIssues := issues(metaID)
	require.NotEmpty(t, metaIssues)
	var photo map[string]any
	for _, i := range metaIssues {
		if i.(map[string]any)["code"] == "local:missing_image" {
			photo = i.(map[string]any)
		}
	}
	require.NotNil(t, photo, "the cap's missing photo: %v", metaIssues)
	assert.Equal(t, "/products/"+productOf(cap.variant), photo["fix_path"])

	// Google's review: the tee is disapproved for a missing GTIN.
	var gtin map[string]any
	for _, i := range issues(googleID) {
		if i.(map[string]any)["code"] == "missing_gtin" {
			gtin = i.(map[string]any)
		}
	}
	require.NotNil(t, gtin)
	assert.Equal(t, "error", gtin["severity"])
	assert.Equal(t, "/products/"+productOf(tee.variant)+"/variants/"+tee.variant, gtin["fix_path"], "fixed on the variant")

	// A price change reaches both catalogs.
	status, out = e.do(owner, http.MethodPut, e.store("/variants/"+tee.variant), map[string]any{"price": "40.00"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.drainEvents()
	require.NoError(t, mk.Sync(ctx, e.storeID))
	last := f.metaBatches[len(f.metaBatches)-1]
	assert.Equal(t, "40.00 QAR", last[0]["data"].(map[string]any)["price"])
	assert.Equal(t, "40000000", f.googleIns[len(f.googleIns)-1]["productAttributes"].(map[string]any)["price"].(map[string]any)["amountMicros"])

	// Fixed at Google: the issue resolves on the next status read.
	f.mu.Lock()
	f.gtinIssue = ""
	f.mu.Unlock()
	clock = clock.Add(16 * time.Minute)
	require.NoError(t, mk.Sync(ctx, e.storeID))
	for _, i := range issues(googleID) {
		assert.NotEqual(t, "missing_gtin", i.(map[string]any)["code"])
	}
	status, list := e.do(owner, http.MethodGet, e.store("/channels/"+googleID+"/listings?status=active"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	assert.Len(t, list["data"], 1)

	// Taken off Meta and Google.
	for _, id := range []string{metaID, googleID} {
		status, out = e.do(owner, http.MethodPost, e.store("/channels/"+id+"/listings/remove"), map[string]any{"product_ids": []string{productOf(tee.variant)}})
		require.Equal(t, http.StatusOK, status, "%v", out)
	}
	require.NoError(t, mk.Sync(ctx, e.storeID))
	last = f.metaBatches[len(f.metaBatches)-1]
	assert.Equal(t, "DELETE", last[0]["method"])
	assert.Contains(t, f.googleDel, "en~QA~"+tee.variant)

	// A cart permalink with a discount opens checkout with the code applied.
	status, out = e.do(owner, http.MethodPost, e.store("/discounts"), map[string]any{"method": "code", "type": "order", "code": "INSTA10",
		"title": "Instagram", "value_type": "percentage", "value": "10"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	s := e.storefront()
	res, _ := s.do(http.MethodGet, "/cart/"+tee.variant+":2,"+cap.variant+":1?discount=INSTA10&utm_source=instagram", "", nil)
	require.Equal(t, http.StatusSeeOther, res.StatusCode)
	loc := res.Header.Get("Location")
	require.True(t, strings.HasPrefix(loc, "/checkouts/"), loc)
	assert.Contains(t, loc, "discount=INSTA10")
	token := strings.TrimPrefix(strings.SplitN(loc, "?", 2)[0], "/checkouts/")
	res, _ = s.do(http.MethodGet, loc, "", nil)
	assert.Equal(t, http.StatusOK, res.StatusCode)
	var codes []string
	var lines int
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT c.discount_codes, jsonb_array_length(c.line_items)
		FROM checkouts c WHERE c.token = $1`, token).Scan(&codes, &lines))
	assert.Contains(t, codes, "INSTA10")
	assert.Equal(t, 2, lines)

	status, rep := e.do(owner, http.MethodGet, e.store("/analytics/reports/sales_by_social_network"), nil)
	require.Equal(t, http.StatusOK, status, "%v", rep)
}

func slicesWithout(list []string, v string) []string {
	out := []string{}
	for _, x := range list {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

// The Sales channels page maps over each channel's marketplaces and fields:
// they're lists for every channel, feed-only ones included (never null).
func TestSalesChannelsListsAreNeverNull(t *testing.T) {
	e := newEnv(t)
	status, out := e.do(plain(e.ownerID), http.MethodGet, e.store("/channels"), nil)
	require.Equal(t, http.StatusOK, status, "%v", out)
	chans := out["data"].([]any)
	require.NotEmpty(t, chans)
	for _, c := range chans {
		ch := c.(map[string]any)
		assert.IsType(t, []any{}, ch["marketplaces"], "%s marketplaces", ch["channel"])
		assert.IsType(t, []any{}, ch["fields"], "%s fields", ch["channel"])
	}
}
