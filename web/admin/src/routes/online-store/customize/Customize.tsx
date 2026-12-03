// Visual theme editor (specs 20): sections tree, theme settings, live
// design-mode preview, settings panel, undo/redo, shared server draft.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useParams } from "@tanstack/react-router";
import { closestCenter, DndContext, KeyboardSensor, PointerSensor, pointerWithin, useDndMonitor, useSensor, useSensors, type CollisionDetection, type DragEndEvent } from "@dnd-kit/core";
import { SortableContext, sortableKeyboardCoordinates, useSortable, verticalListSortingStrategy } from "@dnd-kit/sortable";
import { CSS } from "@dnd-kit/utilities";
import {
  ArrowLeft, ChevronDown, ChevronRight, Code2, Copy, Eye, EyeOff, GripVertical, Laptop, Link2, Maximize2, MoreHorizontal, MousePointerClick,
  Plus, Redo2, Search, Smartphone, Tablet, Trash2, Undo2, X, Sparkles } from "lucide-react";
import { AIPanel } from "../../../components/AIPanel";
import { useAIEnabled } from "../../../lib/ai";
import { useI18n } from "../../../lib/i18n";
import { useStore, meQuery } from "../../../lib/store";
import { useStoreEvents } from "../../../lib/realtime";
import { Badge, Banner, Button, confirmDialog, cx, ErrorState, Input, Modal, Select, Skeleton, useToast } from "../../../components/ui";
import { MenuButton } from "../../../components/FilterPill";
import type { Key } from "../../../locales/en";
import { editorApi, type EditorState, type Op, type Schema, type SectionData, type SettingsData } from "./api";
import {
  allowedIn, applyOps, asTemplate, capOn, blockAt, blockFromPreset, blocksPtr, domSectionId, findBlockPath, newId, orderOf, ptr, sectionFromPreset, templateSuffix,
  templateType, themeValues, type Docs, type Place,
} from "./model";
import { SettingField, type FieldCtx } from "./inputs";
import { languageName } from "../../../lib/countries";

type Sel = { file: string; key: string; blocks: string[] } | null;
type Hint = { reload?: boolean; sections?: string[] };
type Device = "desktop" | "tablet" | "mobile" | "full";
const WIDTHS: Record<Device, string> = { desktop: "100%", tablet: "768px", mobile: "390px", full: "100%" };
const TEMPLATE_ORDER = ["index", "product", "collection", "list-collections", "page", "blog", "article", "cart", "search", "404", "password"];
const isMac = typeof navigator !== "undefined" && /Mac/.test(navigator.platform);

