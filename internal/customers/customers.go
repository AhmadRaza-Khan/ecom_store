package customers

import (
	"context"
	"errors"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/customers/customersdb"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/phone"
)

type ConsentInput struct {
	State      string `json:"state"`        // subscribed | unsubscribed | not_subscribed | pending
	OptInLevel string `json:"opt_in_level"` // single_opt_in | confirmed_opt_in | unknown
}

// CustomerInput creates or updates a customer; nil fields stay unchanged.
type CustomerInput struct {
	Email          *string       `json:"email"`
	Phone          *string       `json:"phone"`
	FirstName      *string       `json:"first_name"`
	LastName       *string       `json:"last_name"`
	Locale         *string       `json:"locale"`
	Note           *string       `json:"note"`
	Tags           *[]string     `json:"tags"`
	TaxExempt      *bool         `json:"tax_exempt"`
	TaxExemptions  *[]string     `json:"tax_exemptions"`
	State          *string       `json:"state"` // enabled | disabled (invited/declined come from invitations)
	EmailMarketing *ConsentInput `json:"email_marketing"`
	SMSMarketing   *ConsentInput `json:"sms_marketing"`
	// WhatsAppMarketing: broadcasts on WhatsApp (specs-v2/58 g).
	WhatsAppMarketing *ConsentInput  `json:"whatsapp_marketing"`
	Addresses         []AddressInput `json:"addresses"` // create only
	// Metafields are set with the customer (null deletes one); others stay.
	Metafields []catalog.MetafieldInput `json:"metafields,omitempty"`
	Version    int32                    `json:"version"` // update: optimistic concurrency
	Source     string                   `json:"-"`       // consent source: admin | import | account | checkout
	IP         *netip.Addr              `json:"-"`
}

var (
	localeRe        = regexp.MustCompile(`^[a-z]{2}(-[A-Z]{2})?$`)
	consentStates   = []string{"not_subscribed", "pending", "subscribed", "unsubscribed"}
	optInLevels     = []string{"single_opt_in", "confirmed_opt_in", "unknown"}
	exemptionRe     = regexp.MustCompile(`^[A-Za-z0-9_.\- ]{1,64}$`)
	errNeedsContact = fieldErr("email", "required", "Enter an email or a phone number.")
)

func clean(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return s
}

func normalizeTags(tags []string) ([]string, error) {
	seen := map[string]bool{}
	out := []string{}
	for _, t := range tags {
		t = clean(t, 255)
		if t == "" || seen[strings.ToLower(t)] {
			continue
		}
		seen[strings.ToLower(t)] = true
		out = append(out, t)
	}
	if len(out) > 250 {
		return nil, fieldErr("tags", "too_many", "A customer can have at most 250 tags.")
	}
	return out, nil
}

// contact normalizes email and phone (phone read in the store's country).
func contact(ctx context.Context, email, ph *string) (*string, *string, error) {
	var e, p *string
	if email != nil && strings.TrimSpace(*email) != "" {
		n, err := identity.NormalizeEmail(*email)
		if err != nil {
			return nil, nil, fieldErr("email", "invalid", "Enter a valid email address.")
		}
		e = &n
	}
	if ph != nil && strings.TrimSpace(*ph) != "" {
		n, err := phone.Normalize(*ph, current(ctx).Country)
		if err != nil {
			return nil, nil, fieldErr("phone", "invalid", "Enter a valid phone number, with the country code if it's not local.")
		}
		p = &n
	}
	return e, p, nil
}

func validConsent(field string, c *ConsentInput) error {
	if c == nil {
		return nil
	}
	if c.OptInLevel == "" {
		c.OptInLevel = "single_opt_in"
	}
	if !slices.Contains(consentStates, c.State) {
		return fieldErr(field+".state", "invalid", "Unknown subscription state.")
	}
	if !slices.Contains(optInLevels, c.OptInLevel) {
		return fieldErr(field+".opt_in_level", "invalid", "Unknown opt-in level.")
	}
	return nil
}

