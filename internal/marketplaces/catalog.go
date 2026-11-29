package marketplaces

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Catalog channels (specs-v2/63): Meta and Google take the store's
// products as a catalog (no orders: buyers check out on the store). The
// merchant brings their own access: a Meta system user token for their
// catalog, a Google service account added to their Merchant Center.

const (
	ChannelMeta     = "meta"
	ChannelGoogle   = "google"
	ChannelTikTok   = "tiktok"
	ChannelSnapchat = "snapchat"
)

// IsCatalog: a catalog channel (no listings review per marketplace, no orders).

const googleTokenURL = "https://oauth2.googleapis.com/token" //nolint:gosec // G101: a public endpoint, not a credential

func IsCatalog(channel string) bool {
	return channel == ChannelMeta || channel == ChannelGoogle || channel == ChannelTikTok || channel == ChannelSnapchat
}

// CatalogItem is one variant as a catalog entry. Amounts are minor units.
type CatalogItem struct {
	ID           string // our variant id: the retailer id / offer id
	GroupID      string
	Title        string
	Description  string
	Link         string
	Image        string
	Images       []string
	Availability string // in_stock | out_of_stock | backorder
	Price        int64
	SalePrice    *int64
	Currency     string
	Brand        string
	GTIN         string
	MPN          string
	Category     string
}

// Target is where in the account the items go.
type Target struct {
	Language   string // en, ar
	Country    string // QA, AE…
	DataSource string // Google: accounts/{id}/dataSources/{id}
}

// ItemStatus is what the channel thinks of an item.
type ItemStatus struct {
	Status string // pending | active | error
	Issues []Issue
}

type CatalogConnector interface {
	Info() Info
	// Prepare checks the access and readies the account (Google: its API
	// data source); settings it returns are kept on the connection.
	Prepare(ctx context.Context, c Creds, t Target) (map[string]string, error)
	Upsert(ctx context.Context, c Creds, t Target, items []CatalogItem) (map[string][]Issue, error)
	Delete(ctx context.Context, c Creds, t Target, ids []string) error
	Statuses(ctx context.Context, c Creds, t Target) (map[string]ItemStatus, error)
}

func money2(minor int64, currency string) string {
	f := decimalOf(minor, currency)
	return strconv.FormatFloat(f, 'f', int(exponent(currency)), 64)
}

