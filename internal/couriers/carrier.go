// Package couriers connects a store's own courier accounts (specs 14 §4):
// shipping labels bought from the order page, tracking until delivery (the
// courier's webhooks, or polling), and live rates at checkout. Credentials
// are encrypted like payment providers'.
package couriers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Carrier is one courier's API.
type Carrier interface {
	Info() Info
	// Check validates the credentials' shape before they are saved.
	Check(c Creds) error
	TestConnection(ctx context.Context, c Creds, test bool) error
	// Quote prices a parcel per service (ErrUnsupported when the courier has
	// no rates API).
	Quote(ctx context.Context, c Creds, test bool, q QuoteRequest) ([]Quote, error)
	// Create books the shipment and returns its tracking number and label.
	Create(ctx context.Context, c Creds, test bool, r ShipmentRequest) (Shipment, error)
	// Label fetches a label the courier prepares after booking.
	Label(ctx context.Context, c Creds, test bool, s Shipment) ([]byte, error)
	// Cancel cancels a booked shipment (ErrUnsupported: void it here only).
	Cancel(ctx context.Context, c Creds, test bool, s Shipment) error
	// Track returns the shipment's events and where it stands.
	Track(ctx context.Context, c Creds, test bool, s Shipment) (Tracking, error)
}

// webhooker parses a courier's tracking webhook.
type webhooker interface {
	Webhook(c Creds, h http.Header, body []byte) (ref string, t Tracking, err error)
}

// registrar registers our webhook with the courier when an account connects.
type registrar interface {
	Register(ctx context.Context, c Creds, test bool, url string) (id string, err error)
}

var ErrUnsupported = errors.New("not supported by this courier")

// Creds are a store's credentials for one courier.
type Creds map[string]string

// Field is one credential the merchant enters.
type Field struct {
	Key      string `json:"key"`
	Secret   bool   `json:"secret"`
	Required bool   `json:"required"`
}

// Product is a courier product the merchant can choose for a label.
type Product struct {
	Code          string `json:"code"`
	Name          string `json:"name"`
	Domestic      bool   `json:"domestic"`      // within one country
	International bool   `json:"international"` // across borders
}

type Info struct {
	Carrier   string    `json:"carrier"`
	Name      string    `json:"name"`
	Countries []string  `json:"countries"`
	Fields    []Field   `json:"fields"`
	Services  []Product `json:"services"`
	Rates     bool      `json:"rates"`   // live rates at checkout
	COD       bool      `json:"cod"`     // collects cash on delivery
	Cancel    bool      `json:"cancel"`  // cancels a booked shipment
	Webhook   bool      `json:"webhook"` // pushes tracking (else polled)
	SignupURL string    `json:"signup_url"`
	DocsURL   string    `json:"docs_url"`
	// TrackURL is the public tracking page ("%s" is the tracking number).
	TrackURL string `json:"-"`
}

// Party is a sender or receiver.
type Party struct {
	Name, Company, Phone, Email string
	Address1, Address2          string
	City, Province, Zip         string
	Country                     string // ISO 3166-1 alpha-2
	Lat, Lng                    *float64
}

type Item struct {
	Title       string
	SKU         string
	Quantity    int64
	UnitPrice   int64 // minor units
	WeightGrams int64 // per unit
}

// Parcel is the box, in centimetres and grams (contents included).
type Parcel struct {
	LengthCm, WidthCm, HeightCm float64
	WeightGrams                 int64
}

type QuoteRequest struct {
	Service  string // a product to price; "" = the courier's choice
	From, To Party
	Parcel   Parcel
	Items    []Item
	Value    int64 // goods value, minor units
	Currency string
}

type Quote struct {
	Service  string `json:"service"`
	Name     string `json:"name"`
	Amount   int64  `json:"amount"` // minor units of Currency
	Currency string `json:"currency"`
	Days     int    `json:"days,omitempty"`
}