export function CustomizePage() {
  const { themeId, handle } = useParams({ strict: false }) as { themeId: string; handle: string };
  const { t } = useI18n();
  const { id: storeId, can, summary } = useStore();
  // Preview languages: the store's, primary first (others live under /<code>).
  const primaryLang = summary.data?.primary_locale ?? "en";
  const storeLangs = [primaryLang, ...(summary.data?.enabled_locales ?? []).filter((l) => l !== primaryLang)];
  const toast = useToast();
  const qc = useQueryClient();
  const me = useQuery(meQuery);
  const eapi = useMemo(() => editorApi(storeId!, themeId), [storeId, themeId]);
  const [template, setTemplate] = useState(() => new URLSearchParams(location.search).get("template") || "templates/index.json");
  const state = useQuery({ queryKey: ["theme-editor", storeId, themeId, template], enabled: !!storeId, queryFn: () => eapi.state(template), staleTime: Infinity });
  const s = state.data;

  // ---- documents, draft sync, history ----
  const [docs, setDocs] = useState<Docs>({});
  const docsRef = useRef<Docs>({});
  docsRef.current = docs;
  const version = useRef(0);
  const [draftFiles, setDraftFiles] = useState<Set<string>>(new Set());
  const queue = useRef<Op[]>([]);
  const hints = useRef<Hint>({});
  const inflight = useRef<Promise<void> | null>(null);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const undoStack = useRef<{ before: Docs; key?: string; at: number }[]>([]);
  const redoStack = useRef<Docs[]>([]);
  const [, tick] = useState(0);
  const [remount, setRemount] = useState(0);
  const [saving, setSaving] = useState(false);
  const [aiOpen, setAiOpen] = useState(false);
  const aiEnabled = useAIEnabled(storeId ?? undefined);

  useEffect(() => {
    if (!s) return;
    setDocs(s.files as Docs);
    version.current = s.draft.version;
    setDraftFiles(new Set(s.draft.files));
    undoStack.current = [];
    redoStack.current = [];
    setRemount((n) => n + 1);
  }, [s]);
  useEffect(() => { document.title = `${s?.theme.name ?? "…"} · ${t("ve.title")}`; }, [s?.theme.name, t]);

  // ---- preview ----
  const frame = useRef<HTMLIFrameElement>(null);
  const storefront = summary.data?.storefront_url?.replace(/\/$/, "") ?? "";
  const origin = storefront ? new URL(storefront).origin : "";
  const [device, setDevice] = useState<Device>("desktop");
  const [lang, setLang] = useState(primaryLang);
  const [inspect, setInspect] = useState(true);
  const [frameSrc, setFrameSrc] = useState("");
  const toFrame = useCallback((m: Record<string, unknown>) => {
    frame.current?.contentWindow?.postMessage({ ...m, source: "sooquna-editor" }, origin || "*");
  }, [origin]);

  const samples = useQuery({
    queryKey: ["store", storeId, "editor-samples"], enabled: !!storeId, staleTime: 5 * 60_000,
    queryFn: async () => {
      const first = (type: string) => eapi.links(type, "").then((l) => l[0]?.url).catch(() => undefined);
      const [product, page, article, blog] = await Promise.all([first("product"), first("page"), first("article"), first("blog")]);
      return { product, page, article, blog };
    },
  });
  const pathFor = useCallback((tpl: string) => {
    if (tpl.startsWith("custom_pages/")) return "/custom/" + tpl.replace(/^custom_pages\//, "").replace(/\.liquid$/, "");
    const type = templateType(tpl), suffix = templateSuffix(tpl);
    const sm: { product?: string; page?: string; article?: string; blog?: string } = samples.data ?? {};
    const base: Record<string, string> = {
      index: "/", product: sm.product ?? "/collections/all", collection: "/collections/all", "list-collections": "/collections",
      page: sm.page ?? "/pages/contact", blog: sm.blog ?? "/blogs/news", article: sm.article ?? sm.blog ?? "/blogs/news", cart: "/cart",
      search: "/search?q=a", "404": "/this-page-does-not-exist", password: "/password",
    };
    const p = base[type] ?? "/";
    return suffix ? `${p}${p.includes("?") ? "&" : "?"}view=${encodeURIComponent(suffix)}` : p;
  }, [samples.data]);
  useEffect(() => {
    if (!s || !storefront || samples.isPending) return;
    const u = new URL((lang !== "en" ? `/${lang}` : "") + pathFor(template), storefront);
    u.searchParams.set("design_token", s.design_token);
    setFrameSrc(u.toString());
  }, [s?.design_token, storefront, lang, samples.isPending]); // eslint-disable-line react-hooks/exhaustive-deps
  const goTemplate = (tpl: string) => {
    setTemplate(tpl);
    setSel(null);
    if (s && storefront) {
      const u = new URL((lang !== "en" ? `/${lang}` : "") + pathFor(tpl), storefront);
      u.searchParams.set("design_token", s.design_token);
      setFrameSrc(u.toString());
    }
    history.replaceState(history.state, "", `${location.pathname}?template=${encodeURIComponent(tpl)}`);
  };

  const refreshPreview = (h: Hint) => {
    if (h.reload) toFrame({ type: "reload" });
    else for (const id of new Set(h.sections ?? [])) toFrame({ type: "rerender", sectionId: id });
  };

  const flush = useCallback(async () => {
    if (inflight.current) { await inflight.current; }
    if (!queue.current.length) return;
    const ops = queue.current;
    const h = hints.current;
    queue.current = [];
    hints.current = {};
    const run = (async () => {
      try {
        const res = await eapi.draft(version.current, ops);
        version.current = res.version;
        setDraftFiles((prev) => {
          const n = new Set(prev);
          for (const p of Object.keys(res.files)) n.add(p);
          return n;
        });
        if (res.notice) toast(res.notice);
        refreshPreview(h);
      } catch (e) {
        toast((e as Error).message, true);
        queue.current = [];
        await qc.invalidateQueries({ queryKey: ["theme-editor", storeId, themeId] });
        toFrame({ type: "reload" });
      }
    })();
    inflight.current = run;
    await run;
    inflight.current = null;
    if (queue.current.length) void flush();
  }, [eapi, qc, storeId, themeId, toast, toFrame]); // eslint-disable-line react-hooks/exhaustive-deps

  // change applies ops locally now and to the draft shortly after (150ms).
  const change = useCallback((ops: Op[], hint: Hint, coalesce?: string) => {
    const before = docsRef.current;
    const touched: Docs = {};
    for (const op of ops) touched[op.file] = before[op.file];
    const top = undoStack.current.at(-1);
    if (coalesce && top?.key === coalesce && Date.now() - top.at < 800) top.at = Date.now();
    else {
      undoStack.current.push({ before: touched, key: coalesce, at: Date.now() });
      if (undoStack.current.length > 100) undoStack.current.shift();
    }
    redoStack.current = [];
    let next: Docs;
    try { next = applyOps(before, ops); } catch (e) { toast((e as Error).message, true); return; }
    docsRef.current = next;
    setDocs(next);
    queue.current.push(...ops);
    hints.current = { reload: hints.current.reload || hint.reload, sections: [...(hints.current.sections ?? []), ...(hint.sections ?? [])] };
    clearTimeout(timer.current);
    timer.current = setTimeout(() => void flush(), 150);
    tick((n) => n + 1);
  }, [flush, toast]);

  const restore = (target: Docs, push: "undo" | "redo") => {
    const cur = docsRef.current;
    const ops: Op[] = Object.keys(target).filter((p) => target[p] !== undefined).map((p) => ({ op: "set", file: p, path: "", value: target[p] }));
    if (!ops.length) return;
    const back: Docs = {};
    for (const p of Object.keys(target)) back[p] = cur[p];
    if (push === "undo") undoStack.current.push({ before: back, at: 0 }); else redoStack.current.push(back);
    const next = { ...cur, ...target };
    docsRef.current = next;
    setDocs(next);
    setRemount((n) => n + 1);
    queue.current.push(...ops);
    hints.current = { ...hints.current, reload: true };
    clearTimeout(timer.current);
    timer.current = setTimeout(() => void flush(), 150);
  };
  const undo = () => { const e = undoStack.current.pop(); if (e) restore(e.before, "redo"); tick((n) => n + 1); };
  const redo = () => { const d = redoStack.current.pop(); if (d) restore(d, "undo"); tick((n) => n + 1); };

  // ---- selection ----
  const [sel, setSel] = useState<Sel>(null);
  // ?feature=wishlist (Store features → Customise) opens that feature's settings.
  const [featureParam] = useState(() => new URLSearchParams(location.search).get("feature"));
  const [tab, setTab] = useState<"sections" | "settings">("sections");
  useEffect(() => {
    if (featureParam && s?.settings_schema?.some((g) => g.capability === featureParam)) setTab("settings");
  }, [featureParam, s?.settings_schema]);
  const select = (next: Sel, scroll = true) => {
    setSel(next);
    if (next) toFrame({ type: "select", sectionId: domSectionId(next.file, next.key), blockId: next.blocks.at(-1) ?? null, scroll });
  };
  useEffect(() => { toFrame({ type: "inspector", on: inspect }); }, [inspect, toFrame]);

  // ---- section ops ----
  const tplDoc = (file: string) => asTemplate(docs[file]);
  const sectionHint = (file: string, key: string): Hint => ({ sections: [domSectionId(file, key)] });
  const moveSection = (file: string, from: number, to: number) => {
    const order = tplDoc(file).order;
    if (to < 0 || to >= order.length || from === to) return;
    change([{ op: "move", file, from: ptr("order", from), path: ptr("order", to) }], { reload: true });
  };
  const toggleSection = (file: string, key: string) => {
    const d = tplDoc(file).sections[key];
    change([{ op: d.disabled ? "remove" : "set", file, path: ptr("sections", key, "disabled"), ...(d.disabled ? {} : { value: true }) }], { reload: true });
  };
  const removeSection = async (file: string, key: string) => {
    const d = tplDoc(file).sections[key];
    const schema = s?.sections[d.type];
    if (!schema?.presets?.length && !(await confirmDialog({ title: t("ve.remove_static_title"), body: t("ve.remove_static_body"), tone: "critical", confirmLabel: t("ve.remove") }))) return;
    const i = tplDoc(file).order.indexOf(key);
    change([{ op: "remove", file, path: ptr("order", i) }, { op: "remove", file, path: ptr("sections", key) }], { reload: true });
    if (sel?.file === file && sel.key === key) setSel(null);
  };
  const duplicateSection = (file: string, key: string) => {
    const doc = tplDoc(file);
    const id = newId(Object.keys(doc.sections), doc.sections[key].type.replace(/[^a-z0-9]/gi, "").slice(0, 12) || "section");
    const i = doc.order.indexOf(key);
    change([{ op: "set", file, path: ptr("sections", id), value: structuredClone(doc.sections[key]) },
      { op: "add", file, path: ptr("order", i + 1), value: id }], { reload: true });
  };
  const addSection = (file: string, type: string, presetIdx: number) => {
    const doc = tplDoc(file);
    const schema = s!.sections[type];
    const id = newId(Object.keys(doc.sections), type.replace(/[^a-z0-9]/gi, "").slice(0, 12) || "section");
    const data = sectionFromPreset(type, schema.presets?.[presetIdx]);
    change([{ op: "set", file, path: ptr("sections", id), value: data }, { op: "add", file, path: ptr("order", "-"), value: id }], { reload: true });
    select({ file, key: id, blocks: [] });
  };

  // ---- block ops ----
  const blockContainer = (file: string, key: string, path: string[]) => {
    const sec = tplDoc(file).sections[key];
    return path.length ? blockAt(sec, path) : sec;
  };
  const addBlock = (file: string, key: string, path: string[], type: string, presetIdx?: number) => {
    const parent = blockContainer(file, key, path);
    const schema = s!.blocks[type];
    const ids = [...Object.keys(parent?.blocks ?? {}), ...collectIds(tplDoc(file).sections[key])];
    const id = newId(ids, type.replace(/[^a-z0-9]/gi, "").slice(0, 10) || "b");
    const data = presetIdx !== undefined && schema?.presets ? blockFromPreset(type, schema.presets[presetIdx]) : { type, settings: {} };
    const base = blocksPtr(key, path);
    const ops: Op[] = [{ op: "set", file, path: `${base}/blocks/${id.replace(/~/g, "~0").replace(/\//g, "~1")}`, value: data }];
    ops.push({ op: "add", file, path: `${base}/block_order/-`, value: id });
    if (!parent?.block_order) ops.unshift({ op: "set", file, path: `${base}/block_order`, value: orderOf(parent ?? {}) });
    change(ops, sectionHint(file, key));
    select({ file, key, blocks: [...path, id] });
  };
  const removeBlock = (file: string, key: string, path: string[]) => {
    const parentPath = path.slice(0, -1), id = path.at(-1)!;
    const parent = blockContainer(file, key, parentPath);
    const i = parent?.block_order?.indexOf(id) ?? -1;
    const base = blocksPtr(key, parentPath);
    const ops: Op[] = [];
    if (i >= 0) ops.push({ op: "remove", file, path: `${base}/block_order/${i}` });
    ops.push({ op: "remove", file, path: blocksPtr(key, path) });
    change(ops, sectionHint(file, key));
    setSel({ file, key, blocks: parentPath });
  };
  const toggleBlock = (file: string, key: string, path: string[]) => {
    const b = blockAt(tplDoc(file).sections[key], path);
    change([{ op: b?.disabled ? "remove" : "set", file, path: blocksPtr(key, path) + "/disabled", ...(b?.disabled ? {} : { value: true }) }], sectionHint(file, key));
  };
  const duplicateBlock = (file: string, key: string, path: string[]) => {
    const parentPath = path.slice(0, -1), id = path.at(-1)!;
    const parent = blockContainer(file, key, parentPath);
    const b = parent?.blocks?.[id];
    if (!b) return;
    const nid = newId(collectIds(tplDoc(file).sections[key]), b.type.replace(/[^a-z0-9]/gi, "").slice(0, 10) || "b");
    const base = blocksPtr(key, parentPath);
    const i = parent?.block_order?.indexOf(id) ?? -1;
    change([{ op: "set", file, path: `${base}/blocks/${nid}`, value: structuredClone(b) },
      { op: "add", file, path: `${base}/block_order/${i >= 0 ? i + 1 : "-"}`, value: nid }], sectionHint(file, key));
  };
  const moveBlock = (file: string, key: string, parentPath: string[], from: number, to: number) => {
    if (from < 0 || to < 0 || from === to) return;
    const base = blocksPtr(key, parentPath);
    const parent = blockContainer(file, key, parentPath);
    const ops: Op[] = [];
    // No block_order yet: write down the order shown first, then move in it.
    if (!parent?.block_order) ops.push({ op: "set", file, path: `${base}/block_order`, value: orderOf(parent ?? {}) });
    ops.push({ op: "move", file, from: `${base}/block_order/${from}`, path: `${base}/block_order/${to}` });
    change(ops, sectionHint(file, key));
  };

  const setSetting = (target: NonNullable<Sel>, id: string, v: unknown) => {
    const base = target.blocks.length ? blocksPtr(target.key, target.blocks) : ptr("sections", target.key);
    const p = `${base}/settings/${id}`;
    change([v === null || v === undefined ? { op: "remove", file: target.file, path: p } : { op: "set", file: target.file, path: p, value: v }],
      sectionHint(target.file, target.key), `${target.file}${p}`);
  };
  const setThemeSetting = (id: string, v: unknown) => {
    const data = (docs["config/settings_data.json"] ?? {}) as SettingsData;
    const file = "config/settings_data.json";
    if (typeof data.current !== "object" || data.current === null) {
      const vals = typeof data.current === "string" ? { ...(data.presets?.[data.current] ?? {}) } : {};
      vals[id] = v;
      change([{ op: "set", file, path: "/current", value: vals }], { reload: true });
      return;
    }
    change([{ op: "set", file, path: ptr("current", id), value: v }], { reload: true }, `${file}/${id}`);
  };

  // ---- messages from the preview ----
  useEffect(() => {
    const onMsg = (e: MessageEvent) => {
      if (!origin || e.origin !== origin || e.source !== frame.current?.contentWindow) return;
      const d = e.data as { source?: string; type?: string; sectionId?: string; blockId?: string | null; template?: string; delta?: number; targetId?: string; place?: string };
      if (!d || d.source !== "sooquna-preview" || typeof d.type !== "string") return;
      const locate = (sid: string): { file: string; key: string } | null => {
        if (sid.startsWith("template--")) return { file: template, key: sid.slice(10) };
        const m = /^sections--(.+?)__(.+)$/.exec(sid);
        return m ? { file: `sections/${m[1]}.json`, key: m[2] } : null;
      };
      if (d.type === "ready" && d.template && d.template !== template && s?.templates.some((x) => x.path === d.template)) {
        setTemplate(d.template); // the shopper-style navigation inside the preview
        setSel(null);
      } else if (d.type === "select" && d.sectionId) {
        const at = locate(d.sectionId);
        if (!at) return;
        const sec = asTemplate(docsRef.current[at.file]).sections[at.key];
        const blocks = d.blockId ? findBlockPath(sec, d.blockId) ?? [] : [];
        setSel({ ...at, blocks });
        setTab("sections");
      } else if (d.type === "move" && d.sectionId) {
        const at = locate(d.sectionId);
        if (!at) return;
        const order = asTemplate(docsRef.current[at.file]).order;
        const from = order.indexOf(at.key);
        let to = from;
        if (typeof d.delta === "number") to = from + d.delta;
        else if (d.targetId) {
          const tgt = locate(d.targetId);
          if (!tgt || tgt.file !== at.file) return;
          to = order.indexOf(tgt.key) + (d.place === "after" ? 1 : 0);
          if (to > from) to--;
        }
        moveSection(at.file, from, to);
      }
    };
    addEventListener("message", onMsg);
    return () => removeEventListener("message", onMsg);
  }); // re-bound each render: reads the latest state

  // ---- live updates from other editors ----
  useStoreEvents(storeId ?? undefined, (ev) => {
    const d = ev.data as { theme_id?: string; by_id?: string; by?: string } | null;
    if (!d || d.theme_id !== themeId || d.by_id === me.data?.id) return;
    if (ev.type === "theme.draft_changed" || ev.type === "theme.file_changed") {
      if (queue.current.length) return;
      void qc.invalidateQueries({ queryKey: ["theme-editor", storeId, themeId] }).then(() => toFrame({ type: "reload" }));
      if (d.by) toast(t("ve.changed_by", { who: d.by.replace(/\s*<[^>]*>$/, "").replace(/^<|>$/g, "") }));
    }
  });

  // ---- keyboard ----
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const m = isMac ? e.metaKey : e.ctrlKey;
      if (!m) return;
      const el = document.activeElement as HTMLElement | null;
      const typing = !!el && (el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.isContentEditable);
      const k = e.key.toLowerCase();
      if (k === "s") { e.preventDefault(); void doSave(); }
      else if (!typing && k === "z" && !e.shiftKey) { e.preventDefault(); undo(); }
      else if (!typing && ((k === "z" && e.shiftKey) || k === "y")) { e.preventDefault(); redo(); }
    };
    addEventListener("keydown", onKey);
    const unload = (e: BeforeUnloadEvent) => { if (queue.current.length || inflight.current) e.preventDefault(); };
    addEventListener("beforeunload", unload);
    return () => { removeEventListener("keydown", onKey); removeEventListener("beforeunload", unload); };
  });

  // ---- save / publish ----
  const doSave = async () => {
    clearTimeout(timer.current);
    await flush();
    setSaving(true);
    try {
      await eapi.save();
      toast(t("ve.saved"));
      setDraftFiles(new Set());
      await qc.invalidateQueries({ queryKey: ["theme-editor", storeId, themeId] });
    } catch (e) {
      toast((e as Error).message, true);
    } finally {
      setSaving(false);
    }
  };
  const discard = async () => {
    if (!(await confirmDialog({ title: t("ve.discard_title"), body: t("ve.discard_body"), tone: "critical", confirmLabel: t("ve.discard") }))) return;
    clearTimeout(timer.current);
    queue.current = [];
    await eapi.discard();
    setDraftFiles(new Set());
    await qc.invalidateQueries({ queryKey: ["theme-editor", storeId, themeId] });
    toFrame({ type: "reload" });
  };

  if (state.isError) return <div className="p-6"><ErrorState error={state.error} retry={() => state.refetch()} /></div>;
  if (!s || !storeId) return <div className="p-6"><Skeleton lines={8} /></div>;

  const dirty = draftFiles.size > 0 || queue.current.length > 0;
  const live = s.theme.role === "main";
  const tplJSON = s.templates.find((x) => x.path === template)?.json ?? false;
  const groupsOrdered = s.groups.map((g) => ({ g, file: `sections/${g}.json`, doc: asTemplate(docs[`sections/${g}.json`]) }));
  const before = groupsOrdered.filter((x) => x.doc.type === "header");
  const after = groupsOrdered.filter((x) => x.doc.type !== "header");
  const fieldCtx: FieldCtx = { api: eapi, storeId, canEditCode: s.can_edit_code, customPages: s.templates.filter((x) => x.kind === "custom_page").map((x) => x.type), remount };
  const selected = sel ? (() => {
    const sec = tplDoc(sel.file).sections[sel.key];
    if (!sec) return null;
    const schema = s.sections[sec.type];
    if (!sel.blocks.length) return { kind: "section" as const, data: sec, schema, defs: schema?.settings ?? [], name: schema?.name ?? sec.type };
    const b = blockAt(sec, sel.blocks);
    if (!b) return null;
    const parentData = sel.blocks.length > 1 ? blockAt(sec, sel.blocks.slice(0, -1)) : sec;
    const parentSchema = sel.blocks.length > 1 ? s.blocks[parentData!.type] : schema;
    const local = parentSchema?.blocks?.find((x) => x.type === b.type);
    const themeBlock = s.blocks[b.type];
    const defs = local?.settings?.length ? local.settings : themeBlock?.settings ?? local?.settings ?? [];
    return { kind: "block" as const, data: b, schema: themeBlock, defs, name: local?.name ?? themeBlock?.name ?? b.type };
  })() : null;

  const containerProps = { s, docs, sel, select, onHover: (file: string, key: string, blocks: string[] = []) => toFrame({ type: "hover", sectionId: domSectionId(file, key), blockId: blocks.at(-1) ?? null }),
    moveSection, toggleSection, removeSection, duplicateSection, addSection, addBlock, removeBlock, toggleBlock, duplicateBlock, moveBlock };

  return (
    <div className="fixed inset-0 flex flex-col bg-subtle" aria-label={t("ve.title")}>
      {/* top bar */}
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line bg-white px-3">
        <Link to="/store/$handle/storefront/themes" params={{ handle }} title={t("ve.back")} aria-label={t("ve.back")}
          className="flex size-9 items-center justify-center rounded-md text-ink-muted hover:bg-muted hover:text-ink"><ArrowLeft className="size-4 rtl:-scale-x-100" /></Link>
        <div className="flex min-w-0 items-center gap-2">
          <span className="truncate text-[15px] font-semibold">{s.theme.name}</span>
          <Badge tone={live ? "success" : undefined}>{live ? t("code.live") : t("code.draft")}</Badge>
        </div>
        <TemplatePicker s={s} current={template} onPick={goTemplate} eapi={eapi} onCreated={async (p) => { await qc.invalidateQueries({ queryKey: ["theme-editor", storeId, themeId] }); goTemplate(p); }} />
        <div className="flex-1" />
        <div className="hidden items-center gap-0.5 rounded-lg bg-muted p-0.5 md:flex" role="radiogroup" aria-label={t("ve.device")}>
          {(["desktop", "tablet", "mobile", "full"] as Device[]).map((d) => {
            const Icon = { desktop: Laptop, tablet: Tablet, mobile: Smartphone, full: Maximize2 }[d];
            return <button key={d} type="button" role="radio" aria-checked={device === d} title={t(`ve.device.${d}` as Key)} aria-label={t(`ve.device.${d}` as Key)} onClick={() => setDevice(d)}
              className={cx("flex size-8 items-center justify-center rounded-md", device === d ? "bg-white text-ink shadow-sm" : "text-ink-muted hover:text-ink")}><Icon className="size-4" /></button>;
          })}
        </div>
        {storeLangs.length > 1 && (
          <Select aria-label={t("ve.preview_language")} value={lang} onChange={(e) => {
            const l = e.target.value;
            setLang(l);
            const u = new URL(frameSrc);
            const prefix = new RegExp(`^/(${storeLangs.map((x) => x.replace(/[^\w-]/g, "")).join("|")})(?=/|$)`);
            u.pathname = (l !== primaryLang ? `/${l}` : "") + u.pathname.replace(prefix, "");
            setFrameSrc(u.toString());
          }} className="h-8 w-auto py-0 text-[13px]">
            {storeLangs.map((l) => <option key={l} value={l}>{languageName(l)}</option>)}
          </Select>
        )}
        {aiEnabled && <IconBtn label={t("ai.open")} pressed={aiOpen} onClick={() => setAiOpen(!aiOpen)}><Sparkles className="size-4" /></IconBtn>}
        <IconBtn label={`${t("ve.undo")} (${isMac ? "⌘" : "Ctrl"}+Z)`} disabled={!undoStack.current.length} onClick={undo}><Undo2 className="size-4" /></IconBtn>
        <IconBtn label={`${t("ve.redo")} (${isMac ? "⌘⇧" : "Ctrl+"}${isMac ? "Z" : "Y"})`} disabled={!redoStack.current.length} onClick={redo}><Redo2 className="size-4" /></IconBtn>
        <IconBtn label={t("ve.inspector")} pressed={inspect} onClick={() => setInspect(!inspect)}><MousePointerClick className="size-4" /></IconBtn>
        <MenuButton label={<MoreHorizontal className="size-4" aria-label={t("ve.more")} />}>
          {(close) => {
            const item = (label: string, icon: React.ReactNode, run: () => void, danger = false) => (
              <button type="button" role="menuitem" className={cx("flex w-full items-center gap-2 whitespace-nowrap rounded-lg px-2 py-1.5 text-start text-sm hover:bg-subtle", danger && "text-danger")}
                onClick={() => { close(); run(); }}>{icon}{label}</button>
            );
            return (
              <>
                {can("online_store.themes.view") && item(t("ve.edit_code"), <Code2 className="size-4" />, () => window.open(`/editor/${encodeURIComponent(handle)}/themes/${themeId}/code`, "_blank", "noopener"))}
                {item(t("ve.share_preview"), <Link2 className="size-4" />, async () => {
                  try { const l = await eapi.shareLink(); await navigator.clipboard.writeText(l.url).catch(() => {}); toast(t("ve.share_copied")); } catch (e) { toast((e as Error).message, true); }
                })}
                {item(t("ve.open_preview"), <Eye className="size-4" />, () => window.open(frameSrc.replace(/design_token=[^&]+&?/, "").replace(/[?&]$/, ""), "_blank", "noopener"))}
                {dirty && item(t("ve.discard"), <Trash2 className="size-4" />, () => void discard(), true)}
              </>
            );
          }}
        </MenuButton>
        {!live && s.theme.role !== "development" && can("online_store.themes.publish") && (
          <Button size="sm" onClick={async () => {
            if (dirty) { toast(t("ve.save_before_publish"), true); return; }
            if (!(await confirmDialog({ title: t("code.publish_title"), body: t("code.publish_body", { name: s.theme.name }), confirmLabel: t("code.publish") }))) return;
            try { await eapi.publish(); toast(t("code.published")); await qc.invalidateQueries({ queryKey: ["theme-editor", storeId, themeId] }); } catch (e) { toast((e as Error).message, true); }
          }}>{t("code.publish")}</Button>
        )}
        <Button size="sm" variant="primary" loading={saving} disabled={!dirty} onClick={() => void doSave()}>{t("ve.save")}</Button>
      </header>
      {s.draft.stale && <div className="border-b border-line bg-white px-3 py-2"><Banner tone="warning">{t("ve.stale")}</Banner></div>}

      <div className="flex min-h-0 flex-1">
        {/* left sidebar */}
        {device !== "full" && (
          <aside className="flex w-72 shrink-0 flex-col border-e border-line bg-white">
            <div role="tablist" className="flex gap-1 border-b border-line p-2">
              {(["sections", "settings"] as const).map((x) => (
                <button key={x} type="button" role="tab" aria-selected={tab === x} onClick={() => setTab(x)}
                  className={cx("flex-1 rounded-md px-2 py-1.5 text-[13px] font-medium", tab === x ? "bg-brand-tint text-brand" : "text-ink-muted hover:bg-subtle hover:text-ink")}>{t(`ve.tab.${x}` as Key)}</button>
              ))}
            </div>
            <div className="min-h-0 flex-1 overflow-y-auto">
              {tab === "sections" ? (
                <div className="space-y-4 p-2 pb-8">
                  {before.map((x) => <Container key={x.file} {...containerProps} file={x.file} title={x.doc.name ?? x.g} place={{ kind: "group", type: x.doc.type ?? x.g.replace(/-group$/, "") }} />)}
                  {tplJSON ? <Container {...containerProps} file={template} title={t("ve.template")} place={{ kind: "template", type: templateType(template) }} />
                    : <p className="rounded-lg bg-subtle p-3 text-xs text-ink-muted">{template.startsWith("custom_pages/") ? t("ve.custom_page_note") : t("ve.liquid_template_note")}</p>}
                  {after.map((x) => <Container key={x.file} {...containerProps} file={x.file} title={x.doc.name ?? x.g} place={{ kind: "group", type: x.doc.type ?? x.g.replace(/-group$/, "") }} />)}
                </div>
              ) : (
                <ThemeSettings s={s} docs={docs} ctx={fieldCtx} onChange={setThemeSetting} feature={featureParam} />
              )}
            </div>
          </aside>
        )}

        {/* preview */}
        <main className="flex min-w-0 flex-1 justify-center overflow-auto p-3">
          <div className="h-full overflow-hidden rounded-xl border border-line bg-white shadow-sm transition-[width] duration-200" style={{ width: WIDTHS[device], maxWidth: "100%" }}>
            {frameSrc ? <iframe ref={frame} src={frameSrc} title={t("ve.preview")} className="size-full" onLoad={() => { toFrame({ type: "inspector", on: inspect }); if (sel) select(sel, false); }} />
              : <div className="p-6"><Skeleton lines={6} /></div>}
          </div>
        </main>

        {/* AI Builder: docked on desktop, a bottom sheet on phones */}
        {aiOpen && storeId && (
          <AIPanel storeId={storeId} themeId={themeId} onClose={() => setAiOpen(false)}
            onChanged={() => { void qc.invalidateQueries({ queryKey: ["theme-editor", storeId, themeId] }).then(() => toFrame({ type: "reload" })); }}
            className="fixed inset-x-0 bottom-0 z-40 h-[75vh] rounded-t-2xl border-t border-line shadow-pop md:static md:z-auto md:h-auto md:w-96 md:shrink-0 md:rounded-none md:border-s md:border-t-0 md:shadow-none" />
        )}

        {/* settings panel */}
        {selected && sel && device !== "full" && !aiOpen && (
          <aside className="flex w-80 shrink-0 flex-col border-s border-line bg-white" aria-label={t("ve.settings_panel")}>
            <div className="flex h-12 items-center gap-2 border-b border-line px-3">
              <span className="min-w-0 flex-1 truncate text-[14px] font-semibold">{selected.name}</span>
              <button type="button" aria-label={t("code.close")} onClick={() => setSel(null)} className="rounded p-1 text-ink-muted hover:bg-muted hover:text-ink"><X className="size-4" /></button>
            </div>
            <div className="min-h-0 flex-1 space-y-4 overflow-y-auto p-4">
              {selected.defs.length === 0 && <p className="text-[13px] text-ink-muted">{t("ve.no_settings")}</p>}
              {selected.defs.map((def, i) => (
                <SettingField key={(def.id ?? "") + i + remount} def={def} ctx={fieldCtx}
                  value={def.id ? (selected.data.settings?.[def.id] ?? def.default) : undefined}
                  onChange={(v) => def.id && setSetting(sel, def.id, v)} />
              ))}
            </div>
            <div className="flex gap-2 border-t border-line p-3">
              {selected.kind === "section" ? (
                <>
                  <Button size="sm" onClick={() => duplicateSection(sel.file, sel.key)}><Copy className="size-3.5" />{t("ve.duplicate")}</Button>
                  <Button size="sm" variant="critical" onClick={() => void removeSection(sel.file, sel.key)}><Trash2 className="size-3.5" />{t("ve.remove")}</Button>
                </>
              ) : (
                <>
                  <Button size="sm" onClick={() => duplicateBlock(sel.file, sel.key, sel.blocks)}><Copy className="size-3.5" />{t("ve.duplicate")}</Button>
                  <Button size="sm" variant="critical" onClick={() => removeBlock(sel.file, sel.key, sel.blocks)}><Trash2 className="size-3.5" />{t("ve.remove")}</Button>
                </>
              )}
            </div>
          </aside>
        )}
      </div>
    </div>
  );
}

