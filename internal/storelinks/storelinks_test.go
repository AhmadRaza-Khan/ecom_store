package storelinks

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/tenancy"
)

// The links have the shapes the storefront serves (and that emails, feeds
// and WhatsApp templates already sent point at).
func TestLinks(t *testing.T) {
	l := For(tenancy.StoreContext{Handle: "noor"}, "https://noor.sooquna.store/")
	v := uuid.MustParse("01a1a22d-9406-7a44-b4e7-8cb1d61c5890")
	inv := uuid.MustParse("01a1a22d-ad2c-7df7-a42e-a391b7426817")
	for got, want := range map[string]string{
		l.Shop():                       "https://noor.sooquna.store",
		l.Hosted():                     "https://noor.sooquna.store",
		l.Home():                       "https://noor.sooquna.store/",
		l.Product("oud-oil"):           "https://noor.sooquna.store/products/oud-oil",
		l.Variant("oud-oil", v):        "https://noor.sooquna.store/products/oud-oil?variant=" + v.String(),
		l.Collection("gifts"):          "https://noor.sooquna.store/collections/gifts",
		l.Page("about"):                "https://noor.sooquna.store/pages/about",
		l.Article("news", "eid"):       "https://noor.sooquna.store/blogs/news/eid",
		l.Cart():                       "https://noor.sooquna.store/cart",
		l.OrderStatus("tok"):           "https://noor.sooquna.store/orders/tok",
		l.Invoice("tok", inv):          "https://noor.sooquna.store/checkouts/tok/invoices/" + inv.String(),
		l.CartCheckout("{cart_token}"): "https://noor.sooquna.store/cart/c/{cart_token}",
		l.CheckoutRecovery("tok"):      "https://noor.sooquna.store/checkouts/tok",
		l.Checkout():                   "https://noor.sooquna.store/checkout",
		l.PaymentReturn("skipcash"):    "https://noor.sooquna.store/payments/skipcash/return",
		l.Review("tok"):                "https://noor.sooquna.store/account/review?token=tok",
		l.AccountActivate("tok"):       "https://noor.sooquna.store/account/activate?token=tok",
		l.AccountReset("tok"):          "https://noor.sooquna.store/account/reset?token=tok",
		l.GiftCardCheck():              "https://noor.sooquna.store/gift_cards/check",
		l.Feed("tok", "xml"):           "https://noor.sooquna.store/.sooquna/feeds/tok.xml",
		l.Tracked("c/tok?b=1&i=0"):     "https://noor.sooquna.store/.sooquna/m/c/tok?b=1&i=0",
		l.HostedURL("checkouts/x"):     "https://noor.sooquna.store/checkouts/x",
	} {
		assert.Equal(t, want, got)
	}
	assert.Equal(t, "/products/oud-oil", (Links{}).Product("oud-oil"), "no storefront address configured: a relative link, as before")
	assert.Equal(t, "/products/", ProductPath(""), "the prefix the catalog's redirects use")
}

// Links use the primary domain: the merchant's own once it's primary, so
// emails never show the platform address next to a connected domain.
func TestLinksUsePrimaryDomain(t *testing.T) {
	sc := tenancy.StoreContext{Handle: "noor", PrimaryHost: "Shop.NoorPerfumes.com"}
	l := For(sc, "https://noor.sooquna.store")
	assert.Equal(t, "https://shop.noorperfumes.com/orders/tok", l.OrderStatus("tok"))
	assert.Equal(t, "https://shop.noorperfumes.com/products/oud-oil", l.Product("oud-oil"))
	assert.Equal(t, "https://shop.noorperfumes.com/account/reset?token=t", l.AccountReset("t"))

	dev := For(sc, "https://noor.sooquna.test:8443/")
	assert.Equal(t, "https://shop.noorperfumes.com:8443/cart", dev.Cart(), "the dev port carries over")

	none := For(tenancy.StoreContext{Handle: "noor"}, "https://noor.sooquna.store")
	assert.Equal(t, "https://noor.sooquna.store/cart", none.Cart(), "no primary domain yet: the platform address")

	fixed := Platform("https://noor.sooquna.store/")
	assert.Equal(t, "https://noor.sooquna.store", fixed.Hosted(), "WhatsApp templates keep the platform address")
}

// Store links are built here only (specs-v2/00 §4): a hand-built shop path
// elsewhere would keep pointing at the Liquid storefront once a store has
// another frontend (specs-v2/69).
func TestNoHandBuiltShopLinks(t *testing.T) {
	root := ".."
	handBuilt := regexp.MustCompile(`"/(products|collections|pages|blogs)/"\s*\+|\+\s*"/(products|collections|pages|blogs)/"`)
	var offenders []string
	require.NoError(t, filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") || strings.Contains(p, string(filepath.Separator)+"storelinks"+string(filepath.Separator)) {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(b), "\n") {
			if handBuilt.MatchString(line) && !strings.Contains(strings.TrimSpace(line), "//") {
				offenders = append(offenders, p+":"+itoa(i+1))
			}
		}
		return nil
	}))
	assert.Empty(t, offenders, "build store links with storelinks")
}

func itoa(n int) string {
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}
