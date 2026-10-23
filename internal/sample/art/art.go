// Package art draws the sample products' pictures (specs 32 §3): simple,
// clean studio-style illustrations we own outright, as SVG, in the colour
// of each variant. No text (servers needn't have fonts); the sample module
// rasterizes them to JPEG and imports them like any upload.
package art

import (
	"bytes"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Size is the picture's width and height in pixels.
const Size = 1200

// Spec describes one picture.
type Spec struct {
	Kind   string // abaya, perfume, headphones, ... (Kinds)
	Color  string // main colour, #rrggbb
	Accent string // trim, cap, label; derived from Color when empty
	BG     string // backdrop; a soft tint of Color when empty
	Seed   int    // varies small details (pattern, angle)
}

type painter func(b *canvas, s Spec)

var painters = map[string]painter{
	"abaya": abaya, "kandora": kandora, "dress": dress, "scarf": scarf, "ghutra": ghutra,
	"sneaker": sneaker, "sandal": sandal, "tote": tote, "crossbody": crossbody, "clutch": clutch, "wallet": wallet,
	"perfume": perfume, "attar": attar, "watch": watch, "sunglasses": sunglasses,
	"phonecase": phonecase, "charger": charger, "powerbank": powerbank, "cable": cable, "earbuds": earbuds,
	"headphones": headphones, "smartwatch": smartwatch, "speaker": speaker, "sleeve": sleeve, "stand": stand,
	"keyboard": keyboard, "mouse": mouse, "webcam": webcam, "ringlight": ringlight, "plug": plug, "card": memcard,
	"controller": controller, "glass": glassProtector,
	"dates": dates, "pouch": pouch, "jar": jar, "bottle": tallBottle, "box": box, "bar": bar, "sack": sack, "tin": tin,
	"cheese": cheese, "dropper": dropper, "spray": spray, "tube": tube, "balm": balm, "soap": soap, "burner": burner,
	"giftbox": giftbox, "cream": cream, "tray": tray, "cake": cake,
}

// Kinds lists every kind Render draws.
func Kinds() []string {
	out := make([]string, 0, len(painters))
	for k := range painters {
		out = append(out, k)
	}
	return out
}

// Render returns the SVG for s; an unknown kind draws a gift box.
func Render(s Spec) []byte {
	if s.Accent == "" {
		s.Accent = mix(s.Color, "#ffffff", 0.55)
		if lum(s.Color) > 0.6 {
			s.Accent = mix(s.Color, "#000000", 0.45)
		}
	}
	if s.BG == "" {
		s.BG = mix(s.Color, "#f6f1ea", 0.86)
	}
	b := &canvas{}
	fmt.Fprintf(&b.buf, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 1200 1200">`, Size, Size)
	b.defs(s)
	b.printf(`<rect width="1200" height="1200" fill="url(#bg)"/>`)
	b.printf(`<ellipse cx="600" cy="1030" rx="360" ry="42" fill="#000" opacity="0.16" filter="url(#blur)"/>`)
	p, ok := painters[s.Kind]
	if !ok {
		p = giftbox
	}
	p(b, s)
	b.printf(`</svg>`)
	return b.buf.Bytes()
}

// ---------- drawing ----------

type canvas struct{ buf bytes.Buffer }

func (b *canvas) printf(format string, a ...any) { fmt.Fprintf(&b.buf, format, a...) }

// defs: backdrop, body shading (left light, right dark), sheen and blur.
func (b *canvas) defs(s Spec) {
	b.printf(`<defs>`)
	b.printf(`<radialGradient id="bg" cx="50%%" cy="38%%" r="75%%"><stop offset="0" stop-color="%s"/><stop offset="1" stop-color="%s"/></radialGradient>`,
		mix(s.BG, "#ffffff", 0.45), mix(s.BG, "#000000", 0.08))
	b.printf(`<linearGradient id="body" x1="0" x2="1" y1="0" y2="0"><stop offset="0" stop-color="%s"/><stop offset="0.45" stop-color="%s"/><stop offset="1" stop-color="%s"/></linearGradient>`,
		mix(s.Color, "#ffffff", 0.22), s.Color, mix(s.Color, "#000000", 0.32))
	b.printf(`<linearGradient id="bodyv" x1="0" x2="0" y1="0" y2="1"><stop offset="0" stop-color="%s"/><stop offset="1" stop-color="%s"/></linearGradient>`,
		mix(s.Color, "#ffffff", 0.18), mix(s.Color, "#000000", 0.28))
	b.printf(`<linearGradient id="acc" x1="0" x2="1" y1="0" y2="1"><stop offset="0" stop-color="%s"/><stop offset="1" stop-color="%s"/></linearGradient>`,
		mix(s.Accent, "#ffffff", 0.25), mix(s.Accent, "#000000", 0.2))
	b.printf(`<linearGradient id="glass" x1="0" x2="1" y1="0" y2="1"><stop offset="0" stop-color="#ffffff" stop-opacity="0.75"/><stop offset="0.5" stop-color="#ffffff" stop-opacity="0.15"/><stop offset="1" stop-color="#ffffff" stop-opacity="0.45"/></linearGradient>`)
	b.printf(`<linearGradient id="metal" x1="0" x2="1"><stop offset="0" stop-color="#f4f1ea"/><stop offset="0.5" stop-color="#b9b3a7"/><stop offset="1" stop-color="#e6e1d6"/></linearGradient>`)
	b.printf(`<linearGradient id="gold" x1="0" x2="1"><stop offset="0" stop-color="#f6e3a8"/><stop offset="0.5" stop-color="#c79a3e"/><stop offset="1" stop-color="#ead08a"/></linearGradient>`)
	b.printf(`<filter id="blur" x="-20%%" y="-200%%" width="140%%" height="500%%"><feGaussianBlur stdDeviation="16"/></filter>`)
	b.printf(`</defs>`)
}

func (b *canvas) path(d, fill string, extra ...string) {
	b.printf(`<path d="%s" fill="%s" %s/>`, d, fill, strings.Join(extra, " "))
}

func (b *canvas) rect(x, y, w, h, r float64, fill string, extra ...string) {
	b.printf(`<rect x="%s" y="%s" width="%s" height="%s" rx="%s" fill="%s" %s/>`, f(x), f(y), f(w), f(h), f(r), fill, strings.Join(extra, " "))
}

func (b *canvas) circle(cx, cy, r float64, fill string, extra ...string) {
	b.printf(`<circle cx="%s" cy="%s" r="%s" fill="%s" %s/>`, f(cx), f(cy), f(r), fill, strings.Join(extra, " "))
}

func (b *canvas) ellipse(cx, cy, rx, ry float64, fill string, extra ...string) {
	b.printf(`<ellipse cx="%s" cy="%s" rx="%s" ry="%s" fill="%s" %s/>`, f(cx), f(cy), f(rx), f(ry), fill, strings.Join(extra, " "))
}

func (b *canvas) line(x1, y1, x2, y2 float64, stroke string, w float64, extra ...string) {
	b.printf(`<line x1="%s" y1="%s" x2="%s" y2="%s" stroke="%s" stroke-width="%s" stroke-linecap="round" %s/>`,
		f(x1), f(y1), f(x2), f(y2), stroke, f(w), strings.Join(extra, " "))
}

// sheen is the soft highlight down an object's left side.
func (b *canvas) sheen(x, y, w, h, r float64) {
	b.rect(x, y, w, h, r, "#ffffff", `opacity="0.18"`)
}

func f(v float64) string { return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) }

// ---------- colour ----------

func rgb(hex string) (float64, float64, float64) {
	hex = strings.TrimPrefix(hex, "#")
	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}
	v, err := strconv.ParseUint(hex, 16, 32)
	if err != nil || len(hex) != 6 {
		return 0.5, 0.5, 0.5
	}
	return float64(v>>16&0xff) / 255, float64(v>>8&0xff) / 255, float64(v&0xff) / 255
}

