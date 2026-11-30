package segmentql

import (
	"embed"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/money"
)

type kind int

const (
	kInt     kind = iota // number_of_orders
	kMoney               // amount_spent (store currency)
	kPercent             // amount_spent_percentile
	kDate                // *_date
	kSet                 // customer_tags, customer_cities: CONTAINS
	kEnum                // subscription / account status
	kText                // language, email domain
	kBool                // tax_exempt
)

var kindNames = map[kind]string{kInt: "number", kMoney: "money", kPercent: "percent", kDate: "date", kSet: "list", kEnum: "enum", kText: "text", kBool: "boolean"}

var (
	numOps  = []string{"=", "!=", ">", ">=", "<", "<=", "between"}
	dateOps = []string{"=", ">", ">=", "<", "<=", "between", "is_null", "is_not_null"}
	setOps  = []string{"contains", "not_contains"}
	eqOps   = []string{"=", "!="}
)

type fieldDef struct {
	kind  kind
	ops   []string
	enum  []string // allowed values, upper case
	sql   string   // column expression or template (see compileCmp)
	label [2]string
	desc  [2]string
	ex    string
	// available is false when the data arrives with a later module (orders,
	// checkout). Such a field matches nobody until then — truthfully, since
	// no store has that data yet.
	available bool
}

var subscription = []string{"SUBSCRIBED", "NOT_SUBSCRIBED", "PENDING", "UNSUBSCRIBED"}

