package catalog

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog/catalogdb"
	"github.com/sooquna/sooquna/internal/platform/csvx"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/storage"
	"github.com/sooquna/sooquna/internal/shell"
	"github.com/sooquna/sooquna/internal/shell/shelldb"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Product CSV import/export in Sooquna's product CSV layout (specs 08 §6):
// merchants migrating from Sooquna upload their export unchanged, and our
// export opens in Sooquna too. Rows sharing a Handle form one product: the
// first carries product fields, the rest add variants and images.

const (
	maxImportRows = 100_000
	previewRows   = 10
)

// Fields we understand, keyed by normalized header (aliases included).
var csvFields = map[string]string{
	"handle": "handle", "title": "title", "body (html)": "body_html", "body html": "body_html", "description": "body_html",
	"vendor": "vendor", "product category": "category", "type": "product_type", "product type": "product_type",
	"tags": "tags", "published": "published", "status": "status", "gift card": "gift_card",
	"seo title": "seo_title", "seo description": "seo_description",
	"option1 name": "option1_name", "option1 value": "option1_value", "option2 name": "option2_name",
	"option2 value": "option2_value", "option3 name": "option3_name", "option3 value": "option3_value",
	"variant sku": "sku", "variant grams": "grams", "variant inventory policy": "inventory_policy",
	"variant price": "price", "variant compare at price": "compare_at_price", "variant requires shipping": "requires_shipping",
	"variant taxable": "taxable", "variant barcode": "barcode", "variant weight unit": "weight_unit",
	"variant tax code": "tax_code", "cost per item": "cost", "image src": "image_src", "image position": "image_position",
	"image alt text": "image_alt", "variant image": "variant_image",
	"variant inventory qty": "inventory_qty", // imported by module 09
}

var exportHeader = []string{"Handle", "Title", "Body (HTML)", "Vendor", "Product Category", "Type", "Tags", "Published",
	"Option1 Name", "Option1 Value", "Option2 Name", "Option2 Value", "Option3 Name", "Option3 Value",
	"Variant SKU", "Variant Grams", "Variant Inventory Policy", "Variant Price", "Variant Compare At Price",
	"Variant Requires Shipping", "Variant Taxable", "Variant Barcode", "Image Src", "Image Position", "Image Alt Text",
	"Gift Card", "SEO Title", "SEO Description", "Variant Image", "Variant Weight Unit", "Variant Tax Code", "Cost per item", "Status"}

func normHeader(h string) string { return csvx.NormHeader(h) }

func newCSVReader(r io.Reader) (*csv.Reader, error) {
	cr, err := csvx.NewReader(r)
	if errors.Is(err, csvx.ErrEncoding) {
		return nil, errs.Invalid("invalid_encoding", "Save the file as CSV UTF-8.")
	}
	return cr, err
}

// ---------- preview ----------

type ColumnMapping struct {
	Header string `json:"header"`
	Field  string `json:"field"` // "" = ignored
}

type ImportPreview struct {
	AssetID  uuid.UUID       `json:"asset_id"`
	Format   string          `json:"format"`
	Columns  []ColumnMapping `json:"columns"`
	Rows     [][]string      `json:"rows"`
	Total    int             `json:"total_rows"`
	Products int             `json:"products"`
	Problems []string        `json:"problems"`
}

func (s *Service) openUpload(ctx context.Context, assetID uuid.UUID) (io.ReadCloser, error) {
	var rc io.ReadCloser
	err := s.inStore(ctx, func(tx db.TenantTx, _ *catalogdb.Queries) error {
		r, a, err := s.media.Open(ctx, tx, assetID)
		if err != nil {
			return err
		}
		if !strings.Contains(a.ContentType, "csv") && !strings.HasSuffix(strings.ToLower(a.Filename), ".csv") && a.ContentType != "text/plain" {
			_ = r.Close()
			return errs.Invalid("not_csv", "Upload a .csv file.")
		}
		rc = r
		return nil
	})
	return rc, err
}