func hex(r, g, b float64) string {
	c := func(x float64) int { return int(math.Round(math.Max(0, math.Min(1, x)) * 255)) }
	return fmt.Sprintf("#%02x%02x%02x", c(r), c(g), c(b))
}

// mix blends a toward b by t (0 = a, 1 = b).
func mix(a, b string, t float64) string {
	r1, g1, b1 := rgb(a)
	r2, g2, b2 := rgb(b)
	return hex(r1+(r2-r1)*t, g1+(g2-g1)*t, b1+(b2-b1)*t)
}

func lum(c string) float64 {
	r, g, b := rgb(c)
	return 0.2126*r + 0.7152*g + 0.0722*b
}

func dark(c string, t float64) string  { return mix(c, "#000000", t) }
func light(c string, t float64) string { return mix(c, "#ffffff", t) }

// ---------- fashion ----------

func robe(b *canvas, s Spec, collar bool) {
	// body: shoulders at 300, hem at 990, gentle flare
	b.path("M470 250 Q600 214 730 250 L842 318 Q880 340 872 382 L846 610 L812 600 L796 430 L808 980 Q600 1004 392 980 L404 430 L388 600 L354 610 L328 382 Q320 340 358 318 Z", "url(#body)")
	b.path("M560 236 Q600 300 640 236", "none", `stroke="`+dark(s.Color, 0.35)+`" stroke-width="10"`)
	b.path("M600 300 L600 970", "none", `stroke="`+dark(s.Color, 0.25)+`" stroke-width="5" opacity="0.6"`)
	b.path("M404 440 Q420 720 400 975", "none", `stroke="#ffffff" stroke-width="22" opacity="0.10"`)
	if collar {
		b.path("M548 238 L600 330 L652 238", "none", `stroke="`+s.Accent+`" stroke-width="12" stroke-linejoin="round"`)
		b.line(600, 330, 600, 520, s.Accent, 9) // tarboosh tassel
		b.circle(600, 530, 13, s.Accent)
	}
}