var fields = map[string]fieldDef{
	"number_of_orders": {kind: kInt, ops: numOps, sql: "c.orders_count", available: true,
		label: [2]string{"Number of orders", "عدد الطلبات"}, desc: [2]string{"Orders the customer has placed.", "الطلبات التي قدّمها العميل."}, ex: "number_of_orders >= 3"},
	"amount_spent": {kind: kMoney, ops: numOps, sql: "c.total_spent", available: true,
		label: [2]string{"Amount spent", "المبلغ المنفق"}, desc: [2]string{"Total spent, in the store currency.", "إجمالي الإنفاق بعملة المتجر."}, ex: "amount_spent > 500"},
	"amount_spent_percentile": {kind: kPercent, ops: []string{">", ">=", "<", "<="}, available: true,
		label: [2]string{"Spend percentile", "شريحة الإنفاق"}, desc: [2]string{"Rank by spend among paying customers: >= 90 is the top 10%.", "الترتيب حسب الإنفاق بين العملاء الذين اشتروا: >= 90 يعني أعلى 10٪."}, ex: "amount_spent_percentile >= 90"},
	"first_order_date": {kind: kDate, ops: dateOps, sql: "c.first_order_at", available: true,
		label: [2]string{"First order date", "تاريخ أول طلب"}, ex: "first_order_date > -30d"},
	"last_order_date": {kind: kDate, ops: dateOps, sql: "c.last_order_at", available: true,
		label: [2]string{"Last order date", "تاريخ آخر طلب"}, ex: "last_order_date < -90d"},
	"customer_added_date": {kind: kDate, ops: dateOps[:6], sql: "c.created_at", available: true,
		label: [2]string{"Date added", "تاريخ الإضافة"}, ex: "customer_added_date > -7d"},
	"abandoned_checkout_date": {kind: kDate, ops: dateOps,
		label: [2]string{"Abandoned checkout date", "تاريخ السلة المتروكة"}, desc: [2]string{"Fills in once checkout launches.", "تتوفر البيانات عند إطلاق الدفع."}, ex: "abandoned_checkout_date > -30d"},
	"customer_tags": {kind: kSet, ops: setOps, available: true,
		sql:   "EXISTS (SELECT 1 FROM customer_tags t WHERE t.store_id = c.store_id AND t.customer_id = c.id AND lower(t.tag) = %s)",
		label: [2]string{"Tags", "الوسوم"}, ex: "customer_tags CONTAINS 'vip'"},
	"customer_cities": {kind: kSet, ops: setOps, available: true,
		sql:   "EXISTS (SELECT 1 FROM customer_addresses a WHERE a.store_id = c.store_id AND a.customer_id = c.id AND lower(a.city) = %s)",
		label: [2]string{"Cities", "المدن"}, desc: [2]string{"Any saved address.", "أي عنوان محفوظ."}, ex: "customer_cities CONTAINS 'Doha'"},
	"customer_countries": {kind: kSet, ops: setOps, available: true,
		sql:   "EXISTS (SELECT 1 FROM customer_addresses a WHERE a.store_id = c.store_id AND a.customer_id = c.id AND lower(a.country_code) = %s)",
		label: [2]string{"Countries", "الدول"}, desc: [2]string{"Two-letter code of any saved address.", "رمز الدولة لأي عنوان محفوظ."}, ex: "customer_countries CONTAINS 'QA'"},
	"customer_regions": {kind: kSet, ops: setOps, available: true,
		sql:   "EXISTS (SELECT 1 FROM customer_addresses a WHERE a.store_id = c.store_id AND a.customer_id = c.id AND lower(a.province_code) = %s)",
		label: [2]string{"Regions", "المناطق"}, ex: "customer_regions CONTAINS 'DU'"},
	"email_subscription_status": {kind: kEnum, ops: eqOps, enum: subscription, sql: "c.email_marketing_state", available: true,
		label: [2]string{"Email subscription", "اشتراك البريد"}, ex: "email_subscription_status = 'SUBSCRIBED'"},
	"sms_subscription_status": {kind: kEnum, ops: eqOps, enum: subscription, sql: "c.sms_marketing_state", available: true,
		label: [2]string{"SMS subscription", "اشتراك الرسائل"}, ex: "sms_subscription_status = 'SUBSCRIBED'"},
	"customer_account_status": {kind: kEnum, ops: eqOps, enum: []string{"ENABLED", "DISABLED", "INVITED", "DECLINED"}, sql: "c.state::text", available: true,
		label: [2]string{"Account status", "حالة الحساب"}, ex: "customer_account_status = 'ENABLED'"},
	"customer_language": {kind: kText, ops: eqOps, sql: "c.locale", available: true,
		label: [2]string{"Language", "اللغة"}, ex: "customer_language = 'ar'"},
	"customer_email_domain": {kind: kText, ops: eqOps, available: true,
		label: [2]string{"Email domain", "نطاق البريد"}, ex: "customer_email_domain = 'gmail.com'"},
	// The rewards program (specs-v2/50).
	"loyalty_points": {kind: kInt, ops: numOps, available: true,
		sql:   "coalesce((SELECT la.points_available FROM loyalty_accounts la WHERE la.store_id = c.store_id AND la.customer_id = c.id), 0)",
		label: [2]string{"Rewards points", "نقاط المكافآت"}, desc: [2]string{"Points available to spend.", "النقاط المتاحة للاستبدال."}, ex: "loyalty_points >= 500"},
	"loyalty_tier": {kind: kText, ops: eqOps, available: true,
		sql:   "coalesce((SELECT la.tier FROM loyalty_accounts la WHERE la.store_id = c.store_id AND la.customer_id = c.id), '')",
		label: [2]string{"Rewards tier", "مستوى المكافآت"}, desc: [2]string{"The tier's key, as in the rewards settings.", "مفتاح المستوى كما في إعدادات المكافآت."}, ex: "loyalty_tier = 'gold'"},
	"tax_exempt": {kind: kBool, ops: eqOps, sql: "c.tax_exempt", available: true,
		label: [2]string{"Tax exempt", "معفى من الضريبة"}, ex: "tax_exempt = true"},
}

type funcDef struct {
	params    map[string]string // name -> kind of value
	example   string
	available bool
	label     [2]string
}

var functions = map[string]funcDef{
	// Order lines arrive with module 13; until then nobody has purchased.
	"products_purchased": {params: map[string]string{"id": "string"}, example: "products_purchased(id: '<product id>')",
		label: [2]string{"Purchased product", "اشترى منتجًا"}},
}

func (d fieldDef) allows(op string) bool { return slices.Contains(d.ops, op) }

var opText = map[string]string{"contains": "CONTAINS", "not_contains": "NOT CONTAINS", "between": "BETWEEN", "is_null": "IS NULL", "is_not_null": "IS NOT NULL"}