func (s *Service) PreviewImport(ctx context.Context, assetID uuid.UUID) (ImportPreview, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return ImportPreview{}, err
	}
	rc, err := s.openUpload(ctx, assetID)
	if err != nil {
		return ImportPreview{}, err
	}
	defer rc.Close()
	cr, err := newCSVReader(rc)
	if err != nil {
		return ImportPreview{}, err
	}
	header, err := cr.Read()
	if err != nil {
		return ImportPreview{}, errs.Invalid("empty_file", "The file is empty or not a CSV.")
	}
	out := ImportPreview{AssetID: assetID, Format: "sooquna", Rows: [][]string{}, Problems: []string{}}
	hasHandle, hasTitle := false, false
	for _, h := range header {
		f := csvFields[normHeader(h)]
		out.Columns = append(out.Columns, ColumnMapping{Header: h, Field: f})
		hasHandle = hasHandle || f == "handle"
		hasTitle = hasTitle || f == "title"
	}
	if !hasHandle && !hasTitle {
		out.Problems = append(out.Problems, "The file needs a Handle or Title column.")
	}
	handles := map[string]bool{}
	hIdx, tIdx := slices.IndexFunc(out.Columns, func(c ColumnMapping) bool { return c.Field == "handle" }),
		slices.IndexFunc(out.Columns, func(c ColumnMapping) bool { return c.Field == "title" })
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			out.Problems = append(out.Problems, fmt.Sprintf("Row %d: %v", out.Total+2, err))
			break
		}
		out.Total++
		if out.Total > maxImportRows {
			out.Problems = append(out.Problems, fmt.Sprintf("Files can have at most %d rows.", maxImportRows))
			break
		}
		if len(out.Rows) < previewRows {
			out.Rows = append(out.Rows, rec)
		}
		key := cell(rec, hIdx)
		if key == "" {
			key = cell(rec, tIdx)
		}
		if key != "" {
			handles[strings.ToLower(key)] = true
		}
	}
	out.Products = len(handles)
	return out, nil
}

func cell(rec []string, i int) string {
	if i < 0 || i >= len(rec) {
		return ""
	}
	return strings.TrimSpace(rec[i])
}

// ---------- import ----------

type ImportInput struct {
	AssetID        uuid.UUID `json:"asset_id"`
	UpdateExisting bool      `json:"update_existing"` // match by handle
	Publish        *bool     `json:"publish"`         // override the Published column
}

type ImportArgs struct {
	jobs.Store
	JobID     uuid.UUID       `json:"job_id"`
	Input     ImportInput     `json:"input"`
	Actor     audit.Actor     `json:"actor"`
	Effective authz.Effective `json:"effective"` // the initiator's permissions, enforced row by row
}

func (ImportArgs) Kind() string { return "catalog.import" }
func (ImportArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 1} // an import is not safely repeatable mid-way; the merchant re-runs it
}

func (s *Service) StartImport(ctx context.Context, in ImportInput) (uuid.UUID, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return uuid.Nil, err
	}
	p, err := s.PreviewImport(ctx, in.AssetID)
	if err != nil {
		return uuid.Nil, err
	}
	if len(p.Problems) > 0 {
		return uuid.Nil, errs.Invalid("invalid_file", strings.Join(p.Problems, " "))
	}
	e, _ := authz.FromContext(ctx)
	var jobID uuid.UUID
	err = s.inStore(ctx, func(tx db.TenantTx, _ *catalogdb.Queries) error {
		var err error
		if jobID, err = shell.StartJob(ctx, tx, "products.import", p.Products, in); err != nil {
			return err
		}
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, ImportArgs{Store: jobs.Store{ID: tx.StoreID()}, JobID: jobID, Input: in,
			Actor: audit.ActorFrom(ctx), Effective: e}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "product.import_started", ResourceType: "bulk_job", ResourceID: jobID.String(),
			Metadata: map[string]any{"asset_id": in.AssetID.String(), "products": p.Products, "rows": p.Total}})
	})
	return jobID, err
}

type rowError struct {
	Row     int    `json:"row"`
	Handle  string `json:"handle"`
	Message string `json:"message"`
}

