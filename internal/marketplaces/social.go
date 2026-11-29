package marketplaces

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/money"
)

// Catalog channels (specs-v2/63): Meta and Google. Products chosen for a
// channel are listings like a marketplace's (module 62), keyed by variant
// id. Every change to their price, stock or details marks them, and the
// 20-second sync pushes them in batches (well inside the spec's 15
// minutes). Every 15 minutes the channel's review of each item is read
// back; problems (ours before sending, and the channel's) are kept as
// issues with a link to the product to fix.

const statusEvery = 15 * time.Minute

// utmSource is how the channel's visits show in reports (module 26).
var utmSource = map[string]string{ChannelMeta: "facebook", ChannelGoogle: "google"}

func (s *Service) connectCatalog(ctx context.Context, in ConnectInput) (Connection, error) {
	conn := s.catalogs[in.Channel]
	info := conn.Info()
	creds := Creds{}
	for _, f := range info.Fields {
		v := strings.TrimSpace(in.Credentials[f.Key])
		if v == "" && f.Required {
			return Connection{}, fieldErr("credentials."+f.Key, "required", "Enter this from your "+info.Name+" account.")
		}
		if utf8.RuneCountInString(v) > 20000 {
			return Connection{}, fieldErr("credentials."+f.Key, "too_long", "This value is too long.")
		}
		creds[f.Key] = v
	}
	sc := current(ctx)
	st := defaults()
	if in.Settings != nil {
		st.Language, st.Country = in.Settings.Language, in.Settings.Country
	}
	st.Language = strings.ToLower(cmpOr(strings.TrimSpace(st.Language), strings.SplitN(sc.PrimaryLocale, "-", 2)[0]))
	st.Country = strings.ToUpper(cmpOr(strings.TrimSpace(st.Country), sc.Country))
	if len(st.Language) != 2 {
		return Connection{}, fieldErr("settings.language", "invalid", "Choose the catalog's language.")
	}
	if len(st.Country) != 2 {
		return Connection{}, fieldErr("settings.country", "invalid", "Choose the country the catalog sells in.")
	}
	remote, err := conn.Prepare(ctx, creds, Target{Language: st.Language, Country: st.Country})
	if err != nil {
		var ce *ChannelError
		if errors.As(err, &ce) {
			return Connection{}, errs.Invalid("connection_failed", info.Name+" didn't accept this connection: "+ce.Message)
		}
		return Connection{}, err
	}
	st.Remote = remote
	id := ids.New()
	raw, _ := json.Marshal(creds)
	enc, err := s.keyring.Encrypt(raw, credsAAD(sc.ID, id))
	if err != nil {
		return Connection{}, err
	}
	hints := map[string]string{}
	for _, f := range info.Fields {
		if f.Secret {
			hints[f.Key] = mask(creds[f.Key])
		} else {
			hints[f.Key] = creds[f.Key]
		}
	}
	hint, _ := json.Marshal(hints)
	settings, _ := json.Marshal(st)
	var out connRow
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		var open bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM channel_connections WHERE channel = $1 AND status <> 'disconnected')`, in.Channel).
			Scan(&open); err != nil {
			return err
		}
		if open {
			return ErrAlreadyConnected
		}
		if _, err := tx.Exec(ctx, `INSERT INTO channel_connections (store_id, id, channel, name, credentials_encrypted, credentials_hint, marketplace_ids,
			settings, created_by) VALUES ($1, $2, $3, $4, $5, $6, '{default}', $7, $8)`,
			tx.StoreID(), id, in.Channel, info.Name, enc, hint, settings, audit.ActorFrom(ctx).Name); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "channel.connected", ResourceType: "channel_connection", ResourceID: id.String(),
			Metadata: map[string]any{"channel": in.Channel, "language": st.Language, "country": st.Country}}); err != nil {
			return err
		}
		out, err = s.loadConn(ctx, tx, id, false)
		return err
	})
	return out.Connection, err
}

func (c connRow) target() Target {
	return Target{Language: c.Settings.Language, Country: c.Settings.Country, DataSource: c.Settings.Remote["data_source"]}
}

// ---------- the catalog sync ----------

type catalogRow struct {
	ID        uuid.UUID
	VariantID uuid.UUID
	ProductID uuid.UUID
	Removing  bool
	Status    string
}

func (s *Service) syncCatalog(ctx context.Context, storeID uuid.UUID, c connRow, creds Creds) error {
	conn := s.catalogs[c.Channel]
	if conn == nil || s.items == nil {
		return nil
	}
	var list []catalogRow
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT l.id, l.variant_id, v.product_id, l.removing, l.status FROM channel_listings l
			JOIN variants v ON v.store_id = l.store_id AND v.id = l.variant_id
			WHERE l.connection_id = $1 AND (l.needs_push OR l.needs_create OR l.removing) ORDER BY l.removing DESC, l.updated_at LIMIT 1000`, c.ID)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (catalogRow, error) {
			var x catalogRow
			err := r.Scan(&x.ID, &x.VariantID, &x.ProductID, &x.Removing, &x.Status)
			return x, err
		})
		return err
	}); err != nil {
		return err
	}
	t := c.target()
	if len(list) > 0 {
		if err := s.pushCatalog(ctx, storeID, c, conn, creds, t, list); err != nil {
			return err
		}
	}
	if c.LastStatusAt == nil || s.now().Sub(*c.LastStatusAt) >= statusEvery {
		return s.readStatuses(ctx, storeID, c, conn, creds, t)
	}
	return nil
}

