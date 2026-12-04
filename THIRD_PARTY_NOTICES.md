# Third-party notices

Data and code from other projects that ship with Sooquna, with the notices
their licences require.

## Product taxonomy

`internal/catalog/taxonomy/categories_en.txt.gz` is derived from the
Shopify Product Taxonomy (https://github.com/Shopify/product-taxonomy),
reformatted (category ids without their prefix).

MIT License

Copyright (c) Shopify Inc.

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

## 3D model viewer and decoders

The storefront serves these files from `internal/render/static/model-viewer/`
(the admin's 3D preview copies the decoders to `web/admin/public/model-viewer/`
and bundles model-viewer from npm):

- `model-viewer.min.js`: `<model-viewer>` 4.4.0 (https://github.com/google/model-viewer),
  Copyright Google LLC, Apache License 2.0 (`LICENSE-model-viewer`). It bundles
  three.js (https://github.com/mrdoob/three.js), Copyright © 2010-2025 three.js
  authors, MIT License (`LICENSE-three`).
- `draco/`: the Draco mesh decoder (https://github.com/google/draco), as shipped
  with three.js r183, Copyright Google LLC, Apache License 2.0.
- `basis/`: the Basis Universal transcoder
  (https://github.com/BinomialLLC/basis_universal), as shipped with three.js r183,
  Copyright Binomial LLC, Apache License 2.0.

The 3D model service (`deploy/model3d`) uses glTF Transform (MIT), meshoptimizer
(MIT), the Draco decoder (Apache 2.0), sharp (Apache 2.0), Puppeteer (Apache 2.0),
three.js (MIT) and Chromium, installed from npm and Debian at build time.

## Payment provider and courier logos

`web/admin/src/assets/app-logos/` holds the logos of the payment providers and
couriers Sooquna connects to, shown on their tiles in the App Store to say
which service an app connects. They are trademarks of their owners, used only
to identify their services; Sooquna claims no right in them and they aren't
covered by Sooquna's licence. Each was taken from the owner's own website or
official app icon and resized to 128 px:

| File | Owner | Source |
|---|---|---|
| `skipcash.png` | SkipCash | SkipCash app icon (App Store) |
| `qnb.png` | Qatar National Bank | the QNB logo (Wikimedia Commons) on white |
| `sadad.png` | Sadad Payment Solutions | Sadad QA app icon (App Store) |
| `myfatoorah.png` | MyFatoorah | myfatoorah.com site icon |
| `tap.png` | Tap Payments | tap.company site icon |
| `paylater.png` | PayLater | paylaterapp.com site icon |
| `tabby.png` | Tabby | tabby.ai site icon |
| `tamara.png` | Tamara | tamara.co site icon |
| `aramex.png` | Aramex | Aramex app icon (App Store) |
| `dhl_express.png` | DHL | the DHL logo on DHL yellow |
| `nbox.png` | NBOX | nbox.qa site icon |

Replace a file when its owner changes its brand, or remove it if the owner asks.
