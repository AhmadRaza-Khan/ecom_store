package pos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/invoices"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
	pmoney "github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// ---------- catalog ----------

type CatalogVariant struct {
	ID         uuid.UUID `json:"id"`
	Title      string    `json:"title"`
	SKU        string    `json:"sku"`
	Barcode    string    `json:"barcode"`
	Price      string    `json:"price"`
	CompareAt  *string   `json:"compare_at_price"`
	Taxable    bool      `json:"taxable"`
	Tracked    bool      `json:"inventory_tracked"`
	Available  int       `json:"available"` // at the device's location
	ContinueOK bool      `json:"continue_selling"`
}

type CatalogProduct struct {
	ID          uuid.UUID        `json:"id"`
	Title       string           `json:"title"`
	ProductType string           `json:"product_type"`
	Vendor      string           `json:"vendor"`
	Tags        []string         `json:"tags"`
	Image       string           `json:"image"`
	GiftCard    bool             `json:"gift_card"`
	Variants    []CatalogVariant `json:"variants"`
	UpdatedAt   time.Time        `json:"updated_at"`
}

type Catalog struct {
	Products []CatalogProduct `json:"products"`
	// Removed: products no longer sold at the till since `since` (archived,
	// drafted, deleted): the device drops them.
	Removed  []uuid.UUID `json:"removed"`
	Currency string      `json:"currency"`
	// Next: pass as since next time (the server's clock).
	Next    time.Time `json:"next"`
	HasMore bool      `json:"has_more"`
}

const catalogPage = 500

