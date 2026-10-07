package shipping

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func i64(v int64) *int64     { return &v }
func f64(v float64) *float64 { return &v }

var (
	general, fragile = uuid.New(), uuid.New()
	doha, wakra      = uuid.New(), uuid.New()
	shirt, vase      = uuid.New(), uuid.New()
)

func baseConfig() Config {
	std, exp, heavy := uuid.New(), uuid.New(), uuid.New()
	return Config{
		Profiles: []Profile{
			{ID: general, Default: true, Groups: []Group{{LocationIDs: []uuid.UUID{doha, wakra}, Zones: []Zone{
				{Name: "Domestic", Countries: []CountrySel{{Code: "QA"}}, Rates: []Rate{
					{ID: std, Name: "Standard", Type: RateFlat, Price: 1500, FreeOver: i64(20000)},
					{ID: exp, Name: "Express", Type: RateFlat, Price: 3000},
					{ID: heavy, Name: "Heavy", Type: RateWeightBased, Price: 5000, Min: i64(10000)},
				}},
				{Name: "Dubai", Countries: []CountrySel{{Code: "AE", Provinces: []string{"DU"}}}, Rates: []Rate{
					{ID: uuid.New(), Name: "Standard", Type: RateFlat, Price: 4000}}},
				{Name: "GCC", Countries: []CountrySel{{Code: "AE"}, {Code: "SA"}}, Rates: []Rate{
					{ID: uuid.New(), Name: "Standard", Type: RateFlat, Price: 6000},
					{ID: uuid.New(), Name: "Big order", Type: RatePriceBased, Price: 0, Min: i64(50000)}}},
				{Name: "World", Countries: []CountrySel{{Code: "*"}}, Rates: []Rate{
					{ID: uuid.New(), Name: "International", Type: RateFlat, Price: 9000}}},
			}}}},
			{ID: fragile, Name: "Fragile", Groups: []Group{{LocationIDs: []uuid.UUID{doha}, Zones: []Zone{
				{Name: "Domestic", Countries: []CountrySel{{Code: "QA"}}, Rates: []Rate{
					{ID: uuid.New(), Name: "Standard", Type: RateFlat, Price: 2500},
					{ID: uuid.New(), Name: "White glove", Type: RateFlat, Price: 8000}}},
			}}}},
		},
		VariantProfile: map[uuid.UUID]uuid.UUID{vase: fragile},
		Locations: []Location{
			{ID: doha, Name: "Doha store", Country: "QA", Lat: f64(25.2854), Lng: f64(51.5310), Delivery: true,
				Areas: []LocalArea{
					{ID: uuid.New(), Name: "West Bay", Kind: "polygon", Price: 1000,
						Polygon: [][2]float64{{51.515, 25.315}, {51.545, 25.315}, {51.545, 25.335}, {51.515, 25.335}}},
					{ID: uuid.New(), Name: "10 km", Kind: "radius", RadiusM: 10000, Price: 2000, MinOrder: 5000, FreeOver: i64(30000)},
				},
				Pickup: true, PickupReadyTime: "2h"},
			{ID: wakra, Name: "Wakra", Country: "QA", Lat: f64(25.1715), Lng: f64(51.6034), Delivery: true,
				Areas: []LocalArea{{ID: uuid.New(), Name: "Zones", Kind: "codes", Codes: []string{"90", "91"}, Price: 1200}}},
		},
	}
}

func titles(res Result, kind Kind) map[string]int64 {
	out := map[string]int64{}
	for _, o := range res.Options {
		if o.Kind == kind {
			out[o.Title] = o.Price
		}
	}
	return out
}