function collectIds(sec: SectionData | undefined): string[] {
  const out: string[] = [];
  const walk = (b?: Record<string, { blocks?: Record<string, unknown> }>) => {
    for (const [k, v] of Object.entries(b ?? {})) { out.push(k); walk(v.blocks as Record<string, { blocks?: Record<string, unknown> }>); }
  };
  walk(sec?.blocks as Record<string, { blocks?: Record<string, unknown> }>);
  return out;
}

function IconBtn({ label, onClick, children, disabled, pressed }: { label: string; onClick: () => void; children: React.ReactNode; disabled?: boolean; pressed?: boolean }) {
  return (
    <button type="button" title={label} aria-label={label} aria-pressed={pressed} disabled={disabled} onClick={onClick}
      className={cx("flex size-8 items-center justify-center rounded-md text-ink-muted hover:bg-muted hover:text-ink disabled:opacity-40", pressed && "bg-brand-tint text-brand")}>{children}</button>
  );
}

// ---------- template picker ----------

function TemplatePicker({ s, current, onPick, eapi, onCreated }: { s: EditorState; current: string; onPick: (p: string) => void; eapi: ReturnType<typeof editorApi>; onCreated: (p: string) => void }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const [q, setQ] = useState("");
  const [creating, setCreating] = useState(false);
  const label = (p: string) => {
    const x = s.templates.find((y) => y.path === p);
    if (!x) return p;
    if (x.kind === "custom_page") return `${t("ve.custom_page")}: ${x.type}`;
    return t(`ve.tpl.${x.type}` as Key) + (x.suffix ? ` · ${x.suffix}` : "");
  };
  const list = s.templates.filter((x) => !q || label(x.path).toLowerCase().includes(q.toLowerCase()) || x.path.includes(q.toLowerCase()))
    .sort((a, b) => (a.kind === b.kind ? 0 : a.kind === "template" ? -1 : 1) || (TEMPLATE_ORDER.indexOf(a.type) + 99) % 99 - (TEMPLATE_ORDER.indexOf(b.type) + 99) % 99 || a.path.localeCompare(b.path));
  return (
    <div className="relative">
      <button type="button" onClick={() => setOpen(!open)} aria-expanded={open} className="ms-2 flex h-9 items-center gap-1.5 rounded-[10px] border border-line-strong bg-white px-3 text-[13px] font-medium hover:bg-subtle">
        {label(current)}<ChevronDown className="size-3.5 text-ink-subtle" />
      </button>
      {open && (
        <div className="anim-pop absolute start-0 top-11 z-30 w-80 rounded-xl border border-line bg-white p-2 shadow-pop">
          <div className="relative mb-2">
            <Search className="pointer-events-none absolute start-2.5 top-1/2 size-3.5 -translate-y-1/2 text-ink-subtle" />
            <input autoFocus value={q} onChange={(e) => setQ(e.target.value)} placeholder={t("ve.search_templates")} aria-label={t("ve.search_templates")}
              className="h-8 w-full rounded-md border border-line-strong ps-8 pe-2 text-[13px] outline-none focus:border-brand" />
          </div>
          <ul className="max-h-80 overflow-y-auto text-[13px]">
            {list.map((x) => (
              <li key={x.path}>
                <button type="button" onClick={() => { onPick(x.path); setOpen(false); }}
                  className={cx("flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-start", x.path === current ? "bg-brand-tint text-brand" : "hover:bg-subtle")}>
                  <span className="truncate">{label(x.path)}</span>{!x.json && <span className="text-[11px] text-ink-subtle">{t("ve.preview_only")}</span>}
                </button>
              </li>
            ))}
          </ul>
          <div className="mt-2 border-t border-line pt-2"><Button size="sm" onClick={() => { setCreating(true); setOpen(false); }}><Plus className="size-3.5" />{t("ve.create_template")}</Button></div>
        </div>
      )}
      {creating && <CreateTemplate s={s} eapi={eapi} onClose={() => setCreating(false)} onCreated={(p) => { setCreating(false); onCreated(p); }} />}
    </div>
  );
}