// Catalog is the till's catalog: active products with their variants and
// the stock at the device's location; since gives what changed (products,
// or stock at the location) after it.
func (s *Service) Catalog(ctx context.Context, since *time.Time) (Catalog, error) {
	if err := authz.Require(ctx, authz.PosAccess); err != nil {
		return Catalog{}, err
	}
	d, _ := DeviceFrom(ctx)
	sc, _ := tenancy.FromContext(ctx)
	out := Catalog{Products: []CatalogProduct{}, Removed: []uuid.UUID{}, Currency: sc.Currency}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := tx.QueryRow(ctx, `SELECT now()`).Scan(&out.Next); err != nil {
			return err
		}
		from := time.Time{}
		if since != nil {
			from = *since
		}
		rows, err := tx.Query(ctx, `SELECT p.id, p.title, p.product_type, p.vendor, p.gift_card, p.updated_at,
			coalesce((SELECT array_agg(pt.tag ORDER BY pt.tag) FROM product_tags pt WHERE pt.product_id = p.id), '{}'),
			(SELECT m.asset_id FROM product_media m WHERE m.product_id = p.id AND m.asset_id IS NOT NULL ORDER BY m.position LIMIT 1)
			FROM products p
			WHERE p.status = 'active' AND p.deleted_at IS NULL AND (p.updated_at > $1 OR EXISTS (
			  SELECT 1 FROM variants v JOIN inventory_items i ON i.store_id = v.store_id AND i.id = v.inventory_item_id
			  JOIN inventory_levels lv ON lv.store_id = i.store_id AND lv.inventory_item_id = i.id AND lv.location_id = $2
			  WHERE v.product_id = p.id AND lv.updated_at > $1))
			ORDER BY p.updated_at, p.id LIMIT $3`, from, d.LocationID, catalogPage+1)
		if err != nil {
			return err
		}
		type prow struct {
			p     CatalogProduct
			asset *uuid.UUID
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (prow, error) {
			var x prow
			return x, r.Scan(&x.p.ID, &x.p.Title, &x.p.ProductType, &x.p.Vendor, &x.p.GiftCard, &x.p.UpdatedAt, &x.p.Tags, &x.asset)
		})
		if err != nil {
			return err
		}
		if len(list) > catalogPage {
			list, out.HasMore = list[:catalogPage], true
			out.Next = list[len(list)-1].p.UpdatedAt
		}
		var pids, assets []uuid.UUID
		for _, x := range list {
			pids = append(pids, x.p.ID)
			if x.asset != nil {
				assets = append(assets, *x.asset)
			}
		}
		views, err := s.media.Views(ctx, tx, assets)
		if err != nil {
			return err
		}
		vrows, err := tx.Query(ctx, `SELECT v.product_id, v.id, v.title, v.sku, v.barcode, v.price, v.compare_at_price, v.taxable,
			coalesce(i.tracked, false), coalesce(lv.available, 0), v.inventory_policy = 'continue'
			FROM variants v
			LEFT JOIN inventory_items i ON i.store_id = v.store_id AND i.id = v.inventory_item_id
			LEFT JOIN inventory_levels lv ON lv.store_id = v.store_id AND lv.inventory_item_id = v.inventory_item_id AND lv.location_id = $2
			WHERE v.product_id = ANY($1) ORDER BY v.product_id, v.position`, pids, d.LocationID)
		if err != nil {
			return err
		}
		byProduct := map[uuid.UUID][]CatalogVariant{}
		for vrows.Next() {
			var pid uuid.UUID
			var v CatalogVariant
			var price int64
			var compare *int64
			if err := vrows.Scan(&pid, &v.ID, &v.Title, &v.SKU, &v.Barcode, &price, &compare, &v.Taxable, &v.Tracked, &v.Available, &v.ContinueOK); err != nil {
				vrows.Close()
				return err
			}
			v.Price = decimal(price, sc.Currency)
			if compare != nil && *compare > price {
				c := decimal(*compare, sc.Currency)
				v.CompareAt = &c
			}
			byProduct[pid] = append(byProduct[pid], v)
		}
		vrows.Close()
		if err := vrows.Err(); err != nil {
			return err
		}
		for _, x := range list {
			if x.asset != nil {
				if a, ok := views[*x.asset]; ok {
					x.p.Image = thumbnail(a.URL, a)
				}
			}
			x.p.Variants = byProduct[x.p.ID]
			if x.p.Variants == nil {
				x.p.Variants = []CatalogVariant{}
			}
			if x.p.Tags == nil {
				x.p.Tags = []string{}
			}
			out.Products = append(out.Products, x.p)
		}
		if since != nil {
			rows, err := tx.Query(ctx, `SELECT id FROM products WHERE updated_at > $1 AND (status <> 'active' OR deleted_at IS NOT NULL)`, *since)
			if err != nil {
				return err
			}
			out.Removed, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
			if err != nil {
				return err
			}
			if out.Removed == nil {
				out.Removed = []uuid.UUID{}
			}
		}
		return nil
	})
	return out, err
}

func decimal(v int64, currency string) string {
	m, err := pmoney.New(v, currency)
	if err != nil {
		return fmt.Sprintf("%d", v)
	}
	return m.Decimal()
}

func parseMoney(field, v, currency string) (int64, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, nil
	}
	m, err := pmoney.Parse(v, currency)
	if err != nil || m.Amount < 0 {
		return 0, fieldErr(field, "invalid", "Enter an amount like 12.50.")
	}
	return m.Amount, nil
}

// ---------- customers ----------

// Customers searches the store's customers (name, email or phone).
func (s *Service) Customers(ctx context.Context, q string) ([]customers.Customer, error) {
	if err := authz.Require(ctx, authz.PosAccess); err != nil {
		return nil, err
	}
	q = strings.TrimSpace(q)
	if q == "" {
		return []customers.Customer{}, nil
	}
	list, _, err := s.customers.List(ctx, customers.Filter{Query: q, Limit: 20})
	if list == nil {
		list = []customers.Customer{}
	}
	return list, err
}