func (d fieldDef) opsText() string {
	out := make([]string, len(d.ops))
	for i, o := range d.ops {
		out[i] = o
		if t, ok := opText[o]; ok {
			out[i] = t
		}
	}
	return strings.Join(out, ", ")
}

// check validates value kinds when parsing (currency-free checks).
func (d fieldDef) check(n *Node) error {
	vals := []*Value{n.Value}
	if n.Value2 != nil {
		vals = append(vals, n.Value2)
	}
	for _, v := range vals {
		if err := d.checkValue(n, v); err != nil {
			return err
		}
	}
	return nil
}

func (d fieldDef) checkValue(n *Node, v *Value) error {
	bad := func(want string) error { return errAt(n.Pos, "%s expects %s, like %s.", n.Field, want, d.ex) }
	switch d.kind {
	case kInt:
		i, err := strconv.ParseInt(v.Raw, 10, 64)
		if v.Kind != "number" || err != nil || i < 0 || i > 1e9 {
			return bad("a whole number")
		}
	case kMoney:
		if v.Kind != "number" || strings.HasPrefix(v.Raw, "-") || strings.HasPrefix(v.Raw, "+") {
			return bad("an amount")
		}
	case kPercent:
		i, err := strconv.Atoi(v.Raw)
		if v.Kind != "number" || err != nil || i < 0 || i > 100 {
			return bad("a number from 0 to 100")
		}
	case kDate:
		switch v.Kind {
		case "date":
			if _, err := time.Parse(time.DateOnly, v.Raw); err != nil {
				return errAt(n.Pos, "%q is not a real date.", v.Raw)
			}
		case "relative":
			if _, err := relative(v.Raw, time.Now()); err != nil {
				return errAt(n.Pos, "%s", err.Error())
			}
		default:
			return bad("a date (2026-01-31) or a relative date (-30d)")
		}
	case kSet, kText:
		if v.Kind != "string" || strings.TrimSpace(v.Raw) == "" {
			return bad("text in quotes")
		}
	case kEnum:
		if v.Kind != "string" || !slices.Contains(d.enum, strings.ToUpper(v.Raw)) {
			return errAt(n.Pos, "%s is one of %s.", n.Field, "'"+strings.Join(d.enum, "', '")+"'")
		}
		v.Raw = strings.ToUpper(v.Raw)
	case kBool:
		if v.Kind != "bool" {
			return bad("true or false")
		}
	}
	return nil
}

func (f funcDef) check(n *Node) error {
	for k := range f.params {
		v, ok := n.Params[k]
		if !ok {
			return errAt(n.Pos, "%s needs %s, like %s.", n.Fn, k, f.example)
		}
		if k == "id" {
			if _, err := uuid.Parse(v.Raw); v.Kind != "string" || err != nil {
				return errAt(n.Pos, "%s needs a product id in quotes.", n.Fn)
			}
		}
	}
	return nil
}

// relative turns -90d / +2w / -3m / -1y into a time relative to now.
func relative(raw string, now time.Time) (time.Time, error) {
	unit := raw[len(raw)-1]
	n, err := strconv.Atoi(raw[:len(raw)-1])
	if err != nil || n < -36500 || n > 36500 {
		return time.Time{}, fmt.Errorf("relative dates look like -30d, -2w, -6m or -1y")
	}
	switch unit {
	case 'd':
		return now.AddDate(0, 0, n), nil
	case 'w':
		return now.AddDate(0, 0, 7*n), nil
	case 'm':
		return now.AddDate(0, n, 0), nil
	case 'y':
		if n < -100 || n > 100 {
			return time.Time{}, fmt.Errorf("relative years go up to 100")
		}
		return now.AddDate(n, 0, 0), nil
	}
	return time.Time{}, fmt.Errorf("relative dates look like -30d, -2w, -6m or -1y")
}

// ---------- compiler ----------