type ImportResult struct {
	Created    int        `json:"created"`
	Updated    int        `json:"updated"`
	Skipped    int        `json:"skipped"`
	Failed     int        `json:"failed"`
	Images     int        `json:"images_queued"`
	Errors     []rowError `json:"errors"` // first 50
	ErrorsFile string     `json:"errors_file,omitempty"`
	Notes      []string   `json:"notes,omitempty"`
}

type csvProduct struct {
	handle   string
	firstRow int
	rows     [][]string
	rowNums  []int
}

// ImportWorker runs product CSV imports.
type ImportWorker struct {
	river.WorkerDefaults[ImportArgs]
	Catalog *Service
	Runner  shell.Runner
	Stores  *tenancy.Resolver
}

func (w *ImportWorker) Timeout(*river.Job[ImportArgs]) time.Duration { return time.Hour }

func (w *ImportWorker) Work(ctx context.Context, job *river.Job[ImportArgs]) error {
	s, a := w.Catalog, job.Args
	sc, err := w.Stores.ByID(ctx, a.ID)
	if err != nil {
		return err
	}
	ctx = tenancy.NewContext(audit.WithActor(authz.WithEffective(ctx, a.Effective), a.Actor), sc)
	if err := w.Runner.Begin(ctx, a.ID, a.JobID); err != nil {
		if errors.Is(err, shell.ErrCancelled) {
			return nil
		}
		return err
	}
	res, err := s.runImport(ctx, a, func(done int) error { return w.Runner.Progress(ctx, a.ID, a.JobID, done) })
	if errors.Is(err, shell.ErrCancelled) {
		return nil
	}
	return w.Runner.Finish(ctx, a.ID, a.JobID, res, err)
}

func (s *Service) runImport(ctx context.Context, a ImportArgs, progress func(int) error) (ImportResult, error) {
	res := ImportResult{Errors: []rowError{}}
	rc, err := s.openUpload(ctx, a.Input.AssetID)
	if err != nil {
		return res, err
	}
	defer rc.Close()
	cr, err := newCSVReader(rc)
	if err != nil {
		return res, err
	}
	header, err := cr.Read()
	if err != nil {
		return res, err
	}
	col := map[string]int{}
	for i, h := range header {
		if f := csvFields[normHeader(h)]; f != "" {
			if _, dup := col[f]; !dup {
				col[f] = i
			}
		}
	}
	get := func(rec []string, f string) string {
		i, ok := col[f]
		if !ok {
			return ""
		}
		return cell(rec, i)
	}
	// Group rows by handle, keeping file order.
	var order []*csvProduct
	byHandle := map[string]*csvProduct{}
	rowNum := 1
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		rowNum++
		if err != nil {
			return res, fmt.Errorf("row %d: %w", rowNum, err)
		}
		h := strings.ToLower(get(rec, "handle"))
		if h == "" {
			h = strings.ToLower(get(rec, "title")) // files without handles: one product per title
		}
		if h == "" {
			continue
		}
		p, ok := byHandle[h]
		if !ok {
			p = &csvProduct{handle: h, firstRow: rowNum}
			byHandle[h] = p
			order = append(order, p)
		}
		p.rows, p.rowNums = append(p.rows, rec), append(p.rowNums, rowNum)
	}
	_, hasQty := col["inventory_qty"]
	if hasQty && s.inventoryHooks() == nil {
		res.Notes = append(res.Notes, "Inventory quantities were not imported (inventory tracking is unavailable).")
	}
	var allErrors []rowError
	fail := func(p *csvProduct, msg string) {
		res.Failed++
		allErrors = append(allErrors, rowError{Row: p.firstRow, Handle: p.handle, Message: msg})
	}
	for i, p := range order {
		in, images, err := s.productFromCSV(ctx, p, get, a.Input.Publish)
		if err != nil {
			fail(p, err.Error())
		} else {
			pid, created, updated, n, err := s.upsertImported(ctx, in, images, a.Input.UpdateExisting)
			switch {
			case err != nil:
				fail(p, errMessage(err))
			case created:
				res.Created++
			case updated:
				res.Updated++
			default:
				res.Skipped++
				allErrors = append(allErrors, rowError{Row: p.firstRow, Handle: p.handle, Message: "A product with this handle already exists (skipped)."})
			}
			res.Images += n
			if hasQty && (created || updated) {
				if err := s.importStock(ctx, pid, p, get); err != nil {
					fail(p, "Product saved, but its stock couldn't be set: "+errMessage(err))
				}
			}
		}
		if (i+1)%25 == 0 || i == len(order)-1 {
			if err := progress(i + 1); err != nil {
				return res, err
			}
		}
	}
	if len(allErrors) > 0 {
		res.Errors = allErrors[:min(len(allErrors), 50)]
		key := fmt.Sprintf("imports/%s/%s-errors.csv", current(ctx).ID, a.JobID)
		if err := s.writeErrorsFile(ctx, key, allErrors); err != nil {
			s.log.WarnContext(ctx, "import errors file failed", "error", err)
		} else {
			res.ErrorsFile = key
		}
	}
	return res, nil
}