// CreateCustomer adds a customer from the till.
func (s *Service) CreateCustomer(ctx context.Context, in customers.CustomerInput) (customers.Customer, error) {
	if err := authz.Require(ctx, authz.PosAccess); err != nil {
		return customers.Customer{}, err
	}
	return s.customers.Create(ctx, in)
}

// ---------- selling ----------

type DiscountIn struct {
	Type  string `json:"type"` // percentage | fixed_amount
	Value string `json:"value"`
	Title string `json:"title"`
}

type LineIn struct {
	VariantID *uuid.UUID  `json:"variant_id"`
	Custom    *CustomIn   `json:"custom"`
	Quantity  int64       `json:"quantity"`
	Price     string      `json:"price"` // a changed price (pos.price_override)
	Discount  *DiscountIn `json:"discount"`
	Ship      bool        `json:"ship"`
}

type CustomIn struct {
	Title   string `json:"title"`
	Price   string `json:"price"`
	Taxable bool   `json:"taxable"`
}

type TenderIn struct {
	Method    string `json:"method"` // cash | card_present | gift_card | other
	Amount    string `json:"amount"` // what it pays
	Received  string `json:"received"`
	Code      string `json:"code"`      // gift card code
	Reference string `json:"reference"` // card terminal approval code
	Provider  string `json:"provider"`  // card terminal
}

type SaleInput struct {
	IdempotencyKey string           `json:"idempotency_key"`
	Lines          []LineIn         `json:"lines"`
	Discount       *DiscountIn      `json:"discount"`
	CustomerID     *uuid.UUID       `json:"customer_id"`
	Email          string           `json:"email"`
	Phone          string           `json:"phone"`
	ShipTo         *address.Address `json:"ship_to"`
	Shipping       *struct {
		Title string `json:"title"`
		Price string `json:"price"`
	} `json:"shipping"`
	Note        string     `json:"note"`
	Tip         string     `json:"tip"`
	Tenders     []TenderIn `json:"tenders"`
	Unpaid      bool       `json:"unpaid"`
	ProcessedAt *time.Time `json:"processed_at"` // offline sales: when it was sold
}

// toOrder checks the till powers and turns the sale into the order input.
func (s *Service) toOrder(ctx context.Context, in SaleInput, offline bool) (orders.POSOrderInput, []TenderIn, error) {
	d, _ := DeviceFrom(ctx)
	st, _ := StaffFrom(ctx)
	sc, _ := tenancy.FromContext(ctx)
	cur := sc.Currency
	out := orders.POSOrderInput{CustomerID: in.CustomerID, Email: in.Email, Phone: in.Phone, ShipTo: in.ShipTo, Note: strings.TrimSpace(in.Note),
		Unpaid: in.Unpaid, LocationID: d.LocationID, DeviceID: d.ID, StaffID: st.UserID, StaffName: st.Name, Location: d.Location, Offline: offline}
	if in.ProcessedAt != nil && offline {
		out.ProcessedAt = *in.ProcessedAt
	}
	discounting := in.Discount != nil
	if in.Discount != nil {
		out.Discount = &orders.DiscountInput{Type: in.Discount.Type, Value: in.Discount.Value, Title: firstNonEmpty(in.Discount.Title, "Discount")}
	}
	for i, l := range in.Lines {
		ol := orders.POSLine{VariantID: l.VariantID, Quantity: l.Quantity, Ship: l.Ship}
		if l.Custom != nil {
			ol.Custom = &orders.CustomItem{Title: firstNonEmpty(strings.TrimSpace(l.Custom.Title), "Custom sale"), Price: l.Custom.Price,
				Taxable: l.Custom.Taxable, RequiresShipping: l.Ship}
		}
		if strings.TrimSpace(l.Price) != "" && l.VariantID != nil {
			if !offline {
				if err := authz.Require(ctx, authz.PosPriceOverride); err != nil {
					return out, nil, err
				}
			}
			p, err := parseMoney(fmt.Sprintf("lines[%d].price", i), l.Price, cur)
			if err != nil {
				return out, nil, err
			}
			ol.UnitPrice = &p
		}
		if l.Discount != nil {
			discounting = true
			ol.Discount = &orders.DiscountInput{Type: l.Discount.Type, Value: l.Discount.Value, Title: firstNonEmpty(l.Discount.Title, "Discount")}
		}
		out.Lines = append(out.Lines, ol)
	}
	// Offline sales already happened: the device checked the powers then.
	if discounting && !offline {
		if err := authz.Require(ctx, authz.PosDiscountApply); err != nil {
			return out, nil, err
		}
	}
	if in.Unpaid && !offline {
		if err := authz.Require(ctx, authz.OrdersCreate); err != nil {
			return out, nil, err
		}
	}
	if in.Shipping != nil {
		out.Shipping = &orders.ShippingInput{Title: firstNonEmpty(in.Shipping.Title, "Shipping"), Price: in.Shipping.Price}
	}
	tip, err := parseMoney("tip", in.Tip, cur)
	if err != nil {
		return out, nil, err
	}
	out.Tip = tip
	for i, t := range in.Tenders {
		amt, err := parseMoney(fmt.Sprintf("tenders[%d].amount", i), t.Amount, cur)
		if err != nil {
			return out, nil, err
		}
		if t.Method == "cash" {
			rec, err := parseMoney(fmt.Sprintf("tenders[%d].received", i), t.Received, cur)
			if err != nil {
				return out, nil, err
			}
			if rec > 0 && rec < amt {
				return out, nil, fieldErr(fmt.Sprintf("tenders[%d].received", i), "too_little", "The cash received is less than the amount.")
			}
		}
		out.Tenders = append(out.Tenders, orders.Tender{Method: t.Method, Amount: amt, Provider: clip(t.Provider, 50), Reference: clip(t.Reference, 100)})
	}
	return out, in.Tenders, nil
}