function CreateTemplate({ s, eapi, onClose, onCreated }: { s: EditorState; eapi: ReturnType<typeof editorApi>; onClose: () => void; onCreated: (p: string) => void }) {
  const { t } = useI18n();
  const types = TEMPLATE_ORDER.filter((x) => x !== "password");
  const [type, setType] = useState("product");
  const [suffix, setSuffix] = useState("");
  const [from, setFrom] = useState("");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const sources = s.templates.filter((x) => x.json && x.type === type);
  const valid = /^[a-z0-9_-]{1,40}$/.test(suffix);
  return (
    <Modal open size="sm" title={t("ve.create_template")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={busy} disabled={!valid} onClick={async () => {
        setBusy(true);
        setErr("");
        try { const r = await eapi.createTemplate(type, suffix, from); onCreated(r.path); } catch (e) { setErr((e as Error).message); setBusy(false); }
      }}>{t("code.create")}</Button></>}>
      <div className="space-y-3 text-sm">
        {err && <Banner tone="critical">{err}</Banner>}
        <label className="block space-y-1"><span className="font-medium">{t("ve.template_for")}</span>
          <Select value={type} onChange={(e) => { setType(e.target.value); setFrom(""); }}>{types.map((x) => <option key={x} value={x}>{t(`ve.tpl.${x}` as Key)}</option>)}</Select></label>
        <label className="block space-y-1"><span className="font-medium">{t("ve.template_name")}</span>
          <Input dir="ltr" value={suffix} onChange={(e) => setSuffix(e.target.value.toLowerCase())} placeholder="preorder" />
          <span className="block text-xs text-ink-muted">{t("ve.template_name_hint")}</span></label>
        <label className="block space-y-1"><span className="font-medium">{t("ve.based_on")}</span>
          <Select value={from} onChange={(e) => setFrom(e.target.value)}>
            <option value="">{t("ve.default_template")}</option>
            {sources.filter((x) => x.suffix).map((x) => <option key={x.path} value={x.path}>{x.suffix}</option>)}
          </Select></label>
        {valid && <p className="text-xs text-ink-muted">{t("code.will_create")} <code dir="ltr" className="font-mono">templates/{type}.{suffix}.json</code></p>}
      </div>
    </Modal>
  );
}

