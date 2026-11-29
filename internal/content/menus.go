package content

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/store/storedb"
)

var ErrMenuNotFound = errs.NotFound("menu_not_found", "Menu not found.")

// LinkTypes a menu item can point at (the link picker's sources). Resource
// links store an id, so they survive handle changes (specs 21 §3).
var LinkTypes = map[string]bool{"home": true, "catalog": true, "collections": true, "search": true, "product": true, "collection": true,
	"page": true, "blog": true, "article": true, "policy": true, "custom_page": true, "url": true}

type MenuItem struct {
	ID    string     `json:"id"`
	Title string     `json:"title"`
	Type  string     `json:"type"`
	Ref   string     `json:"ref,omitempty"` // resource id, custom page name or policy kind
	URL   string     `json:"url,omitempty"` // type url
	Items []MenuItem `json:"items"`
	// Resolved for reading (not stored).
	Href    string `json:"href,omitempty"`
	Missing bool   `json:"missing,omitempty"`
}

type Menu struct {
	ID        uuid.UUID  `json:"id"`
	Handle    string     `json:"handle"`
	Title     string     `json:"title"`
	Items     []MenuItem `json:"items"`
	UpdatedAt time.Time  `json:"updated_at"`
	Version   int        `json:"version"`
}

type MenuInput struct {
	Version int        `json:"version"`
	Handle  string     `json:"handle"`
	Title   string     `json:"title"`
	Items   []MenuItem `json:"items"`
}

func validItems(items []MenuItem, depth int, count *int, field string) ([]MenuItem, error) {
	out := make([]MenuItem, 0, len(items))
	for i, it := range items {
		f := field + "[" + itoa(i) + "]"
		*count++
		if *count > 250 {
			return nil, fieldErr("items", "too_many", "A menu can have at most 250 items.")
		}
		if depth > 3 {
			return nil, fieldErr(f, "too_deep", "Menus can be at most 3 levels deep.")
		}
		it.Title = clean(it.Title, 255)
		if it.Title == "" {
			return nil, fieldErr(f+".title", "required", "Give the menu item a name.")
		}
		if !LinkTypes[it.Type] {
			return nil, fieldErr(f+".type", "invalid", "Choose what the item links to.")
		}
		switch it.Type {
		case "product", "collection", "page", "blog", "article":
			if _, err := uuid.Parse(it.Ref); err != nil {
				return nil, fieldErr(f+".ref", "required", "Choose what the item links to.")
			}
			it.URL = ""
		case "custom_page":
			if !handleRe.MatchString(it.Ref) {
				return nil, fieldErr(f+".ref", "required", "Choose a custom page.")
			}
			it.URL = ""
		case "policy":
			if policyHandles[it.Ref] == "" {
				return nil, fieldErr(f+".ref", "required", "Choose a policy.")
			}
			it.URL = ""
		case "url":
			u := strings.TrimSpace(it.URL)
			pu, err := url.Parse(u)
			if u == "" || err != nil || (!strings.HasPrefix(u, "/") && !strings.HasPrefix(u, "#") && pu.Scheme != "https" && pu.Scheme != "http" &&
				pu.Scheme != "mailto" && pu.Scheme != "tel") || strings.HasPrefix(u, "//") {
				return nil, fieldErr(f+".url", "invalid", "Enter a link like /pages/about or https://….")
			}
			it.URL, it.Ref = u, ""
		default:
			it.Ref, it.URL = "", ""
		}
		if it.ID == "" {
			it.ID = ids.New().String()
		}
		it.Href, it.Missing = "", false
		children, err := validItems(it.Items, depth+1, count, f+".items")
		if err != nil {
			return nil, err
		}
		it.Items = children
		out = append(out, it)
	}
	return out, nil
}

func itoa(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}

func scanMenu(r pgx.Row) (Menu, error) {
	var m Menu
	var raw []byte
	err := r.Scan(&m.ID, &m.Handle, &m.Title, &raw, &m.UpdatedAt, &m.Version)
	if err == nil {
		_ = json.Unmarshal(raw, &m.Items)
	}
	if m.Items == nil {
		m.Items = []MenuItem{}
	}
	return m, err
}

const menuCols = `id, handle, title, items, updated_at, version`

