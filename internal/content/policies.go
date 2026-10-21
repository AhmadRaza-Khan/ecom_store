package content

import (
	"context"
	"embed"
	"html"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/localize"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/i18n"
)

// policyHandles are the storefront URLs (/policies/<handle>), as Sooquna's.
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

// The platform's drafts (policy titles and bodies, default menu titles)
// come in every platform language that has them: locales/<code>.json and
// menus/<code>.json (docs/I18N.md).
//
//go:embed locales
var localesFS embed.FS

//go:embed menus
var menusFS embed.FS

var (
	msgs       = i18n.MustLoad(localesFS, "locales")
	menuTitles = i18n.MustLoadPhrases(menusFS, "menus")
)

func policyTitle(lang, kind string) string { return msgs.T(lang, "policy."+kind+".title") }

// policyTemplate drafts a policy from the store's details. Merchants are
// told to review it (it isn't legal advice).
func policyTemplate(kind, lang, name, email, phone string) string {
	contact := html.EscapeString(email)
	if phone != "" {
		contact += " · " + html.EscapeString(phone)
	}
	return msgs.T(lang, "policy."+kind+".body", "name", html.EscapeString(name), "contact", contact)
}

// ensurePolicies drafts the policies once (new stores; and older ones the
// first time Settings > Policies opens). A draft nobody has edited yet
// (version 1, still the other language's default title) is redrafted in
// the primary language, e.g. after the store's primary language changed.
func (s *Service) ensurePolicies(ctx context.Context, tx db.TenantTx, name, locale string) error {
	lang := i18n.Negotiate(locale, "")
	var email, phone string
	_ = tx.QueryRow(ctx, `SELECT coalesce(contact_email::text, ''), support_phone FROM store_settings`).Scan(&email, &phone)
	for _, k := range PolicyKinds {
		// Untouched drafts in another language get redrafted.
		var others []string
		for _, l := range i18n.Supported {
			if l != lang {
				others = append(others, policyTitle(l, k))
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO policies (store_id, kind, title, body_html) VALUES ($1, $2, $3, $4)
			ON CONFLICT (store_id, kind) DO UPDATE SET title = excluded.title, body_html = excluded.body_html
			WHERE policies.version = 1 AND policies.title = ANY($5)`,
			tx.StoreID(), k, policyTitle(lang, k), policyTemplate(k, lang, name, email, phone), others); err != nil {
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

// SeedTranslations adds the store's other languages for what the platform
// drafted: policies nobody edited yet and default menu titles (specs 28
// §8), wherever the platform has that language's text.
func SeedTranslations(ctx context.Context, tx db.TenantTx, locale, storeName string) error {
	if !i18n.Known(locale) {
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
		// The draft's own language: the one whose default title it has.
		from := ""
		for _, l := range i18n.Supported {
			if p.title == policyTitle(l, p.kind) {
				from = l
			}
		}
		if from == "" || from == locale {
			continue
		}
		if msgs.Has(locale, "policy."+p.kind+".title") {
			if err := localize.Seed(ctx, tx, "policy", p.kind, locale, "title", policyTitle(locale, p.kind), p.title); err != nil {
				return err
			}
		}
		if p.version == 1 && p.body == policyTemplate(p.kind, from, storeName, email, phone) && msgs.Has(locale, "policy."+p.kind+".body") {
			if err := localize.Seed(ctx, tx, "policy", p.kind, locale, "body_html", policyTemplate(p.kind, locale, storeName, email, phone), p.body); err != nil {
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
			if tr := menuTitles.Translate(it.Title, locale); tr != "" && it.ID != "" {
				if err := localize.Seed(ctx, tx, "menu", id, locale, "item:"+it.ID, tr, it.Title); err != nil {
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
		if tr := menuTitles.Translate(m.Title, locale); tr != "" {
			if err := localize.Seed(ctx, tx, "menu", m.ID.String(), locale, "title", tr, m.Title); err != nil {
				return err
			}
		}
		if err := walk(m.ID.String(), m.Items); err != nil {
			return err
		}
	}
	return nil
}
