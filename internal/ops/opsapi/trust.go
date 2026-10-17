package opsapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// noticeTemplates are the standard AUP notices (the operator can edit the
// text before sending); keyed by template, then locale.
var noticeTemplates = map[string]map[string]string{
	"counterfeit": {
		"en": "Your store lists products that appear to be counterfeit or to infringe a brand's trademark.",
		"ar": "يعرض متجرك منتجات تبدو مقلّدة أو تنتهك العلامة التجارية لعلامة أخرى.",
	},
	"prohibited_products": {
		"en": "Your store sells products that aren't allowed on Sooquna (see the prohibited products list in our acceptable use policy).",
		"ar": "يبيع متجرك منتجات غير مسموح بها في سوقنا (راجع قائمة المنتجات المحظورة في سياسة الاستخدام المقبول).",
	},
	"phishing": {
		"en": "Your store was reported for imitating another business or collecting payment or login details under false pretenses.",
		"ar": "أُبلغ عن متجرك لانتحاله صفة نشاط تجاري آخر أو جمعه بيانات الدفع أو الدخول بطرق مضللة.",
	},
	"fraud": {
		"en": "We've seen signs of fraudulent orders or payments on your store.",
		"ar": "رصدنا مؤشرات على طلبات أو مدفوعات احتيالية في متجرك.",
	},
	"chargebacks": {
		"en": "Your store's chargeback rate is above what payment providers allow.",
		"ar": "نسبة المبالغ المستردة القسرية في متجرك أعلى مما يسمح به مزودو الدفع.",
	},
	"other": {"en": "", "ar": ""},
}

func (s *Service) httpNoticeTemplates(_ http.ResponseWriter, _ *http.Request, _ Operator) (any, error) {
	return map[string]any{"data": noticeTemplates}, nil
}

func (s *Service) httpTrustFlags(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	status := r.URL.Query().Get("status")
	if status == "" {
		status = "open"
	}
	list, err := s.rows(r, `SELECT f.id, f.store_id, st.handle::text AS handle, st.name AS store, st.status::text AS store_status, f.source, f.score,
		f.details, f.status, f.reviewed_by, f.reviewed_at, f.created_at, f.updated_at
		FROM trust_flags f JOIN stores st ON st.id = f.store_id
		WHERE ($1 = 'all' OR f.status = $1 OR ($1 = 'open' AND f.status = 'reviewing'))
		ORDER BY f.score DESC, f.created_at LIMIT 300`, status)
	return map[string]any{"data": list}, err
}

func (s *Service) httpReviewFlag(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	id, err := uuidArg(r, "fid")
	if err != nil {
		return nil, err
	}
	var in struct {
		Status string `json:"status"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Status != "reviewing" && in.Status != "cleared" && in.Status != "actioned" {
		return nil, errs.Invalid("invalid_status", "Mark the flag reviewing, cleared or actioned.")
	}
	tag, err := s.d.Platform.Exec(r.Context(), `UPDATE trust_flags SET status = $2, reviewed_by = $3, reviewed_at = now() WHERE id = $1`,
		id, in.Status, o.Email)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, errs.NotFound("flag_not_found", "Flag not found.")
	}
	return nil, nil
}

type enforcementInput struct {
	reasonBody
	Template string     `json:"template"`
	Notice   string     `json:"notice"` // replaces the template's text when set
	FlagID   *uuid.UUID `json:"flag_id"`
}

// enforce records the enforcement and notifies the owner in their language.
func (s *Service) enforce(ctx context.Context, o Operator, storeID uuid.UUID, action string, in enforcementInput) (uuid.UUID, error) {
	tmpl, ok := noticeTemplates[in.Template]
	if !ok {
		return uuid.Nil, errs.Invalid("invalid_template", "Pick a notice template.")
	}
	notice := strings.TrimSpace(in.Notice)
	locale := "en"
	_ = s.d.Platform.QueryRow(ctx, `SELECT u.locale FROM store_members m JOIN users u ON u.id = m.user_id
		WHERE m.store_id = $1 AND m.kind = 'owner'`, storeID).Scan(&locale)
	if notice == "" {
		notice = tmpl[locale]
		if notice == "" {
			notice = tmpl["en"]
		}
	}
	if notice == "" {
		return uuid.Nil, errs.Invalid("notice_required", "Write the notice for the merchant.")
	}
	id := ids.New()
	if _, err := s.d.Platform.Exec(ctx, `INSERT INTO aup_enforcements (store_id, id, action, template, notice, flag_id, ops_user_id)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, storeID, id, action, in.Template, notice, in.FlagID, o.UserID); err != nil {
		return uuid.Nil, err
	}
	if in.FlagID != nil {
		if _, err := s.d.Platform.Exec(ctx, `UPDATE trust_flags SET status = 'actioned', reviewed_by = $2, reviewed_at = now()
			WHERE id = $1 AND store_id = $3`, *in.FlagID, o.Email, storeID); err != nil {
			return uuid.Nil, err
		}
	}
	typ := "store_warning"
	if action == "takedown" {
		typ = "store_takedown"
	}
	ref := "AUP-" + strings.ToUpper(id.String()[:8])
	if err := s.d.Services.Notify.NotifyOwner(ctx, storeID, typ, map[string]string{"notice": notice, "reference": ref, "event": id.String()}); err != nil {
		return id, err
	}
	return id, s.storeAudit(ctx, o, storeID, audit.Entry{Action: "store.policy_" + action, ResourceType: "store", ResourceID: storeID.String(),
		Metadata: map[string]any{"template": in.Template, "reference": ref}})
}