// importStock sets each imported variant's available quantity at the first
// location ("Variant Inventory Qty"), matching variants by option values.
func (s *Service) importStock(ctx context.Context, productID uuid.UUID, p *csvProduct, get func([]string, string) string) error {
	h := s.inventoryHooks()
	if h == nil {
		return nil
	}
	names := []string{get(p.rows[0], "option1_name"), get(p.rows[0], "option2_name"), get(p.rows[0], "option3_name")}
	noOptions := names[0] == "" || (strings.EqualFold(names[0], "Title") && strings.EqualFold(get(p.rows[0], "option1_value"), "Default Title"))
	qty := map[string]int{}
	for _, rec := range p.rows {
		raw := get(rec, "inventory_qty")
		if raw == "" {
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			continue
		}
		key := ""
		if !noOptions {
			key = strings.ToLower(strings.Join([]string{get(rec, "option1_value"), get(rec, "option2_value"), get(rec, "option3_value")}, "\x00"))
		}
		qty[key] = n
	}
	if len(qty) == 0 {
		return nil
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
		vs, err := q.ProductVariants(ctx, productID)
		if err != nil {
			return err
		}
		for _, v := range vs {
			key := ""
			if !noOptions {
				parts := []string{"", "", ""}
				for i, o := range []*string{v.Option1, v.Option2, v.Option3} {
					if o != nil {
						parts[i] = *o
					}
				}
				key = strings.ToLower(strings.Join(parts, "\x00"))
			}
			if n, ok := qty[key]; ok {
				if err := h.SetInitialStock(ctx, tx, v.ID, n); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func errMessage(err error) string {
	var e *errs.Error
	if errors.As(err, &e) {
		msg := e.Message
		for _, f := range e.Fields {
			if f.Message != "" && f.Message != msg {
				msg += " (" + f.Field + ": " + f.Message + ")"
			} else if f.Field != "" {
				msg += " (" + f.Field + ")"
			}
		}
		return msg
	}
	return "Unexpected error."
}

func parseBool(s string, def bool) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "yes", "1", "y":
		return true
	case "false", "no", "0", "n":
		return false
	}
	return def
}

type importImage struct {
	src, alt string
	pos      int
}

func (s *Service) productFromCSV(ctx context.Context, p *csvProduct, get func([]string, string) string, publish *bool) (ProductInput, []importImage, error) {
	first := p.rows[0]
	in := ProductInput{Handle: p.handle, Title: get(first, "title"), BodyHTML: get(first, "body_html"), Vendor: get(first, "vendor"),
		ProductType: get(first, "product_type"), SEOTitle: get(first, "seo_title"), SEODescription: get(first, "seo_description"),
		GiftCard: parseBool(get(first, "gift_card"), false)}
	if in.Title == "" {
		in.Title = p.handle
	}
	if !handleRe.MatchString(in.Handle) {
		in.Handle = "" // derive from the title
	}
	for _, t := range strings.Split(get(first, "tags"), ",") {
		if t = strings.TrimSpace(t); t != "" {
			in.Tags = append(in.Tags, t)
		}
	}
	in.Status = strings.ToLower(get(first, "status"))
	if in.Status == "" {
		in.Status = "active"
	}
	pub := parseBool(get(first, "published"), true)
	if publish != nil {
		pub = *publish
	}
	in.Published = &pub
	if cat := get(first, "category"); cat != "" {
		if id, ok := s.categoryByName(ctx, cat); ok {
			in.CategoryID = &id
		}
	}
	// Options (Sooquna's "Title / Default Title" means no options).
	names := []string{get(first, "option1_name"), get(first, "option2_name"), get(first, "option3_name")}
	if strings.EqualFold(names[0], "Title") && strings.EqualFold(get(first, "option1_value"), "Default Title") {
		names = []string{"", "", ""}
	}
	nOpts := 0
	for nOpts < 3 && names[nOpts] != "" {
		nOpts++
	}
	values := make([][]string, nOpts)
	var images []importImage
	seenImg := map[string]bool{}
	for _, rec := range p.rows {
		if src := get(rec, "image_src"); src != "" && !seenImg[src] {
			pos, _ := strconv.Atoi(get(rec, "image_position"))
			images = append(images, importImage{src: src, alt: get(rec, "image_alt"), pos: pos})
			seenImg[src] = true
		}
		if src := get(rec, "variant_image"); src != "" && !seenImg[src] {
			images = append(images, importImage{src: src, pos: 1 << 20})
			seenImg[src] = true
		}
		hasVariant := get(rec, "price") != "" || get(rec, "sku") != "" || get(rec, "option1_value") != ""
		if !hasVariant {
			continue
		}
		v := VariantInput{SKU: get(rec, "sku"), Barcode: get(rec, "barcode"), Price: get(rec, "price"),
			TaxCode: get(rec, "tax_code"), InventoryPolicy: strings.ToLower(get(rec, "inventory_policy")), WeightUnit: get(rec, "weight_unit")}
		if v.Price == "" {
			v.Price = "0"
		}
		for _, f := range []struct {
			name string
			dst  **string
		}{{"compare_at_price", &v.CompareAtPrice}, {"cost", &v.Cost}} {
			if x := get(rec, f.name); x != "" {
				*f.dst = &x
			}
		}
		t, r := parseBool(get(rec, "taxable"), true), parseBool(get(rec, "requires_shipping"), !in.GiftCard)
		v.Taxable, v.RequiresShipping = &t, &r
		if g, err := strconv.ParseFloat(get(rec, "grams"), 64); err == nil && g > 0 {
			unit := cmpOr(v.WeightUnit, "kg")
			if _, ok := unitGrams[unit]; !ok {
				unit = "kg"
			}
			v.Weight, v.WeightUnit = g/unitGrams[unit], unit
		}
		if v.InventoryPolicy != "continue" {
			v.InventoryPolicy = "deny"
		}
		for k := 0; k < nOpts; k++ {
			val := get(rec, fmt.Sprintf("option%d_value", k+1))
			if val == "" {
				return in, nil, fmt.Errorf("variant without a value for option %q", names[k])
			}
			v.Options = append(v.Options, val)
			if !slices.Contains(values[k], val) {
				values[k] = append(values[k], val)
			}
		}
		in.Variants = append(in.Variants, v)
	}
	for k := 0; k < nOpts; k++ {
		o := OptionInput{Name: names[k]}
		for _, val := range values[k] {
			o.Values = append(o.Values, OptionValueInput{Value: val})
		}
		in.Options = append(in.Options, o)
	}
	slices.SortStableFunc(images, func(a, b importImage) int { return a.pos - b.pos })
	return in, images, nil
}

func (s *Service) categoryByName(ctx context.Context, name string) (string, bool) {
	var id string
	err := s.inStore(ctx, func(tx db.TenantTx, _ *catalogdb.Queries) error {
		return tx.QueryRow(ctx, `SELECT id FROM taxonomy_categories WHERE lower(full_name_en) = lower($1) OR id = $1 LIMIT 1`, categoryID(name)).Scan(&id)
	})
	return id, err == nil
}

// upsertImported creates or updates one product (its own transaction).
func (s *Service) upsertImported(ctx context.Context, in ProductInput, images []importImage, update bool) (pid uuid.UUID, created, updated bool, imagesQueued int, err error) {
	var existing *catalogdb.Product
	if in.Handle != "" {
		err := s.inStore(ctx, func(_ db.TenantTx, q *catalogdb.Queries) error {
			p, err := q.GetProductByHandle(ctx, in.Handle)
			if err == nil {
				existing = &p
			}
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		})
		if err != nil {
			return uuid.Nil, false, false, 0, err
		}
	}
	switch {
	case existing == nil:
		p, err := s.Create(ctx, in)
		if err != nil {
			return uuid.Nil, false, false, 0, err
		}
		pid, created = p.ID, true
	case !update:
		return uuid.Nil, false, false, 0, nil
	default:
		cur, err := s.Get(ctx, existing.ID)
		if err != nil {
			return uuid.Nil, false, false, 0, err
		}
		// Keep variant ids (and inventory) by matching option values.
		byTitle := map[string]uuid.UUID{}
		for _, v := range cur.Variants {
			byTitle[strings.ToLower(strings.Join(v.Options, "\x00"))] = v.ID
		}
		for i := range in.Variants {
			if id, ok := byTitle[strings.ToLower(strings.Join(in.Variants[i].Options, "\x00"))]; ok {
				id := id
				in.Variants[i].ID = &id
			}
		}
		in.Version = cur.Version
		if _, err := s.Update(ctx, existing.ID, in); err != nil {
			return uuid.Nil, false, false, 0, err
		}
		pid, updated = existing.ID, true
		if len(cur.Media) > 0 {
			images = nil // don't duplicate images on re-import
		}
	}
	for _, img := range images {
		if imagesQueued >= MaxMediaPerProduct {
			break
		}
		err := s.inStore(ctx, func(tx db.TenantTx, q *catalogdb.Queries) error {
			a, err := s.media.ImportURLTx(ctx, tx, img.src, "product_media")
			if err != nil {
				return err
			}
			_, err = q.InsertProductMedia(ctx, catalogdb.InsertProductMediaParams{StoreID: tx.StoreID(), ID: ids.New(), ProductID: pid,
				AssetID: &a.ID, Kind: catalogdb.ProductMediaKindImage, Alt: clean(img.alt, 512)})
			if err != nil {
				return err
			}
			return s.afterMediaChange(ctx, tx, q, pid, "product.media_added", uuid.Nil)
		})
		if err == nil {
			imagesQueued++
		}
	}
	return pid, created, updated, imagesQueued, nil
}

func (s *Service) writeErrorsFile(ctx context.Context, key string, rows []rowError) error {
	var buf bytes.Buffer
	buf.WriteString("\ufeff")
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"Row", "Handle", "Error"})
	for _, r := range rows {
		_ = w.Write([]string{strconv.Itoa(r.Row), r.Handle, r.Message})
	}
	w.Flush()
	return s.media.Storage().Put(ctx, false, key, bytes.NewReader(buf.Bytes()), int64(buf.Len()),
		storage.PutOptions{ContentType: "text/csv; charset=utf-8"})
}