// Env is what compilation needs about the store and the moment.
type Env struct {
	Currency string
	Location *time.Location // store timezone: "2026-01-31" is that day there
	Now      time.Time
	// SpendAtPercentile returns the spend (minor units) at percentile p
	// (0..1) among paying customers, nil when nobody has spent. When unset,
	// the percentile is computed inside the query (slower on large stores).
	SpendAtPercentile func(p float64) (*int64, error)
}

type compiler struct {
	env  Env
	args []any
}

func (c *compiler) arg(v any) string {
	c.args = append(c.args, v)
	return "$" + strconv.Itoa(len(c.args))
}

// Compile returns a boolean SQL expression over customers "c" and its
// parameters; placeholders continue after startArgs.
func Compile(n *Node, env Env, startArgs []any) (string, []any, error) {
	if env.Location == nil {
		env.Location = time.UTC
	}
	if env.Now.IsZero() {
		env.Now = time.Now()
	}
	c := &compiler{env: env, args: slices.Clone(startArgs)}
	sql, err := c.node(n)
	if err != nil {
		return "", nil, err
	}
	return sql, c.args, nil
}

func (c *compiler) node(n *Node) (string, error) {
	switch n.Op {
	case "and", "or":
		parts := make([]string, len(n.Args))
		for i, a := range n.Args {
			s, err := c.node(a)
			if err != nil {
				return "", err
			}
			parts[i] = "(" + s + ")"
		}
		return strings.Join(parts, map[string]string{"and": " AND ", "or": " OR "}[n.Op]), nil
	case "not":
		s, err := c.node(n.Args[0])
		if err != nil {
			return "", err
		}
		if neverNull(n.Args[0]) {
			// Plain NOT keeps NOT EXISTS plannable as an anti-join.
			return "NOT (" + s + ")", nil
		}
		// coalesce: NOT of an unknown (NULL date) still excludes the row.
		return "NOT coalesce((" + s + "), false)", nil
	case "fn":
		return "false", nil // products_purchased: no order lines yet (module 13)
	case "cmp":
		return c.cmp(n)
	}
	return "", errAt(n.Pos, "Unknown node.")
}

func (c *compiler) cmp(n *Node) (string, error) {
	d, ok := fields[n.Field]
	if !ok || !d.allows(n.Cmp) {
		return "", errAt(n.Pos, "Unknown condition.")
	}
	if !d.available {
		if n.Cmp == "is_null" {
			return "true", nil
		}
		return "false", nil
	}
	switch d.kind {
	case kInt:
		return c.numeric(d.sql, n, func(v *Value) (any, error) {
			return strconv.ParseInt(v.Raw, 10, 64)
		})
	case kMoney:
		return c.numeric(d.sql, n, func(v *Value) (any, error) {
			m, err := money.Parse(v.Raw, c.env.Currency)
			if err != nil {
				return nil, errAt(n.Pos, "%q is not an amount in %s.", v.Raw, c.env.Currency)
			}
			return m.Amount, nil
		})
	case kPercent:
		p, _ := strconv.Atoi(n.Value.Raw)
		if c.env.SpendAtPercentile != nil {
			v, err := c.env.SpendAtPercentile(float64(p) / 100)
			if err != nil {
				return "", err
			}
			if v == nil {
				return "false", nil // nobody has spent yet
			}
			return fmt.Sprintf("c.total_spent > 0 AND c.total_spent %s %s", n.Cmp, c.arg(*v)), nil
		}
		// Rank among paying customers. Uncorrelated on purpose: Postgres runs
		// it once (InitPlan), not per row; RLS scopes it to the store.
		return fmt.Sprintf("c.total_spent > 0 AND c.total_spent %s (SELECT percentile_disc(%s) WITHIN GROUP (ORDER BY x.total_spent) "+
			"FROM customers x WHERE x.deleted_at IS NULL AND x.merged_into_id IS NULL AND x.total_spent > 0)",
			n.Cmp, c.arg(float64(p)/100)), nil
	case kDate:
		return c.date(d.sql, n)
	case kSet:
		q := fmt.Sprintf(d.sql, c.arg(strings.ToLower(strings.TrimSpace(n.Value.Raw))))
		if n.Cmp == "not_contains" {
			return "NOT " + q, nil
		}
		return q, nil
	case kEnum:
		return fmt.Sprintf("%s %s %s", d.sql, sqlOp(n.Cmp), c.arg(strings.ToLower(n.Value.Raw))), nil
	case kText:
		v := strings.ToLower(strings.TrimSpace(n.Value.Raw))
		if n.Field == "customer_email_domain" {
			q := fmt.Sprintf("lower(c.email::text) LIKE %s", c.arg("%@"+escapeLike(strings.TrimPrefix(v, "@"))))
			if n.Cmp == "!=" {
				return "c.email IS NOT NULL AND NOT (" + q + ")", nil
			}
			return q, nil
		}
		return fmt.Sprintf("lower(%s) %s %s", d.sql, sqlOp(n.Cmp), c.arg(v)), nil
	case kBool:
		return fmt.Sprintf("%s %s %s", d.sql, sqlOp(n.Cmp), c.arg(n.Value.Raw == "true")), nil
	}
	return "", errAt(n.Pos, "Unknown field.")
}