// Price prices a cart at the till (what the order will charge).
func (s *Service) Price(ctx context.Context, in SaleInput) (orders.DraftOrder, error) {
	if err := authz.Require(ctx, authz.PosAccess); err != nil {
		return orders.DraftOrder{}, err
	}
	oi, _, err := s.toOrder(ctx, in, false)
	if err != nil {
		return orders.DraftOrder{}, err
	}
	var out orders.DraftOrder
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = s.orders.PricePOS(ctx, tx, oi)
		return err
	})
	return out, err
}

// SaleResult is the placed sale: the order, what was paid, the change.
type SaleResult struct {
	OrderID   uuid.UUID `json:"order_id"`
	Name      string    `json:"name"`
	Total     string    `json:"total"`
	Paid      string    `json:"paid"`
	Change    string    `json:"change"`
	Duplicate bool      `json:"duplicate"` // the same sale sent again: nothing new was made
	Short     bool      `json:"short"`     // sold beyond the stock here (offline)
}

// Sell places a sale made online at the till.
func (s *Service) Sell(ctx context.Context, in SaleInput) (SaleResult, error) {
	if err := authz.Require(ctx, authz.PosAccess); err != nil {
		return SaleResult{}, err
	}
	var out SaleResult
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = s.sell(ctx, tx, in, false)
		return err
	})
	return out, err
}