// ---------- export ----------

type ExportInput struct {
	IDs    []uuid.UUID `json:"ids,omitempty"`
	Filter *BulkFilter `json:"filter,omitempty"` // nil and no ids: all products
	Excel  bool        `json:"excel"`            // UTF-8 BOM so Excel shows Arabic correctly
}

type ExportArgs struct {
	jobs.Store
	JobID     uuid.UUID       `json:"job_id"`
	Input     ExportInput     `json:"input"`
	Actor     audit.Actor     `json:"actor"`
	Effective authz.Effective `json:"effective"`
}

func (ExportArgs) Kind() string { return "catalog.export" }

func (s *Service) StartExport(ctx context.Context, in ExportInput) (uuid.UUID, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return uuid.Nil, err
	}
	e, _ := authz.FromContext(ctx)
	var jobID uuid.UUID
	err := s.inStore(ctx, func(tx db.TenantTx, _ *catalogdb.Queries) error {
		total := len(in.IDs)
		if total == 0 {
			where, args := filterSQL(in.Filter.toFilter())
			if err := tx.QueryRow(ctx, "SELECT count(*) FROM products p WHERE "+where, args...).Scan(&total); err != nil {
				return err
			}
		}
		var err error
		if jobID, err = shell.StartJob(ctx, tx, "products.export", total, in); err != nil {
			return err
		}
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, ExportArgs{Store: jobs.Store{ID: tx.StoreID()}, JobID: jobID, Input: in,
			Actor: audit.ActorFrom(ctx), Effective: e}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "product.export_started", ResourceType: "bulk_job", ResourceID: jobID.String(),
			Metadata: map[string]any{"products": total}})
	})
	return jobID, err
}