// ---------- theme settings ----------

function ThemeSettings({ s, docs, ctx, onChange, feature }: { s: EditorState; docs: Docs; ctx: FieldCtx; onChange: (id: string, v: unknown) => void; feature?: string | null }) {
  const { t } = useI18n();
  const groups = (s.settings_schema ?? []).filter((g) => capOn(s, g.capability));
  const values = themeValues(docs["config/settings_data.json"] as SettingsData, groups);
  const [open, setOpen] = useState<string | null>((feature && groups.find((g) => g.capability === feature)?.name) || groups.find((g) => g.settings?.length)?.name || null);
  return (
    <div className="divide-y divide-line">
      {groups.filter((g) => g.settings?.length).map((g) => (
        <section key={g.name}>
          <button type="button" aria-expanded={open === g.name} onClick={() => setOpen(open === g.name ? null : g.name)}
            className="flex w-full items-center justify-between px-3 py-3 text-start text-[13px] font-semibold hover:bg-subtle">
            {g.name}{open === g.name ? <ChevronDown className="size-4 text-ink-subtle" /> : <ChevronRight className="size-4 text-ink-subtle rtl:-scale-x-100" />}
          </button>
          {open === g.name && (
            <div className="space-y-4 px-3 pb-4">
              {g.settings.map((def, i) => (
                <SettingField key={(def.id ?? "") + i + ctx.remount} def={def} ctx={ctx} value={def.id ? values[def.id] : undefined} siblings={values}
                  onChange={(v) => def.id && onChange(def.id, v)} />
              ))}
            </div>
          )}
        </section>
      ))}
      {groups.length === 0 && <p className="p-3 text-[13px] text-ink-muted">{t("ve.no_settings")}</p>}
    </div>
  );
}

