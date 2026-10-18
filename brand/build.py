#!/usr/bin/env python3
"""Builds every Sooquna logo, icon and favicon from brand/source/logo.jpeg.

    python3 brand/build.py        (needs Pillow and numpy)

The source is the 3D bag-and-S mark with "SOOQUNA" and "سوقنا" on a light
grey background. This script cuts it out, moves its colours onto the brand
palette (web/marketing/src/styles/tokens.css: the reds onto --brand
#8A1538, the dark lettering onto --brand-deep #4D0B22) keeping the shading,
then writes:

  brand/                      masters (transparent PNG): mark, stacked and
                              horizontal lockups, light and on-dark versions
  web/marketing/public/       favicons, app icons, web manifest
  web/marketing/src/assets/brand/   images the site's header/footer use
  web/admin/public/           admin favicons
  internal/auth/static/brand/ sign-in pages (mark + favicons)
  ops-desktop/src-tauri/icons/  the ops desktop app's icons (if present)

Outputs are committed: run this again only when the source changes.
"""
from __future__ import annotations

import colorsys
import io
import os
from collections import deque

import numpy as np
from PIL import Image

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SRC = os.path.join(ROOT, "brand", "source", "logo.jpeg")

# Palette (tokens.css).
BRAND = (0x8A, 0x15, 0x38)
BRAND_DEEP = (0x4D, 0x0B, 0x22)
BRAND_ON_DARK = (0xE4, 0xB7, 0xC5)
BG = (0xFA, 0xF7, 0xF5)  # --bg, behind icons that can't be transparent
WHITE = (0xFF, 0xFF, 0xFF)


def hsv(rgb):
    return colorsys.rgb_to_hsv(*(c / 255 for c in rgb))


# ---------- cut-out ----------

def cut_out(img: Image.Image) -> np.ndarray:
    """RGBA float array: the background (flood-filled from the edges) made
    transparent, its anti-aliased fringe turned into partial alpha."""
    a = np.asarray(img.convert("RGB")).astype(np.float64) / 255
    h, w, _ = a.shape
    bg = np.median(np.concatenate([a[0], a[-1], a[:, 0], a[:, -1]]), axis=0)
    dist = np.abs(a - bg).max(axis=2)
    near = dist < 0.045  # background, give or take JPEG noise
    outside = np.zeros((h, w), bool)
    q = deque()
    for x in range(w):
        for y in (0, h - 1):
            if near[y, x] and not outside[y, x]:
                outside[y, x] = True
                q.append((y, x))
    for y in range(h):
        for x in (0, w - 1):
            if near[y, x] and not outside[y, x]:
                outside[y, x] = True
                q.append((y, x))
    while q:
        y, x = q.popleft()
        for dy, dx in ((1, 0), (-1, 0), (0, 1), (0, -1)):
            ny, nx = y + dy, x + dx
            if 0 <= ny < h and 0 <= nx < w and near[ny, nx] and not outside[ny, nx]:
                outside[ny, nx] = True
                q.append((ny, nx))
    # Enclosed background (the handle's hole, the counters of O, Q, A) is
    # background too, but the white ribbon has flat patches of the same grey:
    # a region is a hole when what surrounds it is coloured (red handle, dark
    # letters), not the ribbon's grey shading.
    mx, mn = a.max(2), a.min(2)
    coloured = ((mx - mn) / np.maximum(mx, 1e-6) > 0.3) | (mx < 0.4)
    seen = outside.copy()
    for y0 in range(h):
        for x0 in np.nonzero(near[y0] & ~seen[y0])[0]:
            if seen[y0, x0]:
                continue
            comp = [(y0, x0)]
            seen[y0, x0] = True
            i = 0
            while i < len(comp):
                y, x = comp[i]
                i += 1
                for dy, dx in ((1, 0), (-1, 0), (0, 1), (0, -1)):
                    ny, nx = y + dy, x + dx
                    if 0 <= ny < h and 0 <= nx < w and near[ny, nx] and not seen[ny, nx]:
                        seen[ny, nx] = True
                        comp.append((ny, nx))
            if len(comp) < 40:
                continue
            ys, xs = np.array(comp).T
            m = np.zeros((h, w), bool)
            m[ys, xs] = True
            ring = m.copy()
            for _ in range(3):
                ring = ring | np.roll(ring, 1, 0) | np.roll(ring, -1, 0) | np.roll(ring, 1, 1) | np.roll(ring, -1, 1)
            ring &= ~m
            if coloured[ring].mean() > 0.6:
                outside |= m
    alpha = np.where(outside, 0.0, 1.0)
    # Fringe: pixels next to the background get alpha from how far they are
    # from it, and their colour is un-blended from the background.
    edge = ~outside & (np.roll(outside, 1, 0) | np.roll(outside, -1, 0) | np.roll(outside, 1, 1) | np.roll(outside, -1, 1))
    fa = np.clip(dist / 0.35, 0, 1)
    alpha = np.where(edge, np.maximum(fa, 0.15), alpha)
    rgb = np.where(edge[..., None], np.clip((a - bg * (1 - alpha[..., None])) / np.maximum(alpha[..., None], 1e-3), 0, 1), a)
    return np.dstack([rgb, alpha])