type ExportWorker struct {
	river.WorkerDefaults[ExportArgs]
	Catalog *Service
	Runner  shell.Runner
	Stores  *tenancy.Resolver
}

func (w *ExportWorker) Timeout(*river.Job[ExportArgs]) time.Duration { return 30 * time.Minute }

func (w *ExportWorker) Work(ctx context.Context, job *river.Job[ExportArgs]) error {
	s, a := w.Catalog, job.Args
	sc, err := w.Stores.ByID(ctx, a.ID)
	if err != nil {
		return err
	}
	ctx = tenancy.NewContext(audit.WithActor(authz.WithEffective(ctx, a.Effective), a.Actor), sc)
	if err := w.Runner.Begin(ctx, a.ID, a.JobID); err != nil {
		if errors.Is(err, shell.ErrCancelled) {
			return nil
		}
		return err
	}
	res, err := s.runExport(ctx, a, func(done int) error { return w.Runner.Progress(ctx, a.ID, a.JobID, done) })
	if errors.Is(err, shell.ErrCancelled) {
		return nil
	}
	return w.Runner.Finish(ctx, a.ID, a.JobID, res, err)
}

type ExportResult struct {
	Products int    `json:"products"`
	Rows     int    `json:"rows"`
	File     string `json:"file"`
}