func (s *Service) pushCatalog(ctx context.Context, storeID uuid.UUID, c connRow, conn CatalogConnector, creds Creds, t Target, list []catalogRow) error {
	var removing []catalogRow
	byVariant := map[uuid.UUID]catalogRow{}
	var products []uuid.UUID
	for _, l := range list {
		if l.Removing {
			removing = append(removing, l)
			continue
		}
		byVariant[l.VariantID] = l
		if !slices.Contains(products, l.ProductID) {
			products = append(products, l.ProductID)
		}
	}
	if len(removing) > 0 {
		idsList := make([]string, len(removing))
		for i, l := range removing {
			idsList[i] = l.VariantID.String()
		}
		if err := conn.Delete(ctx, creds, t, idsList); err != nil {
			return err
		}
		for _, l := range removing {
			s.saveListing(ctx, storeID, l.ID, listingUpdate{status: "inactive", clean: true})
		}
	}
	if len(byVariant) == 0 {
		return nil
	}
	var items []CatalogItem
	local := map[uuid.UUID][]Issue{}
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		got, err := s.items(ctx, tx, c.Channel, t.Language, t.Country, products)
		if err != nil {
			return err
		}
		overrides, err := channelOverrides(ctx, tx, c.Channel, products)
		if err != nil {
			return err
		}
		currency := current(ctx).Currency
		for _, fi := range got {
			vid, err := uuid.Parse(fi.ID)
			if err != nil {
				continue
			}
			l, ok := byVariant[vid]
			if !ok {
				continue
			}
			it := CatalogItem{ID: fi.ID, GroupID: fi.GroupID, Title: fi.Title, Description: fi.Description, Link: withUTM(fi.Link, c.Channel),
				Image: fi.Image, Images: fi.Images, Availability: fi.Availability, Currency: currency, Brand: fi.Brand, GTIN: fi.GTIN, MPN: fi.MPN,
				Category: fi.Category}
			it.Price = priceOf(fi.Price, currency)
			if fi.SalePrice != "" {
				sp := priceOf(fi.SalePrice, currency)
				it.SalePrice = &sp
			}
			if o := overrides[l.ProductID]; o != nil {
				if v := o["title"]; v != "" {
					it.Title = v
				}
				if v := o["description"]; v != "" {
					it.Description = v
				}
			}
			var issues []Issue
			blocked := false
			for _, code := range fi.Issues {
				sev := "WARNING"
				if code == "missing_image" || code == "missing_price" {
					sev, blocked = "ERROR", true
				}
				issues = append(issues, Issue{Code: "local:" + code, Message: localMessage(code, c.Name), Severity: sev})
			}
			local[vid] = issues
			delete(byVariant, vid)
			if blocked {
				s.saveListing(ctx, storeID, l.ID, listingUpdate{status: "error", issues: issues, clean: true, created: true})
				continue
			}
			items = append(items, it)
		}
		return nil
	}); err != nil {
		return err
	}
	// Not on the online store any more (draft, archived, hidden): off the catalog too.
	if len(byVariant) > 0 {
		var gone []string
		for vid := range byVariant {
			gone = append(gone, vid.String())
		}
		if err := conn.Delete(ctx, creds, t, gone); err != nil {
			return err
		}
		for vid, l := range byVariant {
			issue := []Issue{{Code: "local:not_on_store", Message: "Not visible on your online store, so it's not in the " + c.Name + " catalog.", Severity: "WARNING"}}
			local[vid] = issue
			s.saveListing(ctx, storeID, l.ID, listingUpdate{status: "inactive", issues: issue, clean: true, created: true})
		}
	}
	for start := 0; start < len(items); start += 500 {
		batch := items[start:min(start+500, len(items))]
		remote, err := conn.Upsert(ctx, creds, t, batch)
		if err := fatal(err); err != nil {
			return err
		}
		for _, it := range batch {
			vid, _ := uuid.Parse(it.ID)
			l := listingFor(list, vid)
			issues := append(slices.Clone(local[vid]), remote[it.ID]...)
			st := l.Status
			if st == "inactive" || st == "" || st == "error" {
				st = "pending"
			}
			if hasErrors(remote[it.ID]) {
				st = "error"
			}
			price := it.Price
			s.saveListing(ctx, storeID, l.ID, listingUpdate{status: st, issues: issues, price: &price, clean: true, created: true, err: err})
		}
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		for vid, issues := range local {
			if err := setIssues(ctx, tx, c.ID, vid, issues, true); err != nil {
				return err
			}
		}
		return nil
	})
}

