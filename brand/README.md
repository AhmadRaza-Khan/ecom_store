# Sooquna brand assets

Everything here is generated from `source/logo.jpeg` (the bag-and-S mark
with SOOQUNA / سوقنا) by `build.py`, recoloured onto the site palette:
reds onto `--brand` `#8A1538`, lettering onto `--brand-deep` `#4D0B22`
(`web/marketing/src/styles/tokens.css`).

```sh
python3 brand/build.py   # needs Pillow and numpy; run only when the source changes
```

| File | Use |
|---|---|
| `sooquna-mark.png` | The mark alone (no text): app icons, avatars, social profile pictures |
| `sooquna-logo-horizontal.png` | Mark + SOOQUNA + سوقنا side by side: headers, documents |
| `sooquna-logo-horizontal-on-dark.png` | The same for dark backgrounds (white / `--brand-on-dark` lettering) |
| `sooquna-logo-stacked.png` | The original stacked layout: splash screens, print |
| `sooquna-logo-stacked-on-dark.png` | Stacked, for dark backgrounds |
| `sooquna-wordmark.png` | SOOQUNA + سوقنا without the mark |

The script also writes the icons each app serves:
- `web/marketing/public`: favicons (`.ico`, 16/32/48 px), touch icon, 192/512 and maskable icons;
- `web/marketing/src/assets/brand`: header, footer and share-image lockups;
- `web/admin/public`: favicons, touch icon, app icons, top-bar logo;
- `internal/auth/static/brand`: favicons, touch icon, and the sign-in card logo;
- `ops-desktop/src-tauri/icons`: the desktop app's icons, when that folder exists.