func (s *Service) runExport(ctx context.Context, a ExportArgs, progress func(int) error) (ExportResult, error) {
	ids := a.Input.IDs
	if len(ids) == 0 {
		var err error
		if ids, err = s.matchingIDs(ctx, a.ID, a.Input.Filter.toFilter()); err != nil {
			return ExportResult{}, err
		}
	}
	var buf bytes.Buffer
	if a.Input.Excel {
		buf.WriteString("\ufeff")
	}
	w := csv.NewWriter(&buf)
	_ = w.Write(exportHeader)
	res := ExportResult{}
	cost := canSeeCost(ctx)
	for i, id := range ids {
		p, err := s.Get(ctx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return res, err
		}
		category := ""
		if p.CategoryID != nil {
			if c, err := s.Category(ctx, *p.CategoryID, "en"); err == nil {
				category = c.FullName
			}
		}
		rows := exportRows(p, category, cost)
		for _, r := range rows {
			_ = w.Write(r)
		}
		res.Products++
		res.Rows += len(rows)
		if (i+1)%50 == 0 {
			if err := progress(i + 1); err != nil {
				return res, err
			}
		}
	}
	w.Flush()
	res.File = fmt.Sprintf("exports/%s/products-%s.csv", a.ID, a.JobID)
	if err := s.media.Storage().Put(ctx, false, res.File, bytes.NewReader(buf.Bytes()), int64(buf.Len()),
		storage.PutOptions{ContentType: "text/csv; charset=utf-8"}); err != nil {
		return res, err
	}
	return res, progress(len(ids))
}

func boolStr(b bool) string {
	if b {
		return "TRUE"
	}
	return "FALSE"
}

