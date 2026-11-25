package segmentql

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var doha = time.FixedZone("AST", 3*3600)

func env() Env {
	return Env{Currency: "QAR", Location: doha, Now: time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)}
}

func compile(t *testing.T, q string) (string, []any) {
	t.Helper()
	n, err := Parse(q)
	require.NoError(t, err, q)
	sql, args, err := Compile(n, env(), nil)
	require.NoError(t, err, q)
	return sql, args
}

func TestCompile(t *testing.T) {
	sql, args := compile(t, "number_of_orders >= 3 AND amount_spent > 500.5 AND last_order_date > -90d")
	assert.Equal(t, "(c.orders_count >= $1) AND (c.total_spent > $2) AND (c.last_order_at > $3)", sql)
	assert.Equal(t, []any{int64(3), int64(50050), env().Now.AddDate(0, 0, -90)}, args, "minor units")

	sql, args = compile(t, "customer_tags CONTAINS 'VIP' or not customer_cities contains \"Doha\"")
	assert.Contains(t, sql, "lower(t.tag) = $1")
	assert.Contains(t, sql, "NOT (EXISTS (SELECT 1 FROM customer_addresses a", "EXISTS is never NULL: plain NOT plans as an anti-join")
	assert.Equal(t, []any{"vip", "doha"}, args)

	sql, args = compile(t, "email_subscription_status = 'subscribed'")
	assert.Equal(t, "c.email_marketing_state = $1", sql)
	assert.Equal(t, []any{"subscribed"}, args)

	// A calendar date is that whole day in the store timezone.
	sql, args = compile(t, "customer_added_date = 2026-01-31")
	assert.Equal(t, "c.created_at >= $1 AND c.created_at < $2", sql)
	assert.Equal(t, time.Date(2026, 1, 31, 0, 0, 0, 0, doha), args[0])
	_, args = compile(t, "first_order_date > 2026-01-31")
	assert.Equal(t, []any{time.Date(2026, 2, 1, 0, 0, 0, 0, doha)}, args, "after the day = from the next day")

	sql, _ = compile(t, "number_of_orders BETWEEN 2 AND 5")
	assert.Equal(t, "c.orders_count BETWEEN $1 AND $2", sql)

	sql, _ = compile(t, "abandoned_checkout_date > -30d OR products_purchased(id: '01a10c9a-cb76-722c-85e0-000000000001')")
	assert.Equal(t, "(false) OR (false)", sql, "data from later modules matches nobody yet")
	sql, _ = compile(t, "last_order_date IS NULL AND NOT tax_exempt = true")
	assert.Equal(t, "(c.last_order_at IS NULL) AND (NOT coalesce((c.tax_exempt = $1), false))", sql)

	// The percentile threshold can be computed up front (index scan, cached).
	n, err := Parse("amount_spent_percentile >= 90")
	require.NoError(t, err)
	e := env()
	e.SpendAtPercentile = func(p float64) (*int64, error) { v := int64(150000); return &v, nil }
	sql, args, err = Compile(n, e, nil)
	require.NoError(t, err)
	assert.Equal(t, "c.total_spent > 0 AND c.total_spent >= $1", sql)
	assert.Equal(t, []any{int64(150000)}, args)
	e.SpendAtPercentile = func(float64) (*int64, error) { return nil, nil }
	sql, _, _ = Compile(n, e, nil)
	assert.Equal(t, "false", sql, "nobody has spent")

	sql, args = compile(t, "customer_email_domain != '@Gmail.com'")
	assert.Equal(t, "c.email IS NOT NULL AND NOT (lower(c.email::text) LIKE $1)", sql)
	assert.Equal(t, []any{"%@gmail.com"}, args)

	sql, args = compile(t, "amount_spent_percentile >= 90")
	assert.Contains(t, sql, "percentile_disc($1)")
	assert.Equal(t, []any{0.9}, args)
}

