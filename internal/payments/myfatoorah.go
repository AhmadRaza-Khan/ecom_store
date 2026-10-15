package payments

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// MyFatoorah (Kuwait, Saudi Arabia, UAE, Qatar, Bahrain, Oman, Jordan,
// Egypt): an invoice link (SendPayment, "LNK") opens MyFatoorah's page with
// every method enabled on the merchant's account — cards, Apple Pay, KNET,
// mada, Benefit, NAPS… The live host depends on the account's country; one
// sandbox serves all. Docs: https://docs.myfatoorah.com

const MyFatoorahTestURL = "https://apitest.myfatoorah.com"

var myFatoorahHosts = map[string]string{
	"KW": "https://api.myfatoorah.com", "BH": "https://api.myfatoorah.com", "JO": "https://api.myfatoorah.com", "OM": "https://api.myfatoorah.com",
	"AE": "https://api-ae.myfatoorah.com", "SA": "https://api-sa.myfatoorah.com", "QA": "https://api-qa.myfatoorah.com", "EG": "https://api-eg.myfatoorah.com",
}

// myFatoorahCurrency is each account country's base currency.
var myFatoorahCurrency = map[string]string{"KW": "KWD", "BH": "BHD", "JO": "JOD", "OM": "OMR", "AE": "AED", "SA": "SAR", "QA": "QAR", "EG": "EGP"}

type MyFatoorah struct {
	HTTP *http.Client
	// TestURL and LiveURL override the hosts (tests).
	TestURL, LiveURL string
}

func NewMyFatoorah() *MyFatoorah {
	return &MyFatoorah{HTTP: &http.Client{Timeout: 20 * time.Second}, TestURL: MyFatoorahTestURL}
}

func (g *MyFatoorah) api() httpJSON { return httpJSON{provider: ProviderMyFatoorah, client: g.HTTP} }

func (g *MyFatoorah) Info() GatewayInfo {
	return GatewayInfo{Provider: ProviderMyFatoorah, Name: "MyFatoorah", Kind: "cards",
		Countries:  []string{"QA", "KW", "SA", "AE", "BH", "OM", "JO", "EG"},
		Currencies: []string{"QAR", "KWD", "SAR", "AED", "BHD", "OMR", "JOD", "EGP"},
		Methods:    []string{"visa", "mastercard", "amex", "apple_pay", "mada", "knet", "benefit"},
		Fields: []Field{{Key: "api_key", Secret: true, Required: true}, {Key: "country", Required: true, Options: []string{"QA", "KW", "SA", "AE", "BH", "OM", "JO", "EG"}},
			{Key: "webhook_secret", Secret: true}},
		Webhook: true, SignupURL: "https://www.myfatoorah.com", DocsURL: "https://docs.myfatoorah.com/docs/overview",
		Title: "Credit / debit card", Description: "You'll be redirected to MyFatoorah to pay securely."}
}

func (g *MyFatoorah) Check(c Creds, _ bool) error {
	if c["country"] != "" && myFatoorahHosts[c["country"]] == "" {
		return fieldErr("country", "invalid", "Choose the country your MyFatoorah account is in.")
	}
	return nil
}

func (g *MyFatoorah) base(c Creds, test bool) string {
	if test {
		return g.TestURL
	}
	if g.LiveURL != "" {
		return g.LiveURL
	}
	return myFatoorahHosts[c["country"]]
}

func (g *MyFatoorah) auth(c Creds) map[string]string {
	return map[string]string{"Authorization": "Bearer " + c["api_key"]}
}

type myFatoorahEnvelope struct {
	IsSuccess bool            `json:"IsSuccess"`
	Message   string          `json:"Message"`
	Data      json.RawMessage `json:"Data"`
}