func abaya(b *canvas, s Spec) {
	robe(b, s, false)
	// embroidered trim on the sleeves and the opening
	trim := s.Accent
	b.path("M846 610 L812 600", "none", `stroke="`+trim+`" stroke-width="22"`)
	b.path("M354 610 L388 600", "none", `stroke="`+trim+`" stroke-width="22"`)
	for i := 0; i < 9; i++ {
		y := 340 + float64(i)*70
		b.circle(600, y, 7, trim, `opacity="0.9"`)
	}
}

func kandora(b *canvas, s Spec) { robe(b, s, true) }

func dress(b *canvas, s Spec) {
	b.path("M500 250 Q600 230 700 250 L728 420 L860 980 Q600 1012 340 980 L472 420 Z", "url(#body)")
	b.path("M472 420 Q600 450 728 420", "none", `stroke="`+s.Accent+`" stroke-width="16"`)
	b.path("M520 250 Q600 330 680 250", "none", `stroke="`+dark(s.Color, 0.3)+`" stroke-width="10"`)
}

func scarf(b *canvas, s Spec) {
	// a neatly folded stack, the top fold showing its drape and fringe
	b.rect(300, 640, 600, 220, 26, dark(s.Color, 0.28), `transform="rotate(-4 600 750)"`)
	b.rect(290, 560, 620, 230, 26, "url(#body)", `transform="rotate(3 600 675)"`)
	b.path("M330 600 Q600 650 880 600", "none", `stroke="`+light(s.Color, 0.3)+`" stroke-width="10" opacity="0.6" transform="rotate(3 600 675)"`)
	b.path("M330 700 Q600 740 880 700", "none", `stroke="`+dark(s.Color, 0.2)+`" stroke-width="8" opacity="0.5" transform="rotate(3 600 675)"`)
	b.path("M520 420 Q600 380 690 430 L760 600 Q610 650 470 600 Z", "url(#body)")
	b.path("M520 420 Q600 380 690 430", "none", `stroke="`+s.Accent+`" stroke-width="12"`)
	for i := 0; i < 16; i++ {
		x := 320 + float64(i)*36
		b.line(x, 868+float64(i%2)*4, x+4, 920, dark(s.Color, 0.15), 6)
	}
}

func ghutra(b *canvas, s Spec) {
	b.path("M300 360 L900 360 L600 940 Z", "#f7f5f0")
	b.path("M300 360 L900 360 L600 940 Z", "none", `stroke="#d9d4c8" stroke-width="6"`)
	for i := 0; i < 12; i++ {
		for j := 0; j <= i; j++ {
			x := 600 - float64(i)*24 + float64(j)*48
			y := 400 + float64(11-i)*44
			b.rect(x-9, y-9, 18, 18, 2, s.Color, `opacity="0.85"`)
		}
	}
	b.line(310, 372, 890, 372, dark(s.Color, 0.2), 10)
}

func sneaker(b *canvas, s Spec) {
	sole := "#f5f3ee"
	if lum(s.Color) > 0.75 {
		sole = "#2b2a28"
	}
	b.path("M250 760 Q250 600 380 560 L560 520 Q640 430 760 470 L900 560 Q980 610 960 720 L960 780 L260 790 Z", "url(#body)")
	b.path("M240 780 L970 770 Q980 830 930 850 L300 860 Q240 850 240 780 Z", sole)
	b.path("M240 820 L975 805", "none", `stroke="`+dark(sole, 0.18)+`" stroke-width="8"`)
	b.path("M600 520 Q700 600 860 620", "none", `stroke="`+s.Accent+`" stroke-width="28" stroke-linecap="round"`)
	for i := 0; i < 4; i++ {
		x := 590 + float64(i)*42
		b.line(x, 500+float64(i)*14, x+30, 545+float64(i)*14, "#ffffff", 9, `opacity="0.9"`)
	}
	b.path("M760 470 Q820 470 850 510", "none", `stroke="`+dark(s.Color, 0.35)+`" stroke-width="10"`)
}

func sandal(b *canvas, s Spec) {
	// a slide in profile: a thick contoured sole and one wide strap
	b.path("M250 812 Q250 760 320 756 L900 736 Q968 740 968 792 Q968 838 900 842 L320 858 Q250 858 250 812 Z", dark(s.Color, 0.35))
	b.path("M262 790 Q262 752 322 748 L898 730 Q956 734 956 772 L956 790 L262 806 Z", light(s.Color, 0.35))
	b.path("M470 772 Q520 520 700 520 Q860 520 880 760 Z", "url(#body)")
	b.path("M520 700 Q600 600 700 600 Q800 600 830 720", "none", `stroke="`+s.Accent+`" stroke-width="20" opacity="0.9"`)
	b.path("M500 650 Q560 560 640 548", "none", `stroke="#ffffff" stroke-width="16" opacity="0.18"`)
}

func tote(b *canvas, s Spec) {
	b.path("M450 430 Q450 250 600 250 Q750 250 750 430", "none", `stroke="`+dark(s.Color, 0.3)+`" stroke-width="30"`)
	b.path("M330 430 L870 430 L920 960 Q600 990 280 960 Z", "url(#body)")
	b.rect(330, 430, 540, 40, 6, dark(s.Color, 0.2))
	b.circle(450, 470, 14, "url(#gold)")
	b.circle(750, 470, 14, "url(#gold)")
	b.path("M600 470 L600 960", "none", `stroke="`+dark(s.Color, 0.2)+`" stroke-width="5" stroke-dasharray="16 12" opacity="0.6"`)
}

