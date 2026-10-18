package oauth

import (
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The website's "Create your store" links carry ?lang, which the BFF sends
// as ui_locales: the sign-in pages open in that language.
func TestWithUILocale(t *testing.T) {
	form := func(v string) url.Values { return url.Values{"ui_locales": {v}} }
	assert.Equal(t, "/signup?return_to=x&lang=ar", withUILocale("/signup?return_to=x", form("ar")))
	assert.Equal(t, "/login?lang=ar", withUILocale("/login", form("ar-QA en")), "a regional tag uses its language")
	assert.Equal(t, "/login?lang=en", withUILocale("/login", form("xx en")), "the first language Sooquna speaks")
	assert.Equal(t, "/login", withUILocale("/login", form("xx")))
	assert.Equal(t, "/login", withUILocale("/login", url.Values{}))
}
