package marketing

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestRenderEmail(t *testing.T) {
	pid := uuid.New()
	c := Content{Blocks: []Block{{Type: BlockHeader}, {Type: BlockHeading, Text: "Hi {{first_name}} <b>"}, {Type: BlockText, Text: "Line one\nline two\n\nPara"},
		{Type: BlockButton, Text: "Shop", URL: "/collections/all"}, {Type: BlockProducts, ProductIDs: []uuid.UUID{pid}, Columns: 2},
		{Type: BlockDiscount, Code: "{{discount_code}}"}, {Type: BlockSocial, Links: map[string]string{"instagram": "https://instagram.com/x"}}}}
	if err := c.Validate("content"); err != nil {
		t.Fatal(err)
	}
	b := brand{Name: "Sahil", ShopURL: "https://sahil.test", Accent: "#111111", Address: "Doha, QA",
		Products: map[uuid.UUID]emailProduct{pid: {Title: "Shirt", URL: "https://sahil.test/products/shirt", Price: "QAR 10.00"}}}
	html, text, err := b.render(c, renderOpts{Locale: "ar", Subject: "S", Vars: map[string]string{"first_name": "Noor", "discount_code": "CODE1"},
		UTMCampaign: "spring", Unsubscribe: "https://sahil.test/.sooquna/m/u/t",
		Track: func(bi, i int, _ string) string {
			return "https://sahil.test/.sooquna/m/c/t?b=" + itoa(bi) + "&i=" + itoa(i)
		}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`dir="rtl"`, "Hi Noor &lt;b&gt;", "Line one<br>line two", "CODE1", "Shirt", "m/c/t?b=4&amp;i=0", "إلغاء الاشتراك"} {
		if !strings.Contains(html, want) {
			t.Errorf("html missing %q", want)
		}
	}
	if !strings.Contains(text, "utm_campaign=spring") {
		t.Errorf("text links lack utm: %s", text)
	}
	if l, ok := b.linkAt(c, 4, 0, "spring"); !ok || !strings.Contains(l, "/products/shirt") {
		t.Errorf("linkAt = %q", l)
	}
	if l, ok := b.linkAt(c, 6, 0, ""); !ok || l != "https://instagram.com/x" {
		t.Errorf("social linkAt = %q", l)
	}
	bad := Content{Blocks: []Block{{Type: BlockButton, Text: "x", URL: "javascript:alert(1)"}}}
	if bad.Validate("content") == nil {
		t.Error("javascript: link accepted")
	}
}