type ShipmentRequest struct {
	Reference   string // the order name ("#1001"), shown on the label
	OrderNumber string // unique per shipment (our id)
	Service     string
	From, To    Party
	Parcel      Parcel
	Items       []Item
	Value       int64 // goods value, minor units
	Shipping    int64 // what the buyer paid for shipping
	COD         int64 // cash to collect on delivery; 0: prepaid
	Currency    string
	Description string
	ShipDate    time.Time
}

type Shipment struct {
	Ref         string // the courier's id
	Tracking    string
	TrackingURL string
	Label       []byte // PDF; nil when the courier prepares it later
	Service     string
}

// Status is where a shipment stands, in the fulfillment's words.
type Status string

const (
	StatusNone      Status = ""
	StatusInTransit Status = "in_transit"
	StatusOut       Status = "out_for_delivery"
	StatusAttempted Status = "attempted_delivery"
	StatusDelivered Status = "delivered"
	StatusFailure   Status = "failure"
	StatusReturned  Status = "returned" // back with the merchant: the fulfillment shows failure
	StatusCancelled Status = "cancelled"
)

type Event struct {
	At          time.Time `json:"at"`
	Code        string    `json:"code,omitempty"`
	Description string    `json:"description"`
	Location    string    `json:"location,omitempty"`
}

type Tracking struct {
	Status Status
	Events []Event
}

// CarrierError is a failure the courier reported (shown to the merchant).
type CarrierError struct {
	Carrier string
	Code    string
	Message string
}

func (e *CarrierError) Error() string { return e.Carrier + ": " + e.Message }

type netError struct {
	carrier string
	err     error
}

func (e *netError) Error() string { return e.carrier + " unreachable: " + e.err.Error() }

// httpJSON is a JSON round trip: 401/403 are "unauthorized"; other failures
// carry what the courier said.
type httpJSON struct {
	carrier string
	client  *http.Client
	// message pulls a readable error out of a failed response.
	message func(raw []byte) string
}

func (h httpJSON) do(ctx context.Context, method, url string, headers map[string]string, body, into any) error {
	_, err := h.raw(ctx, method, url, headers, body, into)
	return err
}

func (h httpJSON) raw(ctx context.Context, method, url string, headers map[string]string, body, into any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd) //nolint:gosec // the courier's configured host, never user input
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := h.client.Do(req) //nolint:gosec // as above
	if err != nil {
		return nil, &netError{h.carrier, err}
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return raw, &CarrierError{Carrier: h.carrier, Code: "unauthorized", Message: "The credentials were rejected."}
	}
	if resp.StatusCode >= 300 {
		msg := ""
		if h.message != nil {
			msg = h.message(raw)
		}
		if msg == "" {
			msg = errorText(raw, resp.StatusCode)
		}
		return raw, &CarrierError{Carrier: h.carrier, Code: fmt.Sprintf("http_%d", resp.StatusCode), Message: msg}
	}
	if into != nil && len(raw) > 0 && strings.Contains(resp.Header.Get("Content-Type"), "json") {
		if err := json.Unmarshal(raw, into); err != nil {
			return raw, &CarrierError{Carrier: h.carrier, Code: "bad_response", Message: fmt.Sprintf("Unexpected response (HTTP %d).", resp.StatusCode)}
		}
	}
	return raw, nil
}

// errorText pulls a readable message out of an error body.
func errorText(raw []byte, status int) string {
	var v map[string]any
	if json.Unmarshal(raw, &v) == nil {
		for _, k := range []string{"detail", "message", "Message", "title", "error"} {
			if s, ok := v[k].(string); ok && s != "" {
				return s
			}
		}
	}
	return fmt.Sprintf("HTTP %d.", status)
}

// probeErr keeps only errors that mean the credentials or connection are
// wrong (a connection test).
func probeErr(err error) error {
	var ce *CarrierError
	if errors.As(err, &ce) && ce.Code == "unauthorized" {
		return err
	}
	var ne *netError
	if errors.As(err, &ne) {
		return err
	}
	return nil
}

func orDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "-"
	}
	return v
}

func cmpOr(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}
