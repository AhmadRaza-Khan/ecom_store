package catalog

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// Rule is one smart-collection condition (specs 08 §3).
type Rule struct {
	Column    string `json:"column"`              // title, type, category, vendor, tag, price, compare_at_price, weight, inventory_stock, variant_title, metafield
	Relation  string `json:"relation"`            // equals, not_equals, contains, not_contains, starts_with, ends_with, greater_than, less_than, is_empty, is_not_empty
	Condition string `json:"condition"`           // the value (prices: decimal in store currency; weight: kg)
	Metafield string `json:"metafield,omitempty"` // "namespace.key" for column=metafield
}

const MaxRules = 60

var (
	textRelations   = map[string]bool{"equals": true, "not_equals": true, "contains": true, "not_contains": true, "starts_with": true, "ends_with": true, "is_empty": true, "is_not_empty": true}
	numberRelations = map[string]bool{"equals": true, "not_equals": true, "greater_than": true, "less_than": true, "is_empty": true, "is_not_empty": true}
	tagRelations    = map[string]bool{"equals": true, "not_equals": true}
	metafieldKeyRe  = regexp.MustCompile(`^([a-z0-9_]{2,64})\.([a-z0-9_]{1,64})$`)
)

// ruleSQL compiles rules into a boolean SQL expression over products "p",
// appending parameters to args (placeholders continue from len(args)+1).
// Every value is a bound parameter; only whitelisted fragments are inlined.
type ruleSQL struct {
	args []any
}

func (r *ruleSQL) arg(v any) string {
	r.args = append(r.args, v)
	return "$" + strconv.Itoa(len(r.args))
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s)
}

// textCond compares lower(expr) with the condition.
func (r *ruleSQL) textCond(expr, rel, cond string) string {
	c := strings.ToLower(cond)
	switch rel {
	case "equals":
		return fmt.Sprintf("lower(%s) = %s", expr, r.arg(c))
	case "not_equals":
		return fmt.Sprintf("lower(%s) <> %s", expr, r.arg(c))
	case "contains":
		return fmt.Sprintf("lower(%s) LIKE '%%' || %s || '%%'", expr, r.arg(escapeLike(c)))
	case "not_contains":
		return fmt.Sprintf("lower(%s) NOT LIKE '%%' || %s || '%%'", expr, r.arg(escapeLike(c)))
	case "starts_with":
		return fmt.Sprintf("lower(%s) LIKE %s || '%%'", expr, r.arg(escapeLike(c)))
	case "ends_with":
		return fmt.Sprintf("lower(%s) LIKE '%%' || %s", expr, r.arg(escapeLike(c)))
	case "is_empty":
		return fmt.Sprintf("coalesce(%s, '') = ''", expr)
	case "is_not_empty":
		return fmt.Sprintf("coalesce(%s, '') <> ''", expr)
	}
	return "false"
}

func numCond(expr, rel, ph string) string {
	switch rel {
	case "equals":
		return fmt.Sprintf("%s = %s", expr, ph)
	case "not_equals":
		return fmt.Sprintf("%s <> %s", expr, ph)
	case "greater_than":
		return fmt.Sprintf("%s > %s", expr, ph)
	case "less_than":
		return fmt.Sprintf("%s < %s", expr, ph)
	}
	return "false"
}

// variantNum: any variant satisfies the numeric condition.
func (r *ruleSQL) variantNum(col, rel string, v *int64) string {
	switch rel {
	case "is_empty":
		return fmt.Sprintf("EXISTS (SELECT 1 FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id AND v.%s IS NULL)", col)
	case "is_not_empty":
		return fmt.Sprintf("EXISTS (SELECT 1 FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id AND v.%s IS NOT NULL)", col)
	}
	return fmt.Sprintf("EXISTS (SELECT 1 FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id AND %s)",
		numCond("v."+col, rel, r.arg(*v)))
}