func listingFor(list []catalogRow, vid uuid.UUID) catalogRow {
	for _, l := range list {
		if l.VariantID == vid {
			return l
		}
	}
	return catalogRow{}
}

func priceOf(feedPrice, currency string) int64 {
	amount, _, _ := strings.Cut(strings.TrimSpace(feedPrice), " ")
	m, err := money.Parse(strings.ReplaceAll(amount, ",", ""), currency)
	if err != nil {
		return 0
	}
	return m.Amount
}

func withUTM(link, channel string) string {
	if link == "" {
		return ""
	}
	u, err := url.Parse(link)
	if err != nil {
		return link
	}
	q := u.Query()
	q.Set("utm_source", utmSource[channel])
	q.Set("utm_medium", "product_catalog")
	q.Set("utm_campaign", "sooquna_catalog")
	u.RawQuery = q.Encode()
	return u.String()
}

// channelOverrides: per-product title and description for the channel, from
// custom fields in the social.<channel> namespace.
func channelOverrides(ctx context.Context, tx db.TenantTx, channel string, products []uuid.UUID) (map[uuid.UUID]map[string]string, error) {
	rows, err := tx.Query(ctx, `SELECT owner_id, key, value FROM metafields WHERE owner_type = 'product' AND owner_id = ANY($1) AND namespace = $2
		AND key IN ('title', 'description')`, products, "social."+channel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[uuid.UUID]map[string]string{}
	for rows.Next() {
		var id uuid.UUID
		var k string
		var raw []byte
		if err := rows.Scan(&id, &k, &raw); err != nil {
			return nil, err
		}
		var v string
		if json.Unmarshal(raw, &v) != nil {
			continue
		}
		if out[id] == nil {
			out[id] = map[string]string{}
		}
		out[id][k] = strings.TrimSpace(v)
	}
	return out, rows.Err()
}

func localMessage(code, channel string) string {
	switch code {
	case "missing_image":
		return "Add a photo: " + channel + " doesn't show products without one."
	case "missing_price":
		return "Set a price above zero."
	case "missing_identifiers":
		return "Add a barcode (GTIN) or a SKU: products with identifiers get more visibility."
	case "missing_brand":
		return "Add the vendor (brand)."
	case "missing_description":
		return "Add a description."
	case "missing_category":
		return "Choose a product category."
	}
	return code
}

// readStatuses reads the channel's review of every item.
func (s *Service) readStatuses(ctx context.Context, storeID uuid.UUID, c connRow, conn CatalogConnector, creds Creds, t Target) error {
	statuses, err := conn.Statuses(ctx, creds, t)
	if err != nil {
		return err
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id, variant_id FROM channel_listings WHERE connection_id = $1 AND status IN ('pending', 'active', 'error')
			AND NOT removing`, c.ID)
		if err != nil {
			return err
		}
		type lr struct{ id, variant uuid.UUID }
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (lr, error) {
			var x lr
			err := r.Scan(&x.id, &x.variant)
			return x, err
		})
		if err != nil {
			return err
		}
		failing := 0
		for _, l := range list {
			st, ok := statuses[l.variant.String()]
			if !ok {
				continue // not processed by the channel yet
			}
			if st.Status == "error" {
				failing++
			}
			raw, _ := json.Marshal(nonNil(st.Issues))
			if _, err := tx.Exec(ctx, `UPDATE channel_listings SET status = $2, errors = $3, last_checked_at = now() WHERE id = $1`, l.id, st.Status, raw); err != nil {
				return err
			}
			if err := setIssues(ctx, tx, c.ID, l.variant, st.Issues, false); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE channel_connections SET last_status_at = now() WHERE id = $1`, c.ID); err != nil {
			return err
		}
		if failing > 0 {
			go s.notifyOnce(context.WithoutCancel(ctx), storeID, c, "listings", c.Name+" refused some products",
				"Open Sales channels to see why and fix them in the product editor.")
		}
		return nil
	})
}

