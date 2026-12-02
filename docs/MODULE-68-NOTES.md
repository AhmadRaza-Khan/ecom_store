# V2 module 68: 3D models and AR (build notes)

Spec: `specs-v2/68_3d_ar_media.txt`. Deferred items are also in `docs/DEFERRED.md`.

## Where things are

- **Migration** `202612030093_3d_media.sql`: `model_metadata` (per GLB asset: vertices, triangles, uploaded and
  optimized size, dimensions in metres, `has_usdz`, the validation report) and `product_media.sources`
  (`{"usdz_asset_id": …}`, the merchant's own USDZ). sqlc regenerated (it also caught up models from earlier
  migrations; generated code only).
- **Uploads** (`internal/media`): `.glb` and `.usdz` (sniffed: a zip whose first entry is a USD layer) for library and
  product media, up to 50 MB. Browsers send no type for these files, so the type comes from the extension when none
  is declared (the content is still sniffed on completion).
- **Pipeline** (`internal/media/mediaproc`):
  - `glb.go` `InspectGLB`: container, chunks and bounds of every buffer view and accessor; nothing loaded from
    outside the file (buffers or images by URL are refused); required extensions limited to what browsers' viewers
    support; vertex/triangle counts per placed mesh; world-space bounding box (node TRS/matrix), so dimensions; at
    most 5M vertices (warning over 500k), warnings for odd units and animations.
  - `model.go` `storeModel`: stores the GLB as served media (not a download); with `MODEL3D_URL` set, calls the
    model service for an optimized copy (kept only if smaller and still valid, variant `glb`), a poster (variant
    `poster` at 1600 px plus WebP widths), and a USDZ (variant `usdz`). A failing service never fails the upload:
    the model is shown as uploaded and the report says so. USDZ uploads are checked (paths, unpacked size).
  - The transform server resizes a model's or video's poster (`/t/…` for model and video assets).
- **Model service** `deploy/model3d` (Node 24, Chromium): `POST /optimize` (glTF Transform: dedup, instance,
  flatten, join, weld, resample, prune, WebP textures at most 2048 px, meshopt), `POST /poster?size=` (three.js in
  headless Chromium with software WebGL, model-viewer's default angle), `POST /usdz` (three.js USDZExporter). One job
  at a time; the page can only reach the service itself. `npm test` (with `CHROMIUM_PATH`) runs all three on a
  generated textured model. Image `sooquna-model3d` is built by the release workflow; compose profile `model3d`
  (off by default), `MODEL3D_URL` on the worker; `deploy.sh` keeps it at the release version when it runs.
- **API** (`internal/catalog`): media take `usdz_asset_id` (POST media, product `media[]`, PATCH media with `""` to
  remove); a USDZ alone isn't product media. Model media carry `model`: `glb_url` (optimized when there is one),
  `usdz_url` (the merchant's first), `poster_url`, vertices, triangles, sizes, dimensions, warnings. The USDZ counts
  as used by the product.
- **Storefront** (`internal/render/model3d.go`): Liquid `model` and `video` media objects (sources, preview_image:
  the poster, else the product's first photo), `external_video.external_id` is now the real id; filters
  `media_tag`, `model_viewer_tag`, `video_tag`, `external_video_url` (youtube-nocookie, Vimeo `dnt`),
  `external_video_tag`. `<model-viewer>` 4.4.0 and the Draco/Basis decoders are embedded and served at
  `/cdn/sooquna/3d/<hash>/` (immutable); `model_viewer_tag` adds a small module (`loader.js`) once per page that
  imports the viewer only when a model is 200 px from the viewport or touched. Pages without a model load nothing.
  The poster is an `<img slot="poster">` with srcset (the LCP image when the model comes first).
- **Themes** (all four): the gallery renders video files and models (AR on), thumbnails show the poster with a cube
  or play badge, external videos use `external_video_url` (Vimeo now works). Versions: Sahil 1.3.0, others 1.2.0.
- **Admin**: the media card marks models (3D badge), opens a model dialog (live preview with `@google/model-viewer`
  as a lazy chunk, file and optimized size, vertices, real size in cm, warnings, iOS source with add/replace/remove
  USDZ), and a star to make any media first. Dropping a `.usdz` attaches it to the model without one. CSP: admin
  `connect-src` adds the assets domain, `script-src` adds `'wasm-unsafe-eval'` (decoders).
- **Help**: `products/3d-models` (en/ar), linked from `products/photos`.

## Decisions

- **The USDZ is made in the model service with three.js, not Blender or USD tools.** It runs in the same Chromium as
  the poster, so one image does both. Without the service, `<model-viewer>` builds the USDZ on the iPhone itself.
- **Meshopt and WebP**, not Draco and KTX2: meshopt decodes quickly and is bundled in model-viewer; WebP needs no
  extra binaries. The storefront still decodes Draco and KTX2 in uploaded models.
- **Posters are square renders at model-viewer's default camera**, so the swap from poster to viewer doesn't jump.
- **The model service is opt-in.** It needs about 1 GB of RAM and Chromium; without it models still work (as
  uploaded), which keeps the default deployment small.
- **Assets CORS**: model-viewer fetches models, so the public bucket needs a GET CORS rule (dev compose sets it;
  production is in PRE-LAUNCH).

## Acceptance

- The 30 MB → under 8 MB target depends on the model: the service's own test cuts a model with a 2560 px texture
  to a 2048 px WebP with meshopt geometry. Checking a real test set of merchant models, and AR on an iPhone and an
  Android phone, is in PRE-LAUNCH (needs devices).
- Pages without 3D media load no viewer bytes (tested: `TestModelMedia`).