func validate(in *CustomerInput) error {
	if in.Locale != nil && *in.Locale != "" && !localeRe.MatchString(*in.Locale) {
		return fieldErr("locale", "invalid", "Use a language code like en or ar.")
	}
	if in.Note != nil && utf8.RuneCountInString(*in.Note) > 5000 {
		return fieldErr("note", "too_long", "Notes can be at most 5,000 characters.")
	}
	if in.TaxExemptions != nil {
		if len(*in.TaxExemptions) > 20 {
			return fieldErr("tax_exemptions", "too_many", "At most 20 exemptions.")
		}
		for _, e := range *in.TaxExemptions {
			if !exemptionRe.MatchString(e) {
				return fieldErr("tax_exemptions", "invalid", "Exemption codes use letters, numbers, dots and dashes.")
			}
		}
	}
	if in.State != nil && *in.State != "enabled" && *in.State != "disabled" {
		return fieldErr("state", "invalid", "A customer account is enabled or disabled.")
	}
	if err := validConsent("email_marketing", in.EmailMarketing); err != nil {
		return err
	}
	if err := validConsent("sms_marketing", in.SMSMarketing); err != nil {
		return err
	}
	return validConsent("whatsapp_marketing", in.WhatsAppMarketing)
}

func duplicateErr(err error) error {
	switch {
	case isUnique(err, "customers_email_key"):
		return fieldErr("email", "taken", "Another customer already uses this email.")
	case isUnique(err, "customers_phone_key"):
		return fieldErr("phone", "taken", "Another customer already uses this phone number.")
	}
	return err
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// Create adds a customer (admin, import, checkout, storefront sign-up).
func (s *Service) Create(ctx context.Context, in CustomerInput) (Customer, error) {
	if err := authz.Require(ctx, authz.CustomersEdit); err != nil {
		return Customer{}, err
	}
	if !authz.CanSeePII(ctx) {
		return Customer{}, ErrPIIRequired // a new customer always carries contact details
	}
	var id uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		c, err := s.create(ctx, tx, q, in)
		if err != nil {
			return err
		}
		id = c.ID
		return s.catalog.WriteMetafields(ctx, tx, "customer", id, in.Metafields, "metafields")
	})
	if err != nil {
		return Customer{}, err
	}
	return s.Get(ctx, id)
}

func (s *Service) create(ctx context.Context, tx db.TenantTx, q *customersdb.Queries, in CustomerInput) (customersdb.Customer, error) {
	if err := validate(&in); err != nil {
		return customersdb.Customer{}, err
	}
	email, ph, err := contact(ctx, in.Email, in.Phone)
	if err != nil {
		return customersdb.Customer{}, err
	}
	if email == nil && ph == nil {
		return customersdb.Customer{}, errNeedsContact
	}
	if in.Source == "" {
		in.Source = "admin"
	}
	p := customersdb.InsertCustomerParams{StoreID: tx.StoreID(), ID: ids.New(), Email: email, Phone: ph,
		FirstName: clean(str(in.FirstName), 255), LastName: clean(str(in.LastName), 255), Locale: str(in.Locale),
		State: customersdb.CustomerStateEnabled, Note: strings.TrimSpace(str(in.Note)), Currency: current(ctx).Currency,
		EmailMarketingState: "not_subscribed", EmailOptInLevel: "single_opt_in", SmsMarketingState: "not_subscribed", SmsOptInLevel: "single_opt_in",
		TaxExemptions: []string{}}
	if in.State != nil {
		p.State = customersdb.CustomerState(*in.State)
	}
	if in.TaxExempt != nil {
		p.TaxExempt = *in.TaxExempt
	}
	if in.TaxExemptions != nil {
		p.TaxExemptions = *in.TaxExemptions
	}
	c, err := q.InsertCustomer(ctx, p)
	if err != nil {
		return c, duplicateErr(err)
	}
	if in.Tags != nil {
		if err := s.setTags(ctx, tx, q, c.ID, *in.Tags); err != nil {
			return c, err
		}
	}
	for i, a := range in.Addresses {
		a.Default = i == 0
		if _, err := s.addAddress(ctx, tx, q, c.ID, a); err != nil {
			return c, prefixFields(err, "addresses["+itoa(i)+"].")
		}
	}
	if err := s.applyConsents(ctx, tx, q, c.ID, in); err != nil {
		return c, err
	}
	if err := s.record(ctx, tx, c.ID, "customer.created", map[string]any{"source": in.Source}); err != nil {
		return c, err
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: "customer.created", ResourceType: resourceCustomer, ResourceID: c.ID.String(),
		Metadata: map[string]any{"source": in.Source}}); err != nil {
		return c, err
	}
	return c, s.emit(ctx, tx, "customer.created", c.ID, nil)
}