// ---------- sections tree ----------

type ContainerProps = {
  s: EditorState; docs: Docs; sel: Sel; file: string; title: string; place: Place;
  select: (s: Sel, scroll?: boolean) => void; onHover: (file: string, key: string, blocks?: string[]) => void;
  moveSection: (file: string, from: number, to: number) => void; toggleSection: (file: string, key: string) => void;
  removeSection: (file: string, key: string) => Promise<void>; duplicateSection: (file: string, key: string) => void;
  addSection: (file: string, type: string, preset: number) => void;
  addBlock: (file: string, key: string, path: string[], type: string, preset?: number) => void;
  removeBlock: (file: string, key: string, path: string[]) => void; toggleBlock: (file: string, key: string, path: string[]) => void;
  duplicateBlock: (file: string, key: string, path: string[]) => void; moveBlock: (file: string, key: string, parent: string[], from: number, to: number) => void;
};

// The row under the pointer is the drop target. Otherwise (between rows, or
// moving with the keyboard) the dragged item's own row decides, not its
// centre: an expanded section is tall, its centre far below its title.
const underPointer: CollisionDetection = (args) => {
  if (args.pointerCoordinates) {
    const hits = pointerWithin(args);
    if (hits.length) return hits;
  }
  const r = args.collisionRect, h = Math.min(r.height, 32);
  return closestCenter({ ...args, collisionRect: { ...r, height: h, bottom: r.top + h } });
};

function useDnd() {
  return useSensors(useSensor(PointerSensor, { activationConstraint: { distance: 4 } }), useSensor(KeyboardSensor, { coordinateGetter: sortableKeyboardCoordinates }));
}

function Container(p: ContainerProps) {
  const { t } = useI18n();
  const doc = asTemplate(p.docs[p.file]);
  const sensors = useDnd();
  const [adding, setAdding] = useState(false);
  const onDragEnd = (e: DragEndEvent) => {
    if (!e.over || e.active.id === e.over.id) return;
    p.moveSection(p.file, doc.order.indexOf(String(e.active.id)), doc.order.indexOf(String(e.over.id)));
  };
  return (
    <section aria-label={p.title}>
      <h3 className="px-2 pb-1 text-[11px] font-semibold uppercase tracking-[0.06em] text-ink-subtle">{p.title}</h3>
      <DndContext sensors={sensors} collisionDetection={underPointer} onDragEnd={onDragEnd}>
        <SortableContext items={doc.order} strategy={verticalListSortingStrategy}>
          <ul>{doc.order.filter((k) => doc.sections[k]).map((k) => <SectionRow key={k} {...p} k={k} data={doc.sections[k]} />)}</ul>
        </SortableContext>
      </DndContext>
      <button type="button" onClick={() => setAdding(true)} className="mt-1 flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-[13px] font-medium text-brand hover:bg-brand-tint">
        <Plus className="size-4" />{t("ve.add_section")}
      </button>
      {adding && <AddSection s={p.s} place={p.place} doc={doc} onClose={() => setAdding(false)} onAdd={(type, preset) => { p.addSection(p.file, type, preset); setAdding(false); }} />}
    </section>
  );
}