// sell places one sale in tx, once per idempotency key.
func (s *Service) sell(ctx context.Context, tx db.TenantTx, in SaleInput, offline bool) (SaleResult, error) {
	key := strings.TrimSpace(in.IdempotencyKey)
	if len(key) < 8 || len(key) > 100 {
		return SaleResult{}, fieldErr("idempotency_key", "required", "Send a unique key for the sale.")
	}
	d, _ := DeviceFrom(ctx)
	sc, _ := tenancy.FromContext(ctx)
	payload, _ := json.Marshal(in)
	var journal uuid.UUID
	err := tx.QueryRow(ctx, `INSERT INTO pos_offline_sales (store_id, id, device_id, idempotency_key, payload) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (store_id, idempotency_key) DO NOTHING RETURNING id`, tx.StoreID(), ids.New(), d.ID, key, payload).Scan(&journal)
	if errors.Is(err, pgx.ErrNoRows) {
		return s.existing(ctx, tx, key)
	}
	if err != nil {
		return SaleResult{}, err
	}
	oi, tenders, err := s.toOrder(ctx, in, offline)
	if err != nil {
		return SaleResult{}, err
	}
	shift, err := openShift(ctx, tx, d.ID)
	if err != nil {
		return SaleResult{}, err
	}
	cash, change := int64(0), int64(0)
	for i, t := range oi.Tenders {
		if t.Method == "cash" {
			cash += t.Amount
			rec, _ := parseMoney("", tenders[i].Received, sc.Currency)
			if rec > t.Amount {
				change += rec - t.Amount
			}
		}
	}
	if cash > 0 && shift == nil && !offline {
		return SaleResult{}, ErrNoShift
	}
	oi.ShiftID = shift
	// A gift card's last 4 digits go on its payment (payments are written
	// once); the card is charged, balance checked under a lock, after the order.
	for i, t := range oi.Tenders {
		if t.Method != "gift_card" {
			continue
		}
		card, err := s.giftcards.Find(ctx, tx, tenders[i].Code, sc.Currency)
		if err != nil {
			return SaleResult{}, err
		}
		if card == nil {
			return SaleResult{}, fieldErr(fmt.Sprintf("tenders[%d].code", i), "not_found", "That gift card wasn't found.")
		}
		oi.Tenders[i].Reference = "•••• " + card.Last4
	}
	res, err := s.orders.CreatePOSOrder(ctx, tx, oi)
	if err != nil {
		return SaleResult{}, err
	}
	// Gift cards are charged in the same transaction as the order.
	st, _ := StaffFrom(ctx)
	for i, t := range oi.Tenders {
		if t.Method != "gift_card" {
			continue
		}
		if _, err := s.giftcards.PayAtPOS(ctx, tx, tenders[i].Code, t.Amount, res.OrderID, sc.Currency, st.Name); err != nil {
			return SaleResult{}, err
		}
	}
	if cash > 0 && shift != nil {
		if err := cashMove(ctx, tx, *shift, "sale", cash, "", &res.OrderID, st); err != nil {
			return SaleResult{}, err
		}
	}
	// The simplified tax invoice now, for the receipt (15; ZATCA QR in KSA).
	if err := s.invoices.Sync(ctx, tx, res.OrderID); err != nil {
		return SaleResult{}, err
	}
	out := SaleResult{OrderID: res.OrderID, Name: res.Name, Total: decimal(res.Total, sc.Currency), Paid: decimal(res.Paid, sc.Currency),
		Change: decimal(change, sc.Currency), Short: res.Short}
	result, _ := json.Marshal(out)
	if _, err := tx.Exec(ctx, `UPDATE pos_offline_sales SET processed_at = now(), order_id = $2, payload = payload || jsonb_build_object('result', $3::jsonb)
		WHERE id = $1`, journal, res.OrderID, result); err != nil {
		return SaleResult{}, err
	}
	action := "pos.sale"
	if offline {
		action = "pos.offline_sale"
	}
	if err := audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "order", ResourceID: res.OrderID.String(),
		Metadata: map[string]any{"device_id": d.ID, "total": out.Total, "short": res.Short}}); err != nil {
		return SaleResult{}, err
	}
	return out, nil
}

