// Package downloads is digital products (specs 13 §5, 24): files attached
// to a product, and for every order line that bought it a download under the
// order's status page, /orders/{token}/downloads/{id}. The order token is
// the secret, as for the status page itself; each download also has a count
// limit and an expiry counted from payment. Files open only once the order
// is paid (a bank transfer or cash on delivery order waits), and stop if the
// order is cancelled or the line refunded.
package downloads

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/account"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/tenancy"
)

//go:embed locales/*.json
var localesFS embed.FS

//go:embed templates/*.html
var templatesFS embed.FS

var msgs = i18n.MustLoad(localesFS, "locales")

var tmpl = template.Must(template.New("").ParseFS(templatesFS, "templates/*.html"))

const (
	maxFiles = 20
	// linkTTL: the signed storage URL a download redirects to.
	linkTTL = 5 * time.Minute
)

var (
	ErrNotFound     = errs.NotFound("product_file_not_found", "File not found.")
	errNotDigital   = errs.Invalid("invalid_asset_id", "Upload the file as a digital product file first.", errs.FieldError{Field: "asset_id", Code: "invalid", Message: "Upload the file as a digital product file first."})
	errTooManyFiles = errs.Invalid("too_many_files", fmt.Sprintf("A product can have %d files at most.", maxFiles))
)

type Config struct {
	StorefrontURL func(handle string) string
}

type Service struct {
	cfg    Config
	tdb    *db.TenantDB
	media  *media.Service
	notify *notify.Service
	stores *tenancy.Resolver
	log    *slog.Logger
}

func NewService(cfg Config, tdb *db.TenantDB, ms *media.Service, n *notify.Service, acct *account.Service, stores *tenancy.Resolver, log *slog.Logger) *Service {
	s := &Service{cfg: cfg, tdb: tdb, media: ms, notify: n, stores: stores, log: log}
	if acct != nil {
		acct.AddOrderPanel(s.panel)
	}
	return s
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

func (s *Service) links(ctx context.Context) storelinks.Links {
	if s.cfg.StorefrontURL == nil {
		return storelinks.Links{}
	}
	return storelinks.For(current(ctx), s.cfg.StorefrontURL(current(ctx).Handle))
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+field, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// ---------- the product's files (admin) ----------

// File is one file sold with a product.
type File struct {
	ID           uuid.UUID `json:"id"`
	ProductID    uuid.UUID `json:"product_id"`
	AssetID      uuid.UUID `json:"asset_id"`
	Name         string    `json:"name"`
	Filename     string    `json:"filename"`
	ContentType  string    `json:"content_type"`
	SizeBytes    int64     `json:"size_bytes"`
	MaxDownloads int       `json:"max_downloads"` // 0: no limit
	ExpiresDays  int       `json:"expires_days"`  // 0: never
	Position     int       `json:"position"`
	CreatedAt    time.Time `json:"created_at"`
}

const fileCols = `f.id, f.product_id, f.asset_id, f.name, a.filename, a.content_type, a.size_bytes, f.max_downloads, f.expires_days, f.position, f.created_at
	FROM product_files f JOIN assets a ON a.store_id = f.store_id AND a.id = f.asset_id`

func scanFile(r pgx.CollectableRow) (File, error) {
	var f File
	err := r.Scan(&f.ID, &f.ProductID, &f.AssetID, &f.Name, &f.Filename, &f.ContentType, &f.SizeBytes, &f.MaxDownloads, &f.ExpiresDays, &f.Position, &f.CreatedAt)
	return f, err
}

func filesOf(ctx context.Context, tx db.TenantTx, productID uuid.UUID) ([]File, error) {
	rows, err := tx.Query(ctx, `SELECT `+fileCols+` WHERE f.product_id = $1 ORDER BY f.position, f.created_at`, productID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, scanFile)
	if out == nil {
		out = []File{}
	}
	return out, err
}

// Files lists a product's files.
func (s *Service) Files(ctx context.Context, productID uuid.UUID) ([]File, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return nil, err
	}
	var out []File
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = filesOf(ctx, tx, productID)
		return err
	})
	return out, err
}

// FileInput is a file's name and limits.
type FileInput struct {
	AssetID      *uuid.UUID `json:"asset_id"`
	Name         *string    `json:"name"`
	MaxDownloads *int       `json:"max_downloads"`
	ExpiresDays  *int       `json:"expires_days"`
}

func (in FileInput) validate() error {
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if n == "" || utf8.RuneCountInString(n) > 200 {
			return fieldErr("name", "invalid", "Give the file a name (200 characters at most).")
		}
	}
	if in.MaxDownloads != nil && (*in.MaxDownloads < 0 || *in.MaxDownloads > 1000) {
		return fieldErr("max_downloads", "invalid", "Enter 0 (no limit) to 1,000 downloads.")
	}
	if in.ExpiresDays != nil && (*in.ExpiresDays < 0 || *in.ExpiresDays > 3650) {
		return fieldErr("expires_days", "invalid", "Enter 0 (never) to 3,650 days.")
	}
	return nil
}