// neverNull reports whether a node's SQL is always true or false (never
// NULL): EXISTS-based sets, logic over such nodes, and constants.
func neverNull(n *Node) bool {
	switch n.Op {
	case "fn":
		return true
	case "and", "or", "not":
		for _, a := range n.Args {
			if !neverNull(a) {
				return false
			}
		}
		return true
	case "cmp":
		d := fields[n.Field]
		return d.kind == kSet || !d.available || n.Cmp == "is_null" || n.Cmp == "is_not_null"
	}
	return false
}

func sqlOp(op string) string {
	if op == "!=" {
		return "<>"
	}
	return op // = > >= < <= (whitelisted by the field's ops)
}

func (c *compiler) numeric(col string, n *Node, conv func(*Value) (any, error)) (string, error) {
	a, err := conv(n.Value)
	if err != nil {
		return "", err
	}
	if n.Cmp == "between" {
		b, err := conv(n.Value2)
		if err != nil {
			return "", err
		}
		if a.(int64) > b.(int64) {
			return "", errAt(n.Pos, "BETWEEN needs the smaller value first.")
		}
		return fmt.Sprintf("%s BETWEEN %s AND %s", col, c.arg(a), c.arg(b)), nil
	}
	return fmt.Sprintf("%s %s %s", col, sqlOp(n.Cmp), c.arg(a)), nil
}

// bounds returns [start, end) for a date value: a calendar day in the store
// timezone, or an instant (start == end) for relative dates.
func (c *compiler) bounds(v *Value) (time.Time, time.Time, bool) {
	if v.Kind == "relative" {
		t, _ := relative(v.Raw, c.env.Now)
		return t, t, false
	}
	d, _ := time.ParseInLocation(time.DateOnly, v.Raw, c.env.Location)
	return d, d.AddDate(0, 0, 1), true
}

func (c *compiler) date(col string, n *Node) (string, error) {
	switch n.Cmp {
	case "is_null":
		return col + " IS NULL", nil
	case "is_not_null":
		return col + " IS NOT NULL", nil
	}
	start, end, day := c.bounds(n.Value)
	switch n.Cmp {
	case "=":
		if !day { // the calendar day of the relative moment
			y, m, dd := start.In(c.env.Location).Date()
			start = time.Date(y, m, dd, 0, 0, 0, 0, c.env.Location)
			end = start.AddDate(0, 0, 1)
		}
		return fmt.Sprintf("%s >= %s AND %s < %s", col, c.arg(start), col, c.arg(end)), nil
	case ">":
		if day {
			return fmt.Sprintf("%s >= %s", col, c.arg(end)), nil
		}
		return fmt.Sprintf("%s > %s", col, c.arg(start)), nil
	case ">=":
		return fmt.Sprintf("%s >= %s", col, c.arg(start)), nil
	case "<":
		return fmt.Sprintf("%s < %s", col, c.arg(start)), nil
	case "<=":
		if day {
			return fmt.Sprintf("%s < %s", col, c.arg(end)), nil
		}
		return fmt.Sprintf("%s <= %s", col, c.arg(start)), nil
	case "between":
		s2, e2, day2 := c.bounds(n.Value2)
		if s2.Before(start) {
			return "", errAt(n.Pos, "BETWEEN needs the earlier date first.")
		}
		if day2 {
			return fmt.Sprintf("%s >= %s AND %s < %s", col, c.arg(start), col, c.arg(e2)), nil
		}
		return fmt.Sprintf("%s >= %s AND %s <= %s", col, c.arg(start), col, c.arg(s2)), nil
	}
	return "", errAt(n.Pos, "Unknown date condition.")
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s)
}