func httpJSON(ctx context.Context, client *http.Client, channel, method, u, bearer string, body, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd) //nolint:gosec // G704: u is Meta's or Google's fixed API host plus an escaped path
	if err != nil {
		return err
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := client.Do(req) //nolint:gosec // G704: only Meta's and Google's fixed API hosts
	if err != nil {
		return &ChannelError{Channel: channel, Status: 503, Code: "unreachable", Message: "The channel couldn't be reached."}
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if res.StatusCode >= 300 {
		var e struct {
			Error json.RawMessage `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		var detail struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
			Status  string `json:"status"`
		}
		_ = json.Unmarshal(e.Error, &detail)
		ce := &ChannelError{Channel: channel, Status: res.StatusCode, Code: strconv.Itoa(res.StatusCode), Message: cmpOr(detail.Message, http.StatusText(res.StatusCode))}
		if detail.Status != "" {
			ce.Code = detail.Status
		}
		return ce
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// ---------- Meta ----------

// Meta is the Catalog Batch API (POST /{catalog_id}/items_batch, Graph
// API, the same version the WhatsApp module uses).
type Meta struct {
	BaseURL string
	HTTP    *http.Client
}

func NewMeta() *Meta {
	return &Meta{BaseURL: "https://graph.facebook.com/v21.0", HTTP: &http.Client{Timeout: 60 * time.Second}}
}

func (m *Meta) Info() Info {
	return Info{Channel: ChannelMeta, Name: "Facebook & Instagram", Available: true,
		Fields:  []Field{{Key: "catalog_id", Required: true}, {Key: "access_token", Required: true, Secret: true}},
		DocsURL: "https://www.facebook.com/business/help/1275400645914358", SignupURL: "https://business.facebook.com/commerce"}
}

func (m *Meta) url(path string, q url.Values, token string) string {
	if q == nil {
		q = url.Values{}
	}
	q.Set("access_token", token)
	return strings.TrimRight(m.BaseURL, "/") + path + "?" + q.Encode()
}

func (m *Meta) Prepare(ctx context.Context, c Creds, _ Target) (map[string]string, error) {
	var res struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := httpJSON(ctx, m.HTTP, ChannelMeta, http.MethodGet, m.url("/"+url.PathEscape(c["catalog_id"]), url.Values{"fields": {"id,name"}}, c["access_token"]),
		"", nil, &res); err != nil {
		return nil, err
	}
	return map[string]string{"catalog_name": res.Name}, nil
}

func metaAvailability(a string) string {
	switch a {
	case "in_stock":
		return "in stock"
	case "backorder":
		return "available for order"
	}
	return "out of stock"
}

func (m *Meta) Upsert(ctx context.Context, c Creds, _ Target, items []CatalogItem) (map[string][]Issue, error) {
	reqs := make([]map[string]any, 0, len(items))
	for _, it := range items {
		data := map[string]any{"id": it.ID, "title": clip(it.Title, 200), "description": clip(cmpOr(it.Description, it.Title), 9999),
			"availability": metaAvailability(it.Availability), "condition": "new", "price": money2(it.Price, it.Currency) + " " + it.Currency,
			"link": it.Link, "brand": clip(it.Brand, 100)}
		if it.SalePrice != nil {
			data["sale_price"] = money2(*it.SalePrice, it.Currency) + " " + it.Currency
		}
		if it.Image != "" {
			images := []map[string]any{{"url": it.Image}}
			for _, u := range it.Images {
				images = append(images, map[string]any{"url": u})
			}
			data["image"] = images
			data["image_link"] = it.Image
		}
		if it.GroupID != "" {
			data["item_group_id"] = it.GroupID
		}
		if it.GTIN != "" {
			data["gtin"] = it.GTIN
		}
		if it.Category != "" {
			data["product_type"] = clip(it.Category, 750)
		}
		reqs = append(reqs, map[string]any{"method": "UPDATE", "data": data})
	}
	raw, _ := json.Marshal(reqs)
	form := url.Values{"item_type": {"PRODUCT_ITEM"}, "allow_upsert": {"true"}, "requests": {string(raw)}, "access_token": {c["access_token"]}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(m.BaseURL, "/")+"/"+url.PathEscape(c["catalog_id"])+"/items_batch", //nolint:gosec // G704: Meta's fixed Graph host
		strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := m.HTTP.Do(req) //nolint:gosec // G704: Meta's fixed Graph host
	if err != nil {
		return nil, &ChannelError{Channel: ChannelMeta, Status: 503, Code: "unreachable", Message: "Meta couldn't be reached."}
	}
	defer res.Body.Close()
	var out struct {
		Handles          []string `json:"handles"`
		ValidationStatus []struct {
			RetailerID string `json:"retailer_id"`
			Errors     []struct {
				Message string `json:"message"`
			} `json:"errors"`
			Warnings []struct {
				Message string `json:"message"`
			} `json:"warnings"`
		} `json:"validation_status"`
		Error *struct {
			Message string `json:"message"`
			Code    int    `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&out)
	if res.StatusCode >= 300 || out.Error != nil {
		ce := &ChannelError{Channel: ChannelMeta, Status: res.StatusCode, Code: "error", Message: "Meta refused the catalog update."}
		if out.Error != nil {
			ce.Code, ce.Message = strconv.Itoa(out.Error.Code), out.Error.Message
			if out.Error.Code == 190 || out.Error.Code == 200 {
				ce.Status = http.StatusUnauthorized
			}
		}
		return nil, ce
	}
	issues := map[string][]Issue{}
	for _, v := range out.ValidationStatus {
		for _, e := range v.Errors {
			issues[v.RetailerID] = append(issues[v.RetailerID], Issue{Code: "meta_validation", Message: e.Message, Severity: "ERROR"})
		}
		for _, w := range v.Warnings {
			issues[v.RetailerID] = append(issues[v.RetailerID], Issue{Code: "meta_warning", Message: w.Message, Severity: "WARNING"})
		}
	}
	return issues, nil
}

func (m *Meta) Delete(ctx context.Context, c Creds, _ Target, ids []string) error {
	reqs := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		reqs = append(reqs, map[string]any{"method": "DELETE", "data": map[string]any{"id": id}})
	}
	raw, _ := json.Marshal(reqs)
	form := url.Values{"item_type": {"PRODUCT_ITEM"}, "requests": {string(raw)}, "access_token": {c["access_token"]}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(m.BaseURL, "/")+"/"+url.PathEscape(c["catalog_id"])+"/items_batch", //nolint:gosec // G704: Meta's fixed Graph host
		strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := m.HTTP.Do(req) //nolint:gosec // G704: Meta's fixed Graph host
	if err != nil {
		return &ChannelError{Channel: ChannelMeta, Status: 503, Code: "unreachable", Message: "Meta couldn't be reached."}
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		return &ChannelError{Channel: ChannelMeta, Status: res.StatusCode, Code: "error", Message: "Meta refused to remove the items."}
	}
	return nil
}

func (m *Meta) Statuses(ctx context.Context, c Creds, _ Target) (map[string]ItemStatus, error) {
	out := map[string]ItemStatus{}
	next := m.url("/"+url.PathEscape(c["catalog_id"])+"/products", url.Values{"fields": {"retailer_id,review_status,errors"}, "limit": {"500"}},
		c["access_token"])
	for page := 0; page < 40 && next != ""; page++ {
		var res struct {
			Data []struct {
				RetailerID   string `json:"retailer_id"`
				ReviewStatus string `json:"review_status"`
				Errors       []struct {
					Title         string `json:"title"`
					Description   string `json:"description"`
					ErrorType     string `json:"error_type"`
					ErrorPriority string `json:"error_priority"`
				} `json:"errors"`
			} `json:"data"`
			Paging struct {
				Next string `json:"next"`
			} `json:"paging"`
		}
		if err := httpJSON(ctx, m.HTTP, ChannelMeta, http.MethodGet, next, "", nil, &res); err != nil {
			return out, err
		}
		for _, d := range res.Data {
			st := ItemStatus{Status: "pending"}
			switch d.ReviewStatus {
			case "approved":
				st.Status = "active"
			case "rejected":
				st.Status = "error"
			}
			for _, e := range d.Errors {
				sev := "WARNING"
				if e.ErrorPriority == "HIGH" || d.ReviewStatus == "rejected" {
					sev = "ERROR"
				}
				st.Issues = append(st.Issues, Issue{Code: cmpOr(strings.ToLower(e.ErrorType), "meta_issue"), Message: strings.TrimSpace(e.Title + ". " + e.Description),
					Severity: sev})
			}
			out[d.RetailerID] = st
		}
		next = res.Paging.Next
	}
	return out, nil
}

// ---------- Google ----------

// Google is the Merchant API (products v1 and data sources v1, the
// successor of the Content API for Shopping), with a service account the
// merchant adds to their Merchant Center.
type Google struct {
	BaseURL  string
	TokenURL string // overrides the service account's token_uri (tests)
	HTTP     *http.Client

	mu     sync.Mutex
	tokens map[string]lwaToken
}

func NewGoogle() *Google {
	return &Google{BaseURL: "https://merchantapi.googleapis.com", HTTP: &http.Client{Timeout: 60 * time.Second}, tokens: map[string]lwaToken{}}
}

func (g *Google) Info() Info {
	return Info{Channel: ChannelGoogle, Name: "Google", Available: true,
		Fields:  []Field{{Key: "merchant_id", Required: true}, {Key: "service_account_json", Required: true, Secret: true}},
		DocsURL: "https://developers.google.com/merchant/api/guides/authorization/access-your-account", SignupURL: "https://merchants.google.com"}
}

type serviceAccount struct {
	ClientEmail string `json:"client_email"`
	PrivateKey  string `json:"private_key"`
	TokenURI    string `json:"token_uri"`
}

// token signs a JWT with the service account's key and trades it for an
// access token (OAuth 2.0 JWT bearer grant).
func (g *Google) token(ctx context.Context, c Creds) (string, error) {
	g.mu.Lock()
	t, ok := g.tokens[c["service_account_json"]]
	g.mu.Unlock()
	if ok && time.Now().Before(t.expires) {
		return t.value, nil
	}
	bad := &ChannelError{Channel: ChannelGoogle, Status: http.StatusUnauthorized, Code: "invalid_key", Message: "This isn't a valid service account key (JSON)."}
	var sa serviceAccount
	if err := json.Unmarshal([]byte(c["service_account_json"]), &sa); err != nil || sa.ClientEmail == "" || sa.PrivateKey == "" {
		return "", bad
	}
	block, _ := pem.Decode([]byte(sa.PrivateKey))
	if block == nil {
		return "", bad
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return "", bad
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return "", bad
	}
	// Always Google's token endpoint: the service account file's token_uri is
	// pasted by the merchant, and a signed assertion goes there.
	aud := cmpOr(g.TokenURL, googleTokenURL)
	now := time.Now()
	enc := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	unsigned := enc(map[string]string{"alg": "RS256", "typ": "JWT"}) + "." + enc(map[string]any{"iss": sa.ClientEmail,
		"scope": "https://www.googleapis.com/auth/content", "aud": aud, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix()})
	sum := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {unsigned + "." + base64.RawURLEncoding.EncodeToString(sig)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, aud, strings.NewReader(form.Encode())) //nolint:gosec // G704: Google's fixed token endpoint
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := g.HTTP.Do(req) //nolint:gosec // G704: Google's fixed token endpoint
	if err != nil {
		return "", &ChannelError{Channel: ChannelGoogle, Status: 503, Code: "unreachable", Message: "Google couldn't be reached."}
	}
	defer res.Body.Close()
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error_description"`
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	if out.AccessToken == "" {
		return "", &ChannelError{Channel: ChannelGoogle, Status: http.StatusUnauthorized, Code: "invalid_grant",
			Message: cmpOr(out.Error, "Google didn't accept the service account.")}
	}
	g.mu.Lock()
	g.tokens[c["service_account_json"]] = lwaToken{value: out.AccessToken, expires: now.Add(time.Duration(max(out.ExpiresIn-60, 30)) * time.Second)}
	g.mu.Unlock()
	return out.AccessToken, nil
}

func (g *Google) call(ctx context.Context, c Creds, method, path string, q url.Values, body, out any) error {
	tok, err := g.token(ctx, c)
	if err != nil {
		return err
	}
	u := strings.TrimRight(g.BaseURL, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return httpJSON(ctx, g.HTTP, ChannelGoogle, method, u, tok, body, out)
}

func account(c Creds) string {
	return "accounts/" + url.PathEscape(strings.TrimSpace(c["merchant_id"]))
}

// Prepare finds (or creates) Sooquna's API data source for the language
// and country.
func (g *Google) Prepare(ctx context.Context, c Creds, t Target) (map[string]string, error) {
	var list struct {
		DataSources []struct {
			Name                     string `json:"name"`
			DisplayName              string `json:"displayName"`
			Input                    string `json:"input"`
			PrimaryProductDataSource *struct {
				ContentLanguage string `json:"contentLanguage"`
				FeedLabel       string `json:"feedLabel"`
			} `json:"primaryProductDataSource"`
		} `json:"dataSources"`
	}
	if err := g.call(ctx, c, http.MethodGet, "/datasources/v1/"+account(c)+"/dataSources", nil, nil, &list); err != nil {
		return nil, err
	}
	for _, d := range list.DataSources {
		if d.Input == "API" && d.PrimaryProductDataSource != nil && d.PrimaryProductDataSource.ContentLanguage == t.Language &&
			strings.EqualFold(d.PrimaryProductDataSource.FeedLabel, t.Country) {
			return map[string]string{"data_source": d.Name}, nil
		}
	}
	var created struct {
		Name string `json:"name"`
	}
	body := map[string]any{"displayName": "Sooquna (" + t.Language + "-" + t.Country + ")",
		"primaryProductDataSource": map[string]any{"contentLanguage": t.Language, "feedLabel": t.Country, "countries": []string{t.Country}}}
	if err := g.call(ctx, c, http.MethodPost, "/datasources/v1/"+account(c)+"/dataSources", nil, body, &created); err != nil {
		return nil, err
	}
	if created.Name == "" {
		return nil, errors.New("google: no data source created")
	}
	return map[string]string{"data_source": created.Name}, nil
}

func googlePrice(minor int64, currency string) map[string]any {
	micros := minor
	for range 6 - int(exponent(currency)) {
		micros *= 10
	}
	return map[string]any{"amountMicros": strconv.FormatInt(micros, 10), "currencyCode": currency}
}

func (g *Google) Upsert(ctx context.Context, c Creds, t Target, items []CatalogItem) (map[string][]Issue, error) {
	issues := map[string][]Issue{}
	for _, it := range items {
		attrs := map[string]any{"title": clip(it.Title, 150), "description": clip(cmpOr(it.Description, it.Title), 5000), "link": it.Link,
			"availability": strings.ToUpper(it.Availability), "condition": "NEW", "price": googlePrice(it.Price, it.Currency), "brand": clip(it.Brand, 70)}
		if it.Image != "" {
			attrs["imageLink"] = it.Image
		}
		if len(it.Images) > 0 {
			attrs["additionalImageLinks"] = it.Images
		}
		if it.SalePrice != nil {
			attrs["salePrice"] = googlePrice(*it.SalePrice, it.Currency)
		}
		if it.GroupID != "" {
			attrs["itemGroupId"] = it.GroupID
		}
		if it.GTIN != "" {
			attrs["gtins"] = []string{it.GTIN}
		}
		if it.MPN != "" {
			attrs["mpn"] = it.MPN
		}
		attrs["identifierExists"] = it.GTIN != "" || it.MPN != ""
		if it.Category != "" {
			attrs["productTypes"] = []string{clip(it.Category, 750)}
		}
		body := map[string]any{"offerId": it.ID, "contentLanguage": t.Language, "feedLabel": t.Country, "productAttributes": attrs}
		err := g.call(ctx, c, http.MethodPost, "/products/v1/"+account(c)+"/productInputs:insert", url.Values{"dataSource": {t.DataSource}}, body, nil)
		var ce *ChannelError
		if errors.As(err, &ce) && !ce.Auth() && !ce.Retryable() {
			issues[it.ID] = append(issues[it.ID], Issue{Code: "google_refused", Message: ce.Message, Severity: "ERROR"})
			continue
		}
		if err != nil {
			return issues, err
		}
	}
	return issues, nil
}

func (g *Google) Delete(ctx context.Context, c Creds, t Target, ids []string) error {
	for _, id := range ids {
		err := g.call(ctx, c, http.MethodDelete, "/products/v1/"+account(c)+"/productInputs/"+url.PathEscape(t.Language+"~"+t.Country+"~"+id),
			url.Values{"dataSource": {t.DataSource}}, nil, nil)
		var ce *ChannelError
		if errors.As(err, &ce) && ce.Status == http.StatusNotFound {
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (g *Google) Statuses(ctx context.Context, c Creds, t Target) (map[string]ItemStatus, error) {
	out := map[string]ItemStatus{}
	token := ""
	for page := 0; page < 50; page++ {
		q := url.Values{"pageSize": {"1000"}}
		if token != "" {
			q.Set("pageToken", token)
		}
		var res struct {
			Products []struct {
				OfferID         string `json:"offerId"`
				ContentLanguage string `json:"contentLanguage"`
				FeedLabel       string `json:"feedLabel"`
				ProductStatus   struct {
					DestinationStatuses []struct {
						ApprovedCountries    []string `json:"approvedCountries"`
						PendingCountries     []string `json:"pendingCountries"`
						DisapprovedCountries []string `json:"disapprovedCountries"`
					} `json:"destinationStatuses"`
					ItemLevelIssues []struct {
						Code        string `json:"code"`
						Severity    string `json:"severity"`
						Attribute   string `json:"attribute"`
						Description string `json:"description"`
						Detail      string `json:"detail"`
					} `json:"itemLevelIssues"`
				} `json:"productStatus"`
			} `json:"products"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := g.call(ctx, c, http.MethodGet, "/products/v1/"+account(c)+"/products", q, nil, &res); err != nil {
			return out, err
		}
		for _, p := range res.Products {
			if p.ContentLanguage != t.Language || !strings.EqualFold(p.FeedLabel, t.Country) {
				continue
			}
			st := ItemStatus{Status: "pending"}
			approved, disapproved := false, false
			for _, d := range p.ProductStatus.DestinationStatuses {
				approved = approved || len(d.ApprovedCountries) > 0
				disapproved = disapproved || len(d.DisapprovedCountries) > 0
			}
			for _, i := range p.ProductStatus.ItemLevelIssues {
				sev := "WARNING"
				if i.Severity == "DISAPPROVED" {
					sev, disapproved = "ERROR", true
				}
				st.Issues = append(st.Issues, Issue{Code: i.Code, Message: strings.TrimSpace(i.Description + ". " + i.Detail), Severity: sev,
					Attributes: nonEmpty(i.Attribute)})
			}
			switch {
			case disapproved && !approved:
				st.Status = "error"
			case approved:
				st.Status = "active"
			}
			out[p.OfferID] = st
		}
		if token = res.NextPageToken; token == "" {
			break
		}
	}
	return out, nil
}

func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// feedOnly are catalogs reached through a scheduled feed (module 27):
// their catalog APIs need partner apps Sooquna doesn't have yet.
func feedOnly(channel string) Info {
	switch channel {
	case ChannelTikTok:
		return Info{Channel: ChannelTikTok, Name: "TikTok", Available: false, Unavailable: "feed",
			DocsURL: "https://ads.tiktok.com/help/article/how-to-create-a-catalog", SignupURL: "https://ads.tiktok.com"}
	default:
		return Info{Channel: ChannelSnapchat, Name: "Snapchat", Available: false, Unavailable: "feed",
			DocsURL: "https://businesshelp.snapchat.com/s/article/catalog-setup", SignupURL: "https://ads.snapchat.com"}
	}
}