// useSortableItem makes a whole list item (a row and the blocks under it)
// the thing that moves, so an expanded section drags with its blocks.
function useSortableItem(id: string) {
  const s = useSortable({ id });
  return {
    ref: s.setNodeRef,
    style: { transform: CSS.Translate.toString(s.transform), transition: s.transition },
    className: s.isDragging ? "relative z-10 rounded-md bg-white shadow-pop" : undefined,
    handle: { ...s.attributes, ...s.listeners },
  };
}

function Row({ selected, depth, label, disabled, expandable, expanded, onToggleExpand, onSelect, onHover, actions, handle }: {
  selected: boolean; depth: number; label: string; disabled?: boolean; expandable?: boolean; expanded?: boolean;
  onToggleExpand?: () => void; onSelect: () => void; onHover: () => void; actions: React.ReactNode; handle?: React.HTMLAttributes<HTMLButtonElement>;
}) {
  const { t } = useI18n();
  return (
    <div style={{ paddingInlineStart: 4 + depth * 14 }}
      className={cx("group flex h-8 items-center gap-1 rounded-md pe-1 text-[13px]", selected ? "bg-brand-tint text-brand" : "hover:bg-subtle", disabled && "opacity-50")}
      onMouseEnter={onHover}>
      {expandable ? (
        <button type="button" onClick={onToggleExpand} aria-label={expanded ? t("ve.collapse") : t("ve.expand")} className="rounded p-0.5 text-ink-subtle hover:text-ink">
          {expanded ? <ChevronDown className="size-3.5" /> : <ChevronRight className="size-3.5 rtl:-scale-x-100" />}
        </button>
      ) : <span className="w-4.5" />}
      <button type="button" onClick={onSelect} className="min-w-0 flex-1 truncate text-start" title={label}>{label}</button>
      <span className="flex items-center opacity-0 focus-within:opacity-100 group-hover:opacity-100">{actions}</span>
      {handle && (
        <button type="button" {...handle} aria-label={t("ve.drag", { name: label })} className="cursor-grab touch-none rounded p-0.5 text-ink-subtle hover:text-ink active:cursor-grabbing">
          <GripVertical className="size-3.5" />
        </button>
      )}
    </div>
  );
}

function RowActions({ disabled, onToggle, onDuplicate, onRemove }: { disabled?: boolean; onToggle: () => void; onDuplicate: () => void; onRemove: () => void }) {
  const { t } = useI18n();
  return (
    <>
      <button type="button" onClick={onToggle} aria-label={disabled ? t("ve.show") : t("ve.hide")} title={disabled ? t("ve.show") : t("ve.hide")} className="rounded p-1 text-ink-subtle hover:text-ink">
        {disabled ? <EyeOff className="size-3.5" /> : <Eye className="size-3.5" />}
      </button>
      <MenuButton label={<MoreHorizontal className="size-3.5" aria-label={t("ve.more")} />}>
        {(close) => (
          <>
            <button type="button" role="menuitem" className="flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-sm hover:bg-subtle" onClick={() => { close(); onDuplicate(); }}><Copy className="size-4" />{t("ve.duplicate")}</button>
            <button type="button" role="menuitem" className="flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-sm text-danger hover:bg-subtle" onClick={() => { close(); onRemove(); }}><Trash2 className="size-4" />{t("ve.remove")}</button>
          </>
        )}
      </MenuButton>
    </>
  );
}

function SectionRow(p: ContainerProps & { k: string; data: SectionData }) {
  const { t } = useI18n();
  const schema = p.s.sections[p.data.type];
  const [open, setOpen] = useState(false);
  const isSel = p.sel?.file === p.file && p.sel.key === p.k;
  useEffect(() => { if (isSel) setOpen(true); }, [isSel]);
  const canBlocks = (schema?.blocks?.length ?? 0) > 0;
  const item = useSortableItem(p.k);
  // A section's blocks fold away while it's dragged (as in Shopify), so every
  // row is one line high and lands where it's dropped; they reopen after.
  const [dragging, setDragging] = useState(false);
  useDndMonitor({
    onDragStart: (e) => { if (e.active.id === p.k) setDragging(true); },
    onDragEnd: () => setDragging(false), onDragCancel: () => setDragging(false),
  });
  return (
    <li ref={item.ref} style={item.style} className={item.className}>
      <Row depth={0} handle={item.handle} selected={isSel && !p.sel?.blocks.length} label={offLabel(p.s, schema?.capability, schema?.name ?? p.data.type, t("ve.feature_off"))} disabled={p.data.disabled || !capOn(p.s, schema?.capability)}
        expandable={canBlocks || Object.keys(p.data.blocks ?? {}).length > 0} expanded={open} onToggleExpand={() => setOpen(!open)}
        onSelect={() => p.select({ file: p.file, key: p.k, blocks: [] })} onHover={() => p.onHover(p.file, p.k)}
        actions={<RowActions disabled={p.data.disabled} onToggle={() => p.toggleSection(p.file, p.k)} onDuplicate={() => p.duplicateSection(p.file, p.k)} onRemove={() => void p.removeSection(p.file, p.k)} />} />
      {open && !dragging && <BlockList {...p} sectionKey={p.k} path={[]} parent={p.data} parentSchema={schema} depth={1} />}
    </li>
  );
}

function BlockList(p: ContainerProps & { sectionKey: string; path: string[]; parent: { blocks?: Record<string, import("./api").BlockData>; block_order?: string[] }; parentSchema?: Schema; depth: number }) {
  const { t } = useI18n();
  const sensors = useDnd();
  const order = orderOf(p.parent).filter((id) => p.parent.blocks?.[id] && !p.parent.blocks[id].static);
  const [adding, setAdding] = useState(false);
  const existing = order.map((id) => p.parent.blocks![id].type);
  const options = blockOptions(p.s, p.parentSchema, existing);
  const only = options.length === 1 ? options[0] : null;
  const count = order.length;
  const full = !!p.parentSchema?.max_blocks && count >= p.parentSchema.max_blocks;
  const onDragEnd = (e: DragEndEvent) => {
    if (!e.over || e.active.id === e.over.id) return;
    const full = orderOf(p.parent);
    p.moveBlock(p.file, p.sectionKey, p.path, full.indexOf(String(e.active.id)), full.indexOf(String(e.over.id)));
  };
  return (
    <div>
      <DndContext sensors={sensors} collisionDetection={underPointer} onDragEnd={onDragEnd}>
        <SortableContext items={order} strategy={verticalListSortingStrategy}>
          <ul>{order.map((id) => <BlockRow key={id} {...p} id={id} />)}</ul>
        </SortableContext>
      </DndContext>
      {options.length > 0 && !full && (
        <button type="button" onClick={() => only ? p.addBlock(p.file, p.sectionKey, p.path, only.type, only.preset) : setAdding(true)} style={{ paddingInlineStart: 8 + p.depth * 14 }}
          className="flex w-full items-center gap-2 rounded-md py-1 text-[12px] font-medium text-brand hover:bg-brand-tint"><Plus className="size-3.5" />{only ? t("ve.add_named", { name: only.name }) : t("ve.add_block")}</button>
      )}
      {adding && <AddBlock options={options} onClose={() => setAdding(false)}
        onAdd={(type, preset) => { p.addBlock(p.file, p.sectionKey, p.path, type, preset); setAdding(false); }} />}
    </div>
  );
}

