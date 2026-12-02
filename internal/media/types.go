package media

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/media/mediadb"
)

// Purpose says what an upload is for: where it is stored, which types and
// sizes are allowed, and which permission is needed.
type Purpose struct {
	Key        string
	Public     bool // sooquna-assets (CDN) vs sooquna-private (signed URLs)
	Permission authz.Permission
	Kinds      map[mediadb.AssetKind]bool
	Types      map[string]bool // sniffed content types allowed
	MaxBytes   map[mediadb.AssetKind]int64
}

const mb = 1 << 20

var (
	imageTypes = []string{"image/jpeg", "image/png", "image/gif", "image/webp", "image/avif", "image/heic", "image/svg+xml"}
	videoTypes = []string{"video/mp4", "video/webm", "video/quicktime"}
	modelTypes = []string{"model/gltf-binary", "model/vnd.usdz+zip"} // GLB; USDZ for iOS Quick Look (specs-v2/68)
	docTypes   = []string{"application/pdf", "text/plain", "text/csv", "application/zip"}
	audioTypes = []string{"audio/mpeg"}
	sheetTypes = []string{"text/csv", "application/zip"} // .xlsx is a zip
)

func set[T comparable](xs ...[]T) map[T]bool {
	m := map[T]bool{}
	for _, x := range xs {
		for _, v := range x {
			m[v] = true
		}
	}
	return m
}

var maxSizes = map[mediadb.AssetKind]int64{
	mediadb.AssetKindImage:   25 * mb,
	mediadb.AssetKindVideo:   200 * mb, // single PUT; resumable multipart for larger videos is a later step
	mediadb.AssetKindFile:    100 * mb,
	mediadb.AssetKindModel3d: 50 * mb,
}

// Purposes (specs 24 §1). HTML is never accepted anywhere.
var Purposes = map[string]Purpose{
	"library": {Key: "library", Public: true, Permission: authz.SettingsFiles,
		Kinds: set([]mediadb.AssetKind{mediadb.AssetKindImage, mediadb.AssetKindVideo, mediadb.AssetKindFile, mediadb.AssetKindModel3d}),
		Types: set(imageTypes, videoTypes, modelTypes, docTypes), MaxBytes: maxSizes},
	"product_media": {Key: "product_media", Public: true, Permission: authz.ProductsEdit,
		Kinds: set([]mediadb.AssetKind{mediadb.AssetKindImage, mediadb.AssetKindVideo, mediadb.AssetKindModel3d}),
		Types: set(imageTypes, videoTypes, modelTypes), MaxBytes: maxSizes},
	"import": {Key: "import", Public: false, Permission: authz.ProductsEdit,
		Kinds: set([]mediadb.AssetKind{mediadb.AssetKindFile}), Types: set(sheetTypes),
		MaxBytes: map[mediadb.AssetKind]int64{mediadb.AssetKindFile: 50 * mb}},
	// Customers' review photos and videos (specs-v2/48): no SVG, smaller.
	"review": {Key: "review", Public: true, Permission: authz.ReviewsModerate,
		Kinds:    set([]mediadb.AssetKind{mediadb.AssetKindImage, mediadb.AssetKindVideo}),
		Types:    set([]string{"image/jpeg", "image/png", "image/webp", "image/avif", "image/heic", "image/gif"}, videoTypes),
		MaxBytes: map[mediadb.AssetKind]int64{mediadb.AssetKindImage: 10 * mb, mediadb.AssetKindVideo: 50 * mb}},
	"digital": {Key: "digital", Public: false, Permission: authz.ProductsEdit,
		Kinds: set([]mediadb.AssetKind{mediadb.AssetKindImage, mediadb.AssetKindVideo, mediadb.AssetKindFile}),
		Types: set(imageTypes, videoTypes, docTypes, audioTypes), MaxBytes: maxSizes},
}