# ---------- recolour ----------

def recolour(rgba: np.ndarray, text_latin=BRAND_DEEP, text_arabic=BRAND, text_rows=None) -> np.ndarray:
    """Reds onto --brand (hue, saturation and brightness re-centred on the
    brand, shading kept); dark lettering onto text_latin; whites and greys
    untouched. text_rows splits the Latin and Arabic wordmarks (rows of the
    Arabic line take text_arabic)."""
    out = rgba.copy()
    rgb = rgba[..., :3]
    mx, mn = rgb.max(2), rgb.min(2)
    sat = np.where(mx > 0, (mx - mn) / np.maximum(mx, 1e-6), 0)
    r, g, b = rgb[..., 0], rgb[..., 1], rgb[..., 2]
    visible = rgba[..., 3] > 0

    red = visible & (sat > 0.35) & (r > g) & (r > b)
    if red.any():
        H, S, V = np.vectorize(colorsys.rgb_to_hsv)(r[red], g[red], b[red])
        bh, bs, bv = hsv(BRAND)
        # Brightness: the 75th percentile (the bag's lit faces, what the eye
        # reads as "the colour") lands on --brand; shadows and gloss scale
        # with it.
        s_scale = bs / np.median(S)
        v_scale = bv / np.percentile(V, 75)
        nr, ng, nb = np.vectorize(colorsys.hsv_to_rgb)(np.full_like(H, bh), np.clip(S * s_scale, 0, 1), np.clip(V * v_scale, 0, 1))
        out[red, 0], out[red, 1], out[red, 2] = nr, ng, nb

    dark = visible & ~red & (mx < 0.45) & (sat > 0.15) & (b >= r)  # the navy lettering and its bevel
    if dark.any():
        lum = rgb[dark].mean(1)
        ref = np.median(lum)
        for tgt, rows in ((text_latin, None), (text_arabic, text_rows)):
            mask = dark.copy()
            if rows is not None:
                rr = np.zeros_like(mask)
                rr[rows[0]:rows[1]] = True
                mask &= rr
            elif text_rows is not None:
                rr = np.ones_like(mask)
                rr[text_rows[0]:text_rows[1]] = False
                mask &= rr
            if mask.any():
                l = rgb[mask].mean(1)
                k = np.clip(l / ref, 0.4, 2.2)[:, None]
                out[mask, :3] = np.clip(np.array(tgt) / 255 * k, 0, 1)
    return out


def to_image(a: np.ndarray) -> Image.Image:
    return Image.fromarray((np.clip(a, 0, 1) * 255).round().astype(np.uint8), "RGBA")


def trim(im: Image.Image, pad: int = 0) -> Image.Image:
    box = im.getchannel("A").point(lambda v: 255 if v > 8 else 0).getbbox()
    im = im.crop(box)
    if pad:
        c = Image.new("RGBA", (im.width + 2 * pad, im.height + 2 * pad), (0, 0, 0, 0))
        c.paste(im, (pad, pad))
        im = c
    return im