// defaultMenus are what Sooquna gives new stores.
func defaultMenus() map[string]MenuInput {
	return map[string]MenuInput{
		"main-menu": {Handle: "main-menu", Title: "Main menu", Items: []MenuItem{{Title: "Home", Type: "home"}, {Title: "Catalog", Type: "catalog"}}},
		"footer": {Handle: "footer", Title: "Footer menu", Items: []MenuItem{{Title: "Search", Type: "search"},
			{Title: "Refund policy", Type: "policy", Ref: "refund"}, {Title: "Privacy policy", Type: "policy", Ref: "privacy"},
			{Title: "Terms of service", Type: "policy", Ref: "terms"}}},
	}
}

// ensureDefaultMenus creates the main and footer menus once.
func ensureDefaultMenus(ctx context.Context, tx db.TenantTx) error {
	for _, m := range defaultMenus() {
		n := 0
		items, err := validItems(m.Items, 1, &n, "items")
		if err != nil {
			return err
		}
		raw, _ := json.Marshal(items)
		if _, err := tx.Exec(ctx, `INSERT INTO menus (store_id, id, handle, title, items) VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`,
			tx.StoreID(), ids.New(), m.Handle, m.Title, raw); err != nil {
			return err
		}
	}
	return nil
}

// ProvisioningStep gives new stores their default menus and policies.
func (s *Service) ProvisioningStep() store.Step {
	return store.Step{Name: "content", Run: func(ctx context.Context, st storedb.Store, _ store.ProvisionParams) error {
		return s.tdb.WithStore(ctx, st.ID, func(tx db.TenantTx) error {
			if err := ensureDefaultMenus(ctx, tx); err != nil {
				return err
			}
			return s.ensurePolicies(ctx, tx, st.Name, st.PrimaryLocale)
		})
	}}
}