// A block's row reads its own text where it has some ("Free delivery…"), so
// two blocks of one type can be told apart.
function blockLabel(settings?: Record<string, unknown>) {
  for (const k of ["heading", "title", "label", "text", "author"]) {
    const v = settings?.[k];
    if (typeof v === "string") {
      const plain = v.replace(/<[^>]*>/g, " ").replace(/\s+/g, " ").trim();
      if (plain) return plain;
    }
  }
  return "";
}

function BlockRow(p: ContainerProps & { sectionKey: string; path: string[]; parent: { blocks?: Record<string, import("./api").BlockData> }; parentSchema?: Schema; depth: number; id: string }) {
  const { t } = useI18n();
  const b = p.parent.blocks![p.id];
  const path = [...p.path, p.id];
  const local = p.parentSchema?.blocks?.find((x) => x.type === b.type);
  const themeSchema = p.s.blocks[b.type];
  const defaults = Object.fromEntries((local?.settings ?? themeSchema?.settings ?? []).filter((x) => x.id && x.default !== undefined).map((x) => [x.id, x.default]));
  const name = blockLabel({ ...defaults, ...b.settings }) || local?.name || themeSchema?.name || b.type;
  const [open, setOpen] = useState(false);
  const isSel = p.sel?.file === p.file && p.sel.key === p.sectionKey && p.sel.blocks.join("/") === path.join("/");
  const nested = !local?.settings?.length && (themeSchema?.blocks?.length ?? 0) > 0;
  const item = useSortableItem(p.id);
  return (
    <li ref={item.ref} style={item.style} className={item.className}>
      <Row depth={p.depth} handle={item.handle} selected={isSel} label={offLabel(p.s, local?.capability ?? themeSchema?.capability, stripTags(name), t("ve.feature_off"))} disabled={b.disabled || !capOn(p.s, local?.capability ?? themeSchema?.capability)} expandable={nested} expanded={open} onToggleExpand={() => setOpen(!open)}
        onSelect={() => p.select({ file: p.file, key: p.sectionKey, blocks: path })} onHover={() => p.onHover(p.file, p.sectionKey, path)}
        actions={<RowActions disabled={b.disabled} onToggle={() => p.toggleBlock(p.file, p.sectionKey, path)} onDuplicate={() => p.duplicateBlock(p.file, p.sectionKey, path)} onRemove={() => p.removeBlock(p.file, p.sectionKey, path)} />} />
      {open && nested && <BlockList {...p} path={path} parent={b} parentSchema={themeSchema} depth={p.depth + 1} />}
    </li>
  );
}
const stripTags = (s: string) => s.replace(/<[^>]*>/g, "").slice(0, 60);

// A section or block whose store feature is off still sits in the template
// but renders nothing; its row says so.
function offLabel(s: EditorState, capability: string | undefined, name: string, off: string) {
  return capOn(s, capability) ? name : `${name} · ${off}`;
}

// ---------- add section / block ----------

function AddSection({ s, place, doc, onClose, onAdd }: { s: EditorState; place: Place; doc: ReturnType<typeof asTemplate>; onClose: () => void; onAdd: (type: string, preset: number) => void }) {
  const { t } = useI18n();
  const [q, setQ] = useState("");
  const counts: Record<string, number> = {};
  for (const k of doc.order) { const ty = doc.sections[k]?.type; if (ty) counts[ty] = (counts[ty] ?? 0) + 1; }
  const options = Object.entries(s.sections).flatMap(([type, sc]) =>
    (sc.presets ?? []).map((pr, i) => ({ type, preset: i, name: pr.name, schema: sc })))
    .filter((o) => allowedIn(o.schema, place) && capOn(s, o.schema.capability) && !(o.schema.limit && (counts[o.type] ?? 0) >= o.schema.limit))
    .filter((o) => !q || o.name.toLowerCase().includes(q.toLowerCase()))
    .sort((a, b) => a.name.localeCompare(b.name));
  return (
    <Modal open variant="sheet" title={t("ve.add_section")} onClose={onClose}>
      <Input autoFocus value={q} onChange={(e) => setQ(e.target.value)} placeholder={t("ve.search_sections")} aria-label={t("ve.search_sections")} />
      <ul className="grid grid-cols-2 gap-2">
        {options.map((o) => (
          <li key={o.type + o.preset}>
            <button type="button" onClick={() => onAdd(o.type, o.preset)} className="flex h-24 w-full flex-col justify-between rounded-xl border border-line p-3 text-start hover:border-brand hover:bg-brand-tint">
              <SectionThumb blocks={o.schema.presets?.[o.preset]?.blocks?.length ?? 0} />
              <span className="truncate text-[13px] font-medium">{o.name}</span>
            </button>
          </li>
        ))}
        {options.length === 0 && <li className="col-span-2 py-6 text-center text-sm text-ink-muted">{t("ve.no_sections")}</li>}
      </ul>
    </Modal>
  );
}

// A simple wireframe thumbnail (themes don't ship screenshots yet).
function SectionThumb({ blocks }: { blocks: number }) {
  return (
    <span className="flex h-8 w-full gap-1" aria-hidden>
      {Array.from({ length: Math.max(1, Math.min(blocks, 4)) }, (_, i) => <span key={i} className="flex-1 rounded bg-muted" />)}
    </span>
  );
}

// The blocks a container can take now: its own definitions, then theme
// blocks (one entry per preset) when it accepts @theme, minus those at their limit.
function blockOptions(s: EditorState, parentSchema: Schema | undefined, existing: string[]) {
  const defs = parentSchema?.blocks ?? [];
  const local = defs.filter((d) => d.type !== "@theme" && d.type !== "@app" && capOn(s, d.capability ?? s.blocks[d.type]?.capability)).map((d) => ({ type: d.type, name: d.name ?? s.blocks[d.type]?.name ?? d.type, limit: d.limit,
    // A theme block named by the section starts from its first preset; a section-local definition has none.
    preset: !d.settings && s.blocks[d.type]?.presets?.length ? 0 : undefined as number | undefined }));
  const themeBlocks = defs.some((d) => d.type === "@theme")
    ? Object.entries(s.blocks).filter(([type, sc]) => !type.startsWith("_") && !type.startsWith("@app/") && capOn(s, sc.capability)).flatMap(([type, sc]) => (sc.presets?.length ? sc.presets : [{ name: sc.name ?? type }]).map((pr, i) => ({ type, name: pr.name, limit: undefined as number | undefined, preset: sc.presets?.length ? i : undefined })))
    : [];
  // Installed apps' blocks (@app/<app>/<block>) where the container accepts @app.
  const appBlocks = defs.some((d) => d.type === "@app")
    ? Object.entries(s.blocks).filter(([type]) => type.startsWith("@app/")).map(([type, sc]) => ({ type, name: `${sc.name ?? type} · ${type.split("/")[1]}`, limit: undefined as number | undefined, preset: undefined as number | undefined }))
    : [];
  return [...local, ...themeBlocks.filter((tb) => !local.some((l) => l.type === tb.type)), ...appBlocks]
    .filter((o) => !(o.limit && existing.filter((x) => x === o.type).length >= o.limit));
}

function AddBlock({ options, onClose, onAdd }: { options: ReturnType<typeof blockOptions>; onClose: () => void; onAdd: (type: string, preset?: number) => void }) {
  const { t } = useI18n();
  return (
    <Modal open size="sm" title={t("ve.add_block")} onClose={onClose}>
      <ul className="grid grid-cols-2 gap-2">
        {options.map((o) => (
          <li key={o.type + (o.preset ?? "")}>
            <button type="button" onClick={() => onAdd(o.type, o.preset)} className="w-full truncate rounded-lg border border-line px-3 py-2.5 text-start text-[13px] font-medium hover:border-brand hover:bg-brand-tint">{o.name}</button>
          </li>
        ))}
      </ul>
    </Modal>
  );
}