// exportRows renders one product in Sooquna's layout: product fields on the
// first row, one row per variant, extra rows for remaining images.
func exportRows(p Product, category string, cost bool) [][]string {
	var rows [][]string
	optNames := []string{"", "", ""}
	for i, o := range p.Options {
		optNames[i] = o.Name
	}
	if len(p.Options) == 0 {
		optNames[0] = "Title"
	}
	images := []MediaView{}
	for _, m := range p.Media {
		if m.Kind == "image" && m.URL != "" {
			images = append(images, m)
		}
	}
	n := max(len(p.Variants), len(images))
	for i := 0; i < n; i++ {
		r := make([]string, len(exportHeader))
		set := func(h, v string) { r[slices.Index(exportHeader, h)] = v }
		set("Handle", p.Handle)
		if i == 0 {
			set("Title", p.Title)
			set("Body (HTML)", p.BodyHTML)
			set("Vendor", p.Vendor)
			set("Product Category", category)
			set("Type", p.ProductType)
			set("Tags", strings.Join(p.Tags, ", "))
			set("Published", boolStr(p.Published))
			set("Gift Card", boolStr(p.GiftCard))
			set("SEO Title", p.SEOTitle)
			set("SEO Description", p.SEODescription)
			set("Status", p.Status)
			for k := 0; k < 3; k++ {
				set(fmt.Sprintf("Option%d Name", k+1), optNames[k])
			}
		}
		if i < len(p.Variants) {
			v := p.Variants[i]
			if len(p.Options) == 0 {
				set("Option1 Value", "Default Title")
			}
			for k, val := range v.Options {
				set(fmt.Sprintf("Option%d Value", k+1), val)
			}
			set("Variant SKU", v.SKU)
			set("Variant Grams", strconv.Itoa(int(v.WeightGrams)))
			set("Variant Inventory Policy", v.InventoryPolicy)
			set("Variant Price", v.Price)
			if v.CompareAtPrice != nil {
				set("Variant Compare At Price", *v.CompareAtPrice)
			}
			set("Variant Requires Shipping", boolStr(v.RequiresShipping))
			set("Variant Taxable", boolStr(v.Taxable))
			set("Variant Barcode", v.Barcode)
			set("Variant Weight Unit", v.WeightUnit)
			set("Variant Tax Code", v.TaxCode)
			if cost && v.Cost != nil {
				set("Cost per item", *v.Cost)
			}
			if v.ImageMediaID != nil {
				for _, m := range p.Media {
					if m.ID == *v.ImageMediaID {
						set("Variant Image", m.URL)
					}
				}
			}
		}
		if i < len(images) {
			set("Image Src", images[i].URL)
			set("Image Position", strconv.Itoa(i+1))
			set("Image Alt Text", images[i].Alt)
		}
		rows = append(rows, r)
	}
	return rows
}

// FileURL returns a short-lived download link for an import/export job's file.
func (s *Service) FileURL(ctx context.Context, jobID uuid.UUID, which string) (string, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return "", err
	}
	var key string
	err := s.inStore(ctx, func(tx db.TenantTx, _ *catalogdb.Queries) error {
		j, err := shelldb.New(tx).GetBulkJob(ctx, jobID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("job_not_found", "Job not found.")
		}
		if err != nil {
			return err
		}
		var r map[string]any
		_ = json.Unmarshal(j.Result, &r)
		key, _ = r[which].(string)
		return nil
	})
	if err != nil {
		return "", err
	}
	if key == "" || !strings.HasPrefix(key, "imports/"+current(ctx).ID.String()+"/") && !strings.HasPrefix(key, "exports/"+current(ctx).ID.String()+"/") {
		return "", errs.NotFound("file_not_found", "This job has no file.")
	}
	name := "products.csv"
	if which == "errors_file" {
		name = "import-errors.csv"
	}
	return s.media.Storage().PresignGet(ctx, false, key, name, 10*time.Minute)
}

// categoryID accepts a category as exported by other platforms
// ("gid://<platform>/TaxonomyCategory/aa-1-13"): the id after the last "/".
func categoryID(name string) string {
	if i := strings.Index(name, "/TaxonomyCategory/"); i >= 0 {
		return name[i+len("/TaxonomyCategory/"):]
	}
	return name
}