func (s *Service) Menus(ctx context.Context) ([]Menu, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return nil, err
	}
	out := []Menu{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM menus`).Scan(&n); err != nil {
			return err
		}
		if n == 0 { // stores created before menus existed
			if err := ensureDefaultMenus(ctx, tx); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `SELECT `+menuCols+` FROM menus ORDER BY handle = 'main-menu' DESC, handle = 'footer' DESC, title`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Menu, error) { return scanMenu(r) })
		if err != nil {
			return err
		}
		return ResolveMenus(ctx, tx, out)
	})
	return out, err
}

func (s *Service) Menu(ctx context.Context, id uuid.UUID) (Menu, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Menu{}, err
	}
	var m Menu
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		m, err = scanMenu(tx.QueryRow(ctx, `SELECT `+menuCols+` FROM menus WHERE id = $1`, id))
		if noRows(err) {
			return ErrMenuNotFound
		}
		if err != nil {
			return err
		}
		list := []Menu{m}
		err = ResolveMenus(ctx, tx, list)
		m = list[0]
		return err
	})
	return m, err
}

func (s *Service) SaveMenu(ctx context.Context, id *uuid.UUID, in MenuInput) (Menu, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Menu{}, err
	}
	in.Title = clean(in.Title, 255)
	if in.Title == "" {
		return Menu{}, fieldErr("title", "required", "Give the menu a name.")
	}
	n := 0
	items, err := validItems(in.Items, 1, &n, "items")
	if err != nil {
		return Menu{}, err
	}
	raw, _ := json.Marshal(items)
	var m Menu
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		h, err := normHandle(in.Handle, in.Title, "menu")
		if err != nil {
			return err
		}
		if id == nil {
			if h, err = uniqueHandle(ctx, tx, "menus", "", nil, h, uuid.Nil); err != nil {
				return err
			}
			m, err = scanMenu(tx.QueryRow(ctx, `INSERT INTO menus (store_id, id, handle, title, items) VALUES ($1, $2, $3, $4, $5) RETURNING `+menuCols,
				tx.StoreID(), ids.New(), h, in.Title, raw))
		} else {
			var cur Menu
			if cur, err = scanMenu(tx.QueryRow(ctx, `SELECT `+menuCols+` FROM menus WHERE id = $1 FOR UPDATE`, *id)); err != nil {
				if noRows(err) {
					return ErrMenuNotFound
				}
				return err
			}
			if cur.Version != in.Version {
				return ErrVersionConflict
			}
			// Themes refer to main-menu and footer by handle: those keep it.
			if cur.Handle == "main-menu" || cur.Handle == "footer" {
				h = cur.Handle
			} else if h, err = uniqueHandle(ctx, tx, "menus", "", nil, h, *id); err != nil {
				return err
			}
			m, err = scanMenu(tx.QueryRow(ctx, `UPDATE menus SET handle = $2, title = $3, items = $4, version = version + 1 WHERE id = $1 RETURNING `+menuCols,
				*id, h, in.Title, raw))
		}
		if err != nil {
			return err
		}
		list := []Menu{m}
		if err := ResolveMenus(ctx, tx, list); err != nil {
			return err
		}
		m = list[0]
		action := map[bool]string{true: "menu.created", false: "menu.updated"}[id == nil]
		if err := audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "menu", ResourceID: m.ID.String(), Metadata: map[string]any{"handle": m.Handle}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, action, "menu", m.ID)
	})
	return m, err
}

func (s *Service) DeleteMenu(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		var handle string
		if err := tx.QueryRow(ctx, `SELECT handle FROM menus WHERE id = $1`, id).Scan(&handle); err != nil {
			if noRows(err) {
				return ErrMenuNotFound
			}
			return err
		}
		if handle == "main-menu" || handle == "footer" {
			return errs.Conflict("default_menu", "The main menu and footer menu can't be deleted.")
		}
		if _, err := tx.Exec(ctx, `DELETE FROM menus WHERE id = $1`, id); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "menu.deleted", ResourceType: "menu", ResourceID: id.String(), Metadata: map[string]any{"handle": handle}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "menu.deleted", "menu", id)
	})
}

// ResolveMenus fills each item's href from its target's current handle and
// flags deleted targets (one query per resource type for all menus).
func ResolveMenus(ctx context.Context, tx db.TenantTx, menus []Menu) error {
	want := map[string][]uuid.UUID{}
	var walk func(items []MenuItem)
	walk = func(items []MenuItem) {
		for _, it := range items {
			if id, err := uuid.Parse(it.Ref); err == nil {
				want[it.Type] = append(want[it.Type], id)
			}
			walk(it.Items)
		}
	}
	for _, m := range menus {
		walk(m.Items)
	}
	urls := map[uuid.UUID]string{}
	queries := map[string]string{
		"product":    `SELECT id, '/products/' || handle FROM products WHERE id = ANY($1) AND deleted_at IS NULL`,
		"collection": `SELECT id, '/collections/' || handle FROM collections WHERE id = ANY($1)`,
		"page":       `SELECT id, '/pages/' || handle FROM pages WHERE id = ANY($1) AND deleted_at IS NULL`,
		"blog":       `SELECT id, '/blogs/' || handle FROM blogs WHERE id = ANY($1)`,
		"article": `SELECT a.id, '/blogs/' || b.handle || '/' || a.handle FROM articles a JOIN blogs b ON b.store_id = a.store_id AND b.id = a.blog_id
			WHERE a.id = ANY($1)`,
	}
	for typ, list := range want {
		q, ok := queries[typ]
		if !ok {
			continue
		}
		rows, err := tx.Query(ctx, q, list)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id uuid.UUID
			var u string
			if err := rows.Scan(&id, &u); err != nil {
				rows.Close()
				return err
			}
			urls[id] = u
		}
		rows.Close()
	}
	var resolve func(items []MenuItem) []MenuItem
	resolve = func(items []MenuItem) []MenuItem {
		out := make([]MenuItem, len(items))
		for i, it := range items {
			switch it.Type {
			case "home":
				it.Href = "/"
			case "catalog":
				it.Href = "/collections/all"
			case "collections":
				it.Href = "/collections"
			case "search":
				it.Href = "/search"
			case "policy":
				it.Href = "/policies/" + policyHandles[it.Ref]
			case "custom_page":
				it.Href = "/custom/" + it.Ref
			case "url":
				it.Href = it.URL
			default:
				id, _ := uuid.Parse(it.Ref)
				if u, ok := urls[id]; ok {
					it.Href = u
				} else {
					it.Href, it.Missing = "#", true
				}
			}
			if it.Items == nil {
				it.Items = []MenuItem{}
			}
			it.Items = resolve(it.Items)
			out[i] = it
		}
		return out
	}
	for i := range menus {
		menus[i].Items = resolve(menus[i].Items)
	}
	return nil
}

// StorefrontMenus loads every menu, resolved (the renderer's linklists).
func StorefrontMenus(ctx context.Context, tx db.TenantTx) ([]Menu, error) {
	rows, err := tx.Query(ctx, `SELECT `+menuCols+` FROM menus`)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Menu, error) { return scanMenu(r) })
	if err != nil {
		return nil, err
	}
	return list, ResolveMenus(ctx, tx, list)
}

// ValidateMenuItems checks a menu's items as SaveMenu does (launch events
// swap menus, specs-v2/57).
func ValidateMenuItems(items []MenuItem) ([]MenuItem, error) {
	n := 0
	return validItems(items, 1, &n, "items")
}