func TestZonesAndRates(t *testing.T) {
	c := baseConfig()
	line := Line{VariantID: shirt, Quantity: 2, Subtotal: 10000, WeightGrams: 500, RequiresShipping: true}
	res := c.Calculate(Request{Lines: []Line{line}, Destination: Destination{Country: "qa"}})
	assert.True(t, res.RequiresShipping)
	assert.Equal(t, map[string]int64{"Standard": 1500, "Express": 3000}, titles(res, KindShipping), "heavy needs 10 kg")

	// Free over 200: Standard becomes free; options sort by price.
	line.Subtotal = 20000
	res = c.Calculate(Request{Lines: []Line{line}, Destination: Destination{Country: "QA"}})
	assert.Equal(t, int64(0), res.Options[0].Price)
	assert.Equal(t, "Standard", res.Options[0].Title)

	// Weight-based.
	line.WeightGrams, line.Quantity = 6000, 2
	res = c.Calculate(Request{Lines: []Line{line}, Destination: Destination{Country: "QA"}})
	assert.Contains(t, titles(res, KindShipping), "Heavy")

	// A province zone beats the country zone; another emirate gets the GCC zone.
	line = Line{VariantID: shirt, Quantity: 1, Subtotal: 10000, RequiresShipping: true}
	res = c.Calculate(Request{Lines: []Line{line}, Destination: Destination{Country: "AE", Province: "DU"}})
	assert.Equal(t, map[string]int64{"Standard": 4000}, titles(res, KindShipping))
	res = c.Calculate(Request{Lines: []Line{line}, Destination: Destination{Country: "AE", Province: "SH"}})
	assert.Equal(t, map[string]int64{"Standard": 6000}, titles(res, KindShipping))
	line.Subtotal = 60000
	res = c.Calculate(Request{Lines: []Line{line}, Destination: Destination{Country: "SA"}})
	assert.Equal(t, map[string]int64{"Standard": 6000, "Big order": 0}, titles(res, KindShipping))

	// Rest of world.
	res = c.Calculate(Request{Lines: []Line{line}, Destination: Destination{Country: "GB"}})
	assert.Equal(t, map[string]int64{"International": 9000}, titles(res, KindShipping))
}

func TestProfilesCombine(t *testing.T) {
	c := baseConfig()
	lines := []Line{
		{VariantID: shirt, Quantity: 1, Subtotal: 10000, RequiresShipping: true},
		{VariantID: vase, Quantity: 1, Subtotal: 25000, RequiresShipping: true},
	}
	// Same name in both profiles: added up. Names only one profile has drop out.
	res := c.Calculate(Request{Lines: lines, Destination: Destination{Country: "QA"}})
	assert.Equal(t, map[string]int64{"Standard": 1500 + 2500}, titles(res, KindShipping))
	assert.Len(t, res.Options[0].RateIDs, 2)

	// No shared name: cheapest of each, as one "Shipping" rate.
	c.Profiles[1].Groups[0].Zones[0].Rates[0].Name = "Careful"
	res = c.Calculate(Request{Lines: lines, Destination: Destination{Country: "QA"}})
	assert.Equal(t, map[string]int64{"Shipping": 1500 + 2500}, titles(res, KindShipping))

	// The fragile profile doesn't ship abroad: the cart can't be shipped.
	res = c.Calculate(Request{Lines: lines, Destination: Destination{Country: "GB"}})
	assert.Empty(t, titles(res, KindShipping))
	assert.Equal(t, []uuid.UUID{vase}, res.Unshippable)
}

func TestLocationGroupsFollowStock(t *testing.T) {
	c := baseConfig()
	// The vase is only stocked in Wakra, which the fragile profile doesn't ship from.
	lines := []Line{{VariantID: vase, Quantity: 1, Subtotal: 25000, RequiresShipping: true, LocationIDs: []uuid.UUID{wakra}}}
	res := c.Calculate(Request{Lines: lines, Destination: Destination{Country: "QA"}})
	assert.Empty(t, titles(res, KindShipping))
	lines[0].LocationIDs = []uuid.UUID{doha}
	res = c.Calculate(Request{Lines: lines, Destination: Destination{Country: "QA"}})
	assert.NotEmpty(t, titles(res, KindShipping))
}

func TestLocalDelivery(t *testing.T) {
	c := baseConfig()
	line := Line{VariantID: shirt, Quantity: 1, Subtotal: 10000, RequiresShipping: true}
	// West Bay (inside the drawn polygon).
	res := c.Calculate(Request{Lines: []Line{line}, Destination: Destination{Country: "QA", Lat: f64(25.325), Lng: f64(51.53)}})
	d := titles(res, KindLocalDelivery)
	require.Contains(t, d, "Local delivery")
	assert.Equal(t, int64(1000), d["Local delivery"])

	// Old Airport, ~5 km: the radius area, then free above 300.
	dest := Destination{Country: "QA", Lat: f64(25.2550), Lng: f64(51.5600)}
	res = c.Calculate(Request{Lines: []Line{line}, Destination: dest})
	assert.Equal(t, int64(2000), titles(res, KindLocalDelivery)["Local delivery"])
	line.Subtotal = 30000
	res = c.Calculate(Request{Lines: []Line{line}, Destination: dest})
	assert.Equal(t, int64(0), titles(res, KindLocalDelivery)["Local delivery"])

	// Below the minimum: no delivery, and the minimum is reported.
	line.Subtotal = 3000
	res = c.Calculate(Request{Lines: []Line{line}, Destination: dest})
	assert.Empty(t, titles(res, KindLocalDelivery))
	require.NotNil(t, res.DeliveryMinimum)
	assert.Equal(t, int64(5000), *res.DeliveryMinimum)

	// Zone numbers (no map pin): Wakra's codes; "091" is zone 91.
	line.Subtotal = 10000
	res = c.Calculate(Request{Lines: []Line{line}, Destination: Destination{Country: "QA", Zone: "091"}})
	o := res.Options[len(res.Options)-2] // before pickup
	assert.Equal(t, KindLocalDelivery, o.Kind)
	assert.Equal(t, wakra, *o.LocationID)

	// Far away (Al Khor, ~45 km): no delivery.
	res = c.Calculate(Request{Lines: []Line{line}, Destination: Destination{Country: "QA", Lat: f64(25.68), Lng: f64(51.50)}})
	assert.Empty(t, titles(res, KindLocalDelivery))

	// Pickup is always offered, free.
	assert.Equal(t, map[string]int64{"Doha store": 0}, titles(res, KindPickup))
}