func itoa(i int) string { return strconv.Itoa(i) }

func prefixFields(err error, prefix string) error {
	var e *errs.Error
	if !errors.As(err, &e) || len(e.Fields) == 0 {
		return err
	}
	out := *e
	out.Fields = make([]errs.FieldError, len(e.Fields))
	for i, f := range e.Fields {
		f.Field = prefix + f.Field
		out.Fields[i] = f
	}
	return &out
}

// applyConsents records marketing consent changes (state + history row).
func (s *Service) applyConsents(ctx context.Context, tx db.TenantTx, q *customersdb.Queries, id uuid.UUID, in CustomerInput) error {
	actor := audit.ActorFrom(ctx)
	for _, ch := range []struct {
		channel string
		c       *ConsentInput
	}{{"email", in.EmailMarketing}, {"sms", in.SMSMarketing}, {"whatsapp", in.WhatsAppMarketing}} {
		if ch.c == nil {
			continue
		}
		var err error
		switch ch.channel {
		case "email":
			err = q.SetEmailMarketing(ctx, customersdb.SetEmailMarketingParams{ID: id, State: ch.c.State, OptInLevel: ch.c.OptInLevel})
		case "sms":
			err = q.SetSMSMarketing(ctx, customersdb.SetSMSMarketingParams{ID: id, State: ch.c.State, OptInLevel: ch.c.OptInLevel})
		default: // the level lives in the history row
			_, err = tx.Exec(ctx, `UPDATE customers SET whatsapp_marketing_state = $2, whatsapp_consent_updated_at = now(), version = version + 1 WHERE id = $1`,
				id, ch.c.State)
		}
		if err != nil {
			return err
		}
		if err := q.InsertConsent(ctx, customersdb.InsertConsentParams{StoreID: tx.StoreID(), ID: ids.New(), CustomerID: id, Channel: ch.channel,
			State: ch.c.State, OptInLevel: ch.c.OptInLevel, Source: in.Source, Ip: in.IP, Actor: actor.Name}); err != nil {
			return err
		}
		if err := s.record(ctx, tx, id, "marketing."+ch.channel+"."+ch.c.State, map[string]any{"source": in.Source}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) setTags(ctx context.Context, tx db.TenantTx, q *customersdb.Queries, id uuid.UUID, tags []string) error {
	norm, err := normalizeTags(tags)
	if err != nil {
		return err
	}
	if err := q.DeleteCustomerTags(ctx, id); err != nil {
		return err
	}
	return q.AddCustomerTags(ctx, customersdb.AddCustomerTagsParams{StoreID: tx.StoreID(), CustomerID: id, Tags: norm})
}

// Update changes the given fields (optimistic concurrency on version).
func (s *Service) Update(ctx context.Context, id uuid.UUID, in CustomerInput) (Customer, error) {
	if err := authz.Require(ctx, authz.CustomersEdit); err != nil {
		return Customer{}, err
	}
	if (in.Email != nil || in.Phone != nil) && !authz.CanSeePII(ctx) {
		return Customer{}, ErrPIIRequired
	}
	if err := validate(&in); err != nil {
		return Customer{}, err
	}
	if in.Source == "" {
		in.Source = "admin"
	}
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		cur, err := mustGet(ctx, q, id)
		if err != nil {
			return err
		}
		if in.Version != 0 && cur.Version != in.Version {
			return ErrVersionConflict
		}
		if cur.ErasedAt != nil {
			return errs.Conflict("customer_erased", "This customer's data was erased.")
		}
		if err := s.catalog.WriteMetafields(ctx, tx, "customer", id, in.Metafields, "metafields"); err != nil {
			return err
		}
		p := customersdb.UpdateCustomerParams{ID: id, Email: cur.Email, Phone: cur.Phone, FirstName: cur.FirstName, LastName: cur.LastName,
			Locale: cur.Locale, State: cur.State, Note: cur.Note, TaxExempt: cur.TaxExempt, TaxExemptions: cur.TaxExemptions}
		var changed []string
		if in.Email != nil || in.Phone != nil {
			e, ph, err := contact(ctx, in.Email, in.Phone)
			if err != nil {
				return err
			}
			if in.Email != nil {
				p.Email = e
			}
			if in.Phone != nil {
				p.Phone = ph
			}
			if p.Email == nil && p.Phone == nil {
				return errNeedsContact
			}
			if str(p.Email) != str(cur.Email) {
				changed = append(changed, "email")
			}
			if str(p.Phone) != str(cur.Phone) {
				changed = append(changed, "phone")
			}
		}
		set := func(field string, dst *string, v *string, max int) {
			if v == nil {
				return
			}
			n := clean(*v, max)
			if field == "note" {
				n = strings.TrimSpace(*v)
			}
			if n != *dst {
				*dst = n
				changed = append(changed, field)
			}
		}
		set("first_name", &p.FirstName, in.FirstName, 255)
		set("last_name", &p.LastName, in.LastName, 255)
		set("locale", &p.Locale, in.Locale, 16)
		set("note", &p.Note, in.Note, 5000)
		if in.TaxExempt != nil && *in.TaxExempt != p.TaxExempt {
			p.TaxExempt = *in.TaxExempt
			changed = append(changed, "tax_exempt")
		}
		if in.TaxExemptions != nil && !slices.Equal(*in.TaxExemptions, p.TaxExemptions) {
			p.TaxExemptions = *in.TaxExemptions
			changed = append(changed, "tax_exemptions")
		}
		disabled := false
		if in.State != nil && *in.State != string(p.State) {
			// Re-enabling an invited account keeps it invited until activated.
			if *in.State != "enabled" || p.State != customersdb.CustomerStateInvited {
				p.State = customersdb.CustomerState(*in.State)
				changed = append(changed, "state")
				disabled = p.State == customersdb.CustomerStateDisabled
			}
		}
		if _, err := q.UpdateCustomer(ctx, p); err != nil {
			return duplicateErr(err)
		}
		if in.Tags != nil {
			before, err := q.CustomerTags(ctx, id)
			if err != nil {
				return err
			}
			if err := s.setTags(ctx, tx, q, id, *in.Tags); err != nil {
				return err
			}
			after, _ := normalizeTags(*in.Tags)
			if !slices.Equal(before, sortedLower(after)) {
				changed = append(changed, "tags")
			}
		}
		if err := s.applyConsents(ctx, tx, q, id, in); err != nil {
			return err
		}
		if disabled {
			if err := s.revokeSessions(ctx, tx, q, id); err != nil {
				return err
			}
			if err := s.record(ctx, tx, id, "account.disabled", nil); err != nil {
				return err
			}
		}
		if len(changed) > 0 {
			if err := s.record(ctx, tx, id, "customer.updated", map[string]any{"fields": changed}); err != nil {
				return err
			}
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "customer.updated", ResourceType: resourceCustomer, ResourceID: id.String(),
			Metadata: map[string]any{"fields": changed, "marketing": in.EmailMarketing != nil || in.SMSMarketing != nil || in.WhatsAppMarketing != nil}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "customer.updated", id, nil)
	})
	if err != nil {
		return Customer{}, err
	}
	return s.Get(ctx, id)
}