// Sniff detects a content type from the first bytes. It returns "" for
// anything not on the global allowlist (executables, HTML, unknown binaries).
func Sniff(head []byte) string {
	b := head
	has := func(prefix string) bool { return bytes.HasPrefix(b, []byte(prefix)) }
	switch {
	case len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF:
		return "image/jpeg"
	case has("\x89PNG\r\n\x1a\n"):
		return "image/png"
	case has("GIF87a"), has("GIF89a"):
		return "image/gif"
	case len(b) >= 12 && has("RIFF") && string(b[8:12]) == "WEBP":
		return "image/webp"
	case len(b) >= 12 && string(b[4:8]) == "ftyp":
		switch brand := string(b[8:12]); brand {
		case "avif", "avis":
			return "image/avif"
		case "heic", "heix", "hevc", "mif1", "msf1":
			return "image/heic"
		case "qt  ":
			return "video/quicktime"
		default:
			return "video/mp4" // isom, mp41, mp42, M4V, dash, ...
		}
	case has("\x1a\x45\xdf\xa3"):
		return "video/webm"
	case has("%PDF-"):
		return "application/pdf"
	case has("PK\x03\x04"):
		if isUSDZ(b) {
			return "model/vnd.usdz+zip"
		}
		return "application/zip"
	case has("glTF"):
		return "model/gltf-binary"
	case has("ID3"), len(b) >= 2 && b[0] == 0xFF && (b[1]&0xE0) == 0xE0:
		return "audio/mpeg"
	}
	return sniffText(b)
}

// isUSDZ: a zip whose first entry is a USD layer (USDZ, the format iOS
// Quick Look shows in AR). The first local header's name starts at byte 30.
func isUSDZ(b []byte) bool {
	if len(b) < 30 {
		return false
	}
	n := int(b[26]) | int(b[27])<<8
	if n == 0 || len(b) < 30+n {
		return false
	}
	name := strings.ToLower(string(b[30 : 30+n]))
	return strings.HasSuffix(name, ".usdc") || strings.HasSuffix(name, ".usda") || strings.HasSuffix(name, ".usd")
}

// sniffText accepts UTF-8 text without NULs; SVG and HTML are told apart and
// HTML is refused (never serve user HTML, specs 24 §7).
func sniffText(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	// Binary content: control bytes other than tab, LF, CR and form feed.
	for _, c := range b {
		if (c < 0x20 && c != '\t' && c != '\n' && c != '\r' && c != '\f') || c == 0x7f {
			return ""
		}
	}
	// The prefix may end inside a multi-byte rune: drop an incomplete tail.
	valid := false
	for cut := 0; cut <= 3 && cut < len(b); cut++ {
		if utf8.Valid(b[:len(b)-cut]) {
			valid = true
			break
		}
	}
	if !valid {
		return ""
	}
	lower := strings.ToLower(strings.TrimLeft(string(bytes.TrimPrefix(b, []byte("\xef\xbb\xbf"))), " \t\r\n"))
	switch {
	case strings.HasPrefix(lower, "<!doctype html"), strings.HasPrefix(lower, "<html"), strings.Contains(lower, "<script"):
		if strings.Contains(lower, "<svg") && !strings.Contains(lower, "<html") {
			return "image/svg+xml" // scripts inside SVG are removed by SanitizeSVG
		}
		return ""
	case strings.HasPrefix(lower, "<svg"), strings.HasPrefix(lower, "<?xml") && strings.Contains(lower, "<svg"):
		return "image/svg+xml"
	case strings.HasPrefix(lower, "<"):
		return "" // other markup (XML, HTML fragments)
	}
	// Delimited text. Only a prefix is sniffed, and wide sheets (a Sooquna
	// export has ~50 columns) put no line break in it: separators decide.
	if strings.Count(lower, ",") >= 2 || strings.Count(lower, ";") >= 2 ||
		(strings.Count(lower, ",") > 0 && strings.Contains(lower, "\n")) {
		return "text/csv"
	}
	return "text/plain"
}

// typeByExtension is the type of a file the browser didn't name (3D models).
// The content is still sniffed when the upload completes.
func typeByExtension(filename string) string {
	switch strings.ToLower(path.Ext(filename)) {
	case ".glb":
		return "model/gltf-binary"
	case ".usdz":
		return "model/vnd.usdz+zip"
	}
	return ""
}

