// Setting inputs of the visual editor (specs 20 §2–3): one control per
// schema setting type, the shared link picker, and the file/resource pickers.
import { lazy, Suspense, useEffect, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { ExternalLink, Hash, ImagePlus, Link2, Search, TriangleAlert, Upload, X } from "lucide-react";
import { useI18n } from "../../../lib/i18n";
import { uploadFile, thumbOf } from "../../../lib/upload";
import { Button, cx, Input, Modal, Select, Skeleton, Textarea } from "../../../components/ui";
import type { Key } from "../../../locales/en";
import { GenerateButton } from "../../../components/Generate";
import type { EditorApi, FileAsset, LinkTarget, Setting } from "./api";

const RichText = lazy(() => import("../../../components/RichText"));

export type FieldCtx = { api: EditorApi; storeId: string; canEditCode: boolean; customPages: string[]; remount: number };

const labelOf = (s: Setting) => s.label || s.id || "";

export function SettingField({ def, value, onChange, ctx, siblings }: {
  def: Setting; value: unknown; onChange: (v: unknown) => void; ctx: FieldCtx; siblings?: Record<string, unknown>;
}) {
  const { t } = useI18n();
  const id = `set-${def.id}`;
  if (def.type === "header") return <h3 className="pt-3 text-[13px] font-semibold uppercase tracking-wide text-ink-subtle">{def.content}</h3>;
  if (def.type === "paragraph") return <p className="text-[13px] text-ink-muted">{def.content}</p>;
  const str = typeof value === "string" ? value : value == null ? "" : String(value);
  // Text settings get "Generate" (specs-v2/54): the section's other text
  // goes along so the copy fits it.
  const generate = ["text", "inline_richtext", "textarea", "richtext"].includes(def.type) && (
    <GenerateButton feature="section_text" context={{ setting: labelOf(def), kind: def.type, current: str, info: def.info ?? "",
      section_text: Object.fromEntries(Object.entries(siblings ?? {}).filter(([k, v]) => k !== def.id && typeof v === "string" && v.length < 500)) }}
      onUse={(f) => onChange(String(f.text ?? ""))} />
  );
  const wrap = (control: React.ReactNode, inline = false) => (
    <div className={cx("space-y-1.5", inline && "flex items-center justify-between gap-3 space-y-0")}>
      {generate ? <div className="flex items-center justify-between gap-2"><label htmlFor={id} className="block text-[13px] font-medium text-ink">{labelOf(def)}</label>{generate}</div>
        : <label htmlFor={id} className="block text-[13px] font-medium text-ink">{labelOf(def)}</label>}
      {control}
      {def.info && !inline && <p className="text-xs text-ink-muted">{def.info}</p>}
    </div>
  );
  switch (def.type) {
    case "text":
      return wrap(<Input id={id} value={str} placeholder={def.placeholder} onChange={(e) => onChange(e.target.value)} />);
    case "inline_richtext":
      return wrap(<Input id={id} value={str} placeholder={def.placeholder} onChange={(e) => onChange(e.target.value)} />);
    case "textarea":
      return wrap(<Textarea id={id} rows={3} value={str} onChange={(e) => onChange(e.target.value)} />);
    case "richtext":
      return wrap(
        <div className="rounded-[10px] border border-line-strong bg-white">
          <Suspense fallback={<Skeleton lines={2} />}>
            <RichText key={`${def.id}-${ctx.remount}`} value={str} label={labelOf(def)} onChange={(html) => onChange(html)} />
          </Suspense>
        </div>,
      );
    case "html":
    case "liquid":
      return wrap(<>
        <Textarea id={id} rows={6} dir="ltr" className="font-mono text-xs" value={str} readOnly={!ctx.canEditCode} onChange={(e) => onChange(e.target.value)} />
        {!ctx.canEditCode && <p className="text-xs text-ink-muted">{t("ve.code_setting_locked")}</p>}
      </>);
    case "number":
      return wrap(<Input id={id} type="number" dir="ltr" value={str} min={def.min} max={def.max} step={def.step}
        onChange={(e) => onChange(e.target.value === "" ? null : Number(e.target.value))} />);
    case "range": {
      const n = typeof value === "number" ? value : Number(def.default ?? def.min ?? 0);
      return wrap(
        <div className="flex items-center gap-3">
          <input id={id} type="range" className="flex-1 accent-brand" min={def.min} max={def.max} step={def.step ?? 1} value={n} onChange={(e) => onChange(Number(e.target.value))} />
          <span className="w-16 text-end font-mono text-xs text-ink-muted" dir="ltr">{n}{def.unit ?? ""}</span>
        </div>,
      );
    }
    case "checkbox":
      return (
        <label className="flex items-start justify-between gap-3 text-[13px]">
          <span><span className="font-medium text-ink">{labelOf(def)}</span>{def.info && <span className="block text-xs text-ink-muted">{def.info}</span>}</span>
          <input type="checkbox" className="mt-0.5 size-4" checked={value === true} onChange={(e) => onChange(e.target.checked)} />
        </label>
      );
    case "select":
      return wrap(<Select id={id} value={str} onChange={(e) => onChange(e.target.value)}>
        {(def.options ?? []).map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
      </Select>);
    case "radio":
      return wrap(<div className="space-y-1.5" role="radiogroup">
        {(def.options ?? []).map((o) => (
          <label key={o.value} className="flex items-center gap-2 text-[13px]"><input type="radio" checked={str === o.value} onChange={() => onChange(o.value)} />{o.label}</label>
        ))}
      </div>);
    case "text_alignment":
      return wrap(<div className="inline-flex rounded-full bg-muted p-1" role="radiogroup">
        {(["left", "center", "right"] as const).map((a) => (
          <button key={a} type="button" role="radio" aria-checked={(str || def.default) === a} onClick={() => onChange(a)}
            className={cx("rounded-full px-3 py-1 text-xs", (str || def.default) === a ? "bg-white font-medium text-ink shadow-sm" : "text-ink-muted")}>{t(`ve.align.${a}` as Key)}</button>
        ))}
      </div>);
    case "color":
      return wrap(<ColorInput id={id} value={str} onChange={onChange} contrastWith={contrastPartner(def, siblings)} />);
    case "color_background":
      return wrap(<Input id={id} dir="ltr" value={str} placeholder="linear-gradient(…)" onChange={(e) => onChange(e.target.value)} />);
    case "url":
      return wrap(<LinkPicker value={value} onChange={onChange} ctx={ctx} />);
    case "image_picker":
      return wrap(<FilePicker value={str} onChange={onChange} ctx={ctx} kind="image" />);
    case "video":
      return wrap(<FilePicker value={str} onChange={onChange} ctx={ctx} kind="video" />);
    case "video_url":
      return wrap(<Input id={id} dir="ltr" value={str} placeholder="https://www.youtube.com/watch?v=…" onChange={(e) => onChange(e.target.value)} />);
    case "product": case "collection": case "blog": case "page": case "article":
      return wrap(<ResourcePicker type={def.type} value={str} onChange={onChange} ctx={ctx} />);
    case "product_list": case "collection_list":
      return wrap(<ResourceList type={def.type.replace("_list", "")} value={Array.isArray(value) ? (value as string[]) : []} onChange={onChange} ctx={ctx} />);
    case "link_list":
      return wrap(<MenuPicker id={id} value={str} onChange={onChange} ctx={ctx} />);
    case "custom_page":
      return wrap(<Select id={id} value={str} onChange={(e) => onChange(e.target.value)}>
        <option value="">{t("ve.none")}</option>
        {ctx.customPages.map((p) => <option key={p} value={p}>{p}</option>)}
      </Select>);
    case "font_picker":
      return wrap(<FontPicker id={id} value={str} onChange={onChange} />);
    default:
      return wrap(<Input id={id} value={str} onChange={(e) => onChange(e.target.value)} />);
  }
}

// ---------- colours (with WCAG contrast) ----------

// The text colour of a group is checked against its background: x_text ↔ x_background.
function contrastPartner(def: Setting, siblings?: Record<string, unknown>) {
  if (!def.id || !siblings) return undefined;
  const pairs: [RegExp, string][] = [[/(.*)text$/, "$1background"], [/(.*)accent_text$/, "$1accent"]];
  for (const [re, to] of pairs) {
    if (re.test(def.id)) {
      const other = siblings[def.id.replace(re, to)];
      if (typeof other === "string") return other;
    }
  }
  return undefined;
}

function luminance(hex: string) {
  const m = /^#?([0-9a-f]{3}|[0-9a-f]{6})/i.exec(hex);
  if (!m) return null;
  const h = m[1].length === 3 ? m[1].split("").map((c) => c + c).join("") : m[1];
  const [r, g, b] = [0, 2, 4].map((i) => parseInt(h.slice(i, i + 2), 16) / 255).map((c) => (c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4));
  return 0.2126 * r + 0.7152 * g + 0.0722 * b;
}
export function contrast(a: string, b: string) {
  const x = luminance(a), y = luminance(b);
  if (x === null || y === null) return null;
  return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05);
}

function ColorInput({ id, value, onChange, contrastWith }: { id: string; value: string; onChange: (v: string) => void; contrastWith?: string }) {
  const { t } = useI18n();
  const ratio = contrastWith && value ? contrast(value, contrastWith) : null;
  return (
    <div className="space-y-1">
      <div className="flex items-center gap-2">
        <input type="color" aria-label={id} value={/^#[0-9a-f]{6}$/i.test(value) ? value : "#000000"} onChange={(e) => onChange(e.target.value)}
          className="h-9 w-11 cursor-pointer rounded-md border border-line-strong bg-white p-1" />
        <Input id={id} dir="ltr" className="font-mono" value={value} onChange={(e) => onChange(e.target.value)} />
      </div>
      {ratio !== null && ratio < 4.5 && (
        <p className="flex items-center gap-1 text-xs text-warning"><TriangleAlert className="size-3.5" />{t("ve.low_contrast", { ratio: ratio.toFixed(1) })}</p>
      )}
    </div>
  );
}

// ---------- link picker (shared) ----------

const LINK_CATEGORIES = ["fixed", "product", "collection", "page", "custom_page", "blog", "article", "policy"] as const;
export type LinkValue = string | { type: string; id?: string; name?: string; value?: string; title?: string } | null;

export function linkLabel(v: unknown, t: (k: Key) => string): string {
  if (!v) return "";
  if (typeof v === "string") return v;
  const o = v as { type?: string; title?: string; name?: string; value?: string };
  return o.title || o.name || o.value || t(`ve.link.${o.type}` as Key) || "";
}

export function LinkPicker({ value, onChange, ctx }: { value: unknown; onChange: (v: LinkValue) => void; ctx: FieldCtx }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const label = linkLabel(value, t);
  return (
    <div className="flex items-center gap-1.5">
      <button type="button" onClick={() => setOpen(true)} className="flex h-9 min-w-0 flex-1 items-center gap-2 rounded-[10px] border border-line-strong bg-white px-3 text-start text-[13px] hover:border-brand">
        <Link2 className="size-3.5 shrink-0 text-ink-subtle" />
        <span className={cx("truncate", !label && "text-ink-subtle")} dir="auto">{label || t("ve.link_choose")}</span>
      </button>
      {label && <button type="button" aria-label={t("ve.clear")} onClick={() => onChange(null)} className="rounded p-1 text-ink-subtle hover:bg-muted hover:text-ink"><X className="size-3.5" /></button>}
      {open && <LinkDialog ctx={ctx} onClose={() => setOpen(false)} onPick={(v) => { onChange(v); setOpen(false); }} />}
    </div>
  );
}

function LinkDialog({ ctx, onClose, onPick }: { ctx: FieldCtx; onClose: () => void; onPick: (v: LinkValue) => void }) {
  const { t } = useI18n();
  const [cat, setCat] = useState<(typeof LINK_CATEGORIES)[number] | "url" | "anchor">("fixed");
  const [q, setQ] = useState("");
  const [ext, setExt] = useState("https://");
  const list = useQuery({
    queryKey: ["link-picker", ctx.storeId, cat, q], enabled: cat !== "url" && cat !== "anchor", staleTime: 30_000,
    queryFn: () => ctx.api.links(cat, q),
  });
  const pick = (r: LinkTarget) => {
    if (r.type === "fixed" || ["home", "catalog", "collections", "search", "cart", "account"].includes(r.type)) return onPick({ type: r.type, title: r.title });
    if (r.type === "custom_page") return onPick({ type: "custom_page", name: r.ref, title: r.title });
    if (r.type === "policy") return onPick({ type: "policy", name: r.url.split("/").pop(), title: r.title });
    return onPick({ type: r.type, id: r.ref, title: r.title });
  };
  const safe = /^(https?:\/\/|mailto:|tel:|\/)[^\s<>"'`]+$/.test(ext) && !ext.startsWith("//");
  return (
    <Modal open title={t("ve.link_title")} onClose={onClose} size="md">
      <div className="flex min-h-80 gap-4">
        <ul className="w-40 shrink-0 space-y-0.5 text-[13px]" role="tablist">
          {[...LINK_CATEGORIES, "url" as const, "anchor" as const].map((c) => (
            <li key={c}><button type="button" role="tab" aria-selected={cat === c} onClick={() => { setCat(c); setQ(""); }}
              className={cx("w-full rounded-md px-2 py-1.5 text-start", cat === c ? "bg-brand-tint font-medium text-brand" : "text-ink-muted hover:bg-subtle hover:text-ink")}>{t(`ve.linkcat.${c}` as Key)}</button></li>
          ))}
        </ul>
        <div className="min-w-0 flex-1 space-y-2">
          {cat === "url" ? (
            <form className="space-y-2" onSubmit={(e) => { e.preventDefault(); if (safe) onPick({ type: "url", value: ext.trim(), title: ext.trim() }); }}>
              <Input autoFocus dir="ltr" value={ext} onChange={(e) => setExt(e.target.value)} aria-label={t("ve.linkcat.url")} />
              {!safe && <p className="text-xs text-danger">{t("ve.link_unsafe")}</p>}
              <Button type="submit" variant="primary" disabled={!safe}><ExternalLink className="size-4" />{t("ve.use_link")}</Button>
            </form>
          ) : cat === "anchor" ? (
            <form className="space-y-2" onSubmit={(e) => { e.preventDefault(); const v = ext.replace(/^https?:\/\/$/, "").replace(/^#/, ""); if (/^[\w-]+$/.test(v)) onPick({ type: "anchor", value: v, title: "#" + v }); }}>
              <div className="flex items-center gap-1" dir="ltr"><Hash className="size-4 text-ink-subtle" /><Input autoFocus value={ext.replace(/^https?:\/\/$/, "")} onChange={(e) => setExt(e.target.value)} placeholder="section-id" aria-label={t("ve.linkcat.anchor")} /></div>
              <p className="text-xs text-ink-muted">{t("ve.anchor_hint")}</p>
              <Button type="submit" variant="primary">{t("ve.use_link")}</Button>
            </form>
          ) : (
            <>
              {cat !== "fixed" && cat !== "policy" && (
                <div className="relative">
                  <Search className="pointer-events-none absolute start-3 top-1/2 size-4 -translate-y-1/2 text-ink-subtle" />
                  <Input autoFocus className="ps-9" value={q} onChange={(e) => setQ(e.target.value)} placeholder={t("ve.search")} aria-label={t("ve.search")} />
                </div>
              )}
              {list.isPending ? <Skeleton lines={4} /> : (
                <ul className="max-h-80 divide-y divide-line overflow-y-auto rounded-lg border border-line text-[13px]">
                  {(list.data ?? []).map((r) => (
                    <li key={r.type + r.ref + r.url}>
                      <button type="button" onClick={() => pick(r)} className="flex w-full items-center justify-between gap-3 px-3 py-2 text-start hover:bg-subtle">
                        <span className="truncate" dir="auto">{r.title}</span><span className="truncate font-mono text-xs text-ink-subtle" dir="ltr">{r.url}</span>
                      </button>
                    </li>
                  ))}
                  {list.data?.length === 0 && <li className="px-3 py-4 text-ink-muted">{t("ve.no_results")}</li>}
                </ul>
              )}
            </>
          )}
        </div>
      </div>
    </Modal>
  );
}

// ---------- resources ----------

const handleOf = (url: string) => url.split("/").filter(Boolean).pop() ?? "";

function ResourcePicker({ type, value, onChange, ctx }: { type: string; value: string; onChange: (v: string | null) => void; ctx: FieldCtx }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  return (
    <div className="flex items-center gap-1.5">
      <button type="button" onClick={() => setOpen(true)} className="flex h-9 min-w-0 flex-1 items-center gap-2 rounded-[10px] border border-line-strong bg-white px-3 text-start text-[13px] hover:border-brand">
        <span className={cx("truncate", !value && "text-ink-subtle")} dir="auto">{value || t(`ve.pick.${type}` as Key)}</span>
      </button>
      {value && <button type="button" aria-label={t("ve.clear")} onClick={() => onChange(null)} className="rounded p-1 text-ink-subtle hover:bg-muted hover:text-ink"><X className="size-3.5" /></button>}
      {open && <ResourceDialog type={type} ctx={ctx} onClose={() => setOpen(false)} onPick={(r) => { onChange(handleOf(r.url)); setOpen(false); }} />}
    </div>
  );
}

function ResourceList({ type, value, onChange, ctx }: { type: string; value: string[]; onChange: (v: string[]) => void; ctx: FieldCtx }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  return (
    <div className="space-y-1.5">
      {value.map((h, i) => (
        <div key={h + i} className="flex items-center justify-between rounded-md border border-line px-2 py-1 text-[13px]">
          <span className="truncate" dir="ltr">{h}</span>
          <button type="button" aria-label={t("ve.clear")} onClick={() => onChange(value.filter((_, j) => j !== i))} className="rounded p-0.5 text-ink-subtle hover:text-ink"><X className="size-3.5" /></button>
        </div>
      ))}
      <Button size="sm" onClick={() => setOpen(true)}>{t(`ve.pick.${type}` as Key)}</Button>
      {open && <ResourceDialog type={type} ctx={ctx} onClose={() => setOpen(false)} onPick={(r) => { const h = handleOf(r.url); if (!value.includes(h)) onChange([...value, h]); setOpen(false); }} />}
    </div>
  );
}

function ResourceDialog({ type, ctx, onClose, onPick }: { type: string; ctx: FieldCtx; onClose: () => void; onPick: (r: LinkTarget) => void }) {
  const { t } = useI18n();
  const [q, setQ] = useState("");
  const list = useQuery({ queryKey: ["link-picker", ctx.storeId, type, q], staleTime: 30_000, queryFn: () => ctx.api.links(type, q) });
  return (
    <Modal open size="sm" title={t(`ve.pick.${type}` as Key)} onClose={onClose}>
      <Input autoFocus value={q} onChange={(e) => setQ(e.target.value)} placeholder={t("ve.search")} aria-label={t("ve.search")} />
      {list.isPending ? <Skeleton lines={4} /> : (
        <ul className="max-h-80 divide-y divide-line overflow-y-auto rounded-lg border border-line text-[13px]">
          {(list.data ?? []).map((r) => (
            <li key={r.ref}><button type="button" onClick={() => onPick(r)} className="w-full px-3 py-2 text-start hover:bg-subtle" dir="auto">{r.title}</button></li>
          ))}
          {list.data?.length === 0 && <li className="px-3 py-4 text-ink-muted">{t("ve.no_results")}</li>}
        </ul>
      )}
    </Modal>
  );
}

function MenuPicker({ id, value, onChange, ctx }: { id: string; value: string; onChange: (v: string) => void; ctx: FieldCtx }) {
  const { t } = useI18n();
  const menus = useQuery({ queryKey: ["store", ctx.storeId, "menus-for-editor"], queryFn: ctx.api.menus, retry: false });
  if (menus.isError) return <Input id={id} dir="ltr" value={value} onChange={(e) => onChange(e.target.value)} placeholder="main-menu" />;
  return (
    <Select id={id} value={value} onChange={(e) => onChange(e.target.value)}>
      <option value="">{t("ve.none")}</option>
      {(menus.data ?? []).map((m) => <option key={m.handle} value={m.handle}>{m.title}</option>)}
    </Select>
  );
}

// ---------- fonts ----------

const FONTS: { value: string; label: string; stack: string }[] = [
  { value: "system", label: "System", stack: "system-ui, sans-serif" },
  { value: "ibm-plex-sans-arabic", label: "IBM Plex Sans Arabic", stack: "'IBM Plex Sans Arabic', sans-serif" },
  { value: "cairo", label: "Cairo", stack: "Cairo, sans-serif" },
  { value: "tajawal", label: "Tajawal", stack: "Tajawal, sans-serif" },
  { value: "almarai", label: "Almarai", stack: "Almarai, sans-serif" },
  { value: "noto-naskh-arabic", label: "Noto Naskh Arabic", stack: "'Noto Naskh Arabic', serif" },
  { value: "inter", label: "Inter", stack: "Inter, sans-serif" },
  { value: "playfair-display", label: "Playfair Display", stack: "'Playfair Display', serif" },
];

function FontPicker({ id, value, onChange }: { id: string; value: string; onChange: (v: string) => void }) {
  const f = FONTS.find((x) => x.value === value) ?? FONTS[0];
  return (
    <div className="space-y-1.5">
      <Select id={id} value={f.value} onChange={(e) => onChange(e.target.value)}>
        {FONTS.map((x) => <option key={x.value} value={x.value}>{x.label}</option>)}
      </Select>
      <p className="rounded-md bg-subtle px-3 py-2 text-[15px]" style={{ fontFamily: f.stack }}>Aa Bb — أبجد هوز</p>
    </div>
  );
}

// ---------- files ----------

function FilePicker({ value, onChange, ctx, kind }: { value: string; onChange: (v: string | null) => void; ctx: FieldCtx; kind: "image" | "video" }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const id = value.replace(/^asset:/, "");
  const asset = useQuery({ queryKey: ["store", ctx.storeId, "file", id], enabled: !!id, queryFn: () => ctx.api.file(id), staleTime: 60_000, retry: false });
  const src = asset.data ? thumbOf(asset.data) : undefined;
  return (
    <div className="flex items-center gap-2">
      <button type="button" onClick={() => setOpen(true)} className="flex size-20 shrink-0 items-center justify-center overflow-hidden rounded-[10px] border border-dashed border-line-strong bg-subtle text-ink-subtle hover:border-brand" aria-label={t("ve.file_choose")}>
        {src && kind === "image" ? <img src={src} alt={asset.data?.alt ?? ""} className="size-full object-cover" /> : <ImagePlus className="size-5" />}
      </button>
      <div className="min-w-0 flex-1 space-y-1 text-xs">
        {asset.data && <p className="truncate text-ink" dir="auto">{asset.data.filename}</p>}
        <div className="flex gap-1.5">
          <Button size="sm" onClick={() => setOpen(true)}>{value ? t("ve.change") : t("ve.file_choose")}</Button>
          {value && <Button size="sm" variant="plain" onClick={() => onChange(null)}>{t("ve.clear")}</Button>}
        </div>
      </div>
      {open && <FileDialog ctx={ctx} kind={kind} onClose={() => setOpen(false)} onPick={(a) => { onChange(`asset:${a.id}`); setOpen(false); }} />}
    </div>
  );
}

function FileDialog({ ctx, kind, onClose, onPick }: { ctx: FieldCtx; kind: "image" | "video"; onClose: () => void; onPick: (a: FileAsset) => void }) {
  const { t } = useI18n();
  const [q, setQ] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const list = useQuery({ queryKey: ["store", ctx.storeId, "files", "editor", q], queryFn: () => ctx.api.files(q) });
  const items = useMemo(() => (list.data ?? []).filter((a) => a.kind === kind || a.content_type.startsWith(kind + "/")), [list.data, kind]);
  useEffect(() => setErr(""), [q]);
  return (
    <Modal open title={t(kind === "image" ? "ve.images" : "ve.videos")} onClose={onClose}>
      <div className="flex gap-2">
        <Input value={q} onChange={(e) => setQ(e.target.value)} placeholder={t("ve.search")} aria-label={t("ve.search")} />
        <label className={cx("inline-flex h-9 shrink-0 cursor-pointer items-center gap-1.5 rounded-[10px] border border-line-strong bg-white px-3 text-sm font-medium hover:bg-subtle", busy && "opacity-60")}>
          <Upload className="size-4" />{t("ve.upload")}
          <input type="file" hidden accept={kind === "image" ? "image/*" : "video/mp4,video/webm"} disabled={busy} onChange={async (e) => {
            const f = e.target.files?.[0];
            e.target.value = "";
            if (!f) return;
            setBusy(true);
            try { onPick(await uploadFile(ctx.storeId, f, "library") as unknown as FileAsset); } catch (x) { setErr((x as Error).message); } finally { setBusy(false); }
          }} />
        </label>
      </div>
      {err && <p className="text-xs text-danger">{err}</p>}
      {list.isPending ? <Skeleton lines={4} /> : (
        <ul className="grid max-h-96 grid-cols-3 gap-2 overflow-y-auto sm:grid-cols-4">
          {items.map((a) => (
            <li key={a.id}>
              <button type="button" onClick={() => onPick(a)} title={a.filename} className="block aspect-square w-full overflow-hidden rounded-lg border border-line bg-subtle hover:ring-2 hover:ring-brand">
                {kind === "image" && thumbOf(a) ? <img src={thumbOf(a)} alt={a.alt} loading="lazy" className="size-full object-cover" /> : <span className="block truncate p-2 text-xs">{a.filename}</span>}
              </button>
            </li>
          ))}
          {items.length === 0 && <li className="col-span-full py-6 text-center text-sm text-ink-muted">{t("ve.no_files")}</li>}
        </ul>
      )}
    </Modal>
  );
}
