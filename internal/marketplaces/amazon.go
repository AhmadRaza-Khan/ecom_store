package marketplaces

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/money"
)

// Amazon is the Selling Partner API (https://developer-docs.amazon.com/sp-api),
// from the API models in github.com/amzn/selling-partner-api-models:
//
//   - authorization: Login with Amazon refresh tokens (x-amz-access-token);
//   - Listings Items 2021-08-01: put, patch (price and quantity), get, delete;
//   - Catalog Items 2022-04-01: find the ASIN for a barcode;
//   - Product Type Definitions 2020-09-01: categories and what they require;
//   - Orders 2026-01-01: searchOrders (v0 getOrders is deprecated), with
//     buyer, recipient, proceeds and fulfilment included;
//   - Orders v0 confirmShipment: tracking back to Amazon (not deprecated,
//     and not in 2026-01-01);
//   - Finances v0: fees per order;
//   - Sellers v1: the marketplaces the account sells on.
//
// amazon.ae and amazon.sa are served from the EU region endpoint.
type Amazon struct {
	BaseURL    string
	SandboxURL string
	TokenURL   string
	HTTP       *http.Client
	// Pace between listing calls (Listings Items: 5 a second).
	Pace time.Duration

	mu     sync.Mutex
	tokens map[string]lwaToken
	last   time.Time
}

type lwaToken struct {
	value   string
	expires time.Time
}

func NewAmazon() *Amazon {
	return &Amazon{BaseURL: "https://sellingpartnerapi-eu.amazon.com", SandboxURL: "https://sandbox.sellingpartnerapi-eu.amazon.com", //nolint:gosec // G101: Amazon's public endpoints, not credentials
		TokenURL: "https://api.amazon.com/auth/o2/token", HTTP: &http.Client{Timeout: 30 * time.Second}, Pace: 220 * time.Millisecond,
		tokens: map[string]lwaToken{}}
}

// AmazonMarketplaces Sooquna connects.
var AmazonMarketplaces = []Marketplace{
	{ID: "A2VIGQ35RCS4UG", Name: "amazon.ae", Country: "AE", Currency: "AED", Language: "en_AE", URL: "https://sellercentral.amazon.ae"},
	{ID: "A17E79C6D8DWNP", Name: "amazon.sa", Country: "SA", Currency: "SAR", Language: "en_AE", URL: "https://sellercentral.amazon.sa"},
}

func amazonMarketplace(id string) (Marketplace, bool) {
	for _, m := range AmazonMarketplaces {
		if m.ID == id {
			return m, true
		}
	}
	return Marketplace{}, false
}

func (a *Amazon) Info() Info {
	return Info{Channel: ChannelAmazon, Name: "Amazon", Available: true, Marketplaces: AmazonMarketplaces,
		Fields: []Field{{Key: "seller_id", Required: true}, {Key: "client_id", Required: true, Secret: true},
			{Key: "client_secret", Required: true, Secret: true}, {Key: "refresh_token", Required: true, Secret: true}},
		DocsURL: "https://developer-docs.amazon.com/sp-api/docs/self-authorization", SignupURL: "https://sell.amazon.ae"}
}

// ---------- transport ----------

func (a *Amazon) token(ctx context.Context, c Creds) (string, error) {
	key := c["client_id"] + "|" + c["refresh_token"]
	a.mu.Lock()
	t, ok := a.tokens[key]
	a.mu.Unlock()
	if ok && time.Now().Before(t.expires) {
		return t.value, nil
	}
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {c["refresh_token"]}, "client_id": {c["client_id"]},
		"client_secret": {c["client_secret"]}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.TokenURL, strings.NewReader(form.Encode())) //nolint:gosec // G704: Amazon's fixed token URL
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := a.HTTP.Do(req) //nolint:gosec // G704: requests go only to Amazon's fixed hosts
	if err != nil {
		return "", &ChannelError{Channel: ChannelAmazon, Status: 503, Code: "unreachable", Message: "Amazon couldn't be reached."}
	}
	defer res.Body.Close()
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	_ = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out)
	if res.StatusCode != http.StatusOK || out.AccessToken == "" {
		code := cmpOr(out.Error, "invalid_grant")
		return "", &ChannelError{Channel: ChannelAmazon, Status: http.StatusUnauthorized, Code: code,
			Message: cmpOr(out.Description, "Amazon didn't accept the client ID, secret and refresh token.")}
	}
	a.mu.Lock()
	a.tokens[key] = lwaToken{value: out.AccessToken, expires: time.Now().Add(time.Duration(max(out.ExpiresIn-60, 30)) * time.Second)}
	a.mu.Unlock()
	return out.AccessToken, nil
}