func (g *MyFatoorah) call(ctx context.Context, c Creds, test bool, path string, body, into any) error {
	var env myFatoorahEnvelope
	if err := g.api().do(ctx, http.MethodPost, g.base(c, test)+path, g.auth(c), body, &env); err != nil {
		return err
	}
	if !env.IsSuccess {
		return &GatewayError{Provider: ProviderMyFatoorah, Code: "gateway_error", Message: cmpOr(env.Message, "MyFatoorah declined the request.")}
	}
	if into != nil && len(env.Data) > 0 {
		return json.Unmarshal(env.Data, into)
	}
	return nil
}

var digitsOnly = regexp.MustCompile(`\D`)

func (g *MyFatoorah) Create(ctx context.Context, c Creds, test bool, p Payment) (Session, error) {
	lang := "EN"
	if p.Lang == "ar" {
		lang = "AR"
	}
	body := map[string]any{
		"CustomerName": strings.TrimSpace(cmpOr(p.FirstName+" "+p.LastName, "Customer")), "NotificationOption": "LNK",
		"InvoiceValue": json.Number(decimal(p.Amount, p.Currency)), "DisplayCurrencyIso": p.Currency, "Language": lang,
		"CustomerReference": p.AttemptID, "UserDefinedField": p.AttemptID, "CallBackUrl": p.ReturnURL, "ErrorUrl": p.ReturnURL,
	}
	if p.Email != "" {
		body["CustomerEmail"] = p.Email
	}
	if m := digitsOnly.ReplaceAllString(p.Phone, ""); strings.HasPrefix(m, "974") && len(m) == 11 {
		body["MobileCountryCode"], body["CustomerMobile"] = "+974", m[3:]
	}
	var res struct {
		InvoiceID  json.Number `json:"InvoiceId"`
		InvoiceURL string      `json:"InvoiceURL"`
	}
	if err := g.call(ctx, c, test, "/v2/SendPayment", body, &res); err != nil {
		return Session{}, err
	}
	if res.InvoiceURL == "" || res.InvoiceID == "" {
		return Session{}, &GatewayError{Provider: ProviderMyFatoorah, Code: "no_pay_url", Message: "MyFatoorah didn't return a payment page."}
	}
	return Session{Ref: res.InvoiceID.String(), RedirectURL: res.InvoiceURL}, nil
}

var myFatoorahID = regexp.MustCompile(`^[0-9A-Za-z-]{1,64}$`)

// ReturnRef: MyFatoorah appends ?paymentId=…; it is looked up by payment id.
func (g *MyFatoorah) ReturnRef(r *http.Request, _ func() (Creds, bool)) (string, *StatusResult) {
	q := r.URL.Query()
	id := cmpOr(q.Get("paymentId"), q.Get("PaymentId"))
	if !myFatoorahID.MatchString(id) {
		return "", nil
	}
	return "pay:" + id, nil
}

// Status looks a payment up by invoice id (ours) or "pay:{payment id}" (the
// buyer's return).
func (g *MyFatoorah) Status(ctx context.Context, c Creds, test bool, ref string) (StatusResult, error) {
	key, keyType := ref, "InvoiceId"
	if after, ok := strings.CutPrefix(ref, "pay:"); ok {
		key, keyType = after, "PaymentId"
	}
	if !myFatoorahID.MatchString(key) {
		return StatusResult{}, &GatewayError{Provider: ProviderMyFatoorah, Code: "bad_reference", Message: "Not a MyFatoorah reference."}
	}
	var res struct {
		InvoiceID         json.Number `json:"InvoiceId"`
		InvoiceStatus     string      `json:"InvoiceStatus"`
		InvoiceValue      json.Number `json:"InvoiceValue"`
		CustomerReference string      `json:"CustomerReference"`
		Transactions      []struct {
			PaymentID         string `json:"PaymentId"`
			TransactionStatus string `json:"TransactionStatus"`
			PaymentGateway    string `json:"PaymentGateway"`
			Error             string `json:"Error"`
		} `json:"InvoiceTransactions"`
	}
	if err := g.call(ctx, c, test, "/v2/GetPaymentStatus", map[string]string{"Key": key, "KeyType": keyType}, &res); err != nil {
		return StatusResult{}, err
	}
	out := StatusResult{Ref: res.InvoiceID.String(), AttemptID: res.CustomerReference, Amount: res.InvoiceValue.String(),
		Raw: map[string]any{"invoice_id": res.InvoiceID.String(), "invoice_status": res.InvoiceStatus, "invoice_value": res.InvoiceValue.String()}}
	// The invoice is in the account's base currency (the sandbox is a Kuwaiti account).
	out.Currency = myFatoorahCurrency[c["country"]]
	if test {
		out.Currency = "KWD"
	}
	switch strings.ToLower(res.InvoiceStatus) {
	case "paid":
		out.State = "paid"
	case "canceled", "cancelled":
		out.State = "cancelled"
	default:
		out.State = "pending"
		// The buyer came back from a failed or cancelled try.
		if n := len(res.Transactions); n > 0 {
			last := res.Transactions[n-1]
			out.Raw["payment_id"], out.Raw["transaction_status"], out.Raw["gateway"] = last.PaymentID, last.TransactionStatus, last.PaymentGateway
			switch strings.ToLower(last.TransactionStatus) {
			case "failed":
				out.State = "failed"
			case "canceled", "cancelled":
				out.State = "cancelled"
			}
		}
	}
	return out, nil
}