// existing answers a sale sent again with what it made the first time.
func (s *Service) existing(ctx context.Context, tx db.TenantTx, key string) (SaleResult, error) {
	var raw []byte
	var orderID *uuid.UUID
	var errText *string
	if err := tx.QueryRow(ctx, `SELECT payload -> 'result', order_id, error FROM pos_offline_sales WHERE idempotency_key = $1`, key).
		Scan(&raw, &orderID, &errText); err != nil {
		return SaleResult{}, err
	}
	if orderID == nil {
		if errText != nil {
			return SaleResult{}, fieldErr("idempotency_key", "failed", "This sale couldn't be recorded: "+*errText)
		}
		return SaleResult{}, fieldErr("idempotency_key", "in_progress", "This sale is still being recorded. Try again in a moment.")
	}
	var out SaleResult
	_ = json.Unmarshal(raw, &out)
	out.OrderID, out.Duplicate = *orderID, true
	return out, nil
}

// ---------- offline sales ----------

type OfflineResult struct {
	IdempotencyKey string      `json:"idempotency_key"`
	Status         string      `json:"status"` // created | duplicate | failed
	Sale           *SaleResult `json:"sale,omitempty"`
	Error          string      `json:"error,omitempty"`
}

// SyncOffline records sales made offline, oldest first. Each is placed once
// (its idempotency key); one that fails is kept with its error and doesn't
// stop the rest.
func (s *Service) SyncOffline(ctx context.Context, sales []SaleInput) ([]OfflineResult, error) {
	if err := authz.Require(ctx, authz.PosAccess); err != nil {
		return nil, err
	}
	if len(sales) == 0 || len(sales) > 200 {
		return nil, fieldErr("sales", "count", "Send 1 to 200 sales at a time.")
	}
	d, _ := DeviceFrom(ctx)
	out := make([]OfflineResult, 0, len(sales))
	for _, in := range sales {
		r := OfflineResult{IdempotencyKey: in.IdempotencyKey}
		var sale SaleResult
		err := s.inStore(ctx, func(tx db.TenantTx) error {
			var err error
			sale, err = s.sell(ctx, tx, in, true)
			return err
		})
		switch {
		case err == nil && sale.Duplicate:
			r.Status, r.Sale = "duplicate", &sale
		case err == nil:
			r.Status, r.Sale = "created", &sale
		default:
			r.Status, r.Error = "failed", err.Error()
			// Kept for the staff to see in the admin (and retried when sent again).
			payload, _ := json.Marshal(in)
			_ = s.inStore(ctx, func(tx db.TenantTx) error {
				_, e := tx.Exec(ctx, `INSERT INTO pos_offline_sales (store_id, id, device_id, idempotency_key, payload, error)
					VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (store_id, idempotency_key) DO UPDATE SET error = $6 WHERE pos_offline_sales.order_id IS NULL`,
					tx.StoreID(), ids.New(), d.ID, clip(in.IdempotencyKey, 100), payload, clip(err.Error(), 500))
				return e
			})
		}
		out = append(out, r)
	}
	return out, nil
}

// ---------- orders at the till ----------

// FindOrders finds orders to return or reprint (by number, name or phone).
func (s *Service) FindOrders(ctx context.Context, q string) ([]orders.Summary, error) {
	if err := authz.Require(ctx, authz.PosAccess); err != nil {
		return nil, err
	}
	list, _, err := s.orders.List(ctx, orders.Filter{Query: strings.TrimSpace(q), Limit: 20})
	if list == nil {
		list = []orders.Summary{}
	}
	return list, err
}

// Receipt is what the till prints or shows.
type Receipt struct {
	Order    orders.Order `json:"order"`
	Store    ReceiptStore `json:"store"`
	Staff    string       `json:"staff"`
	Received string       `json:"cash_received"`
	Change   string       `json:"change"`
	// Invoice: the simplified tax invoice (15), when one was issued.
	InvoiceNumber string `json:"invoice_number"`
	TaxNumber     string `json:"tax_number"`
	// QR: the ZATCA payload in KSA, else the digital receipt's link.
	QR       string          `json:"qr"`
	QRImage  string          `json:"qr_image"` // the QR as a PNG data URI, for printing
	Template ReceiptTemplate `json:"template"`
}