// KindOf maps a sniffed type to an asset kind.
func KindOf(contentType string) mediadb.AssetKind {
	switch {
	case strings.HasPrefix(contentType, "image/"):
		return mediadb.AssetKindImage
	case strings.HasPrefix(contentType, "video/"):
		return mediadb.AssetKindVideo
	case strings.HasPrefix(contentType, "model/"):
		return mediadb.AssetKindModel3d
	}
	return mediadb.AssetKindFile
}

// compatible reports whether the browser-declared type plausibly matches the
// sniffed one (declared types vary by OS: text/csv vs application/vnd.ms-excel,
// image/jpg, ...). The sniffed type is what we store and serve.
func compatible(declared, sniffed string) bool {
	declared = strings.ToLower(strings.TrimSpace(strings.SplitN(declared, ";", 2)[0]))
	if declared == sniffed || declared == "" || declared == "application/octet-stream" {
		return true
	}
	aliases := map[string][]string{
		"image/jpeg":         {"image/jpg", "image/pjpeg"},
		"text/csv":           {"text/plain", "application/vnd.ms-excel", "application/csv"},
		"text/plain":         {"text/csv"},
		"application/zip":    {"application/x-zip-compressed", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"},
		"image/heic":         {"image/heif"},
		"video/quicktime":    {"video/mp4"},
		"video/mp4":          {"video/quicktime", "video/x-m4v"},
		"audio/mpeg":         {"audio/mp3"},
		"model/vnd.usdz+zip": {"model/usd", "model/vnd.pixar.usd", "application/zip"},
	}
	for _, a := range aliases[sniffed] {
		if declared == a {
			return true
		}
	}
	return KindOf(declared) == KindOf(sniffed) && KindOf(sniffed) != mediadb.AssetKindFile
}

// ---------- SVG sanitizing (specs 24 §2, 34) ----------

var errBadSVG = errors.New("media: invalid SVG")

// svgDropElements are removed with their contents.
var svgDropElements = map[string]bool{
	"script": true, "foreignobject": true, "iframe": true, "object": true, "embed": true, "audio": true,
	"video": true, "handler": true, "listener": true, "set": true, "animate": true, "animatemotion": true,
	"animatetransform": true,
}

// SanitizeSVG removes scripts, event handlers, foreign content and external
// references, so an SVG opened directly on the CDN cannot run code.
func SanitizeSVG(src []byte) ([]byte, error) {
	dec := xml.NewDecoder(bytes.NewReader(src))
	dec.Strict = false
	dec.Entity = map[string]string{} // no custom entities (billion laughs)
	var out bytes.Buffer
	enc := xml.NewEncoder(&out)
	skip := 0
	sawSVG := false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errBadSVG
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if skip > 0 || svgDropElements[name] {
				skip++
				continue
			}
			if name == "svg" {
				sawSVG = true
			}
			attrs := t.Attr[:0]
			for _, a := range t.Attr {
				an := strings.ToLower(a.Name.Local)
				val := strings.ToLower(strings.TrimSpace(a.Value))
				if strings.HasPrefix(an, "on") {
					continue // event handlers
				}
				if an == "href" && !strings.HasPrefix(val, "#") && !strings.HasPrefix(val, "data:image/") {
					continue // only same-document references and inline images
				}
				if strings.Contains(val, "javascript:") || (an == "style" && (strings.Contains(val, "url(") || strings.Contains(val, "expression("))) {
					continue
				}
				attrs = append(attrs, a)
			}
			t.Attr = attrs
			if err := enc.EncodeToken(t); err != nil {
				return nil, errBadSVG
			}
		case xml.EndElement:
			if skip > 0 {
				skip--
				continue
			}
			if err := enc.EncodeToken(t); err != nil {
				return nil, errBadSVG
			}
		case xml.CharData:
			if skip == 0 {
				_ = enc.EncodeToken(t)
			}
		case xml.Comment, xml.ProcInst, xml.Directive:
			// dropped: no DOCTYPE/entities, no processing instructions
		}
	}
	if err := enc.Flush(); err != nil || !sawSVG {
		return nil, errBadSVG
	}
	return out.Bytes(), nil
}
