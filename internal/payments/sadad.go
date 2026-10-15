package payments

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Sadad (Qatar), Web Checkout 2.1: a form signed with the merchant's secret
// key is posted to Sadad's page (the browser goes there through a small
// page of ours that submits it). The result comes back as a signed form
// post to the callback URL and a signed JSON webhook. The secret key decides
// test or live; one URL serves both.
// Docs: https://developer.sadad.qa/web-checkout_2.1/

const (
	SadadCheckoutURL = "https://sadadqa.com/webpurchase"
	SadadAPISandbox  = "https://api-sandbox.sadad.qa"
	SadadAPILive     = "https://api-s.sadad.qa"
)

type Sadad struct {
	HTTP        *http.Client
	CheckoutURL string
	// SandboxURL and LiveURL host the merchant API (the connection test).
	SandboxURL, LiveURL string
}

func NewSadad() *Sadad {
	return &Sadad{HTTP: &http.Client{Timeout: 20 * time.Second}, CheckoutURL: SadadCheckoutURL, SandboxURL: SadadAPISandbox, LiveURL: SadadAPILive}
}

func (g *Sadad) Info() GatewayInfo {
	return GatewayInfo{Provider: ProviderSadad, Name: "Sadad", Kind: "cards", Countries: []string{"QA"}, Currencies: []string{"QAR"},
		Methods: []string{"visa", "mastercard"},
		Fields: []Field{{Key: "merchant_id", Required: true}, {Key: "secret_key", Secret: true, Required: true},
			{Key: "website", Required: true}},
		Webhook: true, SignupURL: "https://sadad.qa", DocsURL: "https://developer.sadad.qa/web-checkout_2.1/",
		Title: "Credit / debit card", Description: "You'll be redirected to Sadad to pay securely."}
}

var sadadMID = regexp.MustCompile(`^[0-9]{4,12}$`)

func (g *Sadad) Check(c Creds, _ bool) error {
	if c["merchant_id"] != "" && !sadadMID.MatchString(c["merchant_id"]) {
		return fieldErr("merchant_id", "invalid", "The Merchant ID is the number shown under Payment Gateway in your Sadad panel.")
	}
	return nil
}

// sadadSign is Sadad's signature: SHA-256 (upper-case hex) of the secret key
// followed by the values in key order.
func sadadSign(secret string, params map[string]string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(secret)
	for _, k := range keys {
		b.WriteString(params[k])
	}
	sum := sha256.Sum256([]byte(b.String()))
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

func (g *Sadad) Create(_ context.Context, c Creds, _ bool, p Payment) (Session, error) {
	mobile := digitsOnly.ReplaceAllString(p.Phone, "")
	if len(mobile) == 8 {
		mobile = "974" + mobile
	}
	params := map[string]string{
		"merchant_id": c["merchant_id"], "ORDER_ID": p.AttemptID, "TXN_AMOUNT": decimal(p.Amount, p.Currency), "WEBSITE": c["website"],
		"CALLBACK_URL": p.ReturnURL, "MOBILE_NO": cmpOr(mobile, "97400000000"), "EMAIL": cmpOr(p.Email, "customer@sooquna.com"),
		"txnDate": time.Now().In(qatar).Format("2006-01-02"),
	}
	params["signature"] = sadadSign(c["secret_key"], params)
	return Session{Ref: p.AttemptID, Form: &PostForm{Action: g.CheckoutURL, Fields: params}}, nil
}

var qatar = time.FixedZone("AST", 3*60*60)

// verify checks a callback's checksumhash: the values as posted, then
// URL-decoded (Sadad's samples differ on which they sign).
func sadadVerify(secret string, raw, decoded map[string]string) bool {
	for _, set := range []map[string]string{decoded, raw} {
		got := set["checksumhash"]
		params := map[string]string{}
		for k, v := range set {
			if k != "checksumhash" {
				params[k] = v
			}
		}
		if got != "" && subtle.ConstantTimeCompare([]byte(sadadSign(secret, params)), []byte(strings.ToUpper(got))) == 1 {
			return true
		}
	}
	return false
}

func sadadState(status string) string {
	switch status {
	case "3":
		return "paid"
	case "2":
		return "failed"
	}
	return "pending"
}

// ReturnRef reads Sadad's signed callback (a form post). Without a valid
// signature nothing is taken from it.
func (g *Sadad) ReturnRef(r *http.Request, creds func() (Creds, bool)) (string, *StatusResult) {
	if r.Method != http.MethodPost {
		return "", nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 32<<10))
	if err != nil {
		return "", nil
	}
	raw, decoded := map[string]string{}, map[string]string{}
	for pair := range strings.SplitSeq(string(body), "&") {
		k, v, _ := strings.Cut(pair, "=")
		dk, _ := url.QueryUnescape(k)
		dv, _ := url.QueryUnescape(v)
		raw[dk], decoded[dk] = v, dv
	}
	ref := decoded["ORDERID"]
	c, ok := creds()
	if !ok || ref == "" || !sadadVerify(c["secret_key"], raw, decoded) {
		return ref, nil
	}
	st := &StatusResult{State: sadadState(decoded["transaction_status"]), Ref: ref, AttemptID: ref, Amount: decoded["TXNAMOUNT"], Currency: "QAR",
		Raw: map[string]any{"transaction_number": decoded["transaction_number"], "status": decoded["STATUS"], "resp_code": decoded["RESPCODE"],
			"resp_msg": decoded["RESPMSG"], "sandbox": decoded["issandboxmode"]}}
	return ref, st
}

