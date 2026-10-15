package content

import (
	"context"
	"html"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/localize"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// policyHandles are the storefront URLs (/policies/<handle>), as Shopify's.
var policyHandles = map[string]string{"refund": "refund-policy", "privacy": "privacy-policy", "terms": "terms-of-service",
	"shipping": "shipping-policy", "contact": "contact-information", "legal": "legal-notice"}

// PolicyKinds in display order.
var PolicyKinds = []string{"refund", "privacy", "terms", "shipping", "contact", "legal"}

// PolicyKindByHandle maps a URL handle back to its kind.
func PolicyKindByHandle(handle string) (string, bool) {
	for k, h := range policyHandles {
		if h == handle {
			return k, true
		}
	}
	return "", false
}

func PolicyHandle(kind string) string { return policyHandles[kind] }

type Policy struct {
	Kind      string    `json:"kind"`
	Handle    string    `json:"handle"`
	Title     string    `json:"title"`
	BodyHTML  string    `json:"body_html"`
	UpdatedAt time.Time `json:"updated_at"`
	Version   int       `json:"version"`
}

type PolicyInput struct {
	Version  int    `json:"version"`
	Title    string `json:"title"`
	BodyHTML string `json:"body_html"`
}

var policyTitles = map[string]map[string]string{
	"en": {"refund": "Refund policy", "privacy": "Privacy policy", "terms": "Terms of service", "shipping": "Shipping policy",
		"contact": "Contact information", "legal": "Legal notice"},
	"ar": {"refund": "سياسة الاسترداد", "privacy": "سياسة الخصوصية", "terms": "شروط الخدمة", "shipping": "سياسة الشحن",
		"contact": "معلومات التواصل", "legal": "إشعار قانوني"},
}

// policyTemplate drafts a policy from the store's details. Merchants are
// told to review it (it isn't legal advice).
func policyTemplate(kind, lang, name, email, phone string) string {
	n, e, p := html.EscapeString(name), html.EscapeString(email), html.EscapeString(phone)
	contact := e
	if p != "" {
		contact += " · " + p
	}
	if lang == "ar" {
		switch kind {
		case "refund":
			return "<p>يمكنك إرجاع المنتجات غير المستخدمة بحالتها الأصلية خلال 14 يوماً من استلامها. لبدء الإرجاع تواصل معنا على " + contact + ".</p>" +
				"<p>بعد استلام المرتجع وفحصه نرد المبلغ بطريقة الدفع الأصلية خلال 5–10 أيام عمل. الطلبات المدفوعة عند الاستلام تُسترد بتحويل بنكي أو رصيد في المتجر.</p>" +
				"<p>لا يمكن إرجاع المنتجات المخفّضة نهائياً أو المنتجات الشخصية لأسباب صحية.</p>"
		case "privacy":
			return "<p>يجمع " + n + " المعلومات اللازمة لتنفيذ طلبك: الاسم ووسيلة التواصل والعنوان وسجل الطلبات. لا نخزّن بيانات البطاقات؛ تتم المدفوعات لدى مزوّد الدفع.</p>" +
				"<p>نستخدم بياناتك لتوصيل الطلبات والتواصل معك، وللتسويق فقط إذا وافقت على ذلك. يمكنك طلب نسخة من بياناتك أو حذفها من حسابك أو بمراسلتنا على " + contact + ".</p>"
		case "terms":
			return "<p>باستخدامك متجر " + n + " فإنك توافق على هذه الشروط. الأسعار بالعملة المعروضة وقد تتغير دون إشعار مسبق. نحتفظ بحق إلغاء أي طلب في حال وجود خطأ في السعر أو التوفر.</p>" +
				"<p>تخضع هذه الشروط لقوانين الدولة التي يعمل فيها المتجر.</p>"
		case "shipping":
			return "<p>نشحن الطلبات خلال 1–2 يوم عمل. تُعرض خيارات التوصيل وتكلفتها عند إتمام الطلب. لأي سؤال عن طلبك تواصل معنا على " + contact + ".</p>"
		case "contact":
			return "<p>" + n + "<br>" + contact + "</p>"
		}
		return ""
	}
	switch kind {
	case "refund":
		return "<p>You can return unused items in their original condition within 14 days of delivery. To start a return, contact us at " + contact + ".</p>" +
			"<p>Once we receive and inspect the return, we refund the original payment method within 5–10 business days. Cash on delivery orders are refunded by bank transfer or store credit.</p>" +
			"<p>Final-sale items and personal-care items can't be returned for hygiene reasons.</p>"
	case "privacy":
		return "<p>" + n + " collects what we need to fulfil your order: your name, contact details, address and order history. We don't store card details; payments are handled by our payment provider.</p>" +
			"<p>We use your information to deliver orders and contact you, and for marketing only if you agreed to it. You can ask for a copy of your data or ask us to erase it from your account or by writing to " + contact + ".</p>"
	case "terms":
		return "<p>By using the " + n + " online store you agree to these terms. Prices are in the currency shown and may change without notice. We may cancel an order if there's an error in its price or availability.</p>" +
			"<p>These terms are governed by the laws of the country where the store operates.</p>"
	case "shipping":
		return "<p>Orders ship within 1–2 business days. Delivery options and costs are shown at checkout. For questions about your order, contact us at " + contact + ".</p>"
	case "contact":
		return "<p>" + n + "<br>" + contact + "</p>"
	}
	return ""
}

// ensurePolicies drafts the policies once (new stores; and older ones the
// first time Settings > Policies opens). A draft nobody has edited yet
// (version 1, still the other language's default title) is redrafted in
// the primary language, e.g. after the store's primary language changed.
func (s *Service) ensurePolicies(ctx context.Context, tx db.TenantTx, name, locale string) error {
	lang, other := "en", "ar"
	if strings.HasPrefix(locale, "ar") {
		lang, other = "ar", "en"
	}
	var email, phone string
	_ = tx.QueryRow(ctx, `SELECT coalesce(contact_email::text, ''), support_phone FROM store_settings`).Scan(&email, &phone)
	for _, k := range PolicyKinds {
		title, body := policyTitles[lang][k], policyTemplate(k, lang, name, email, phone)
		if _, err := tx.Exec(ctx, `INSERT INTO policies (store_id, kind, title, body_html) VALUES ($1, $2, $3, $4)
			ON CONFLICT (store_id, kind) DO UPDATE SET title = excluded.title, body_html = excluded.body_html
			WHERE policies.version = 1 AND policies.title = $5`,
			tx.StoreID(), k, title, body, policyTitles[other][k]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) Policies(ctx context.Context) ([]Policy, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return nil, err
	}
	out := []Policy{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		sc := current(ctx)
		if err := s.ensurePolicies(ctx, tx, sc.Name, sc.PrimaryLocale); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT kind, title, body_html, updated_at, version FROM policies`)
		if err != nil {
			return err
		}
		byKind := map[string]Policy{}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Policy, error) {
			var p Policy
			err := r.Scan(&p.Kind, &p.Title, &p.BodyHTML, &p.UpdatedAt, &p.Version)
			p.Handle = policyHandles[p.Kind]
			return p, err
		})
		if err != nil {
			return err
		}
		for _, p := range list {
			byKind[p.Kind] = p
		}
		for _, k := range PolicyKinds {
			out = append(out, byKind[k])
		}
		return nil
	})
	return out, err
}

func (s *Service) UpdatePolicy(ctx context.Context, kind string, in PolicyInput) (Policy, error) {
	if err := authz.Require(ctx, authz.SettingsGeneral); err != nil {
		return Policy{}, err
	}
	if policyHandles[kind] == "" {
		return Policy{}, errs.NotFound("policy_not_found", "Policy not found.")
	}
	in.Title = clean(in.Title, 255)
	if in.Title == "" {
		return Policy{}, fieldErr("title", "required", "Enter a title.")
	}
	in.BodyHTML = Sanitize(in.BodyHTML)
	var p Policy
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		err := tx.QueryRow(ctx, `UPDATE policies SET title = $2, body_html = $3, version = version + 1 WHERE kind = $1 AND version = $4
			RETURNING kind, title, body_html, updated_at, version`, kind, in.Title, in.BodyHTML, in.Version).
			Scan(&p.Kind, &p.Title, &p.BodyHTML, &p.UpdatedAt, &p.Version)
		if noRows(err) {
			return ErrVersionConflict
		}
		if err != nil {
			return err
		}
		p.Handle = policyHandles[kind]
		if err := audit.Write(ctx, tx, audit.Entry{Action: "policy.updated", ResourceType: "policy", ResourceID: kind}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "policy.updated", outboxRes("policy", kind), nil)
	})
	return p, err
}

// menuTitlesAr: Arabic for the titles the platform's default menus use.
var menuTitlesAr = map[string]string{"Main menu": "القائمة الرئيسية", "Footer menu": "قائمة التذييل", "Home": "الرئيسية", "Catalog": "المتجر",
	"Search": "البحث", "Contact": "تواصل معنا", "Refund policy": "سياسة الاسترداد", "Privacy policy": "سياسة الخصوصية",
	"Terms of service": "شروط الخدمة", "Shipping policy": "سياسة الشحن", "Contact information": "معلومات التواصل", "Legal notice": "إشعار قانوني"}

// SeedTranslations adds Arabic for what the platform drafted in English:
// policies nobody edited yet and default menu titles (specs 28 §8).
func SeedTranslations(ctx context.Context, tx db.TenantTx, locale, storeName string) error {
	if locale != "ar" {
		return nil
	}
	var email, phone string
	_ = tx.QueryRow(ctx, `SELECT coalesce(contact_email::text, ''), support_phone FROM store_settings`).Scan(&email, &phone)
	rows, err := tx.Query(ctx, `SELECT kind, title, body_html, version FROM policies`)
	if err != nil {
		return err
	}
	type pol struct {
		kind, title, body string
		version           int
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (pol, error) {
		var p pol
		return p, r.Scan(&p.kind, &p.title, &p.body, &p.version)
	})
	if err != nil {
		return err
	}
	for _, p := range list {
		if p.title == policyTitles["en"][p.kind] {
			if err := localize.Seed(ctx, tx, "policy", p.kind, locale, "title", policyTitles["ar"][p.kind], p.title); err != nil {
				return err
			}
		}
		if p.version == 1 && p.body == policyTemplate(p.kind, "en", storeName, email, phone) {
			if err := localize.Seed(ctx, tx, "policy", p.kind, locale, "body_html", policyTemplate(p.kind, "ar", storeName, email, phone), p.body); err != nil {
				return err
			}
		}
	}
	menus, err := StorefrontMenus(ctx, tx)
	if err != nil {
		return err
	}
	var walk func(id string, items []MenuItem) error
	walk = func(id string, items []MenuItem) error {
		for _, it := range items {
			if ar, ok := menuTitlesAr[it.Title]; ok && it.ID != "" {
				if err := localize.Seed(ctx, tx, "menu", id, locale, "item:"+it.ID, ar, it.Title); err != nil {
					return err
				}
			}
			if err := walk(id, it.Items); err != nil {
				return err
			}
		}
		return nil
	}
	for _, m := range menus {
		if ar, ok := menuTitlesAr[m.Title]; ok {
			if err := localize.Seed(ctx, tx, "menu", m.ID.String(), locale, "title", ar, m.Title); err != nil {
				return err
			}
		}
		if err := walk(m.ID.String(), m.Items); err != nil {
			return err
		}
	}
	return nil
}