// sortedLower orders tags as CustomerTags returns them.
func sortedLower(tags []string) []string {
	out := slices.Clone(tags)
	slices.SortFunc(out, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return out
}

// Delete soft-deletes a customer without orders; with orders, erase instead
// (the order history must stay for accounting).
func (s *Service) Delete(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.CustomersDelete); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		c, err := mustGet(ctx, q, id)
		if err != nil {
			return err
		}
		if c.OrdersCount > 0 {
			return errs.Conflict("customer_has_orders", "This customer has orders, so they can't be deleted. Erase their personal data instead.")
		}
		if err := s.revokeSessions(ctx, tx, q, id); err != nil {
			return err
		}
		if err := q.SoftDeleteCustomer(ctx, id); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "customer.deleted", ResourceType: resourceCustomer, ResourceID: id.String()}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "customer.deleted", id, nil)
	})
}

// SetMarketing changes marketing consent from the admin (history recorded).
func (s *Service) SetMarketing(ctx context.Context, id uuid.UUID, email, sms, whatsapp *ConsentInput) (Customer, error) {
	return s.Update(ctx, id, CustomerInput{EmailMarketing: email, SMSMarketing: sms, WhatsAppMarketing: whatsapp})
}

type ConsentRecord struct {
	ID         uuid.UUID `json:"id"`
	Channel    string    `json:"channel"`
	State      string    `json:"state"`
	OptInLevel string    `json:"opt_in_level"`
	Source     string    `json:"source"`
	Actor      string    `json:"actor"`
	IP         string    `json:"ip,omitempty"`
	CreatedAt  string    `json:"created_at"`
}