// AddFile attaches an uploaded digital file (upload purpose "digital") to a
// product.
func (s *Service) AddFile(ctx context.Context, productID uuid.UUID, in FileInput) (File, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return File{}, err
	}
	if in.AssetID == nil {
		return File{}, errNotDigital
	}
	if err := in.validate(); err != nil {
		return File{}, err
	}
	var out File
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM products WHERE id = $1 AND deleted_at IS NULL)`, productID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return errs.NotFound("product_not_found", "Product not found.")
		}
		var filename string
		err := tx.QueryRow(ctx, `SELECT filename FROM assets WHERE id = $1 AND purpose = 'digital' AND NOT public AND status = 'ready' AND deleted_at IS NULL`,
			*in.AssetID).Scan(&filename)
		if errors.Is(err, pgx.ErrNoRows) {
			return errNotDigital
		}
		if err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM product_files WHERE product_id = $1`, productID).Scan(&n); err != nil {
			return err
		}
		if n >= maxFiles {
			return errTooManyFiles
		}
		name := filename
		if in.Name != nil {
			name = strings.TrimSpace(*in.Name)
		}
		if utf8.RuneCountInString(name) > 200 {
			name = string([]rune(name)[:200])
		}
		maxDL, days := 5, 30
		if in.MaxDownloads != nil {
			maxDL = *in.MaxDownloads
		}
		if in.ExpiresDays != nil {
			days = *in.ExpiresDays
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO product_files (store_id, id, product_id, asset_id, name, max_downloads, expires_days, position)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, tx.StoreID(), id, productID, *in.AssetID, name, maxDL, days, n); err != nil {
			return err
		}
		if err := media.SetReferences(ctx, tx, "product_file", id.String(), map[string][]uuid.UUID{"file": {*in.AssetID}}); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+fileCols+` WHERE f.id = $1`, id)
		if err != nil {
			return err
		}
		if out, err = pgx.CollectExactlyOneRow(rows, scanFile); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "product.file_added", ResourceType: "product", ResourceID: productID.String(),
			Metadata: map[string]any{"file": name, "file_id": id}})
	})
	return out, err
}

// UpdateFile renames a file or changes its limits (for orders placed from
// now on: past orders keep what they bought).
func (s *Service) UpdateFile(ctx context.Context, productID, fileID uuid.UUID, in FileInput) (File, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return File{}, err
	}
	if err := in.validate(); err != nil {
		return File{}, err
	}
	var out File
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var name *string
		if in.Name != nil {
			n := strings.TrimSpace(*in.Name)
			name = &n
		}
		tag, err := tx.Exec(ctx, `UPDATE product_files SET name = coalesce($3, name), max_downloads = coalesce($4, max_downloads),
			expires_days = coalesce($5, expires_days) WHERE id = $1 AND product_id = $2`, fileID, productID, name, in.MaxDownloads, in.ExpiresDays)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		rows, err := tx.Query(ctx, `SELECT `+fileCols+` WHERE f.id = $1`, fileID)
		if err != nil {
			return err
		}
		if out, err = pgx.CollectExactlyOneRow(rows, scanFile); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "product.file_updated", ResourceType: "product", ResourceID: productID.String(),
			Metadata: map[string]any{"file": out.Name, "file_id": fileID, "max_downloads": out.MaxDownloads, "expires_days": out.ExpiresDays}})
	})
	return out, err
}

// DeleteFile removes a file from the product. Orders that bought it keep
// their download.
func (s *Service) DeleteFile(ctx context.Context, productID, fileID uuid.UUID) error {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		var name string
		err := tx.QueryRow(ctx, `DELETE FROM product_files WHERE id = $1 AND product_id = $2 RETURNING name`, fileID, productID).Scan(&name)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		// Past orders still download the asset: keep it referenced by them.
		var sold bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM order_downloads WHERE file_id = $1)`, fileID).Scan(&sold); err != nil {
			return err
		}
		if !sold {
			if err := media.SetReferences(ctx, tx, "product_file", fileID.String(), nil); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "product.file_removed", ResourceType: "product", ResourceID: productID.String(),
			Metadata: map[string]any{"file": name, "file_id": fileID}})
	})
}

// ---------- an order's downloads ----------

// Download is one file an order line bought.
type Download struct {
	ID               uuid.UUID  `json:"id"`
	OrderLineID      uuid.UUID  `json:"order_line_id"`
	Name             string     `json:"name"`
	Downloads        int        `json:"downloads"`
	MaxDownloads     int        `json:"max_downloads"`
	ExpiresDays      int        `json:"expires_days"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
	LastDownloadedAt *time.Time `json:"last_downloaded_at,omitempty"`
	// State: available | unpaid | expired | used_up | cancelled | refunded
	State string `json:"state"`
}

