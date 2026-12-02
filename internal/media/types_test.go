package media

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSniff(t *testing.T) {
	cases := map[string]string{
		"\xff\xd8\xff\xe0\x00\x10JFIF":     "image/jpeg",
		"\x89PNG\r\n\x1a\n\x00\x00":        "image/png",
		"GIF89a\x01\x00":                   "image/gif",
		"RIFF\x00\x00\x00\x00WEBPVP8 ":     "image/webp",
		"\x00\x00\x00\x1cftypavif\x00\x00": "image/avif",
		"\x00\x00\x00\x18ftypheic":         "image/heic",
		"\x00\x00\x00\x18ftypisom\x00\x00": "video/mp4",
		"\x00\x00\x00\x14ftypqt  ":         "video/quicktime",
		"\x1a\x45\xdf\xa3\x01":             "video/webm",
		"%PDF-1.7\n":                       "application/pdf",
		"PK\x03\x04\x14\x00":               "application/zip",
		"glTF\x02\x00":                     "model/gltf-binary",
		"PK\x03\x04\x0a\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x0a\x00\x00\x00model.usdc": "model/vnd.usdz+zip",
		"ID3\x03\x00": "audio/mpeg",
		"<svg xmlns='http://www.w3.org/2000/svg'/>": "image/svg+xml",
		"<?xml version='1.0'?><svg></svg>":          "image/svg+xml",
		"sku,title,price\nA1,Shirt,10\n":            "text/csv",
		"just some notes":                           "text/plain",
		"مرحبا بالعالم":                             "text/plain",
		// refused
		"MZ\x90\x00\x03\x00":              "", // Windows executable
		"\x7fELF\x02\x01":                 "", // Linux executable
		"<!DOCTYPE html><html><body>":     "",
		"<html><script>alert(1)</script>": "",
		"<?xml version='1.0'?><note/>":    "",
		"\x00\x01\x02binary":              "",
	}
	for in, want := range cases {
		assert.Equal(t, want, Sniff([]byte(in)), "%q", in)
	}
}

// A renamed .exe uploaded as image/jpeg is rejected by the magic-byte check
// (specs 24 §8).
func TestRenamedExecutableRejected(t *testing.T) {
	sniffed := Sniff([]byte("MZ\x90\x00\x03\x00\x00\x00"))
	assert.Empty(t, sniffed)
	assert.False(t, Purposes["library"].Types[sniffed])
	assert.False(t, compatible("image/jpeg", "application/pdf"), "declared image but sniffed pdf")
	assert.True(t, compatible("image/jpg", "image/jpeg"))
	assert.True(t, compatible("application/vnd.ms-excel", "text/csv"))
	assert.True(t, compatible("image/png", "image/webp"), "same kind: browsers mislabel images; we store the sniffed type")
}

func TestSanitizeSVG(t *testing.T) {
	dirty := `<?xml version="1.0"?>
<!DOCTYPE svg [<!ENTITY x "boom">]>
<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)" width="10" height="10">
  <script>alert(document.cookie)</script>
  <a href="javascript:alert(2)"><rect width="5" height="5" onclick="steal()" style="fill:url(http://evil/x)"/></a>
  <foreignObject><iframe src="https://evil"/></foreignObject>
  <use href="#ok"/><use href="https://evil/sprite.svg#x"/>
  <circle cx="5" cy="5" r="2" fill="red"/>
</svg>`
	clean, err := SanitizeSVG([]byte(dirty))
	require.NoError(t, err)
	s := strings.ToLower(string(clean))
	for _, bad := range []string{"<script", "onload", "onclick", "javascript:", "foreignobject", "iframe", "evil", "entity", "doctype"} {
		assert.NotContains(t, s, bad)
	}
	assert.Contains(t, s, "<circle")
	assert.Contains(t, s, `href="#ok"`)

	_, err = SanitizeSVG([]byte("<note>not svg</note>"))
	assert.Error(t, err)
}

// A wide CSV whose header row is longer than the sniffed prefix (Sooquna
// exports have ~50 columns) is still CSV.
func TestSniffWideCSVHeader(t *testing.T) {
	header := strings.Repeat("Variant Inventory Policy,", 40) + "Status\n"
	require.Greater(t, len(header), sniffBytes)
	assert.Equal(t, "text/csv", Sniff([]byte(header)[:sniffBytes]))
	assert.Equal(t, "text/csv", Sniff([]byte("a;b;c")))
	assert.Equal(t, "text/plain", Sniff([]byte("Just a sentence, really.")))
}
