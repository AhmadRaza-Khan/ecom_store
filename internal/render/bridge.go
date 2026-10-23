package render

import (
	"encoding/json"
	"net/url"
)

// designBridge is the visual editor's script inside the preview (specs 20
// §2): hover outlines and click-to-select, section drag handles, live
// section swaps, and design-mode navigation. It talks to the admin only, by
// postMessage with the origin checked both ways; it never evals anything.
func (st *state) designBridge() string {
	u, err := url.Parse(st.r.cfg.AdminURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "" // no admin origin configured: no messaging
	}
	cfg, _ := json.Marshal(map[string]any{
		"admin": u.Scheme + "://" + u.Host, "token": st.designToken, "pageType": st.pageType,
		"template": st.templatePath(st.templateName, st.templateSuffix),
	})
	return `<script>(function(C){` + bridgeJS + `})(` + safeJSON(cfg) + `);</script>`
}

const bridgeJS = `
if (window.parent === window) return;
var post = function (m) { m.source = "sooquna-preview"; parent.postMessage(m, C.admin); };
var withToken = function (href) { var u = new URL(href, location.href); u.searchParams.set("design_token", C.token); return u; };
var inspect = true, hovered = null, selected = null, dragId = null, wanted = null;

function mk(css) { var d = document.createElement("div"); d.setAttribute("data-sooquna-ui", ""); d.style.cssText = "position:fixed;z-index:2147483646;pointer-events:none;box-sizing:border-box;" + css; document.documentElement.appendChild(d); return d; }
var hoverBox = mk("border:1px dashed #8A1538;display:none");
var selBox = mk("border:2px solid #8A1538;display:none");
var label = mk("background:#8A1538;color:#fff;font:600 11px/1 system-ui,sans-serif;padding:4px 6px;border-radius:4px;display:none");
var line = mk("height:3px;background:#8A1538;border-radius:2px;display:none");
var bar = mk("display:none;gap:2px;pointer-events:auto;background:#fff;border:1px solid #D4D4D8;border-radius:8px;padding:2px;box-shadow:0 4px 16px rgba(0,0,0,.12)");
function btn(txt, title) { var b = document.createElement("button"); b.type = "button"; b.textContent = txt; b.title = title; b.setAttribute("aria-label", title); b.style.cssText = "all:unset;cursor:pointer;width:24px;height:24px;display:flex;align-items:center;justify-content:center;border-radius:6px;font:14px/1 system-ui;color:#111"; b.onmouseenter = function () { b.style.background = "#F8EEF1"; }; b.onmouseleave = function () { b.style.background = ""; }; bar.appendChild(b); return b; }
var handle = btn("⠿", "Drag to move"); handle.style.cursor = "grab"; handle.style.touchAction = "none";
var up = btn("↑", "Move up"), down = btn("↓", "Move down");
var barFor = null;

function target(el) {
  if (!el || !el.closest) return null;
  if (el.closest("[data-sooquna-ui]")) return null;
  var s = el.closest("[data-section-id]"); var b = el.closest("[data-block-id][data-block-section]");
  return b && s && s.contains(b) ? b : s;
}
function sectionOf(el) { return el && el.closest ? el.closest("[data-section-id]") : null; }
function place(box, el) {
  if (!el || !document.contains(el)) { box.style.display = "none"; return null; }
  var r = el.getBoundingClientRect();
  box.style.display = "block"; box.style.top = r.top + "px"; box.style.left = r.left + "px"; box.style.width = r.width + "px"; box.style.height = r.height + "px";
  return r;
}
function nameOf(el) { return el.dataset.blockId ? (el.dataset.blockType || "Block") : (el.dataset.sectionName || "Section"); }
function layout() {
  if (!inspect) { hoverBox.style.display = selBox.style.display = label.style.display = bar.style.display = "none"; return; }
  var r = place(hoverBox, hovered && hovered !== selected ? hovered : null);
  place(selBox, selected);
  var lead = hovered || selected;
  var lr = lead && document.contains(lead) ? lead.getBoundingClientRect() : null;
  if (lr) { label.textContent = nameOf(lead); label.style.display = "block"; label.style.top = Math.max(lr.top - 20, 0) + "px"; label.style.left = lr.left + "px"; } else label.style.display = "none";
  var s = sectionOf(lead);
  if (s && document.contains(s)) {
    var sr = s.getBoundingClientRect(); barFor = s;
    bar.style.display = "flex"; bar.style.top = Math.max(sr.top + 6, 6) + "px"; bar.style.left = Math.max(sr.right - 92, 6) + "px";
  } else bar.style.display = "none";
}
// choose moves the selection and tells the theme, with the theme editor's
// events (sooquna:section:select, sooquna:block:select and their
// deselects) so a slider can show the chosen slide.
function fire(el, name) {
  if (!el || !document.contains(el)) return;
  var block = !!el.dataset.blockId, section = el.closest("[data-section-id]");
  var detail = { sectionId: el.dataset.blockSection || (section && section.dataset.sectionId), blockId: block ? el.dataset.blockId : undefined, load: false };
  el.dispatchEvent(new CustomEvent("sooquna:" + (block ? "block" : "section") + ":" + name, { detail: detail, bubbles: true }));
}
function choose(el) {
  if (el === selected) return;
  fire(selected, "deselect");
  selected = el;
  fire(selected, "select");
}
function sel(sectionId, blockId) {
  var s = document.querySelector('[data-section-id="' + CSS.escape(sectionId) + '"]');
  if (!s) return null;
  if (blockId) { var b = s.querySelector('[data-block-id="' + CSS.escape(blockId) + '"]'); if (b) return b; }
  return s;
}

// Over the editor's own toolbar the hovered section stays: moving onto its
// drag handle or arrows must not hide them.
document.addEventListener("mousemove", function (e) { if (!inspect || dragId) return; if (e.target.closest && e.target.closest("[data-sooquna-ui]")) return; var t = target(e.target); if (t !== hovered) { hovered = t; layout(); } }, true);
document.addEventListener("mouseleave", function () { hovered = null; layout(); });
addEventListener("scroll", layout, true); addEventListener("resize", layout);

document.addEventListener("click", function (e) {
  if (e.target.closest && e.target.closest("[data-sooquna-ui]")) return;
  if (inspect) {
    var t = target(e.target);
    if (t) {
      e.preventDefault(); e.stopPropagation(); choose(t); layout();
      wanted = { sectionId: t.dataset.sectionId || t.dataset.blockSection, blockId: t.dataset.blockId || null };
      post({ type: "select", sectionId: (t.dataset.sectionId || t.dataset.blockSection), blockId: t.dataset.blockId || null });
      return;
    }
  }
  var a = e.target.closest && e.target.closest("a[href]");
  if (!a) return;
  var u = new URL(a.getAttribute("href"), location.href);
  if (u.origin !== location.origin || a.target === "_blank") { e.preventDefault(); return; }
  if (u.pathname === location.pathname && u.search === location.search && u.hash) return;
  e.preventDefault(); location.href = withToken(u.href).toString();
}, true);
document.addEventListener("submit", function (e) {
  var f = e.target;
  if ((f.method || "get").toLowerCase() !== "get") { e.preventDefault(); return; }
  var i = document.createElement("input"); i.type = "hidden"; i.name = "design_token"; i.value = C.token; f.appendChild(i);
}, true);

up.onclick = function () { if (barFor) post({ type: "move", sectionId: barFor.dataset.sectionId, delta: -1 }); };
down.onclick = function () { if (barFor) post({ type: "move", sectionId: barFor.dataset.sectionId, delta: 1 }); };
var group = function (id) { return id.indexOf("template--") === 0 ? "template" : id.split("__")[0]; };
// Dragging a section by its handle: pointer events with capture (mouse,
// touch and pen alike; native drag and drop doesn't start from a button in
// every browser). A line shows where it lands; near the top or bottom edge
// the page scrolls; Escape cancels.
var lastY = 0, lastX = 0, scroller = 0;
// Off its own group (over the header, the footer, a gap), the nearest
// section of the group takes the drop: past the last one means "at the end".
function overAt(x, y) {
  var s = sectionOf(document.elementFromPoint(x, y));
  if (!s || group(s.dataset.sectionId) !== group(dragId)) {
    s = null;
    var best = Infinity;
    document.querySelectorAll("[data-section-id]").forEach(function (c) {
      if (group(c.dataset.sectionId) !== group(dragId)) return;
      var b = c.getBoundingClientRect(), d = y < b.top ? b.top - y : y > b.bottom ? y - b.bottom : 0;
      if (b.height > 0 && d < best) { best = d; s = c; }
    });
  }
  if (!s || s === dragged) { line.style.display = "none"; line.dataset.target = ""; return; }
  var r = s.getBoundingClientRect(), after = y > r.top + r.height / 2;
  line.style.display = "block"; line.style.left = r.left + "px"; line.style.width = r.width + "px"; line.style.top = (after ? r.bottom : r.top) - 1 + "px";
  line.dataset.target = s.dataset.sectionId; line.dataset.place = after ? "after" : "before";
}
function autoscroll() {
  if (!dragId) { scroller = 0; return; }
  var edge = 64, v = lastY < edge ? -(edge - lastY) / 3 : lastY > innerHeight - edge ? (lastY - innerHeight + edge) / 3 : 0;
  if (v) { scrollBy(0, v); overAt(lastX, lastY); }
  scroller = requestAnimationFrame(autoscroll);
}
function endDrag(drop) {
  if (!dragId) return;
  var id = dragId, tgt = line.dataset.target, place = line.dataset.place;
  if (dragged) dragged.style.opacity = "";
  dragId = null; dragged = null; line.style.display = "none"; line.dataset.target = "";
  bar.style.pointerEvents = "auto"; handle.style.cursor = "grab"; document.documentElement.style.cursor = "";
  cancelAnimationFrame(scroller); scroller = 0;
  if (drop && tgt && tgt !== id) post({ type: "move", sectionId: id, targetId: tgt, place: place });
  layout();
}
var dragged = null;
handle.addEventListener("pointerdown", function (e) {
  if (!barFor || e.button !== 0) return;
  e.preventDefault(); e.stopPropagation();
  dragId = barFor.dataset.sectionId; dragged = barFor; dragged.style.opacity = "0.5";
  lastX = e.clientX; lastY = e.clientY;
  try { handle.setPointerCapture(e.pointerId); } catch (x) {}
  bar.style.pointerEvents = "none"; handle.style.cursor = "grabbing"; document.documentElement.style.cursor = "grabbing";
  hoverBox.style.display = label.style.display = "none";
  scroller = requestAnimationFrame(autoscroll);
});
handle.addEventListener("pointermove", function (e) { if (!dragId) return; lastX = e.clientX; lastY = e.clientY; overAt(lastX, lastY); });
handle.addEventListener("pointerup", function () { endDrag(true); });
handle.addEventListener("pointercancel", function () { endDrag(false); });
handle.addEventListener("lostpointercapture", function () { endDrag(false); });
document.addEventListener("keydown", function (e) { if (e.key === "Escape" && dragId) { e.preventDefault(); endDrag(false); } }, true);

function rerender(id) {
  var u = withToken(location.href); u.searchParams.set("section_id", id); u.hash = "";
  return fetch(u.toString(), { credentials: "same-origin" }).then(function (r) { if (!r.ok) throw r.status; return r.text(); }).then(function (html) {
    var old = document.getElementById("sooquna-section-" + id);
    var t = document.createElement("template"); t.innerHTML = html.trim();
    var n = t.content.firstElementChild;
    if (!old || !n) return reload();
    n.querySelectorAll("script").forEach(function (s) { var c = document.createElement("script"); for (var i = 0; i < s.attributes.length; i++) c.setAttribute(s.attributes[i].name, s.attributes[i].value); c.textContent = s.textContent; s.replaceWith(c); });
    old.replaceWith(n);
    var stale = selected && !document.contains(selected);
    document.dispatchEvent(new CustomEvent("sooquna:section:load", { detail: { sectionId: id }, bubbles: true }));
    // A block added a moment ago only exists now: select what the editor asked for.
    if (wanted && wanted.sectionId === id) { if (stale) selected = null; choose(sel(wanted.sectionId, wanted.blockId)); }
    layout(); post({ type: "rendered", sectionId: id });
  }).catch(reload);
}
function reload() { try { sessionStorage.setItem("sooquna:scroll", String(scrollY)); } catch (x) {} location.reload(); }
try { var y = sessionStorage.getItem("sooquna:scroll"); if (y) { sessionStorage.removeItem("sooquna:scroll"); addEventListener("load", function () { scrollTo(0, +y); }); } } catch (x) {}

addEventListener("message", function (e) {
  if (e.origin !== C.admin || e.source !== parent) return;
  var d = e.data;
  if (!d || d.source !== "sooquna-editor" || typeof d.type !== "string") return;
  if (d.type === "rerender" && typeof d.sectionId === "string") rerender(d.sectionId);
  else if (d.type === "reload") reload();
  else if (d.type === "inspector") { inspect = !!d.on; layout(); }
  else if (d.type === "select" && typeof d.sectionId === "string") {
    wanted = { sectionId: d.sectionId, blockId: typeof d.blockId === "string" ? d.blockId : null };
    choose(sel(wanted.sectionId, wanted.blockId));
    if (selected && d.scroll) selected.scrollIntoView({ block: "center", behavior: "smooth" });
    layout();
  } else if (d.type === "hover") { hovered = typeof d.sectionId === "string" ? sel(d.sectionId, typeof d.blockId === "string" ? d.blockId : null) : null; layout(); }
});
var path = new URL(location.href); path.searchParams.delete("design_token");
post({ type: "ready", template: C.template, pageType: C.pageType, path: path.pathname + path.search });
`