func crossbody(b *canvas, s Spec) {
	b.path("M380 560 Q380 200 600 200 Q820 200 820 560", "none", `stroke="`+dark(s.Color, 0.3)+`" stroke-width="18"`)
	b.rect(340, 540, 520, 400, 60, "url(#body)")
	b.path("M340 600 Q340 540 400 540 L800 540 Q860 540 860 600 L860 720 Q600 800 340 720 Z", dark(s.Color, 0.12))
	b.rect(560, 700, 80, 60, 10, "url(#gold)")
}

func clutch(b *canvas, s Spec) {
	b.rect(290, 520, 620, 360, 40, "url(#body)")
	b.path("M290 600 L600 760 L910 600 L910 560 Q910 520 870 520 L330 520 Q290 520 290 560 Z", dark(s.Color, 0.15))
	b.circle(600, 740, 26, "url(#gold)")
}

func wallet(b *canvas, s Spec) {
	b.rect(330, 470, 540, 400, 34, dark(s.Color, 0.2))
	b.rect(330, 440, 540, 400, 34, "url(#body)")
	b.rect(360, 470, 480, 340, 22, "none", `stroke="`+light(s.Color, 0.3)+`" stroke-width="5" stroke-dasharray="14 10"`)
	b.rect(780, 600, 90, 90, 14, s.Accent)
}

func perfume(b *canvas, s Spec) {
	b.rect(520, 300, 160, 150, 18, "url(#gold)")
	b.rect(560, 430, 80, 50, 6, dark("#c79a3e", 0.2))
	b.rect(380, 470, 440, 520, 70, "url(#body)", `opacity="0.92"`)
	b.rect(380, 470, 440, 520, 70, "url(#glass)")
	b.rect(450, 640, 300, 170, 20, s.Accent, `opacity="0.85"`)
	b.sheen(410, 520, 50, 400, 25)
}

func attar(b *canvas, s Spec) {
	b.path("M600 250 Q640 330 640 380 L560 380 Q560 330 600 250 Z", "url(#gold)")
	b.rect(560, 380, 80, 60, 10, "url(#gold)")
	b.path("M600 440 Q850 520 820 760 Q800 960 600 980 Q400 960 380 760 Q350 520 600 440 Z", "url(#body)", `opacity="0.92"`)
	b.path("M600 440 Q850 520 820 760 Q800 960 600 980 Q400 960 380 760 Q350 520 600 440 Z", "url(#glass)")
	b.path("M460 700 Q600 640 740 700 Q600 760 460 700 Z", "url(#gold)", `opacity="0.85"`)
}

func watch(b *canvas, s Spec) {
	b.rect(520, 160, 160, 880, 70, "url(#bodyv)")
	b.circle(600, 600, 210, "url(#metal)")
	b.circle(600, 600, 180, light(s.Accent, 0.6))
	for i := 0; i < 12; i++ {
		a := float64(i) * math.Pi / 6
		b.line(600+150*math.Sin(a), 600-150*math.Cos(a), 600+168*math.Sin(a), 600-168*math.Cos(a), "#3a3632", 8)
	}
	b.line(600, 600, 600, 490, "#2a2622", 12)
	b.line(600, 600, 690, 640, "#2a2622", 10)
	b.circle(600, 600, 16, "url(#gold)")
	b.rect(808, 580, 34, 40, 8, "url(#metal)")
}

func sunglasses(b *canvas, s Spec) {
	for _, cx := range []float64{430, 770} {
		b.path(fmt.Sprintf("M%s 520 Q%s 500 %s 520 Q%s 720 %s 720 Q%s 720 %s 520 Z", f(cx-170), f(cx), f(cx+170), f(cx+150), f(cx), f(cx-150), f(cx-170)), "url(#body)")
		b.path(fmt.Sprintf("M%s 545 Q%s 532 %s 545 L%s 620 Q%s 600 %s 560 Z", f(cx-130), f(cx-40), f(cx+60), f(cx-60), f(cx-110), f(cx-130)), "#ffffff", `opacity="0.25"`)
	}
	b.path("M600 545 Q600 500 640 520 M600 545 Q600 500 560 520", "none", `stroke="`+s.Accent+`" stroke-width="18"`)
	b.path("M260 520 L180 470 M940 520 L1020 470", "none", `stroke="`+s.Accent+`" stroke-width="20"`)
}

// ---------- electronics ----------

func phonecase(b *canvas, s Spec) {
	b.rect(420, 200, 360, 760, 70, "url(#body)")
	b.rect(450, 230, 160, 200, 40, dark(s.Color, 0.25))
	for _, p := range [][2]float64{{500, 285}, {560, 285}, {500, 365}} {
		b.circle(p[0], p[1], 28, "#1d1d1f")
		b.circle(p[0], p[1], 16, "#3a3f4a")
	}
	b.circle(560, 365, 10, "#f5e6b0")
	b.sheen(440, 460, 30, 440, 15)
}