func cmpOr(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func (a *Amazon) pace() {
	if a.Pace <= 0 {
		return
	}
	a.mu.Lock()
	wait := a.Pace - time.Since(a.last)
	a.last = time.Now().Add(max(wait, 0))
	a.mu.Unlock()
	if wait > 0 {
		time.Sleep(wait)
	}
}

// do calls the API; out (when not nil) gets the JSON body. 404 is returned
// as a ChannelError with that status.
func (a *Amazon) do(ctx context.Context, c Creds, test bool, method, path string, q url.Values, body, out any) error {
	tok, err := a.token(ctx, c)
	if err != nil {
		return err
	}
	base := a.BaseURL
	if test {
		base = a.SandboxURL
	}
	u := strings.TrimRight(base, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd) //nolint:gosec // G704: u is Amazon's fixed SP-API host plus an escaped path
	if err != nil {
		return err
	}
	req.Header.Set("x-amz-access-token", tok)
	req.Header.Set("User-Agent", "Sooquna/1.0 (Language=Go)")
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := a.HTTP.Do(req) //nolint:gosec // G704: requests go only to Amazon's fixed hosts
	if err != nil {
		return &ChannelError{Channel: ChannelAmazon, Status: 503, Code: "unreachable", Message: "Amazon couldn't be reached."}
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if res.StatusCode >= 300 {
		var e struct {
			Errors []struct {
				Code    string `json:"code"`
				Message string `json:"message"`
				Details string `json:"details"`
			} `json:"errors"`
		}
		_ = json.Unmarshal(raw, &e)
		ce := &ChannelError{Channel: ChannelAmazon, Status: res.StatusCode, Code: strconv.Itoa(res.StatusCode), Message: http.StatusText(res.StatusCode)}
		if len(e.Errors) > 0 {
			ce.Code, ce.Message = e.Errors[0].Code, strings.TrimSpace(e.Errors[0].Message+" "+e.Errors[0].Details)
		}
		return ce
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// ---------- account ----------

func (a *Amazon) Check(ctx context.Context, c Creds, test bool) ([]string, error) {
	var res struct {
		Payload []struct {
			Marketplace struct {
				ID string `json:"id"`
			} `json:"marketplace"`
			Participation struct {
				IsParticipating bool `json:"isParticipating"`
			} `json:"participation"`
		} `json:"payload"`
	}
	if err := a.do(ctx, c, test, http.MethodGet, "/sellers/v1/marketplaceParticipations", nil, nil, &res); err != nil {
		return nil, err
	}
	var out []string
	for _, p := range res.Payload {
		if p.Participation.IsParticipating {
			out = append(out, p.Marketplace.ID)
		}
	}
	return out, nil
}

// ---------- listings ----------

// value is an attribute value as the Listings API takes it.
func value(marketplaceID string, v any, lang string) []map[string]any {
	m := map[string]any{"value": v, "marketplace_id": marketplaceID}
	if lang != "" {
		m["language_tag"] = lang
	}
	return []map[string]any{m}
}

func decimalOf(minor int64, currency string) float64 {
	f, _ := strconv.ParseFloat(money.Money{Amount: minor, Currency: money.Currency(currency)}.Decimal(), 64)
	return f
}

// minorOf reads a decimal amount ("19.99", "-3.5", "12.345") into the
// currency's minor units, rounding half away from zero.
func minorOf(s, currency string) int64 {
	s = strings.TrimSpace(s)
	exp, err := money.Currency(currency).Exponent()
	if s == "" || err != nil {
		return 0
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return 0
	}
	r.Mul(r, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(exp)), nil)))
	f, _ := r.Float64()
	if f < 0 {
		return -int64(-f + 0.5)
	}
	return int64(f + 0.5)
}

func offerAttributes(o Offer) map[string]any {
	attrs := map[string]any{
		"purchasable_offer": []map[string]any{{"marketplace_id": o.MarketplaceID, "currency": o.Currency,
			"our_price": []map[string]any{{"schedule": []map[string]any{{"value_with_tax": decimalOf(o.Price, o.Currency)}}}}}},
	}
	if !o.SkipQuantity {
		attrs["fulfillment_availability"] = []map[string]any{{"fulfillment_channel_code": "DEFAULT", "quantity": max(o.Quantity, 0)}}
	}
	return attrs
}

type submission struct {
	SKU    string  `json:"sku"`
	Status string  `json:"status"` // ACCEPTED | INVALID | VALID
	Issues []Issue `json:"issues"`
}

func (s submission) result() ListingResult {
	r := ListingResult{Status: "pending", Issues: s.Issues}
	if s.Status == "INVALID" || hasErrors(s.Issues) {
		r.Status = "error"
	}
	return r
}

func hasErrors(list []Issue) bool {
	for _, i := range list {
		if i.Severity == "ERROR" {
			return true
		}
	}
	return false
}

func listingPath(sellerID, sku string) string {
	return "/listings/2021-08-01/items/" + url.PathEscape(sellerID) + "/" + url.PathEscape(sku)
}

func (a *Amazon) PutListing(ctx context.Context, c Creds, test bool, l ListingPush) (ListingResult, error) {
	a.pace()
	m, _ := amazonMarketplace(l.MarketplaceID)
	attrs := offerAttributes(l.Offer)
	attrs["condition_type"] = value(l.MarketplaceID, "new_new", "")
	body := map[string]any{"productType": l.ProductType, "requirements": "LISTING", "attributes": attrs}
	if l.MatchedID != "" { // sell on an existing catalog product
		attrs["merchant_suggested_asin"] = value(l.MarketplaceID, l.MatchedID, "")
		body["requirements"] = "LISTING_OFFER_ONLY"
		if l.ProductType == "" {
			body["productType"] = "PRODUCT"
		}
	} else {
		attrs["item_name"] = value(l.MarketplaceID, l.Title, m.Language)
		if l.Brand != "" {
			attrs["brand"] = value(l.MarketplaceID, l.Brand, m.Language)
		}
		if l.Description != "" {
			attrs["product_description"] = value(l.MarketplaceID, l.Description, m.Language)
		}
		if l.ImageURL != "" {
			attrs["main_product_image_locator"] = []map[string]any{{"media_location": l.ImageURL, "marketplace_id": l.MarketplaceID}}
		}
		if l.Barcode != "" {
			attrs["externally_assigned_product_identifier"] = []map[string]any{{"type": barcodeType(l.Barcode), "value": l.Barcode,
				"marketplace_id": l.MarketplaceID}}
		}
		for k, raw := range l.Attributes {
			var v any
			if json.Unmarshal(raw, &v) != nil {
				continue
			}
			switch v.(type) {
			case []any, map[string]any: // already in Amazon's shape
				attrs[k] = v
			default:
				attrs[k] = value(l.MarketplaceID, v, "")
			}
		}
	}
	var res submission
	q := url.Values{"marketplaceIds": {l.MarketplaceID}, "issueLocale": {"en_US"}}
	if err := a.do(ctx, c, test, http.MethodPut, listingPath(c["seller_id"], l.SKU), q, body, &res); err != nil {
		return ListingResult{}, err
	}
	out := res.result()
	out.ExternalID, out.ProductType = l.MatchedID, fmt.Sprint(body["productType"])
	return out, nil
}

func (a *Amazon) PatchOffer(ctx context.Context, c Creds, test bool, o Offer) (ListingResult, error) {
	a.pace()
	attrs := offerAttributes(o)
	var patches []map[string]any
	for _, k := range []string{"purchasable_offer", "fulfillment_availability"} {
		if v, ok := attrs[k]; ok {
			patches = append(patches, map[string]any{"op": "replace", "path": "/attributes/" + k, "value": v})
		}
	}
	pt := cmpOr(o.ProductType, "PRODUCT")
	var res submission
	q := url.Values{"marketplaceIds": {o.MarketplaceID}, "issueLocale": {"en_US"}}
	if err := a.do(ctx, c, test, http.MethodPatch, listingPath(c["seller_id"], o.SKU), q, map[string]any{"productType": pt, "patches": patches}, &res); err != nil {
		return ListingResult{}, err
	}
	return res.result(), nil
}

func (a *Amazon) DeleteListing(ctx context.Context, c Creds, test bool, marketplaceID, sku string) error {
	a.pace()
	err := a.do(ctx, c, test, http.MethodDelete, listingPath(c["seller_id"], sku), url.Values{"marketplaceIds": {marketplaceID}}, nil, nil)
	if ce := (*ChannelError)(nil); errors.As(err, &ce) && ce.Status == http.StatusNotFound {
		return nil // already gone
	}
	return err
}

func (a *Amazon) ListingStatus(ctx context.Context, c Creds, test bool, marketplaceID, sku string) (ListingResult, error) {
	a.pace()
	var res struct {
		Summaries []struct {
			MarketplaceID string   `json:"marketplaceId"`
			ASIN          string   `json:"asin"`
			ProductType   string   `json:"productType"`
			Status        []string `json:"status"`
		} `json:"summaries"`
		Issues []Issue `json:"issues"`
	}
	q := url.Values{"marketplaceIds": {marketplaceID}, "includedData": {"summaries,issues"}, "issueLocale": {"en_US"}}
	err := a.do(ctx, c, test, http.MethodGet, listingPath(c["seller_id"], sku), q, nil, &res)
	if ce := (*ChannelError)(nil); errors.As(err, &ce) && ce.Status == http.StatusNotFound {
		return ListingResult{Status: "pending"}, nil // still being processed
	}
	if err != nil {
		return ListingResult{}, err
	}
	out := ListingResult{Status: "pending", Issues: res.Issues}
	for _, s := range res.Summaries {
		if s.MarketplaceID != "" && s.MarketplaceID != marketplaceID {
			continue
		}
		out.ExternalID, out.ProductType = s.ASIN, s.ProductType
		for _, st := range s.Status {
			if st == "BUYABLE" {
				out.Status = "active"
			}
		}
	}
	if hasErrors(res.Issues) {
		out.Status = "error"
	}
	return out, nil
}

func barcodeType(code string) string {
	switch len(code) {
	case 12:
		return "upc"
	case 14:
		return "gtin"
	}
	return "ean"
}

func (a *Amazon) Match(ctx context.Context, c Creds, test bool, marketplaceID, barcode string) (Match, bool, error) {
	barcode = strings.TrimSpace(barcode)
	if barcode == "" {
		return Match{}, false, nil
	}
	var res struct {
		Items []struct {
			ASIN         string `json:"asin"`
			ProductTypes []struct {
				MarketplaceID string `json:"marketplaceId"`
				ProductType   string `json:"productType"`
			} `json:"productTypes"`
			Summaries []struct {
				ItemName string `json:"itemName"`
			} `json:"summaries"`
		} `json:"items"`
	}
	q := url.Values{"identifiers": {barcode}, "identifiersType": {strings.ToUpper(barcodeType(barcode))}, "marketplaceIds": {marketplaceID},
		"includedData": {"summaries,productTypes"}}
	if err := a.do(ctx, c, test, http.MethodGet, "/catalog/2022-04-01/items", q, nil, &res); err != nil {
		return Match{}, false, err
	}
	if len(res.Items) == 0 {
		return Match{}, false, nil
	}
	it := res.Items[0]
	m := Match{ExternalID: it.ASIN}
	for _, p := range it.ProductTypes {
		m.ProductType = p.ProductType
	}
	if len(it.Summaries) > 0 {
		m.Title = it.Summaries[0].ItemName
	}
	return m, true, nil
}

func (a *Amazon) ProductTypes(ctx context.Context, c Creds, test bool, marketplaceID, keywords string) ([]ProductType, error) {
	var res struct {
		ProductTypes []ProductType `json:"productTypes"`
	}
	q := url.Values{"marketplaceIds": {marketplaceID}, "keywords": {keywords}, "locale": {"en_US"}}
	if err := a.do(ctx, c, test, http.MethodGet, "/definitions/2020-09-01/productTypes", q, nil, &res); err != nil {
		return nil, err
	}
	return res.ProductTypes, nil
}

// Requirements reads the product type's JSON schema (a link the API gives)
// for its required attributes.
func (a *Amazon) Requirements(ctx context.Context, c Creds, test bool, marketplaceID, productType string) ([]Attribute, error) {
	var def struct {
		Schema struct {
			Link struct {
				Resource string `json:"resource"`
			} `json:"link"`
		} `json:"schema"`
	}
	q := url.Values{"marketplaceIds": {marketplaceID}, "requirements": {"LISTING"}, "locale": {"en_US"}, "sellerId": {c["seller_id"]}}
	if err := a.do(ctx, c, test, http.MethodGet, "/definitions/2020-09-01/productTypes/"+url.PathEscape(productType), q, nil, &def); err != nil {
		return nil, err
	}
	if def.Schema.Link.Resource == "" {
		return nil, nil
	}
	if !a.amazonURL(def.Schema.Link.Resource) {
		return nil, &ChannelError{Channel: ChannelAmazon, Status: 502, Code: "schema_link", Message: "Amazon returned an unexpected product type link."}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, def.Schema.Link.Resource, nil) //nolint:gosec // G704: checked by amazonURL
	if err != nil {
		return nil, err
	}
	res, err := a.HTTP.Do(req) //nolint:gosec // G704: requests go only to Amazon's fixed hosts
	if err != nil {
		return nil, &ChannelError{Channel: ChannelAmazon, Status: 503, Code: "unreachable", Message: "Amazon couldn't be reached."}
	}
	defer res.Body.Close()
	var schema struct {
		Required   []string `json:"required"`
		Properties map[string]struct {
			Title string `json:"title"`
		} `json:"properties"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 32<<20)).Decode(&schema); err != nil {
		return nil, err
	}
	auto := map[string]bool{"item_name": true, "brand": true, "product_description": true, "main_product_image_locator": true,
		"externally_assigned_product_identifier": true, "purchasable_offer": true, "fulfillment_availability": true, "condition_type": true,
		"merchant_suggested_asin": true}
	var out []Attribute
	for _, name := range schema.Required {
		if auto[name] {
			continue
		}
		out = append(out, Attribute{Name: name, Title: cmpOr(schema.Properties[name].Title, name), Required: true})
	}
	return out, nil
}

// ---------- orders ----------

type spMoney struct {
	Amount       string `json:"amount"`
	CurrencyCode string `json:"currencyCode"`
}

func (m spMoney) minor() int64 { return minorOf(m.Amount, m.CurrencyCode) }

type spOrder struct {
	OrderID      string `json:"orderId"`
	CreatedTime  string `json:"createdTime"`
	SalesChannel struct {
		MarketplaceID string `json:"marketplaceId"`
	} `json:"salesChannel"`
	Buyer struct {
		BuyerName  string `json:"buyerName"`
		BuyerEmail string `json:"buyerEmail"`
	} `json:"buyer"`
	Recipient struct {
		DeliveryAddress *struct {
			Name          string `json:"name"`
			CompanyName   string `json:"companyName"`
			AddressLine1  string `json:"addressLine1"`
			AddressLine2  string `json:"addressLine2"`
			AddressLine3  string `json:"addressLine3"`
			City          string `json:"city"`
			District      string `json:"districtOrCounty"`
			StateOrRegion string `json:"stateOrRegion"`
			PostalCode    string `json:"postalCode"`
			CountryCode   string `json:"countryCode"`
			Phone         string `json:"phone"`
		} `json:"deliveryAddress"`
	} `json:"recipient"`
	Proceeds struct {
		GrandTotal spMoney `json:"grandTotal"`
	} `json:"proceeds"`
	Fulfillment struct {
		FulfillmentStatus string `json:"fulfillmentStatus"`
		FulfilledBy       string `json:"fulfilledBy"`
	} `json:"fulfillment"`
	OrderItems []struct {
		OrderItemID     string `json:"orderItemId"`
		QuantityOrdered int64  `json:"quantityOrdered"`
		Product         struct {
			ASIN      string `json:"asin"`
			Title     string `json:"title"`
			SellerSKU string `json:"sellerSku"`
			Price     struct {
				UnitPrice spMoney `json:"unitPrice"`
			} `json:"price"`
		} `json:"product"`
		Proceeds struct {
			Breakdowns []struct {
				Type     string  `json:"type"`
				Subtotal spMoney `json:"subtotal"`
			} `json:"breakdowns"`
		} `json:"proceeds"`
	} `json:"orderItems"`
}

func (o spOrder) market(raw json.RawMessage) MarketOrder {
	m := MarketOrder{ID: o.OrderID, MarketplaceID: o.SalesChannel.MarketplaceID, Status: strings.ToLower(o.Fulfillment.FulfillmentStatus),
		FulfilledBy: "merchant", Currency: o.Proceeds.GrandTotal.CurrencyCode, GrandTotal: o.Proceeds.GrandTotal.minor(),
		BuyerName: o.Buyer.BuyerName, BuyerEmail: o.Buyer.BuyerEmail, Raw: raw}
	if o.Fulfillment.FulfilledBy == "AMAZON" {
		m.FulfilledBy = "marketplace"
	}
	m.CreatedAt, _ = time.Parse(time.RFC3339, o.CreatedTime)
	if a := o.Recipient.DeliveryAddress; a != nil {
		first, last, _ := strings.Cut(strings.TrimSpace(a.Name), " ")
		m.Address = &address.Address{FirstName: first, LastName: last, Company: a.CompanyName, Address1: a.AddressLine1,
			Address2: strings.TrimSpace(a.AddressLine2 + " " + a.AddressLine3 + " " + a.District), City: a.City, ProvinceCode: a.StateOrRegion,
			Zip: a.PostalCode, CountryCode: strings.ToUpper(a.CountryCode), Phone: a.Phone}
	}
	for _, it := range o.OrderItems {
		item := MarketItem{OrderItemID: it.OrderItemID, SKU: it.Product.SellerSKU, ExternalID: it.Product.ASIN, Title: it.Product.Title,
			Quantity: it.QuantityOrdered}
		for _, b := range it.Proceeds.Breakdowns {
			v := b.Subtotal.minor()
			if m.Currency == "" {
				m.Currency = b.Subtotal.CurrencyCode
			}
			switch b.Type {
			case "ITEM":
				item.ItemTotal += v
			case "SHIPPING":
				item.Shipping += v
			case "DISCOUNT":
				item.Discount += abs(v)
			}
		}
		if item.ItemTotal == 0 { // no proceeds included: the unit price
			item.ItemTotal = it.Product.Price.UnitPrice.minor() * it.QuantityOrdered
			if m.Currency == "" {
				m.Currency = it.Product.Price.UnitPrice.CurrencyCode
			}
		}
		m.Items = append(m.Items, item)
	}
	return m
}

func abs(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func (a *Amazon) PullOrders(ctx context.Context, c Creds, test bool, marketplaceIDs []string, since time.Time) ([]MarketOrder, error) {
	var out []MarketOrder
	token := ""
	for page := 0; page < 50; page++ {
		q := url.Values{"lastUpdatedAfter": {since.UTC().Format(time.RFC3339)}, "marketplaceIds": {strings.Join(marketplaceIDs, ",")},
			"includedData": {"BUYER,RECIPIENT,PROCEEDS,FULFILLMENT,PROMOTION"}, "maxResultsPerPage": {"100"}}
		if token != "" {
			q.Set("paginationToken", token)
		}
		var res struct {
			Orders     []json.RawMessage `json:"orders"`
			Pagination struct {
				NextToken string `json:"nextToken"`
			} `json:"pagination"`
		}
		if err := a.do(ctx, c, test, http.MethodGet, "/orders/2026-01-01/orders", q, nil, &res); err != nil {
			return out, err
		}
		for _, raw := range res.Orders {
			var o spOrder
			if err := json.Unmarshal(raw, &o); err != nil || o.OrderID == "" {
				continue
			}
			out = append(out, o.market(raw))
		}
		if token = res.Pagination.NextToken; token == "" {
			break
		}
	}
	return out, nil
}

// amazonCarriers: carrier codes Amazon knows, by how our carriers are
// named; anything else goes as "Other" with its name.
var amazonCarriers = map[string]string{"aramex": "Aramex", "dhl": "DHL", "fedex": "FedEx", "ups": "UPS"}

func (a *Amazon) ConfirmShipment(ctx context.Context, c Creds, test bool, s Shipment) error {
	code, name := "Other", cmpOr(s.Carrier, "Other")
	for k, v := range amazonCarriers {
		if strings.Contains(strings.ToLower(s.Carrier), k) {
			code, name = v, ""
		}
	}
	items := make([]map[string]any, 0, len(s.Items))
	for _, it := range s.Items {
		items = append(items, map[string]any{"orderItemId": it.OrderItemID, "quantity": it.Quantity})
	}
	pkg := map[string]any{"packageReferenceId": s.PackageRef, "carrierCode": code, "trackingNumber": s.Tracking,
		"shipDate": s.ShippedAt.UTC().Format(time.RFC3339), "orderItems": items}
	if name != "" {
		pkg["carrierName"] = name
	}
	return a.do(ctx, c, test, http.MethodPost, "/orders/v0/orders/"+url.PathEscape(s.OrderID)+"/shipmentConfirmation", nil,
		map[string]any{"marketplaceId": s.MarketplaceID, "packageDetail": pkg}, nil)
}

func (a *Amazon) OrderFees(ctx context.Context, c Creds, test bool, orderID string) (int64, string, bool, error) {
	type fee struct {
		FeeAmount struct {
			CurrencyCode   string      `json:"CurrencyCode"`
			CurrencyAmount json.Number `json:"CurrencyAmount"`
		} `json:"FeeAmount"`
	}
	var res struct {
		Payload struct {
			FinancialEvents struct {
				ShipmentEventList []struct {
					ShipmentFeeList  []fee `json:"ShipmentFeeList"`
					OrderFeeList     []fee `json:"OrderFeeList"`
					ShipmentItemList []struct {
						ItemFeeList []fee `json:"ItemFeeList"`
					} `json:"ShipmentItemList"`
				} `json:"ShipmentEventList"`
			} `json:"FinancialEvents"`
		} `json:"payload"`
	}
	if err := a.do(ctx, c, test, http.MethodGet, "/finances/v0/orders/"+url.PathEscape(orderID)+"/financialEvents", nil, nil, &res); err != nil {
		return 0, "", false, err
	}
	events := res.Payload.FinancialEvents.ShipmentEventList
	if len(events) == 0 {
		return 0, "", false, nil
	}
	var total int64
	currency := ""
	add := func(list []fee) {
		for _, f := range list {
			currency = cmpOr(currency, f.FeeAmount.CurrencyCode)
			total -= minorOf(f.FeeAmount.CurrencyAmount.String(), f.FeeAmount.CurrencyCode) // fees are charged as negatives
		}
	}
	for _, e := range events {
		add(e.ShipmentFeeList)
		add(e.OrderFeeList)
		for _, it := range e.ShipmentItemList {
			add(it.ItemFeeList)
		}
	}
	return total, currency, true, nil
}

// amazonURL: a link from Amazon's responses (a product type's schema) is
// fetched only from Amazon's own hosts over https, or the configured API
// host (a test server).
func (a *Amazon) amazonURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	for _, base := range []string{a.BaseURL, a.SandboxURL} {
		if b, err := url.Parse(base); err == nil && b.Host != "" && b.Scheme == u.Scheme && b.Host == u.Host {
			return true
		}
	}
	h := strings.ToLower(u.Hostname())
	return u.Scheme == "https" && (strings.HasSuffix(h, ".amazonaws.com") || strings.HasSuffix(h, ".amazon.com"))
}