def square(im: Image.Image, size: int, fill=None, scale: float = 1.0) -> Image.Image:
    """im centred on a size×size canvas, its longer side scale×size."""
    c = Image.new("RGBA", (size, size), (*fill, 255) if fill else (0, 0, 0, 0))
    k = size * scale / max(im.size)
    m = im.resize((max(1, round(im.width * k)), max(1, round(im.height * k))), Image.LANCZOS)
    c.alpha_composite(m, ((size - m.width) // 2, (size - m.height) // 2))
    return c


def tint(im: Image.Image, colour) -> Image.Image:
    """Same shape, one colour (keeps alpha): text on dark backgrounds."""
    a = np.asarray(im).astype(np.float64) / 255
    lum = a[..., :3].mean(2, keepdims=True)
    ref = np.median(lum[a[..., 3] > 0.5]) if (a[..., 3] > 0.5).any() else 0.5
    k = np.clip(0.75 + 0.25 * lum / max(ref, 1e-3), 0.6, 1.15)
    rgb = np.clip(np.array(colour) / 255 * k, 0, 1)
    return to_image(np.dstack([rgb, a[..., 3:]]))


def save(im: Image.Image, *path: str):
    p = os.path.join(ROOT, *path)
    os.makedirs(os.path.dirname(p), exist_ok=True)
    if p.endswith(".ico"):
        im.save(p, sizes=[(16, 16), (32, 32), (48, 48)])
    else:
        im.save(p, optimize=True)
    print("wrote", os.path.relpath(p, ROOT), im.size)


def main():
    src = Image.open(SRC)
    rgba = cut_out(src)
    a = rgba[..., 3]
    rows = np.where((a > 0.05).any(1))[0]
    # The mark sits above an empty row; the two wordmarks below it.
    empty = [y for y in range(rows[0], rows[-1]) if not (a[y] > 0.05).any()]
    split = empty[0]
    # Arabic line: the first empty-ish row band below "SOOQUNA" (its Q tail
    # dips lower, so look for the least-filled row in the lower text half).
    text = a[split + 1:]
    fill = (text > 0.05).sum(1)
    lo = len(fill) // 3
    arabic_start = split + 1 + lo + int(np.argmin(fill[lo: 2 * len(fill) // 3]))

    coloured = recolour(rgba, BRAND_DEEP, BRAND, (arabic_start, rgba.shape[0]))
    img = to_image(coloured)
    mark = trim(img.crop((0, 0, img.width, split)))
    words = trim(img.crop((0, split + 1, img.width, img.height)))
    latin = trim(img.crop((0, split + 1, img.width, arabic_start)))
    arabic = trim(img.crop((0, arabic_start, img.width, img.height)))
    stacked = trim(img)

    # On dark backgrounds (footer, CTA): white Latin, --brand-on-dark Arabic.
    latin_dark, arabic_dark = tint(latin, WHITE), tint(arabic, BRAND_ON_DARK)

    def lockup_h(lat, ara):
        """Mark on the left, the two wordmarks stacked on the right."""
        gap = round(mark.height * 0.08)
        tw = max(lat.width, ara.width)
        k = (mark.height * 0.86) / (lat.height + ara.height + gap)
        lat2 = lat.resize((round(lat.width * k), round(lat.height * k)), Image.LANCZOS)
        ara2 = ara.resize((round(ara.width * k), round(ara.height * k)), Image.LANCZOS)
        tw = max(lat2.width, ara2.width)
        space = round(mark.height * 0.16)
        c = Image.new("RGBA", (mark.width + space + tw, mark.height), (0, 0, 0, 0))
        c.alpha_composite(mark, (0, 0))
        th = lat2.height + ara2.height + round(gap * k)
        y = (mark.height - th) // 2
        x = mark.width + space
        c.alpha_composite(lat2, (x, y))
        c.alpha_composite(ara2, (x + (tw - ara2.width) // 2, y + lat2.height + round(gap * k)))
        return c

    def lockup_v(lat, ara):
        gap = round(lat.height * 0.12)
        w = max(mark.width, lat.width, ara.width)
        c = Image.new("RGBA", (w, mark.height + gap * 2 + lat.height + ara.height), (0, 0, 0, 0))
        c.alpha_composite(mark, ((w - mark.width) // 2, 0))
        c.alpha_composite(lat, ((w - lat.width) // 2, mark.height + gap))
        c.alpha_composite(ara, ((w - ara.width) // 2, mark.height + gap * 2 + lat.height))
        return c

    horizontal, horizontal_dark = lockup_h(latin, arabic), lockup_h(latin_dark, arabic_dark)
    stacked_dark = lockup_v(latin_dark, arabic_dark)

    # ---- masters ----
    save(square(mark, 1024, scale=0.9), "brand", "sooquna-mark.png")
    save(stacked, "brand", "sooquna-logo-stacked.png")
    save(stacked_dark, "brand", "sooquna-logo-stacked-on-dark.png")
    save(horizontal, "brand", "sooquna-logo-horizontal.png")
    save(horizontal_dark, "brand", "sooquna-logo-horizontal-on-dark.png")
    save(words, "brand", "sooquna-wordmark.png")

    # ---- icons ----
    # Small sizes: the mark fills more of the square (it has to read at 16px).
    fav = lambda n: square(mark, n, scale=0.96)
    ico = fav(48)
    ico.save(os.path.join(ROOT, "web/marketing/public/favicon.ico"), sizes=[(16, 16), (32, 32), (48, 48)])
    print("wrote web/marketing/public/favicon.ico")
    for base in ("web/marketing/public", "web/admin/public", "internal/auth/static/brand"):
        save(fav(16), base, "favicon-16.png")
        save(fav(32), base, "favicon-32.png")
        save(fav(48), base, "favicon-48.png")
        # Apple draws touch icons on an opaque square with its own rounding.
        save(square(mark, 180, BG, 0.78), base, "apple-touch-icon.png")
        if base != "internal/auth/static/brand":
            fav(48).save(os.path.join(ROOT, base, "favicon.ico"), sizes=[(16, 16), (32, 32), (48, 48)])
            save(square(mark, 192, scale=0.9), base, "icon-192.png")
            save(square(mark, 512, scale=0.9), base, "icon-512.png")
            # Maskable: the platform may crop to a circle; keep the mark in the safe zone.
            save(square(mark, 512, BG, 0.62), base, "icon-maskable-512.png")
    save(square(mark, 96, scale=0.94), "internal/auth/static/brand", "mark.png")
    # Lockups at twice their display height (crisp on high-density screens).
    h = lambda im, px: im.resize((round(im.width * px / im.height), px), Image.LANCZOS)
    save(h(horizontal, 80), "internal/auth/static/brand", "logo-horizontal.png")   # sign-in card, 40px
    save(h(horizontal, 72), "web/admin/public", "logo-horizontal.png")             # admin top bar, 36px
    save(square(mark, 64, scale=0.96), "web/admin/public", "mark.png")              # admin, phones

    # ---- the ops desktop app (Tauri bundle icons), when it's checked out ----
    tauri = os.path.join(ROOT, "ops-desktop", "src-tauri", "icons")
    if os.path.isdir(tauri):
        app = lambda n: square(mark, n, scale=0.88)
        save(app(32), "ops-desktop/src-tauri/icons", "32x32.png")
        save(app(128), "ops-desktop/src-tauri/icons", "128x128.png")
        save(app(256), "ops-desktop/src-tauri/icons", "128x128@2x.png")
        save(app(512), "ops-desktop/src-tauri/icons", "icon.png")
        app(256).save(os.path.join(tauri, "icon.ico"), sizes=[(16, 16), (24, 24), (32, 32), (48, 48), (64, 64), (128, 128), (256, 256)])
        app(1024).save(os.path.join(tauri, "icon.icns"))
        print("wrote ops-desktop/src-tauri/icons/icon.ico, icon.icns")

    # ---- the website's header, footer and share images ----
    site = "web/marketing/src/assets/brand"
    save(trim(mark), site, "mark.png")
    save(horizontal, site, "logo-horizontal.png")
    save(horizontal_dark, site, "logo-horizontal-on-dark.png")
    save(stacked, site, "logo-stacked.png")
    save(h(horizontal_dark, 168), site, "og-lockup-on-dark.png")  # share images (84px tall, 2x)
    # The docs header (Starlight shows its logo as is, at 40px: 2x).
    save(h(horizontal, 80), site, "docs-logo.png")
    save(h(horizontal_dark, 80), site, "docs-logo-on-dark.png")


if __name__ == "__main__":
    main()