// ---------- formatting and catalog ----------

// Format renders the AST as canonical query text.
func Format(n *Node) string {
	switch n.Op {
	case "and", "or":
		parts := make([]string, len(n.Args))
		for i, a := range n.Args {
			parts[i] = Format(a)
			if (a.Op == "and" || a.Op == "or") && a.Op != n.Op {
				parts[i] = "(" + parts[i] + ")"
			}
		}
		return strings.Join(parts, " "+strings.ToUpper(n.Op)+" ")
	case "not":
		inner := Format(n.Args[0])
		if a := n.Args[0]; a.Op == "and" || a.Op == "or" {
			inner = "(" + inner + ")"
		}
		return "NOT " + inner
	case "fn":
		keys := make([]string, 0, len(n.Params))
		for k := range n.Params {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = k + ": " + formatValue(n.Params[k])
		}
		return n.Fn + "(" + strings.Join(parts, ", ") + ")"
	}
	switch n.Cmp {
	case "is_null", "is_not_null":
		return n.Field + " " + opText[n.Cmp]
	case "between":
		return n.Field + " BETWEEN " + formatValue(*n.Value) + " AND " + formatValue(*n.Value2)
	}
	op := n.Cmp
	if t, ok := opText[op]; ok {
		op = t
	}
	return n.Field + " " + op + " " + formatValue(*n.Value)
}

func formatValue(v Value) string {
	if v.Kind == "string" {
		// The lexer reads \ as an escape: a backslash in the text is written
		// doubled, or the formatted query wouldn't parse (FuzzCompile, 2026-11-25).
		return "'" + strings.ReplaceAll(strings.ReplaceAll(v.Raw, `\`, `\\`), "'", "''") + "'"
	}
	return v.Raw
}

// FieldInfo describes a field for the segment editor.
type FieldInfo struct {
	Name        string            `json:"name"`
	Type        string            `json:"type"`
	Operators   []string          `json:"operators"`
	Values      []string          `json:"values,omitempty"`
	Example     string            `json:"example"`
	Available   bool              `json:"available"`
	Function    bool              `json:"function,omitempty"`
	Label       map[string]string `json:"label"`
	Description map[string]string `json:"description,omitempty"`
}

// Field labels beyond English and Arabic (written next to each field):
// locales/<code>.json, keyed by the English label (docs/I18N.md).
//
//go:embed locales
var localesFS embed.FS

var phrases = i18n.MustLoadPhrases(localesFS, "locales")

// Fields lists every field and function, sorted by name.
func Fields() []FieldInfo {
	out := make([]FieldInfo, 0, len(fields)+len(functions))
	for name, d := range fields {
		fi := FieldInfo{Name: name, Type: kindNames[d.kind], Operators: d.ops, Values: d.enum, Example: d.ex, Available: d.available,
			Label: phrases.Fill(i18n.Text{"en": d.label[0], "ar": d.label[1]})}
		if d.desc[0] != "" {
			fi.Description = phrases.Fill(i18n.Text{"en": d.desc[0], "ar": d.desc[1]})
		}
		out = append(out, fi)
	}
	for name, f := range functions {
		out = append(out, FieldInfo{Name: name, Type: "function", Example: f.example, Available: f.available, Function: true,
			Label:       phrases.Fill(i18n.Text{"en": f.label[0], "ar": f.label[1]}),
			Description: phrases.Fill(i18n.Text{"en": "Fills in once orders launch.", "ar": "تتوفر البيانات عند إطلاق الطلبات."})})
	}
	slices.SortFunc(out, func(a, b FieldInfo) int { return strings.Compare(a.Name, b.Name) })
	return out
}