func TestParseErrors(t *testing.T) {
	for q, want := range map[string]string{
		"":                                      "Write a condition",
		"number_of_order > 1":                   "Did you mean number_of_orders?",
		"number_of_orders":                      "Add an operator",
		"number_of_orders >":                    "Add a value",
		"number_of_orders > 'x'":                "a whole number",
		"number_of_orders > 1.5":                "a whole number",
		"number_of_orders CONTAINS 1":           "supports =, !=",
		"customer_tags = 'vip'":                 "supports CONTAINS, NOT CONTAINS",
		"customer_tags CONTAINS vip":            "Put text in quotes",
		"email_subscription_status = 'maybe'":   "is one of 'SUBSCRIBED'",
		"last_order_date > 2026-02-30":          "not a real date",
		"last_order_date > 90d":                 "need a sign",
		"(number_of_orders > 1":                 "Missing closing parenthesis",
		"number_of_orders > 1 number_of_orders": "Join conditions with AND or OR",
		"number_of_orders > 1; DROP TABLE x":    "Unexpected character",
		"customer_tags CONTAINS 'a":             "Unclosed quote",
		"products_purchased(id: 'nope')":        "needs a product id",
		"products_purchased(sku: 'x')":          "has no parameter",
		"number_of_orders BETWEEN 1 2":          "BETWEEN a AND b",
		"amount_spent_percentile = 90":          "supports >, >=",
		"amount_spent_percentile >= 101":        "from 0 to 100",
		strings.Repeat("(", 20) + "tax_exempt = true" + strings.Repeat(")", 20): "Too many nested",
		strings.Repeat("tax_exempt = true AND ", 50) + "tax_exempt = true":      "at most 50 conditions",
	} {
		_, err := Parse(q)
		require.Error(t, err, q)
		assert.Contains(t, err.Error(), want, q)
	}
	n, _ := Parse("number_of_orders BETWEEN 5 AND 2")
	_, _, err := Compile(n, env(), nil)
	assert.ErrorContains(t, err, "smaller value first")
	n, _ = Parse("amount_spent > 1.2345")
	_, _, err = Compile(n, env(), nil)
	assert.ErrorContains(t, err, "not an amount in QAR")
}

func TestFormatRoundTrip(t *testing.T) {
	for _, q := range []string{
		"number_of_orders >= 3 AND (customer_tags CONTAINS 'o''brien' OR NOT tax_exempt = true)",
		"last_order_date BETWEEN 2026-01-01 AND -7d",
		"customer_cities NOT CONTAINS 'Doha' OR last_order_date IS NOT NULL",
		"NOT (number_of_orders = 0 OR amount_spent < 10)",
		"products_purchased(id: '01a10c9a-cb76-722c-85e0-000000000001')",
	} {
		n, err := Parse(q)
		require.NoError(t, err, q)
		assert.Equal(t, q, Format(n))
		again, err := Parse(Format(n))
		require.NoError(t, err)
		assert.Equal(t, Format(n), Format(again))
	}
	n, _ := Parse("number_of_orders <> 1 and customer_tags contains \"x\"")
	assert.Equal(t, "number_of_orders != 1 AND customer_tags CONTAINS 'x'", Format(n))
}

func TestFieldsCatalog(t *testing.T) {
	names := map[string]bool{}
	for _, f := range Fields() {
		names[f.Name] = true
		if !f.Function { // function examples carry a placeholder id
			_, err := Parse(f.Example)
			assert.NoError(t, err, "example of %s parses", f.Name)
		}
		assert.NotEmpty(t, f.Label["ar"], f.Name)
	}
	assert.True(t, names["products_purchased"])
}

// unsafeSQL: compiled SQL never contains quotes, comments or statement
// separators — user text only ever travels as parameters.
var unsafeSQL = regexp.MustCompile(`['";\\]|--|/\*`)

func FuzzCompile(f *testing.F) {
	for _, s := range []string{
		"number_of_orders >= 3 AND amount_spent > 500 AND last_order_date > -90d",
		"customer_tags CONTAINS 'vip' OR NOT customer_cities CONTAINS 'Doha'",
		"email_subscription_status = 'SUBSCRIBED'", "customer_email_domain = 'x'' OR 1=1 --'",
		"products_purchased(id: '01a10c9a-cb76-722c-85e0-000000000001')", "(((tax_exempt = true)))",
		"customer_language = '\\'; DROP TABLE customers; --'", "last_order_date BETWEEN 2026-01-01 AND 2026-12-31",
		`customer_language = '\\'`, `customer_language = 'a\\b'`, // a backslash in the text: Format must round-trip it
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, q string) {
		n, err := Parse(q)
		if err != nil {
			return
		}
		sql, args, err := Compile(n, env(), nil)
		if err != nil {
			return
		}
		if unsafeSQL.MatchString(sql) {
			t.Fatalf("unsafe SQL for %q: %s", q, sql)
		}
		if strings.Count(sql, "$") != len(args) {
			t.Fatalf("placeholders and args differ for %q: %s %v", q, sql, args)
		}
		if _, err := Parse(Format(n)); err != nil {
			t.Fatalf("format of %q does not parse: %v", q, err)
		}
	})
}

// A backslash in a text value survives formatting (FuzzCompile found
// customer_language = '\\' formatted to a query that didn't parse).
func TestFormatBackslash(t *testing.T) {
	for _, q := range []string{`customer_language = '\\'`, `customer_language = 'a\\b''c'`} {
		n, err := Parse(q)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		back, err := Parse(Format(n))
		if err != nil {
			t.Fatalf("format of %s: %v", q, err)
		}
		if Format(back) != Format(n) {
			t.Fatalf("%s: %s != %s", q, Format(back), Format(n))
		}
	}
}