// Status: Sadad's checkout has no lookup by our order id, so a payment
// settles from its signed callback or webhook; until then it is pending
// (and expires after an hour).
func (g *Sadad) Status(context.Context, Creds, bool, string) (StatusResult, error) {
	return StatusResult{State: "pending"}, nil
}

// TestConnection signs in to Sadad's merchant API with the same Merchant
// ID, secret key and website.
func (g *Sadad) TestConnection(ctx context.Context, c Creds, test bool) error {
	id, err := strconv.ParseInt(c["merchant_id"], 10, 64)
	if err != nil {
		return fieldErr("merchant_id", "invalid", "The Merchant ID is a number.")
	}
	base := g.LiveURL
	if test {
		base = g.SandboxURL
	}
	body, _ := json.Marshal(map[string]any{"sadadId": id, "secretKey": c["secret_key"], "domain": c["website"]})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/userbusinesses/login", bytes.NewReader(body)) //nolint:gosec // the provider's configured host (sandbox or live), never user input
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := g.HTTP.Do(req) //nolint:gosec // the configured Sadad host
	if err != nil {
		return &netError{ProviderSadad, err}
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return &GatewayError{Provider: ProviderSadad, Code: "unauthorized", Message: "Sadad rejected the Merchant ID, secret key or website."}
	case resp.StatusCode >= 300:
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return &GatewayError{Provider: ProviderSadad, Code: "gateway_error", Message: errorText(raw, resp.StatusCode)}
	}
	return nil
}

// Webhook: JSON signed like the callback (checksumhash over the other
// fields, in key order).
func (g *Sadad) Webhook(c Creds, _ http.Header, body []byte) (Webhook, error) {
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	var ev map[string]any
	if err := d.Decode(&ev); err != nil {
		return Webhook{}, errors.New("not a Sadad webhook")
	}
	vals := map[string]string{}
	for k, v := range ev {
		if v == nil {
			vals[k] = ""
		} else {
			vals[k] = fmt.Sprint(v)
		}
	}
	ref := vals["websiteRefNo"]
	if ref == "" {
		return Webhook{}, errors.New("not a Sadad payment webhook")
	}
	w := Webhook{Ref: ref, EventID: cmpOr(vals["transactionNumber"], ref) + ":" + vals["transactionStatus"]}
	if c["secret_key"] != "" && sadadVerify(c["secret_key"], vals, vals) {
		w.SigOK = true
		w.Verified = &StatusResult{State: sadadState(vals["transactionStatus"]), Ref: ref, AttemptID: ref, Amount: vals["txnAmount"], Currency: "QAR",
			Raw: map[string]any{"transaction_number": vals["transactionNumber"], "message": vals["message"], "sandbox": vals["isTestMode"]}}
	}
	return w, nil
}