func charger(b *canvas, s Spec) {
	b.ellipse(600, 760, 300, 90, dark(s.Color, 0.3))
	b.ellipse(600, 730, 300, 90, "url(#body)")
	b.ellipse(600, 725, 200, 56, light(s.Color, 0.1), `opacity="0.7"`)
	b.circle(600, 726, 12, s.Accent)
	b.path("M900 740 Q1000 780 1010 900", "none", `stroke="`+dark(s.Color, 0.2)+`" stroke-width="18"`)
}

func powerbank(b *canvas, s Spec) {
	b.rect(400, 260, 400, 720, 60, "url(#body)")
	for i := 0; i < 4; i++ {
		b.circle(540+float64(i)*40, 330, 10, s.Accent, `opacity="0.9"`)
	}
	b.rect(560, 930, 80, 24, 10, "#1d1d1f")
	b.sheen(420, 300, 34, 640, 17)
}

func cable(b *canvas, s Spec) {
	for i := 0; i < 5; i++ {
		r := 170 + float64(i)*24
		b.ellipse(600, 640, r, r*0.62, "none", `stroke="`+mix(s.Color, "#000000", float64(i)*0.05)+`" stroke-width="20"`)
	}
	b.path("M760 520 Q880 380 900 300", "none", `stroke="`+s.Color+`" stroke-width="20"`)
	b.rect(870, 220, 60, 110, 14, "url(#metal)")
	b.rect(886, 190, 28, 40, 6, "#8e8a82")
}

func earbuds(b *canvas, s Spec) {
	b.rect(380, 520, 440, 380, 170, "url(#body)")
	b.path("M380 660 L820 660", "none", `stroke="`+dark(s.Color, 0.25)+`" stroke-width="6"`)
	b.circle(600, 760, 12, s.Accent)
	for _, x := range []float64{470, 730} {
		b.ellipse(x, 400, 70, 80, "url(#body)")
		b.rect(x-22, 440, 44, 120, 20, "url(#body)")
		b.ellipse(x, 395, 38, 44, dark(s.Color, 0.35))
	}
}

func headphones(b *canvas, s Spec) {
	b.path("M330 640 Q330 260 600 260 Q870 260 870 640", "none", `stroke="`+dark(s.Color, 0.2)+`" stroke-width="60" stroke-linecap="round"`)
	b.path("M330 640 Q330 260 600 260 Q870 260 870 640", "none", `stroke="`+light(s.Color, 0.15)+`" stroke-width="18" stroke-linecap="round" opacity="0.6"`)
	for _, x := range []float64{330, 870} {
		b.rect(x-110, 560, 220, 320, 100, "url(#body)")
		b.rect(x-70, 600, 140, 240, 70, s.Accent, `opacity="0.85"`)
	}
}

func smartwatch(b *canvas, s Spec) {
	b.rect(500, 160, 200, 880, 60, "url(#bodyv)")
	b.rect(400, 400, 400, 420, 100, dark(s.Color, 0.35))
	b.rect(425, 425, 350, 370, 80, "#101114")
	b.circle(600, 610, 110, "none", `stroke="`+s.Accent+`" stroke-width="22"`)
	b.circle(600, 610, 70, "none", `stroke="`+light(s.Accent, 0.4)+`" stroke-width="16"`)
	b.rect(800, 520, 28, 70, 10, "url(#metal)")
}

func speaker(b *canvas, s Spec) {
	b.rect(400, 260, 400, 720, 190, "url(#body)")
	b.ellipse(600, 280, 200, 50, light(s.Color, 0.15))
	for y := 340.0; y < 900; y += 34 {
		for x := 440.0; x < 770; x += 34 {
			b.circle(x+float64(int(y/34)%2)*17, y, 6, dark(s.Color, 0.35), `opacity="0.6"`)
		}
	}
	b.circle(600, 300, 12, s.Accent)
}

func sleeve(b *canvas, s Spec) {
	b.rect(260, 380, 680, 500, 40, "url(#body)")
	b.path("M260 470 L940 470", "none", `stroke="`+dark(s.Color, 0.3)+`" stroke-width="12"`)
	b.rect(880, 450, 40, 44, 8, "url(#metal)")
	b.rect(300, 520, 600, 320, 26, "none", `stroke="`+light(s.Color, 0.25)+`" stroke-width="5" stroke-dasharray="12 10"`)
}

func stand(b *canvas, s Spec) {
	b.path("M380 960 L820 960 L760 900 L440 900 Z", "url(#body)")
	b.path("M560 900 L640 900 L700 520 L640 510 Z", "url(#body)")
	b.rect(520, 300, 300, 520, 40, "#1d1d1f", `transform="rotate(12 670 560)"`)
	b.rect(540, 320, 260, 480, 30, light(s.Accent, 0.3), `transform="rotate(12 670 560)"`)
}