// TestConnection asks for an invoice that doesn't exist: a good key gets a
// normal "not found" answer, a bad one 401.
func (g *MyFatoorah) TestConnection(ctx context.Context, c Creds, test bool) error {
	if !test && myFatoorahHosts[c["country"]] == "" {
		return fieldErr("country", "required", "Choose the country your MyFatoorah account is in.")
	}
	_, err := g.Status(ctx, c, test, strconv.Itoa(1))
	if probeErr(err) != nil {
		var ge *GatewayError
		if errors.As(err, &ge) {
			return &GatewayError{Provider: ProviderMyFatoorah, Code: ge.Code, Message: "MyFatoorah rejected the API key."}
		}
		return err
	}
	return nil
}

// Webhook (version 2): MyFatoorah-Signature is HMAC-SHA256 (base64) with the
// webhook secret over "Invoice.Id=…,Invoice.Status=…,Transaction.Status=…,
// Transaction.PaymentId=…,Invoice.ExternalIdentifier=…".
func (g *MyFatoorah) Webhook(c Creds, h http.Header, body []byte) (Webhook, error) {
	var ev struct {
		Event struct {
			Code      json.Number `json:"Code"`
			Reference string      `json:"Reference"`
		} `json:"Event"`
		Data struct {
			Invoice struct {
				ID                 json.Number `json:"Id"`
				Status             string      `json:"Status"`
				ExternalIdentifier string      `json:"ExternalIdentifier"`
			} `json:"Invoice"`
			Transaction struct {
				Status    string `json:"Status"`
				PaymentID string `json:"PaymentId"`
			} `json:"Transaction"`
		} `json:"Data"`
	}
	if err := json.Unmarshal(body, &ev); err != nil || ev.Data.Invoice.ID == "" {
		return Webhook{}, errors.New("not a MyFatoorah payment webhook")
	}
	d := ev.Data
	s := "Invoice.Id=" + d.Invoice.ID.String() + ",Invoice.Status=" + d.Invoice.Status + ",Transaction.Status=" + d.Transaction.Status +
		",Transaction.PaymentId=" + d.Transaction.PaymentID + ",Invoice.ExternalIdentifier=" + d.Invoice.ExternalIdentifier
	m := hmac.New(sha256.New, []byte(c["webhook_secret"]))
	m.Write([]byte(s))
	want := base64.StdEncoding.EncodeToString(m.Sum(nil))
	event := cmpOr(ev.Event.Reference, d.Invoice.ID.String()+":"+d.Transaction.PaymentID+":"+d.Transaction.Status)
	return Webhook{Ref: d.Invoice.ID.String(), EventID: event,
		SigOK: c["webhook_secret"] != "" && hmac.Equal([]byte(want), []byte(h.Get("MyFatoorah-Signature")))}, nil
}