// Consents returns the consent history (newest first).
func (s *Service) Consents(ctx context.Context, id uuid.UUID) ([]ConsentRecord, error) {
	if err := authz.Require(ctx, authz.CustomersView); err != nil {
		return nil, err
	}
	out := []ConsentRecord{}
	err := s.inStore(ctx, func(_ db.TenantTx, q *customersdb.Queries) error {
		if _, err := q.GetCustomer(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		rows, err := q.ListConsents(ctx, id)
		for _, r := range rows {
			rec := ConsentRecord{ID: r.ID, Channel: r.Channel, State: r.State, OptInLevel: r.OptInLevel, Source: r.Source, Actor: r.Actor,
				CreatedAt: r.CreatedAt.UTC().Format("2006-01-02T15:04:05Z")}
			if r.Ip != nil && authz.CanSeePII(ctx) {
				rec.IP = r.Ip.String()
			}
			out = append(out, rec)
		}
		return err
	})
	return out, err
}

type TagCount struct {
	Tag       string `json:"tag"`
	Customers int64  `json:"customers"`
}

// Tags lists the store's customer tags by popularity (filter pills).
func (s *Service) Tags(ctx context.Context) ([]TagCount, error) {
	if err := authz.Require(ctx, authz.CustomersView); err != nil {
		return nil, err
	}
	out := []TagCount{}
	err := s.inStore(ctx, func(_ db.TenantTx, q *customersdb.Queries) error {
		rows, err := q.TopCustomerTags(ctx)
		for _, r := range rows {
			out = append(out, TagCount{Tag: r.Tag, Customers: r.Customers})
		}
		return err
	})
	return out, err
}

// AddOrderStats folds an order into the customer's stats. Module 13 calls it
// when an order is placed (and with negative values on full refunds).
func (s *Service) AddOrderStats(ctx context.Context, tx db.TenantTx, id uuid.UUID, orders int32, spent int64, at time.Time) error {
	return customersdb.New(tx).AddOrderStats(ctx, customersdb.AddOrderStatsParams{ID: id, OrdersCount: orders, TotalSpent: spent,
		FirstOrderAt: at, LastOrderAt: at})
}
