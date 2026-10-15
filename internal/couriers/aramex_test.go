package couriers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAramex(t *testing.T) {
	var created map[string]any
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/label.pdf" {
			_, _ = w.Write([]byte("%PDF-1.4 aramex"))
			return
		}
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		w.Header().Set("Content-Type", "application/json")
		ci := body["ClientInfo"].(map[string]any)
		if ci["AccountPin"] != "331421" {
			_ = json.NewEncoder(w).Encode(map[string]any{"HasErrors": true, "Notifications": []any{map[string]string{"Code": "ERR82",
				"Message": "ClientInfo - Combinations of Account Number / PIN / Entity are wrong"}}})
			return
		}
		switch r.URL.Path {
		case "/shipping/service_1_0.svc/json/CreateShipments":
			created = body
			_ = json.NewEncoder(w).Encode(map[string]any{"HasErrors": false, "Shipments": []any{map[string]any{"ID": "44120003471", "HasErrors": false,
				"ShipmentLabel": map[string]string{"LabelURL": srv.URL + "/label.pdf"}}}})
		case "/ratecalculator/service_1_0.svc/json/CalculateRate":
			_ = json.NewEncoder(w).Encode(map[string]any{"HasErrors": false, "TotalAmount": map[string]any{"CurrencyCode": "QAR", "Value": 27.5}})
		case "/tracking/service_1_0.svc/json/TrackShipments":
			_ = json.NewEncoder(w).Encode(map[string]any{"HasErrors": false, "TrackingResults": []any{map[string]any{"Key": "44120003471", "Value": []any{
				map[string]string{"UpdateCode": "SH005", "UpdateDescription": "Delivered", "UpdateDateTime": "/Date(1760620000000+0300)/", "UpdateLocation": "Doha"},
				map[string]string{"UpdateCode": "SH003", "UpdateDescription": "Out for Delivery", "UpdateDateTime": "/Date(1760600000000+0300)/"},
			}}}})
		}
	}))
	defer srv.Close()
	g := NewAramex()
	g.SandboxURL = srv.URL
	c := Creds{"username": "api@shop.qa", "password": "p", "account_number": "60500001", "account_pin": "331421", "account_entity": "DOH",
		"account_country_code": "QA"}

	assert.Error(t, g.Check(Creds{"account_entity": "Doha"}))
	require.NoError(t, g.TestConnection(t.Context(), c, true))
	bad := Creds{}
	for k, v := range c {
		bad[k] = v
	}
	bad["account_pin"] = "000000"
	err := g.TestConnection(t.Context(), bad, true)
	var ce *CarrierError
	require.True(t, errors.As(err, &ce))
	assert.Equal(t, "unauthorized", ce.Code)

	q, err := g.Quote(t.Context(), c, true, QuoteRequest{From: Party{City: "Doha", Country: "QA"}, To: Party{City: "Al Wakrah", Country: "QA"},
		Parcel: Parcel{WeightGrams: 1200}, Currency: "QAR"})
	require.NoError(t, err)
	assert.Equal(t, int64(2750), q[0].Amount)
	assert.Equal(t, "DOM:OND", q[0].Service)

	from := Party{Name: "Sahil", Phone: "+97444000000", Address1: "Zone 66, Street 950", City: "Doha", Country: "QA"}
	to := Party{Name: "Noor Hassan", Phone: "+97455123456", Address1: "Zone 12", City: "Doha", Country: "QA"}
	s, err := g.Create(t.Context(), c, true, ShipmentRequest{Reference: "#1001", OrderNumber: "abc", From: from, To: to, Parcel: Parcel{WeightGrams: 900},
		Items: []Item{{Title: "Linen shirt", Quantity: 2, UnitPrice: 5000}}, Value: 10000, COD: 11500, Currency: "QAR", ShipDate: time.Now()})
	require.NoError(t, err)
	assert.Equal(t, "44120003471", s.Tracking)
	assert.Equal(t, "%PDF-1.4 aramex", string(s.Label))
	assert.Contains(t, s.TrackingURL, "ShipmentNumber=44120003471")
	sh := created["Shipments"].([]any)[0].(map[string]any)
	d := sh["Details"].(map[string]any)
	assert.Equal(t, "CODS", d["Services"])
	assert.InDelta(t, 115.0, d["CashOnDeliveryAmount"].(map[string]any)["Value"], 0.001)
	assert.Equal(t, "DOM", d["ProductGroup"])
	assert.Equal(t, "60500001", sh["Shipper"].(map[string]any)["AccountNumber"])
	assert.Regexp(t, `^/Date\(\d+\)/$`, sh["ShippingDateTime"])

	tr, err := g.Track(t.Context(), c, true, s)
	require.NoError(t, err)
	assert.Equal(t, StatusDelivered, tr.Status, "the latest event decides")
	require.Len(t, tr.Events, 2)
	assert.True(t, tr.Events[0].At.Before(tr.Events[1].At))
	assert.ErrorIs(t, g.Cancel(t.Context(), c, true, s), ErrUnsupported)
}
