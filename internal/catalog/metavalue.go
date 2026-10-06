package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/money"
)

// Metafield value types (specs 08 §4). list.<type> holds a JSON array.
var baseTypes = map[string]bool{
	"single_line_text": true, "multi_line_text": true, "rich_text": true, "number_integer": true, "number_decimal": true,
	"boolean": true, "date": true, "date_time": true, "url": true, "color": true, "json": true, "money": true, "weight": true,
	"dimension": true, "volume": true, "rating": true, "file_reference": true, "product_reference": true,
	"variant_reference": true, "collection_reference": true, "page_reference": true, "metaobject_reference": true,
	"customer_reference": true,
}

// listable: rich_text, json, boolean and money can't be lists (Shopify parity).
var notListable = map[string]bool{"rich_text": true, "json": true, "boolean": true, "money": true, "multi_line_text": true}

func ValidType(t string) bool {
	if base, ok := strings.CutPrefix(t, "list."); ok {
		return baseTypes[base] && !notListable[base]
	}
	return baseTypes[t]
}

// Validations configurable on a definition.
type Validations struct {
	Min            *float64 `json:"min,omitempty"` // numbers, text length, list size
	Max            *float64 `json:"max,omitempty"`
	Regex          string   `json:"regex,omitempty"`           // single_line_text
	Choices        []string `json:"choices,omitempty"`         // single_line_text
	MetaobjectType string   `json:"metaobject_type,omitempty"` // metaobject_reference target
	MaxListItems   int      `json:"max_list_items,omitempty"`
}

var (
	dateRe    = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	decimalRe = regexp.MustCompile(`^-?\d{1,18}(\.\d{1,9})?$`)
	units     = map[string]map[string]bool{
		"weight":    {"g": true, "kg": true, "lb": true, "oz": true},
		"dimension": {"mm": true, "cm": true, "m": true, "in": true, "ft": true, "yd": true},
		"volume":    {"ml": true, "cl": true, "l": true, "m3": true, "us_fl_oz": true, "us_pt": true, "us_qt": true, "us_gal": true, "imp_fl_oz": true, "imp_pt": true, "imp_qt": true, "imp_gal": true},
	}
)

// refChecker verifies that referenced resources exist in the store.
type refChecker func(ctx context.Context, kind string, ids []uuid.UUID) error

// ValidateValue checks raw JSON against a type and validations, returning
// the normalized JSON to store.
func validateValue(ctx context.Context, typ string, v Validations, raw json.RawMessage, refs refChecker) (json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, fmt.Errorf("a value is required")
	}
	if len(raw) > 128<<10 {
		return nil, fmt.Errorf("the value is too large (max 128 KB)")
	}
	if base, ok := strings.CutPrefix(typ, "list."); ok {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, fmt.Errorf("expected a list")
		}
		maxItems := 128
		if v.MaxListItems > 0 {
			maxItems = min(v.MaxListItems, 128)
		}
		if len(items) > maxItems {
			return nil, fmt.Errorf("at most %d items", maxItems)
		}
		out := make([]json.RawMessage, len(items))
		var refIDs []uuid.UUID
		for i, it := range items {
			n, err := validateScalar(base, v, it)
			if err != nil {
				return nil, fmt.Errorf("item %d: %w", i+1, err)
			}
			out[i] = n
			if id, ok := refID(base, n); ok {
				refIDs = append(refIDs, id)
			}
		}
		if len(refIDs) > 0 && refs != nil {
			if err := refs(ctx, base, refIDs); err != nil {
				return nil, err
			}
		}
		return json.Marshal(out)
	}
	n, err := validateScalar(typ, v, raw)
	if err != nil {
		return nil, err
	}
	if id, ok := refID(typ, n); ok && refs != nil {
		if err := refs(ctx, typ, []uuid.UUID{id}); err != nil {
			return nil, err
		}
	}
	return n, nil
}

func refID(typ string, raw json.RawMessage) (uuid.UUID, bool) {
	if !strings.HasSuffix(typ, "_reference") {
		return uuid.Nil, false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return uuid.Nil, false
	}
	id, err := uuid.Parse(s)
	return id, err == nil
}

func inRange(x float64, v Validations, what string) error {
	if v.Min != nil && x < *v.Min {
		return fmt.Errorf("%s must be at least %v", what, *v.Min)
	}
	if v.Max != nil && x > *v.Max {
		return fmt.Errorf("%s must be at most %v", what, *v.Max)
	}
	return nil
}