func keyboard(b *canvas, s Spec) {
	b.rect(180, 470, 840, 320, 34, "url(#body)")
	for r := 0; r < 4; r++ {
		for c := 0; c < 12; c++ {
			b.rect(220+float64(c)*65, 505+float64(r)*64, 52, 50, 10, light(s.Color, 0.12), `stroke="`+dark(s.Color, 0.2)+`" stroke-width="3"`)
		}
	}
	b.rect(420, 735, 360, 34, 10, light(s.Color, 0.12))
}

func mouse(b *canvas, s Spec) {
	b.path("M600 280 Q800 280 800 560 Q800 940 600 940 Q400 940 400 560 Q400 280 600 280 Z", "url(#body)")
	b.line(600, 290, 600, 520, dark(s.Color, 0.3), 6)
	b.rect(584, 360, 32, 80, 16, s.Accent)
	b.path("M600 280 Q520 120 440 160", "none", `stroke="`+dark(s.Color, 0.2)+`" stroke-width="14"`)
}

func webcam(b *canvas, s Spec) {
	b.rect(320, 400, 560, 260, 130, "url(#body)")
	b.circle(600, 530, 100, "#14161a")
	b.circle(600, 530, 62, "#2c3a52")
	b.circle(578, 508, 18, "#ffffff", `opacity="0.5"`)
	b.circle(780, 530, 12, s.Accent)
	b.path("M520 660 L680 660 L720 900 L480 900 Z", dark(s.Color, 0.25))
}

func ringlight(b *canvas, s Spec) {
	b.circle(600, 470, 260, "none", `stroke="url(#body)" stroke-width="70"`)
	b.circle(600, 470, 260, "none", `stroke="#fffbe8" stroke-width="30" opacity="0.9"`)
	b.line(600, 740, 600, 980, dark(s.Color, 0.2), 22)
	b.path("M450 1000 L600 960 L750 1000", "none", `stroke="`+dark(s.Color, 0.25)+`" stroke-width="20"`)
}

func plug(b *canvas, s Spec) {
	b.rect(400, 330, 400, 520, 90, "url(#body)")
	b.circle(600, 560, 120, light(s.Color, 0.1))
	for _, x := range []float64{560, 640} {
		b.rect(x-14, 520, 28, 70, 8, dark(s.Color, 0.5))
	}
	b.circle(720, 410, 14, s.Accent)
}

func memcard(b *canvas, s Spec) {
	b.path("M420 260 L740 260 L800 320 L800 940 L420 940 Z", "url(#body)")
	for i := 0; i < 8; i++ {
		b.rect(450+float64(i)*40, 290, 24, 90, 4, "url(#gold)")
	}
	b.rect(460, 560, 300, 260, 20, s.Accent, `opacity="0.85"`)
}

func controller(b *canvas, s Spec) {
	b.path("M300 520 Q420 440 600 470 Q780 440 900 520 Q1010 640 960 840 Q930 920 850 880 L760 790 Q600 760 440 790 L350 880 Q270 920 240 840 Q190 640 300 520 Z", "url(#body)")
	b.circle(460, 600, 46, dark(s.Color, 0.35))
	b.circle(740, 680, 46, dark(s.Color, 0.35))
	for _, p := range [][2]float64{{800, 560}, {850, 610}, {750, 610}, {800, 510}} {
		b.circle(p[0], p[1]+50, 20, s.Accent)
	}
	b.rect(560, 560, 30, 30, 6, dark(s.Color, 0.25))
	b.rect(610, 560, 30, 30, 6, dark(s.Color, 0.25))
}

func glassProtector(b *canvas, s Spec) {
	b.rect(450, 230, 360, 760, 64, "#1d1d1f", `transform="rotate(-6 630 610)"`)
	b.rect(400, 200, 360, 760, 64, "url(#glass)", `stroke="#ffffff" stroke-width="6" opacity="0.9"`)
	b.line(450, 280, 600, 430, "#ffffff", 18, `opacity="0.6"`)
	b.rect(540, 230, 80, 18, 9, s.Color)
}

// ---------- grocery ----------

func dates(b *canvas, s Spec) {
	b.ellipse(600, 860, 360, 90, dark(s.Accent, 0.25))
	b.path("M240 700 Q260 900 600 920 Q940 900 960 700 Z", "url(#acc)")
	for i := 0; i < 14; i++ {
		x := 330 + float64(i%7)*90 + float64(i/7)*45
		y := 640 - float64(i/7)*70
		b.ellipse(x, y, 52, 34, "url(#body)", fmt.Sprintf(`transform="rotate(%d %s %s)"`, (i*23)%50-25, f(x), f(y)))
		b.ellipse(x-14, y-10, 16, 8, "#ffffff", `opacity="0.25"`)
	}
	b.ellipse(600, 700, 360, 30, dark(s.Accent, 0.1))
}

func pouch(b *canvas, s Spec) {
	b.path("M380 300 L820 300 L860 960 Q600 990 340 960 Z", "url(#body)")
	b.rect(380, 280, 440, 60, 10, dark(s.Color, 0.25))
	b.path("M380 340 L380 360 M820 340 L820 360", "none", `stroke="#000" stroke-width="2"`)
	b.rect(450, 520, 300, 260, 24, s.Accent)
	b.circle(600, 650, 70, light(s.Accent, 0.4))
	b.ellipse(600, 650, 30, 50, dark(s.Color, 0.1), `transform="rotate(30 600 650)"`)
}

