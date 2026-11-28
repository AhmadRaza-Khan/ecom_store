package marketing

import (
	"bytes"
	"encoding/xml"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/db"
)

// Google product ratings feed (specs-v2/48 §1, 27 §5): the store's
// published product reviews in Google's Product Reviews Feed schema 2.3,
// served beside a Google product feed as {token}.reviews.xml. Only genuine
// reviews: published, not imported spam, linked to a live product.

type ratingsFeed struct {
	XMLName   xml.Name     `xml:"feed"`
	XSI       string       `xml:"xmlns:xsi,attr"`
	Schema    string       `xml:"xsi:noNamespaceSchemaLocation,attr"`
	Version   string       `xml:"version"`
	Publisher ratingsPub   `xml:"publisher"`
	Reviews   []ratingItem `xml:"reviews>review"`
}

type ratingsPub struct {
	Name string `xml:"name"`
}

type ratingItem struct {
	ID        string        `xml:"review_id"`
	Reviewer  ratingsPub    `xml:"reviewer"`
	Timestamp string        `xml:"review_timestamp"`
	Title     string        `xml:"title,omitempty"`
	Content   string        `xml:"content"`
	URL       ratingURL     `xml:"review_url"`
	Overall   ratingOverall `xml:"ratings>overall"`
	Products  []ratingProd  `xml:"products>product"`
	IsSpam    bool          `xml:"is_spam"`
}

type ratingURL struct {
	Type string `xml:"type,attr"`
	URL  string `xml:",chardata"`
}

type ratingOverall struct {
	Min   int `xml:"min,attr"`
	Max   int `xml:"max,attr"`
	Value int `xml:",chardata"`
}

type ratingProd struct {
	GTINs []string `xml:"product_ids>gtins>gtin,omitempty"`
	SKUs  []string `xml:"product_ids>skus>sku,omitempty"`
	Name  string   `xml:"product_name"`
	URL   string   `xml:"product_url"`
}

func (s *Service) httpRatingsFeed(w http.ResponseWriter, r *http.Request, token string) {
	ctx := r.Context()
	sc := current(ctx)
	var body []byte
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM feeds WHERE token = $1 AND channel = 'google'`, token).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		links := s.links(ctx)
		rows, err := tx.Query(ctx, `SELECT r.id, r.author_name, coalesce(r.published_at, r.created_at), r.title, r.body, r.rating, p.title, p.handle,
			  coalesce((SELECT v.sku FROM variants v WHERE v.product_id = p.id AND v.sku IS NOT NULL AND v.sku <> '' ORDER BY v.position LIMIT 1), ''),
			  coalesce((SELECT v.barcode FROM variants v WHERE v.product_id = p.id AND v.barcode IS NOT NULL AND v.barcode <> '' ORDER BY v.position LIMIT 1), '')
			FROM product_reviews r JOIN products p ON p.store_id = r.store_id AND p.id = r.product_id
			WHERE r.status = 'published' AND r.kind = 'product' AND p.deleted_at IS NULL AND p.status = 'active'
			ORDER BY coalesce(r.published_at, r.created_at) DESC LIMIT 20000`)
		if err != nil {
			return err
		}
		doc := ratingsFeed{XSI: "http://www.w3.org/2001/XMLSchema-instance",
			Schema: "http://www.google.com/shopping/reviews/schema/product/2.3/product_reviews.xsd", Version: "2.3",
			Publisher: ratingsPub{Name: sc.Name}}
		for rows.Next() {
			var rid uuid.UUID
			var name, title, text, ptitle, handle, sku, gtin string
			var at time.Time
			var rating int
			if err := rows.Scan(&rid, &name, &at, &title, &text, &rating, &ptitle, &handle, &sku, &gtin); err != nil {
				rows.Close()
				return err
			}
			if text == "" {
				text = title // Google needs content
			}
			if text == "" {
				continue
			}
			url := links.Product(handle)
			p := ratingProd{Name: ptitle, URL: url}
			if sku != "" {
				p.SKUs = []string{sku}
			}
			if gtin != "" {
				p.GTINs = []string{gtin}
			}
			doc.Reviews = append(doc.Reviews, ratingItem{ID: rid.String(), Reviewer: ratingsPub{Name: name}, Timestamp: at.UTC().Format(time.RFC3339),
				Title: title, Content: text, URL: ratingURL{Type: "group", URL: url + "#reviews"}, Overall: ratingOverall{Min: 1, Max: 5, Value: rating},
				Products: []ratingProd{p}})
		}
		rows.Close()
		var b bytes.Buffer
		b.WriteString(xml.Header)
		if err := xml.NewEncoder(&b).Encode(doc); err != nil {
			return err
		}
		body = b.Bytes()
		return nil
	})
	if errors.Is(err, ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.log.WarnContext(ctx, "ratings feed", "error", err)
		http.Error(w, "The feed couldn't be built. Try again.", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "private, max-age=900")
	w.Header().Set("X-Robots-Tag", "noindex")
	_, _ = w.Write(body)
}