// compile validates and compiles one rule.
func (r *ruleSQL) compile(rule Rule, currency string) (string, error) {
	rel, cond := rule.Relation, strings.TrimSpace(rule.Condition)
	needsValue := rel != "is_empty" && rel != "is_not_empty"
	if needsValue && cond == "" {
		return "", fmt.Errorf("enter a value")
	}
	switch rule.Column {
	case "title", "type", "vendor":
		if !textRelations[rel] {
			return "", fmt.Errorf("unsupported condition %q", rel)
		}
		expr := map[string]string{"title": "p.title", "type": "p.product_type", "vendor": "p.vendor"}[rule.Column]
		return r.textCond(expr, rel, cond), nil
	case "tag":
		if !tagRelations[rel] {
			return "", fmt.Errorf("tags support equals and not equals")
		}
		q := fmt.Sprintf("EXISTS (SELECT 1 FROM product_tags t WHERE t.store_id = p.store_id AND t.product_id = p.id AND lower(t.tag) = %s)", r.arg(strings.ToLower(cond)))
		if rel == "not_equals" {
			return "NOT " + q, nil
		}
		return q, nil
	case "variant_title":
		if !textRelations[rel] {
			return "", fmt.Errorf("unsupported condition %q", rel)
		}
		return fmt.Sprintf("EXISTS (SELECT 1 FROM variants v WHERE v.store_id = p.store_id AND v.product_id = p.id AND %s)",
			r.textCond("v.title", rel, cond)), nil
	case "price", "compare_at_price":
		if !numberRelations[rel] || (rule.Column == "price" && (rel == "is_empty" || rel == "is_not_empty")) {
			return "", fmt.Errorf("unsupported condition %q", rel)
		}
		if !needsValue {
			return r.variantNum(rule.Column, rel, nil), nil
		}
		v, err := parsePrice("condition", cond, currency)
		if err != nil {
			return "", fmt.Errorf("enter an amount like 12.50")
		}
		return r.variantNum(rule.Column, rel, &v), nil
	case "weight":
		if !numberRelations[rel] || !needsValue {
			return "", fmt.Errorf("unsupported condition %q", rel)
		}
		kg, err := strconv.ParseFloat(cond, 64)
		if err != nil || kg < 0 || math.IsInf(kg, 0) {
			return "", fmt.Errorf("enter a weight in kg")
		}
		g := int64(math.Round(kg * 1000))
		return r.variantNum("weight_grams", rel, &g), nil
	case "inventory_stock":
		// Any variant whose available stock (tracked, all locations) matches.
		if !numberRelations[rel] || !needsValue {
			return "", fmt.Errorf("unsupported condition %q", rel)
		}
		n, err := strconv.ParseInt(cond, 10, 64)
		if err != nil {
			return "", fmt.Errorf("enter a whole number")
		}
		stock := `(SELECT coalesce(sum(il.available), 0) FROM inventory_items ii
			JOIN inventory_levels il ON il.store_id = ii.store_id AND il.inventory_item_id = ii.id
			WHERE ii.store_id = v.store_id AND ii.variant_id = v.id)`
		return fmt.Sprintf(`EXISTS (SELECT 1 FROM variants v JOIN inventory_items ti ON ti.store_id = v.store_id AND ti.variant_id = v.id AND ti.tracked
			WHERE v.store_id = p.store_id AND v.product_id = p.id AND %s)`, numCond(stock, rel, r.arg(n))), nil
	case "category":
		// Shopify's "Product category is equal to": the category or any of
		// its subcategories (taxonomy ids nest: aa-1 > aa-1-13).
		if rel != "equals" && rel != "not_equals" {
			return "", fmt.Errorf("categories support equals and not equals")
		}
		ph := r.arg(cond)
		q := fmt.Sprintf("(p.category_id = %s OR p.category_id LIKE %s || '-%%')", ph, ph)
		if rel == "not_equals" {
			return "NOT coalesce(" + q + ", false)", nil
		}
		return q, nil
	case "metafield":
		m := metafieldKeyRe.FindStringSubmatch(rule.Metafield)
		if m == nil {
			return "", fmt.Errorf("choose a metafield (namespace.key)")
		}
		if !textRelations[rel] {
			return "", fmt.Errorf("unsupported condition %q", rel)
		}
		expr := fmt.Sprintf("(SELECT mf.value #>> '{}' FROM metafields mf WHERE mf.store_id = p.store_id AND mf.owner_type = 'product' AND mf.owner_id = p.id AND mf.namespace = %s AND mf.key = %s)",
			r.arg(m[1]), r.arg(m[2]))
		return r.textCond(expr, rel, cond), nil
	}
	return "", fmt.Errorf("unknown column %q", rule.Column)
}

// CompileRules returns the WHERE expression (over "p") and its parameters.
func CompileRules(rules []Rule, disjunctive bool, currency string, startArgs []any) (string, []any, error) {
	if len(rules) == 0 {
		return "", nil, fmt.Errorf("add at least one condition")
	}
	if len(rules) > MaxRules {
		return "", nil, fmt.Errorf("a collection can have at most %d conditions", MaxRules)
	}
	r := &ruleSQL{args: startArgs}
	parts := make([]string, 0, len(rules))
	for i, rule := range rules {
		sql, err := r.compile(rule, currency)
		if err != nil {
			return "", nil, fmt.Errorf("condition %d: %w", i+1, err)
		}
		parts = append(parts, "("+sql+")")
	}
	op := " AND "
	if disjunctive {
		op = " OR "
	}
	return "(" + strings.Join(parts, op) + ")", r.args, nil
}