func jar(b *canvas, s Spec) {
	b.rect(400, 320, 400, 90, 20, "url(#acc)")
	b.path("M390 420 L810 420 Q860 480 860 560 L860 900 Q860 970 790 970 L410 970 Q340 970 340 900 L340 560 Q340 480 390 420 Z", "url(#body)", `opacity="0.95"`)
	b.path("M390 420 L810 420 Q860 480 860 560 L860 900 Q860 970 790 970 L410 970 Q340 970 340 900 L340 560 Q340 480 390 420 Z", "url(#glass)", `opacity="0.6"`)
	b.rect(380, 600, 440, 220, 14, light(s.Accent, 0.6))
	b.rect(380, 600, 440, 30, 6, s.Accent)
	b.circle(600, 720, 50, s.Accent, `opacity="0.8"`)
}

func tallBottle(b *canvas, s Spec) {
	b.rect(560, 160, 80, 90, 12, "url(#acc)")
	b.path("M560 250 L640 250 L640 340 Q760 400 760 520 L760 950 Q760 990 720 990 L480 990 Q440 990 440 950 L440 520 Q440 400 560 340 Z", "url(#body)", `opacity="0.95"`)
	b.path("M560 250 L640 250 L640 340 Q760 400 760 520 L760 950 Q760 990 720 990 L480 990 Q440 990 440 950 L440 520 Q440 400 560 340 Z", "url(#glass)", `opacity="0.55"`)
	b.rect(440, 600, 320, 260, 10, light(s.Accent, 0.65))
	b.path("M520 700 Q600 640 680 700 Q600 800 520 700 Z", s.Accent)
}

func box(b *canvas, s Spec) {
	b.path("M300 440 L600 340 L900 440 L600 540 Z", light(s.Color, 0.15))
	b.path("M300 440 L600 540 L600 960 L300 860 Z", "url(#body)")
	b.path("M900 440 L600 540 L600 960 L900 860 Z", dark(s.Color, 0.25))
	b.path("M450 490 L750 390", "none", `stroke="`+s.Accent+`" stroke-width="40" opacity="0.9"`)
	b.path("M450 490 L450 910", "none", `stroke="`+s.Accent+`" stroke-width="40" opacity="0.9"`)
	b.path("M340 600 L560 676 L560 800 L340 724 Z", "url(#gold)", `opacity="0.7"`)
}

func bar(b *canvas, s Spec) {
	b.path("M260 620 L720 470 L960 560 L500 720 Z", light(s.Color, 0.1))
	b.path("M260 620 L500 720 L500 790 L260 690 Z", dark(s.Color, 0.1))
	b.path("M500 720 L960 560 L960 630 L500 790 Z", dark(s.Color, 0.3))
	b.path("M420 600 L760 490 L860 530 L520 645 Z", s.Accent)
}

func sack(b *canvas, s Spec) {
	b.path("M420 300 Q600 340 780 300 L760 380 Q900 560 880 900 Q600 1000 320 900 Q300 560 440 380 Z", "url(#body)")
	b.path("M440 380 Q600 420 760 380", "none", `stroke="`+dark(s.Color, 0.3)+`" stroke-width="18"`)
	b.rect(440, 560, 320, 220, 30, s.Accent, `opacity="0.9"`)
	b.path("M520 670 Q600 600 680 670", "none", `stroke="#ffffff" stroke-width="12" opacity="0.8"`)
}

func tin(b *canvas, s Spec) {
	b.ellipse(600, 360, 230, 60, light(s.Accent, 0.2))
	b.rect(370, 360, 460, 560, 0, "url(#body)")
	b.ellipse(600, 920, 230, 60, dark(s.Color, 0.25))
	b.rect(370, 360, 460, 70, 0, "url(#acc)")
	b.rect(370, 560, 460, 200, 0, light(s.Accent, 0.6), `opacity="0.85"`)
	b.circle(600, 660, 60, s.Accent)
}

// tray: a round serving tray seen from above at an angle (kunafa, harees).
func tray(b *canvas, s Spec) {
	b.ellipse(600, 760, 420, 210, "url(#gold)")
	b.ellipse(600, 740, 380, 180, dark(s.Accent, 0.15))
	b.ellipse(600, 730, 360, 168, "url(#body)")
	for i := 0; i < 9; i++ {
		x := 400 + float64(i%3)*200 + float64(s.Seed%2)*10
		y := 650 + float64(i/3)*80
		b.ellipse(x, y, 34, 14, light(s.Color, 0.3), `opacity="0.6"`)
	}
	b.ellipse(600, 700, 120, 40, s.Accent, `opacity="0.55"`)
}

