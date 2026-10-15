package couriers

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/shipping"
)

// quoteTTL keeps checkout quotes for a minute (14 §6).
const quoteTTL = time.Minute

type cachedQuote struct {
	price int64
	ok    bool
	at    time.Time
}

var quoteCache sync.Map // key -> cachedQuote

// Quoter prices parcels for courier-calculated rates at checkout
// (shipping.CarrierQuoter). Credentials, locations and the default package
// are read inside tx; the returned function only calls couriers.
func (s *Service) Quoter(ctx context.Context, tx db.TenantTx) (func(context.Context, shipping.CarrierQuote) (int64, bool), error) {
	as, err := loadAccounts(ctx, tx)
	if err != nil {
		return nil, err
	}
	storeID := current(ctx).ID
	type acct struct {
		creds Creds
		test  bool
	}
	accts := map[string]acct{}
	for name, a := range as {
		if !a.Enabled || len(a.credsEnc) == 0 {
			continue
		}
		c, err := s.creds(storeID, a)
		if err != nil {
			continue
		}
		accts[name] = acct{c, testMode(ctx, a)}
	}
	if len(accts) == 0 {
		return func(context.Context, shipping.CarrierQuote) (int64, bool) { return 0, false }, nil
	}
	origins := map[uuid.UUID]Party{}
	rows, err := tx.Query(ctx, `SELECT id, name, address, phone FROM locations WHERE is_active`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id uuid.UUID
		var name, phone string
		var raw []byte
		if err := rows.Scan(&id, &name, &raw, &phone); err != nil {
			rows.Close()
			return nil, err
		}
		var a address.Address
		_ = json.Unmarshal(raw, &a)
		l1, l2 := streetLines(a)
		origins[id] = Party{Name: name, Phone: phone, Address1: l1, Address2: l2, City: a.City, Province: a.ProvinceCode, Zip: a.Zip,
			Country: strings.ToUpper(a.CountryCode), Lat: a.Latitude, Lng: a.Longitude}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	pkgs, err := loadPackages(ctx, tx)
	if err != nil {
		return nil, err
	}
	box := Parcel{LengthCm: 20, WidthCm: 15, HeightCm: 10}
	if len(pkgs) > 0 && pkgs[0].Default {
		box = Parcel{LengthCm: pkgs[0].LengthCm, WidthCm: pkgs[0].WidthCm, HeightCm: pkgs[0].HeightCm, WeightGrams: pkgs[0].Grams}
	}
	return func(ctx context.Context, q shipping.CarrierQuote) (int64, bool) {
		a, ok := accts[q.Carrier]
		from, okFrom := origins[q.LocationID]
		g, okG := s.carriers[q.Carrier]
		if !ok || !okFrom || !okG || from.Country == "" {
			return 0, false
		}
		d := q.Destination
		l1, l2 := streetLines(d)
		to := Party{Name: strings.TrimSpace(d.FirstName + " " + d.LastName), Phone: d.Phone, Address1: l1, Address2: l2, City: d.City,
			Province: d.ProvinceCode, Zip: d.Zip, Country: strings.ToUpper(d.CountryCode), Lat: d.Latitude, Lng: d.Longitude}
		parcel := box
		parcel.WeightGrams += q.Grams
		// Quotes are kept for a minute, per route and 100 g step.
		key := fmt.Sprintf("%s|%s|%s|%t|%s|%s|%s|%s|%d|%d|%s", storeID, q.Carrier, q.Service, a.test, q.LocationID, to.Country, strings.ToLower(to.City),
			to.Zip, parcel.WeightGrams/100, q.Value, q.Currency)
		if v, ok := quoteCache.Load(key); ok {
			if c := v.(cachedQuote); time.Since(c.at) < quoteTTL {
				return c.price, c.ok
			}
		}
		price, found := int64(0), false
		quotes, err := g.Quote(ctx, a.creds, a.test, QuoteRequest{Service: q.Service, From: from, To: to, Parcel: parcel, Value: q.Value, Currency: q.Currency})
		if err != nil {
			s.log.WarnContext(ctx, "courier quote failed", "carrier", q.Carrier, "error", err)
			return 0, false // not cached: the next checkout asks again
		}
		for _, qt := range quotes {
			if qt.Currency != q.Currency || (q.Service != "" && qt.Service != q.Service) {
				continue
			}
			if !found || qt.Amount < price {
				price, found = qt.Amount, true
			}
		}
		quoteCache.Store(key, cachedQuote{price: price, ok: found, at: time.Now()})
		pruneQuotes()
		return price, found
	}, nil
}

var lastPrune sync.Mutex
var prunedAt time.Time

// pruneQuotes drops expired quotes, at most once a minute.
func pruneQuotes() {
	if !lastPrune.TryLock() {
		return
	}
	defer lastPrune.Unlock()
	if time.Since(prunedAt) < quoteTTL {
		return
	}
	prunedAt = time.Now()
	quoteCache.Range(func(k, v any) bool {
		if time.Since(v.(cachedQuote).at) >= quoteTTL {
			quoteCache.Delete(k)
		}
		return true
	})
}