func TestNothingToShip(t *testing.T) {
	c := baseConfig()
	res := c.Calculate(Request{Lines: []Line{{VariantID: shirt, Quantity: 1, Subtotal: 5000, RequiresShipping: false}},
		Destination: Destination{Country: "QA"}})
	assert.False(t, res.RequiresShipping)
	assert.Empty(t, res.Options)
}

func TestHandlesAreStable(t *testing.T) {
	c := baseConfig()
	req := Request{Lines: []Line{{VariantID: shirt, Quantity: 1, Subtotal: 5000, RequiresShipping: true}}, Destination: Destination{Country: "QA"}}
	a, b := c.Calculate(req), c.Calculate(req)
	assert.Equal(t, a.Options[0].Handle, b.Options[0].Handle)
	req.Lines[0].Subtotal = 25000 // Standard becomes free: a different handle
	assert.NotEqual(t, a.Options[0].Handle, c.Calculate(req).Options[0].Handle)
}

func TestPointInPolygon(t *testing.T) {
	sq := [][2]float64{{0, 0}, {10, 0}, {10, 10}, {0, 10}}
	assert.True(t, pointInPolygon(5, 5, sq))
	assert.False(t, pointInPolygon(15, 5, sq))
	// Concave: an L shape.
	l := [][2]float64{{0, 0}, {10, 0}, {10, 3}, {3, 3}, {3, 10}, {0, 10}}
	assert.True(t, pointInPolygon(1, 8, l))
	assert.False(t, pointInPolygon(8, 8, l))
	assert.InDelta(t, 5.6, haversineKm(25.2854, 51.5310, 25.2550, 51.5800), 0.6)
}

func TestSlots(t *testing.T) {
	doha, _ := time.LoadLocation("Asia/Qatar")
	s := Schedule{Slots: []SlotDef{
		{Days: []int{0, 1, 2, 3, 4}, Start: "10:00", End: "13:00", Capacity: 2},
		{Days: []int{0, 1, 2, 3, 4}, Start: "16:00", End: "20:00", Capacity: 3},
	}, SameDayCutoff: "14:00", DaysAhead: 4, BlackoutDates: []string{"2026-10-13"}}
	s.Normalize()
	f, msg := s.Validate()
	require.Empty(t, f, msg)

	// Sunday 11 Oct 2026, 12:30 in Doha: the morning slot has started, the
	// evening one is open (before the 14:00 cut-off).
	now := time.Date(2026, 10, 11, 12, 30, 0, 0, doha)
	days := s.Availability(now, map[string]int{"2026-10-12|10:00-13:00": 2})
	require.Len(t, days, 3, "Sun, Mon, Wed: Tue is a blackout, Thu is beyond 4 days")
	assert.Equal(t, "2026-10-14", days[2].Date)
	assert.Equal(t, "2026-10-11", days[0].Date)
	assert.False(t, days[0].Slots[0].Available)
	assert.True(t, days[0].Slots[1].Available)
	assert.False(t, days[1].Slots[0].Available, "Monday morning is full")
	assert.Equal(t, 0, days[1].Slots[0].Remaining)

	// After the cut-off nothing is left today.
	late := time.Date(2026, 10, 11, 15, 0, 0, 0, doha)
	assert.False(t, s.Availability(late, nil)[0].Slots[1].Available)

	// Weekends (Fri, Sat) have no slots.
	fri := time.Date(2026, 10, 16, 9, 0, 0, 0, doha)
	_, ok := s.SlotFor(fri, "10:00-13:00")
	assert.False(t, ok)

	bad := s
	bad.Slots = append([]SlotDef{}, s.Slots...)
	bad.Slots[0].End = "09:00"
	f, _ = bad.Validate()
	assert.Equal(t, "schedule.slots[0]", f)
}