// httpTakedown suspends a store for an AUP violation (frozen: storefront
// closed, admin billing-only) and sends the templated notice.
func (s *Service) httpTakedown(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in enforcementInput
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if _, ok := noticeTemplates[in.Template]; !ok {
		return nil, errs.Invalid("invalid_template", "Pick a notice template.")
	}
	sc, err := s.loadStore(ctx, id)
	if err != nil {
		return nil, err
	}
	if sc.Status != tenancy.StatusFrozen {
		if _, err := s.setStatus(ctx, o, id, tenancy.StatusFrozen, in.Reason, false); err != nil {
			return nil, err
		}
	}
	eid, err := s.enforce(ctx, o, id, "takedown", in)
	return map[string]any{"enforcement_id": eid}, err
}

func (s *Service) httpWarn(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in enforcementInput
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if _, err := s.loadStore(r.Context(), id); err != nil {
		return nil, err
	}
	eid, err := s.enforce(r.Context(), o, id, "warning", in)
	return map[string]any{"enforcement_id": eid}, err
}

func (s *Service) httpEnforcements(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	list, err := s.rows(r, `SELECT e.id, e.store_id, st.handle::text AS handle, st.name AS store, e.action, e.template, e.notice, e.flag_id,
		u.name AS operator, e.created_at
		FROM aup_enforcements e JOIN stores st ON st.id = e.store_id JOIN ops_users u ON u.id = e.ops_user_id
		WHERE $1 = '' OR e.store_id::text = $1 ORDER BY e.created_at DESC LIMIT 300`, r.URL.Query().Get("store_id"))
	return map[string]any{"data": list}, err
}

// ---------- blocklists ----------

func (s *Service) httpBlocklist(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	q := r.URL.Query()
	list, err := s.rows(r, `SELECT id, kind, value::text AS value, reason, created_by, created_at FROM blocklist_entries
		WHERE ($1 = '' OR kind = $1) AND ($2 = '' OR value ILIKE '%' || $2 || '%') ORDER BY created_at DESC LIMIT 500`, q.Get("kind"), q.Get("q"))
	return map[string]any{"data": list}, err
}

func (s *Service) httpAddBlock(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	var in struct {
		Kind   string `json:"kind"`
		Value  string `json:"value"`
		Reason string `json:"reason"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	in.Value = strings.ToLower(strings.TrimSpace(in.Value))
	switch in.Kind {
	case "email":
		if !strings.Contains(in.Value, "@") {
			return nil, errs.Invalid("invalid_value", "Enter a full email address.")
		}
	case "email_domain", "domain":
		in.Value = strings.TrimPrefix(in.Value, "@")
		if !strings.Contains(in.Value, ".") || strings.ContainsAny(in.Value, "@/ ") {
			return nil, errs.Invalid("invalid_value", "Enter a domain like example.com.")
		}
	case "phone":
		in.Value = strings.Map(func(r rune) rune {
			if (r >= '0' && r <= '9') || r == '+' {
				return r
			}
			return -1
		}, in.Value)
		if len(in.Value) < 7 {
			return nil, errs.Invalid("invalid_value", "Enter a phone number with its country code.")
		}
	case "ip":
		if !parseIP(in.Value) {
			return nil, errs.Invalid("invalid_value", "Enter an IP address.")
		}
	default:
		return nil, errs.Invalid("invalid_kind", "Kind is email, email_domain, phone, domain or ip.")
	}
	id := ids.New()
	_, err := s.d.Platform.Exec(r.Context(), `INSERT INTO blocklist_entries (id, kind, value, reason, created_by) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (kind, value) DO UPDATE SET reason = excluded.reason`, id, in.Kind, in.Value, in.Reason, o.Email)
	return map[string]any{"id": id}, err
}

func (s *Service) httpRemoveBlock(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "bid")
	if err != nil {
		return nil, err
	}
	tag, err := s.d.Platform.Exec(r.Context(), `DELETE FROM blocklist_entries WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		err = errs.NotFound("not_found", "Entry not found.")
	}
	return nil, err
}

// ---------- prohibited keywords ----------

func (s *Service) setting(ctx context.Context, key string, v any) error {
	var raw []byte
	err := s.d.Platform.QueryRow(ctx, `SELECT value FROM platform_settings WHERE key = $1`, key).Scan(&raw)
	if err != nil {
		return nil //nolint:nilerr // unset: zero value
	}
	return json.Unmarshal(raw, v)
}

func (s *Service) saveSetting(ctx context.Context, key string, v any, by string) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.d.Platform.Exec(ctx, `INSERT INTO platform_settings (key, value, updated_by) VALUES ($1, $2, $3)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_by = excluded.updated_by, updated_at = now()`, key, raw, by)
	return err
}

func (s *Service) httpKeywords(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	var v struct {
		Keywords []string `json:"keywords"`
	}
	if err := s.setting(r.Context(), "prohibited_keywords", &v); err != nil {
		return nil, err
	}
	if v.Keywords == nil {
		v.Keywords = []string{}
	}
	return v, nil
}

func (s *Service) httpSaveKeywords(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	var in struct {
		Keywords []string `json:"keywords"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	clean := []string{}
	seen := map[string]bool{}
	for _, k := range in.Keywords {
		k = strings.ToLower(strings.TrimSpace(k))
		if len(k) >= 3 && len(k) <= 80 && !seen[k] {
			seen[k] = true
			clean = append(clean, k)
		}
	}
	if len(clean) > 2000 {
		return nil, errs.Invalid("too_many", "Keep the list under 2,000 keywords.")
	}
	return map[string]any{"keywords": clean}, s.saveSetting(r.Context(), "prohibited_keywords", map[string]any{"keywords": clean}, o.Email)
}

func parseIP(v string) bool {
	_, err := netip.ParseAddr(v)
	return err == nil
}