type ReceiptStore struct {
	Name     string `json:"name"`
	Location string `json:"location"`
	Address  string `json:"address"`
	Phone    string `json:"phone"`
}

// Receipt builds an order's receipt for the till.
func (s *Service) Receipt(ctx context.Context, orderID uuid.UUID) (Receipt, error) {
	if err := authz.Require(ctx, authz.PosAccess); err != nil {
		return Receipt{}, err
	}
	d, _ := DeviceFrom(ctx)
	sc, _ := tenancy.FromContext(ctx)
	var r Receipt
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		o, err := s.orders.LoadSystem(ctx, tx, orderID)
		if err != nil {
			return ErrNotFound
		}
		r.Order = o
		r.Store.Name = sc.Name
		var addr map[string]any
		if err := tx.QueryRow(ctx, `SELECT name, address, phone FROM locations WHERE id = $1`, d.LocationID).Scan(&r.Store.Location, &addr, &r.Store.Phone); err != nil {
			return err
		}
		r.Store.Address = joinAddress(addr)
		var staff *uuid.UUID
		var payload []byte
		_ = tx.QueryRow(ctx, `SELECT o.staff_member_id, coalesce((SELECT p.payload FROM pos_offline_sales p WHERE p.order_id = o.id), '{}')
			FROM orders o WHERE o.id = $1`, orderID).Scan(&staff, &payload)
		if staff != nil {
			if u, err := s.ids.UserByID(ctx, *staff); err == nil {
				r.Staff = firstNonEmpty(u.Name, u.Email)
			}
		}
		var sale struct {
			Tenders []TenderIn  `json:"tenders"`
			Result  *SaleResult `json:"result"`
		}
		_ = json.Unmarshal(payload, &sale)
		for _, t := range sale.Tenders {
			if t.Method == "cash" && strings.TrimSpace(t.Received) != "" {
				r.Received = t.Received
			}
		}
		if sale.Result != nil {
			r.Change = sale.Result.Change
		}
		invs, err := s.invoices.CustomerInvoices(ctx, tx, orderID)
		if err != nil {
			return err
		}
		r.QR = o.StatusURL
		for _, inv := range invs {
			if inv.Kind == "invoice" {
				r.InvoiceNumber, r.TaxNumber = inv.Number, inv.Seller.TaxNumber
				if qr := invoices.ReceiptQR(inv); qr != "" {
					r.QR = qr
				}
			}
		}
		r.Template, err = templateIn(ctx, tx, d.LocationID)
		if r.Template.ShowQR {
			r.QRImage = invoices.QRImage(r.QR)
		}
		return err
	})
	return r, err
}

func joinAddress(a map[string]any) string {
	var parts []string
	for _, k := range []string{"address1", "address2", "city", "region", "postal_code", "country"} {
		if v, ok := a[k].(string); ok && strings.TrimSpace(v) != "" {
			parts = append(parts, strings.TrimSpace(v))
		}
	}
	return strings.Join(parts, ", ")
}

// SendReceipt sends the receipt by email or WhatsApp.
func (s *Service) SendReceipt(ctx context.Context, orderID uuid.UUID, email, phone string) error {
	if err := authz.Require(ctx, authz.PosAccess); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.orders.SendReceipt(ctx, tx, orderID, email, phone); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "pos.receipt_sent", ResourceType: "order", ResourceID: orderID.String()})
	})
}

// ReturnInput: items brought back to the till (an online or a POS order).
type ReturnInput struct {
	Lines   []orders.RefundLineInput `json:"lines"`
	Amount  string                   `json:"amount"` // "" = the suggested amount
	Restock bool                     `json:"restock"`
	Method  string                   `json:"method"` // cash | original | gift_card (store credit)
	Note    string                   `json:"note"`
}