func downloadsOf(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) ([]Download, error) {
	rows, err := tx.Query(ctx, `SELECT d.id, d.order_line_id, d.name, d.downloads, d.max_downloads, d.expires_days, d.expires_at, d.last_downloaded_at,
		CASE WHEN o.cancelled_at IS NOT NULL OR o.state = 'cancelled' THEN 'cancelled'
		     WHEN l.refunded_quantity >= l.quantity OR o.financial_status IN ('refunded', 'voided') THEN 'refunded'
		     WHEN o.financial_status NOT IN ('paid', 'partially_refunded') THEN 'unpaid'
		     WHEN d.expires_at IS NOT NULL AND d.expires_at <= now() THEN 'expired'
		     WHEN d.max_downloads > 0 AND d.downloads >= d.max_downloads THEN 'used_up'
		     ELSE 'available' END
		FROM order_downloads d JOIN orders o ON o.store_id = d.store_id AND o.id = d.order_id
		JOIN order_lines l ON l.store_id = d.store_id AND l.id = d.order_line_id
		WHERE d.order_id = $1 ORDER BY l.position, d.created_at`, orderID)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Download, error) {
		var d Download
		err := r.Scan(&d.ID, &d.OrderLineID, &d.Name, &d.Downloads, &d.MaxDownloads, &d.ExpiresDays, &d.ExpiresAt, &d.LastDownloadedAt, &d.State)
		return d, err
	})
	if out == nil {
		out = []Download{}
	}
	return out, err
}

// OrderDownloads lists an order's downloads (admin).
func (s *Service) OrderDownloads(ctx context.Context, orderID uuid.UUID) ([]Download, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return nil, err
	}
	var out []Download
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = downloadsOf(ctx, tx, orderID)
		return err
	})
	return out, err
}

// Reset gives a download its count back and, for a paid order, a fresh
// expiry (support: "the link stopped working").
func (s *Service) Reset(ctx context.Context, orderID, downloadID uuid.UUID) (Download, error) {
	if err := authz.Require(ctx, authz.OrdersEdit); err != nil {
		return Download{}, err
	}
	var out Download
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE order_downloads d SET downloads = 0,
			expires_at = CASE WHEN d.expires_days > 0 AND o.financial_status IN ('paid', 'partially_refunded') THEN now() + make_interval(days => d.expires_days) ELSE NULL END
			FROM orders o WHERE o.store_id = d.store_id AND o.id = d.order_id AND d.id = $1 AND d.order_id = $2`, downloadID, orderID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.NotFound("download_not_found", "Download not found.")
		}
		list, err := downloadsOf(ctx, tx, orderID)
		if err != nil {
			return err
		}
		for _, d := range list {
			if d.ID == downloadID {
				out = d
			}
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "order.download_reset", ResourceType: "order", ResourceID: orderID.String(),
			Metadata: map[string]any{"download_id": downloadID, "file": out.Name}})
	})
	return out, err
}

// Grant is orders.Downloads: a download for each file of each line's
// product, made with the order.
func (s *Service) Grant(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	tag, err := tx.Exec(ctx, `INSERT INTO order_downloads (store_id, id, order_id, order_line_id, file_id, asset_id, name, max_downloads, expires_days)
		SELECT l.store_id, gen_random_uuid(), l.order_id, l.id, f.id, f.asset_id, f.name, f.max_downloads, f.expires_days
		FROM order_lines l JOIN product_files f ON f.store_id = l.store_id AND f.product_id = l.product_id
		WHERE l.order_id = $1 ORDER BY l.position, f.position
		ON CONFLICT (store_id, order_line_id, file_id) DO NOTHING`, orderID)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	return activate(ctx, tx, orderID)
}

// activate starts the expiry of a paid order's downloads.
func activate(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE order_downloads d SET expires_at = now() + make_interval(days => d.expires_days)
		FROM orders o WHERE o.store_id = d.store_id AND o.id = d.order_id AND d.order_id = $1 AND d.expires_at IS NULL AND d.expires_days > 0
		  AND o.financial_status IN ('paid', 'partially_refunded')`, orderID)
	return err
}

// ---------- rendering ----------

type view struct {
	Lang string
	Data any
}

func (v view) T(key string, args ...any) string {
	pairs := make([]string, 0, len(args))
	for _, a := range args {
		pairs = append(pairs, fmt.Sprint(a))
	}
	return msgs.T(v.Lang, key, pairs...)
}

func renderHTML(name string, v view) template.HTML {
	var b strings.Builder
	if err := tmpl.ExecuteTemplate(&b, name, v); err != nil {
		slog.Default().Error("downloads template", "name", name, "error", err)
		return ""
	}
	return template.HTML(b.String()) //nolint:gosec // html/template output
}