// cake: a round layer cake on a stand.
func cake(b *canvas, s Spec) {
	b.ellipse(600, 930, 300, 50, dark(s.Accent, 0.2))
	b.rect(560, 860, 80, 70, 10, dark(s.Accent, 0.1))
	b.ellipse(600, 860, 330, 60, s.Accent)
	b.rect(330, 520, 540, 320, 0, "url(#body)")
	b.ellipse(600, 840, 270, 60, dark(s.Color, 0.15))
	b.rect(330, 650, 540, 40, 0, light(s.Accent, 0.4))
	b.ellipse(600, 520, 270, 60, light(s.Color, 0.25))
	for i := 0; i < 7; i++ {
		x := 380 + float64(i)*73
		b.circle(x, 512+math.Sin(float64(i))*14, 18, s.Accent)
	}
	b.sheen(360, 560, 26, 240, 13)
}

func cheese(b *canvas, s Spec) {
	b.path("M260 700 L820 520 L960 640 L400 860 Z", light(s.Color, 0.2))
	b.path("M260 700 L400 860 L400 960 L260 800 Z", dark(s.Color, 0.1))
	b.path("M400 860 L960 640 L960 740 L400 960 Z", "url(#body)")
	for _, p := range [][3]float64{{520, 700, 30}, {700, 640, 22}, {640, 760, 18}} {
		b.ellipse(p[0], p[1], p[2]*1.6, p[2], dark(s.Color, 0.15))
	}
}

// ---------- beauty ----------

func dropper(b *canvas, s Spec) {
	b.rect(560, 200, 80, 150, 40, "#1f1d1b")
	b.rect(540, 340, 120, 70, 12, "url(#gold)")
	b.rect(440, 410, 320, 560, 50, "url(#body)", `opacity="0.92"`)
	b.rect(440, 410, 320, 560, 50, "url(#glass)", `opacity="0.6"`)
	b.rect(470, 620, 260, 200, 12, light(s.Accent, 0.6))
	b.line(600, 410, 600, 900, light(s.Color, 0.4), 10, `opacity="0.5"`)
}

func spray(b *canvas, s Spec) {
	b.rect(540, 210, 120, 120, 20, "#ececec")
	b.rect(520, 330, 160, 60, 10, "url(#metal)")
	b.rect(440, 390, 320, 590, 140, "url(#body)", `opacity="0.92"`)
	b.rect(440, 390, 320, 590, 140, "url(#glass)", `opacity="0.55"`)
	b.circle(600, 690, 90, light(s.Accent, 0.55))
}

func tube(b *canvas, s Spec) {
	b.path("M460 220 L740 220 L700 830 L500 830 Z", "url(#body)")
	b.path("M460 220 L740 220 L736 260 L464 260 Z", dark(s.Color, 0.2))
	b.rect(520, 830, 160, 140, 20, s.Accent)
	b.rect(500, 420, 200, 220, 12, light(s.Accent, 0.6), `opacity="0.85"`)
}

func balm(b *canvas, s Spec) {
	b.rect(520, 300, 160, 140, 20, "url(#acc)")
	b.rect(500, 440, 200, 520, 30, "url(#body)")
	b.rect(500, 600, 200, 200, 0, light(s.Accent, 0.55))
	b.sheen(515, 460, 26, 480, 13)
}

func soap(b *canvas, s Spec) {
	b.path("M280 640 L660 520 L940 610 L560 750 Z", light(s.Color, 0.15))
	b.path("M280 640 L560 750 L560 870 L280 760 Z", "url(#body)")
	b.path("M560 750 L940 610 L940 720 L560 870 Z", dark(s.Color, 0.2))
	b.path("M470 640 L700 568 L780 596 L550 672 Z", dark(s.Color, 0.12))
	b.path("M760 540 Q870 480 880 560", "none", `stroke="`+s.Accent+`" stroke-width="20"`)
}

func burner(b *canvas, s Spec) {
	b.path("M440 980 L760 980 L700 760 L500 760 Z", "url(#body)")
	b.rect(470, 730, 260, 40, 8, "url(#gold)")
	b.path("M380 730 L820 730 L760 560 L440 560 Z", "url(#body)")
	b.path("M440 560 Q600 500 760 560", "none", `stroke="`+s.Accent+`" stroke-width="22"`)
	for i, x := range []float64{560, 620, 590} {
		b.path(fmt.Sprintf("M%s 520 Q%s 420 %s 340 Q%s 260 %s 200", f(x), f(x-40), f(x), f(x+40), f(x+float64(i*10-10))), "none",
			`stroke="#ffffff" stroke-width="16" opacity="0.45" stroke-linecap="round"`)
	}
}

func giftbox(b *canvas, s Spec) {
	box(b, s)
	b.path("M600 340 Q520 240 470 300 Q440 360 600 360 Q760 360 730 300 Q680 240 600 340 Z", "url(#gold)")
}

func cream(b *canvas, s Spec) {
	b.rect(360, 520, 480, 120, 30, "url(#acc)")
	b.rect(380, 620, 440, 330, 70, "url(#body)")
	b.rect(380, 720, 440, 120, 0, light(s.Accent, 0.55))
	b.sheen(400, 640, 30, 280, 15)
}