// Return refunds items at the till, restocking them at the device's
// location; cash refunds come out of the drawer.
func (s *Service) Return(ctx context.Context, orderID uuid.UUID, in ReturnInput) (orders.Order, error) {
	if err := authz.Require(ctx, authz.PosRefund); err != nil {
		return orders.Order{}, err
	}
	d, _ := DeviceFrom(ctx)
	st, _ := StaffFrom(ctx)
	sc, _ := tenancy.FromContext(ctx)
	// pos.refund is the till's power to refund: the order service checks orders.refund.
	e, _ := authz.FromContext(ctx)
	e.Permissions = append(append([]authz.Permission{}, e.Permissions...), authz.OrdersRefund, authz.OrdersView, authz.OrdersViewAll)
	rctx := authz.WithEffective(ctx, e)
	var shift *uuid.UUID
	var before string
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		shift, err = openShift(ctx, tx, d.ID)
		if err != nil {
			return err
		}
		if in.Method == "cash" && shift == nil {
			return ErrNoShift
		}
		return tx.QueryRow(ctx, `SELECT total_refunded::text FROM orders WHERE id = $1`, orderID).Scan(&before)
	})
	if err != nil {
		return orders.Order{}, err
	}
	loc := d.LocationID
	o, err := s.orders.CreateRefund(rctx, orderID, orders.RefundInput{Lines: in.Lines, Amount: in.Amount, Restock: in.Restock, LocationID: &loc,
		Note: firstNonEmpty(strings.TrimSpace(in.Note), "Returned at "+d.Location), IdempotencyKey: "pos-return:" + ids.New().String(),
		ToGiftCard: in.Method == "gift_card"})
	if err != nil {
		return o, err
	}
	if in.Method == "cash" && shift != nil {
		refunded := minorOf(o.TotalRefunded, sc.Currency) - minorOf(before, sc.Currency)
		if refunded > 0 {
			err = s.inStore(ctx, func(tx db.TenantTx) error {
				if err := cashMove(ctx, tx, *shift, "refund", refunded, "Return of "+o.Name, &orderID, st); err != nil {
					return err
				}
				return audit.Write(ctx, tx, audit.Entry{Action: "pos.cash_refund", ResourceType: "order", ResourceID: orderID.String(),
					Metadata: map[string]any{"amount": decimal(refunded, sc.Currency)}})
			})
		}
	}
	return o, err
}

func minorOf(v, currency string) int64 {
	n, err := parseMoney("", v, currency)
	if err != nil {
		return 0
	}
	return n
}

// FailedSale is an offline sale that couldn't be recorded (admin).
type FailedSale struct {
	ID             uuid.UUID       `json:"id"`
	DeviceID       uuid.UUID       `json:"device_id"`
	DeviceName     string          `json:"device_name"`
	IdempotencyKey string          `json:"idempotency_key"`
	Error          string          `json:"error"`
	ReceivedAt     time.Time       `json:"received_at"`
	Payload        json.RawMessage `json:"payload"`
}

// FailedOffline lists offline sales that couldn't be recorded, for staff to
// put through by hand (a draft order) or send again from the device.
func (s *Service) FailedOffline(ctx context.Context) ([]FailedSale, error) {
	if err := authz.Require(ctx, authz.PosManage); err != nil {
		return nil, err
	}
	var out []FailedSale
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT p.id, p.device_id, d.name, p.idempotency_key, p.error, p.received_at, p.payload FROM pos_offline_sales p
			JOIN pos_devices d ON d.store_id = p.store_id AND d.id = p.device_id WHERE p.order_id IS NULL AND p.error IS NOT NULL
			ORDER BY p.received_at DESC LIMIT 200`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (FailedSale, error) {
			var f FailedSale
			return f, r.Scan(&f.ID, &f.DeviceID, &f.DeviceName, &f.IdempotencyKey, &f.Error, &f.ReceivedAt, &f.Payload)
		})
		return err
	})
	if out == nil {
		out = []FailedSale{}
	}
	return out, err
}
