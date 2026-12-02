// Sooquna storefront: loads <model-viewer> (specs-v2/68) only when a 3D
// model is about to be seen (200px before it scrolls into view) or is
// touched, so product pages pay nothing for it until then. Decoders are
// served from here too, never from a third-party CDN.
const base = new URL("./", import.meta.url).href;
self.ModelViewerElement = Object.assign(self.ModelViewerElement || {}, {
  dracoDecoderLocation: base + "draco/",
  ktx2TranscoderLocation: base + "basis/",
});

let loading;
const load = () => (loading ||= import(base + "model-viewer.min.js"));

const seen = new WeakSet();
const io = "IntersectionObserver" in self
  ? new IntersectionObserver((entries) => {
      if (entries.some((e) => e.isIntersecting)) {
        load();
        io.disconnect();
      }
    }, { rootMargin: "200px" })
  : null;

function watch(root) {
  root.querySelectorAll("model-viewer").forEach((el) => {
    if (seen.has(el)) return;
    seen.add(el);
    if (io) io.observe(el);
    else load();
    el.addEventListener("pointerdown", load, { once: true });
    el.addEventListener("focusin", load, { once: true });
  });
}

watch(document);
// Sections swapped in later (variant changes, quick view, the theme editor).
new MutationObserver(() => watch(document)).observe(document.documentElement, { childList: true, subtree: true });