// setIssues keeps a variant's open issues on a channel in step: new ones
// open, gone ones resolve. local: our own checks (codes "local:…"), else
// the channel's.
func setIssues(ctx context.Context, tx db.TenantTx, connID, variantID uuid.UUID, issues []Issue, local bool) error {
	codes := []string{}
	for _, i := range issues {
		sev := strings.ToLower(i.Severity)
		if sev != "error" && sev != "warning" {
			sev = "info"
		}
		attr := ""
		if len(i.Attributes) > 0 {
			attr = i.Attributes[0]
		}
		code := clip(i.Code, 200)
		codes = append(codes, code)
		if _, err := tx.Exec(ctx, `INSERT INTO channel_sync_issues (store_id, id, connection_id, variant_id, code, message, severity, attribute)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (store_id, connection_id, variant_id, code) WHERE resolved_at IS NULL
			DO UPDATE SET message = $6, severity = $7, attribute = $8, last_seen_at = now()`,
			tx.StoreID(), ids.New(), connID, variantID, code, clip(i.Message, 2000), sev, attr); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE channel_sync_issues SET resolved_at = now() WHERE connection_id = $1 AND variant_id = $2 AND resolved_at IS NULL
		AND (code LIKE 'local:%') = $3 AND NOT code = ANY($4)`, connID, variantID, local, codes)
	return err
}

// SyncIssue is an open problem with a product on a channel.
type SyncIssue struct {
	ID          uuid.UUID `json:"id"`
	ProductID   uuid.UUID `json:"product_id"`
	VariantID   uuid.UUID `json:"variant_id"`
	Title       string    `json:"title"`
	Code        string    `json:"code"`
	Message     string    `json:"message"`
	Severity    string    `json:"severity"`
	Attribute   string    `json:"attribute"`
	FirstSeenAt time.Time `json:"first_seen_at"`
	FixPath     string    `json:"fix_path"` // the admin page to fix it
}

// Issues lists a channel's open issues, errors first.
func (s *Service) Issues(ctx context.Context, connID uuid.UUID) ([]SyncIssue, error) {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return nil, err
	}
	out := []SyncIssue{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT i.id, v.product_id, i.variant_id,
			p.title || CASE WHEN v.title = 'Default Title' THEN '' ELSE ' — ' || v.title END, i.code, i.message, i.severity, i.attribute, i.first_seen_at
			FROM channel_sync_issues i JOIN variants v ON v.store_id = i.store_id AND v.id = i.variant_id
			JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
			WHERE i.connection_id = $1 AND i.resolved_at IS NULL ORDER BY i.severity = 'error' DESC, i.first_seen_at DESC LIMIT 500`, connID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x SyncIssue
			if err := rows.Scan(&x.ID, &x.ProductID, &x.VariantID, &x.Title, &x.Code, &x.Message, &x.Severity, &x.Attribute, &x.FirstSeenAt); err != nil {
				return err
			}
			// The admin's product editor (not a storefront link).
			x.FixPath = fmt.Sprintf("/products/%s", x.ProductID)
			if strings.Contains(x.Code, "price") || strings.Contains(x.Code, "gtin") || strings.Contains(x.Code, "identifier") ||
				strings.Contains(x.Attribute, "price") || strings.Contains(x.Attribute, "gtin") {
				x.FixPath += "/variants/" + x.VariantID.String()
			}
			out = append(out, x)
		}
		return rows.Err()
	})
	return out, err
}