func validateScalar(typ string, v Validations, raw json.RawMessage) (json.RawMessage, error) {
	str := func() (string, error) {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return "", fmt.Errorf("expected text")
		}
		return s, nil
	}
	switch typ {
	case "single_line_text", "multi_line_text":
		s, err := str()
		if err != nil {
			return nil, err
		}
		s = strings.TrimSpace(s)
		if typ == "single_line_text" && strings.ContainsAny(s, "\r\n") {
			return nil, fmt.Errorf("must be a single line")
		}
		if err := inRange(float64(utf8.RuneCountInString(s)), v, "length"); err != nil {
			return nil, err
		}
		if len(v.Choices) > 0 && !contains(v.Choices, s) {
			return nil, fmt.Errorf("must be one of the allowed choices")
		}
		if v.Regex != "" {
			re, err := regexp.Compile(v.Regex)
			if err == nil && !re.MatchString(s) {
				return nil, fmt.Errorf("doesn't match the required format")
			}
		}
		return json.Marshal(s)
	case "rich_text":
		var doc struct {
			Type     string            `json:"type"`
			Children []json.RawMessage `json:"children"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil || doc.Type != "root" {
			return nil, fmt.Errorf("expected a rich text document")
		}
		return raw, nil
	case "number_integer":
		var n json.Number
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		if err := d.Decode(&n); err != nil {
			return nil, fmt.Errorf("expected a whole number")
		}
		i, err := n.Int64()
		if err != nil {
			return nil, fmt.Errorf("expected a whole number")
		}
		if err := inRange(float64(i), v, "value"); err != nil {
			return nil, err
		}
		return json.Marshal(i)
	case "number_decimal":
		s, err := str()
		if err != nil || !decimalRe.MatchString(s) {
			return nil, fmt.Errorf(`expected a decimal as text, e.g. "12.5"`)
		}
		var f float64
		_, _ = fmt.Sscan(s, &f)
		if err := inRange(f, v, "value"); err != nil {
			return nil, err
		}
		return json.Marshal(s)
	case "boolean":
		var b bool
		if err := json.Unmarshal(raw, &b); err != nil {
			return nil, fmt.Errorf("expected true or false")
		}
		return json.Marshal(b)
	case "date":
		s, err := str()
		if err != nil || !dateRe.MatchString(s) {
			return nil, fmt.Errorf("expected a date like 2026-01-31")
		}
		if _, err := time.Parse("2006-01-02", s); err != nil {
			return nil, fmt.Errorf("expected a date like 2026-01-31")
		}
		return json.Marshal(s)
	case "date_time":
		s, err := str()
		t, err2 := time.Parse(time.RFC3339, s)
		if err != nil || err2 != nil {
			return nil, fmt.Errorf("expected a date and time like 2026-01-31T09:00:00Z")
		}
		return json.Marshal(t.UTC().Format(time.RFC3339))
	case "url":
		s, err := str()
		u, err2 := url.Parse(s)
		if err != nil || err2 != nil || (u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "mailto" && u.Scheme != "tel") {
			return nil, fmt.Errorf("expected a link (https://...)")
		}
		return json.Marshal(s)
	case "color":
		s, err := str()
		if err != nil || !colorRe.MatchString(s) {
			return nil, fmt.Errorf("expected a colour like #1a2b3c")
		}
		return json.Marshal(strings.ToLower(s))
	case "json":
		if !json.Valid(raw) {
			return nil, fmt.Errorf("expected JSON")
		}
		return raw, nil
	case "money":
		var m struct {
			Amount   string `json:"amount"`
			Currency string `json:"currency_code"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf(`expected {"amount": "12.50", "currency_code": "QAR"}`)
		}
		if _, err := money.Parse(m.Amount, m.Currency); err != nil {
			return nil, fmt.Errorf("invalid amount or currency")
		}
		return json.Marshal(m)
	case "weight", "dimension", "volume":
		var m struct {
			Value float64 `json:"value"`
			Unit  string  `json:"unit"`
		}
		if err := json.Unmarshal(raw, &m); err != nil || !units[typ][m.Unit] || m.Value < 0 || math.IsInf(m.Value, 0) {
			return nil, fmt.Errorf(`expected {"value": 1.5, "unit": "..."} with a valid unit`)
		}
		if err := inRange(m.Value, v, "value"); err != nil {
			return nil, err
		}
		return json.Marshal(m)
	case "rating":
		var m struct {
			Value    string `json:"value"`
			ScaleMin string `json:"scale_min"`
			ScaleMax string `json:"scale_max"`
		}
		if err := json.Unmarshal(raw, &m); err != nil || !decimalRe.MatchString(m.Value) || !decimalRe.MatchString(m.ScaleMin) || !decimalRe.MatchString(m.ScaleMax) {
			return nil, fmt.Errorf(`expected {"value": "4.5", "scale_min": "1", "scale_max": "5"}`)
		}
		var val, lo, hi float64
		_, _ = fmt.Sscan(m.Value, &val)
		_, _ = fmt.Sscan(m.ScaleMin, &lo)
		_, _ = fmt.Sscan(m.ScaleMax, &hi)
		if lo >= hi || val < lo || val > hi {
			return nil, fmt.Errorf("the rating must be within its scale")
		}
		return json.Marshal(m)
	default:
		if strings.HasSuffix(typ, "_reference") {
			s, err := str()
			if _, err2 := uuid.Parse(s); err != nil || err2 != nil {
				return nil, fmt.Errorf("expected an id")
			}
			return json.Marshal(s)
		}
	}
	return nil, fmt.Errorf("unknown type %q", typ)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// checkRefs verifies referenced resources exist in this store (RLS scopes
// every query, so ids from other stores simply aren't found).
func checkRefs(tx db.TenantTx) refChecker {
	return func(ctx context.Context, kind string, ids []uuid.UUID) error {
		table := map[string]string{"product_reference": "products", "variant_reference": "variants",
			"collection_reference": "collections", "metaobject_reference": "metaobjects", "file_reference": "assets"}[kind]
		if table == "" {
			return nil // pages (21) and customers (10) are checked once those modules exist
		}
		extra := ""
		if table == "products" || table == "assets" {
			extra = " AND deleted_at IS NULL"
		}
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(DISTINCT id) FROM "+table+" WHERE id = ANY($1)"+extra, ids).Scan(&n); err != nil {
			return err
		}
		uniq := map[uuid.UUID]bool{}
		for _, id := range ids {
			uniq[id] = true
		}
		if n != len(uniq) {
			return fmt.Errorf("references something that doesn't exist")
		}
		return nil
	}
}
