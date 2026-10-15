// Theme code editor (specs 19): file tree, CodeMirror tabs, live theme
// check, preview, history, restore points, conflict merge and presence.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useBlocker, useParams } from "@tanstack/react-router";
import { EditorState } from "@codemirror/state";
import { EditorView } from "@codemirror/view";
import { gotoLine, openSearchPanel } from "@codemirror/search";
import { foldAll, unfoldAll } from "@codemirror/language";
import {
  ArrowLeft, Archive, ChevronDown, Paintbrush, CircleAlert, Download, Eye, FolderTree, History, ListTree, Moon, RefreshCw, Save, Search, Sparkles, Sun,
  TriangleAlert, WrapText, X,
} from "lucide-react";
import { api, ApiError, download, storePath } from "../../../lib/api";
import { useI18n } from "../../../lib/i18n";
import { useStore, meQuery } from "../../../lib/store";
import { useStoreEvents } from "../../../lib/realtime";
import { Badge, Button, confirmDialog, cx, ErrorState, Skeleton, useToast } from "../../../components/ui";
import type { Key } from "../../../locales/en";
import { codeApi, conflictOf, initial, isBinary, personName, type Editor, type Folder, type Problem } from "./api";
import { baseExtensions, languageFor, languageSlot, readOnlySlot, showProblems, themeExt, themeSlot, wrapSlot, type ThemeContext } from "./cm";
import { canFormat, format } from "./format";
import { hasMarkers, merge3 } from "./merge";
import { AddFileDialog, ConflictDialog, DeleteDialog, FileTree, GoToFile, HistoryDialog, RenameDialog, SnapshotsDialog } from "./parts";

type Tab = { path: string; base: string; sha: string; state: EditorState | null; dirty: boolean; problems: Problem[]; stale?: string; binary?: boolean };
type ConflictState = { path: string; theirs: string; sha: string; merged: string; conflicts: number; author: string; deleted: boolean };
type Hit = { path: string; line: number; from: number; to: number; text: string };

const pref = (k: string, d: boolean) => { try { const v = localStorage.getItem(k); return v === null ? d : v === "1"; } catch { return d; } };
const setPref = (k: string, v: boolean) => { try { localStorage.setItem(k, v ? "1" : "0"); } catch { /* private mode */ } };
const isMac = typeof navigator !== "undefined" && /Mac/.test(navigator.platform);
const mod = isMac ? "⌘" : "Ctrl";

export function CodeEditorPage() {
  const { themeId, handle } = useParams({ strict: false }) as { themeId: string; handle: string };
  const { t } = useI18n();
  const { id: storeId, can, summary } = useStore();
  const toast = useToast();
  const qc = useQueryClient();
  const me = useQuery(meQuery);
  const capi = useMemo(() => codeApi(storeId!, themeId), [storeId, themeId]);
  const canEdit = can("online_store.themes.edit_code");
  const canPublish = can("online_store.themes.publish");

  const theme = useQuery({ queryKey: ["store", storeId, "theme", themeId], enabled: !!storeId, queryFn: capi.theme });
  const files = useQuery({ queryKey: ["store", storeId, "theme", themeId, "files"], enabled: !!storeId, queryFn: capi.files });
  const spec = useQuery({ queryKey: ["liquid-spec", storeId], enabled: !!storeId, queryFn: capi.spec, staleTime: Infinity });
  const paths = useMemo(() => new Set((files.data ?? []).map((f) => f.path)), [files.data]);

  // ---- editor state ----
  const host = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView | null>(null);
  const tabs = useRef(new Map<string, Tab>());
  const [order, setOrder] = useState<string[]>([]);
  const [active, setActiveState] = useState<string | null>(null);
  const activeRef = useRef<string | null>(null);
  const [, rerender] = useState(0);
  const bump = () => rerender((n) => n + 1);
  const [dark, setDark] = useState(() => pref("sooquna.code.dark", false));
  const [wrap, setWrap] = useState(() => pref("sooquna.code.wrap", false));
  const [saving, setSaving] = useState(false);
  const [themeProblems, setThemeProblems] = useState<Problem[] | null>(null);
  const [panel, setPanel] = useState<"problems" | "search" | null>("problems");
  const [showPreview, setShowPreview] = useState(false);
  const [showTree, setShowTree] = useState(true);
  const [dialog, setDialog] = useState<
    { kind: "add"; folder: Folder } | { kind: "rename" | "duplicate" | "delete" | "history"; path: string } | { kind: "snapshots" } | { kind: "goto" } | null
  >(null);
  const [conflict, setConflict] = useState<ConflictState | null>(null);
  const [others, setOthers] = useState<Editor[]>([]);
  const [reloadKey, setReloadKey] = useState(0);
  const uploadInput = useRef<HTMLInputElement>(null);

  // Autocomplete context: snippet/section names, theme setting ids, translation keys.
  const ctxRef = useRef<ThemeContext>({ snippets: [], sections: [], settingIds: [], translationKeys: [] });
  useEffect(() => {
    const list = files.data ?? [];
    const names = (dir: string, ext: string) => list.filter((f) => f.path.startsWith(dir + "/") && f.path.endsWith(ext)).map((f) => f.path.slice(dir.length + 1, -ext.length));
    ctxRef.current = { ...ctxRef.current, snippets: names("snippets", ".liquid"), sections: names("sections", ".liquid") };
    const loadJSON = async (p: string) => (paths.has(p) ? JSON.parse((await capi.open(p)).content) : null);
    loadJSON("config/settings_schema.json").then((s: { settings?: { id?: string }[] }[] | null) => {
      ctxRef.current.settingIds = (s ?? []).flatMap((g) => (g.settings ?? []).map((x) => x.id).filter((x): x is string => !!x));
    }).catch(() => {});
    const loc = [...paths].find((p) => /^locales\/[a-z-]+\.default\.json$/i.test(p));
    if (loc) loadJSON(loc).then((o: Record<string, unknown>) => {
      const keys: string[] = [];
      const walk = (v: unknown, pre: string) => {
        if (v && typeof v === "object") for (const [k, x] of Object.entries(v)) walk(x, pre ? `${pre}.${k}` : k);
        else keys.push(pre);
      };
      walk(o, "");
      ctxRef.current.translationKeys = keys;
    }).catch(() => {});
  }, [files.data]); // eslint-disable-line react-hooks/exhaustive-deps

  const anyDirty = [...tabs.current.values()].some((x) => x.dirty);
  useBlocker({
    shouldBlockFn: async () => !(await confirmDialog({ title: t("common.leave_title"), body: t("code.leave_body"), confirmLabel: t("common.leave"), tone: "critical" })),
    disabled: !anyDirty, enableBeforeUnload: anyDirty,
  });

  // ---- live lint (debounced) ----
  const lintTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const lintAbort = useRef<AbortController | null>(null);
  const lint = useCallback((path: string) => {
    clearTimeout(lintTimer.current);
    lintTimer.current = setTimeout(async () => {
      const tab = tabs.current.get(path);
      if (!tab || tab.binary) return;
      const content = path === activeRef.current && view.current ? view.current.state.doc.toString() : tab.state?.doc.toString() ?? "";
      lintAbort.current?.abort();
      const ac = new AbortController();
      lintAbort.current = ac;
      try {
        tab.problems = await capi.checkFile(path, content, ac.signal);
        if (path === activeRef.current && view.current) showProblems(view.current, tab.problems);
        bump();
      } catch { /* aborted or offline: keep the last result */ }
    }, 700);
  }, [capi]);

  // ---- state per file ----
  const save = useRef<(path?: string) => Promise<void>>(async () => {});
  const makeState = useCallback((path: string, doc: string) => EditorState.create({
    doc,
    extensions: [
      baseExtensions({
        onSave: () => void save.current(),
        onChange: () => {
          const p = activeRef.current;
          const tab = p ? tabs.current.get(p) : undefined;
          if (!tab || !view.current) return;
          const now = view.current.state.doc;
          const dirty = now.length !== tab.base.length || now.toString() !== tab.base;
          if (dirty !== tab.dirty) { tab.dirty = dirty; bump(); }
          lint(tab.path);
        },
      }),
      languageSlot.of(languageFor(path, spec.data, () => ctxRef.current)),
      themeSlot.of(themeExt(dark)),
      wrapSlot.of(wrap ? EditorView.lineWrapping : []),
      readOnlySlot.of(EditorState.readOnly.of(!canEdit)),
    ],
  }), [spec.data, dark, wrap, canEdit, lint]);

  // One EditorView; tabs swap their EditorState in and out (undo history stays per tab).
  useEffect(() => {
    if (!host.current) return;
    const v = new EditorView({ parent: host.current, state: EditorState.create({ doc: "" }) });
    view.current = v;
    return () => { v.destroy(); view.current = null; };
  }, []);

  const activate = useCallback((path: string | null) => {
    const v = view.current;
    const prev = activeRef.current ? tabs.current.get(activeRef.current) : undefined;
    if (v && prev && !prev.binary) prev.state = v.state;
    activeRef.current = path;
    setActiveState(path);
    const next = path ? tabs.current.get(path) : undefined;
    if (v && next?.state) {
      v.setState(next.state);
      v.dispatch({ effects: [themeSlot.reconfigure(themeExt(dark)), wrapSlot.reconfigure(wrap ? EditorView.lineWrapping : [])] });
      showProblems(v, next.problems);
      requestAnimationFrame(() => v.focus());
    }
  }, [dark, wrap]);

  const openFile = useCallback(async (path: string, select?: { from: number; to: number }) => {
    let tab = tabs.current.get(path);
    if (!tab) {
      if (isBinary(path)) {
        tab = { path, base: "", sha: "", state: null, dirty: false, problems: [], binary: true };
        tabs.current.set(path, tab);
      } else {
        try {
          const f = await capi.open(path);
          tab = { path, base: f.content, sha: f.sha, state: makeState(path, f.content), dirty: false, problems: f.problems };
          tabs.current.set(path, tab);
        } catch (e) {
          toast((e as Error).message, true);
          return;
        }
      }
      setOrder((o) => (o.includes(path) ? o : [...o, path]));
    }
    activate(path);
    if (select && view.current && !tab.binary) {
      view.current.dispatch({ selection: { anchor: select.from, head: select.to }, scrollIntoView: true });
    }
  }, [capi, makeState, activate, toast]);

  const closeTab = async (path: string) => {
    const tab = tabs.current.get(path);
    if (tab?.dirty && !(await confirmDialog({ title: t("code.discard_title"), body: t("code.discard_body", { path }), confirmLabel: t("code.discard"), tone: "critical" }))) return;
    tabs.current.delete(path);
    const rest = order.filter((p) => p !== path);
    setOrder(rest);
    if (activeRef.current === path) {
      activeRef.current = null;
      activate(rest.at(-1) ?? null);
    }
  };

  // Apply (or re-apply) toggles to the open editor.
  useEffect(() => {
    view.current?.dispatch({ effects: [themeSlot.reconfigure(themeExt(dark)), wrapSlot.reconfigure(wrap ? EditorView.lineWrapping : [])] });
    setPref("sooquna.code.dark", dark);
    setPref("sooquna.code.wrap", wrap);
  }, [dark, wrap]);

  const docOf = (tab: Tab) => (tab.path === activeRef.current && view.current ? view.current.state.doc.toString() : tab.state?.doc.toString() ?? "");
  const setDoc = (tab: Tab, text: string) => {
    if (tab.path === activeRef.current && view.current) {
      view.current.dispatch({ changes: { from: 0, to: view.current.state.doc.length, insert: text } });
    } else if (tab.state) {
      tab.state = tab.state.update({ changes: { from: 0, to: tab.state.doc.length, insert: text } }).state;
    }
  };
  const refreshFiles = () => qc.invalidateQueries({ queryKey: ["store", storeId, "theme", themeId, "files"] });

  // ---- save ----
  save.current = async (path?: string) => {
    const p = path ?? activeRef.current;
    const tab = p ? tabs.current.get(p) : undefined;
    if (!tab || tab.binary || !canEdit || saving) return;
    const content = docOf(tab);
    if (hasMarkers(content)) { toast(t("code.markers_left"), true); return; }
    setSaving(true);
    try {
      const res = await capi.save(tab.path, content, tab.sha);
      Object.assign(tab, { base: content, sha: res.sha, problems: res.problems, dirty: docOf(tab) !== content, stale: undefined });
      if (tab.path === activeRef.current && view.current) showProblems(view.current, res.problems);
      const errs = res.problems.filter((x) => x.severity === "error").length;
      toast(errs ? t("code.saved_with_errors", { n: errs }) : t("code.saved"), errs > 0);
      setThemeProblems(null);
      setReloadKey((k) => k + 1);
      void refreshFiles();
    } catch (e) {
      const c = conflictOf(e);
      if (c) {
        const m = merge3(tab.base, content, c.content ?? "", { mine: t("code.conflict_label_mine"), theirs: personName(c.author) || t("code.someone") });
        setConflict({ path: tab.path, theirs: c.content ?? "", sha: c.sha, merged: m.text, conflicts: m.conflicts, author: personName(c.author), deleted: c.deleted });
      } else if (e instanceof ApiError && e.code === "invalid_theme") {
        tab.problems = e.errors.map((x) => {
          const m = /^(.*?):(\d+): (.*)$/.exec(x.message ?? "");
          return { path: x.field, line: m ? Number(m[2]) : undefined, severity: "error" as const, message: m ? m[3] : x.message ?? "" };
        });
        if (tab.path === activeRef.current && view.current) showProblems(view.current, tab.problems);
        setPanel("problems");
        toast(theme.data?.role === "main" ? t("code.live_rejected") : e.message, true);
      } else toast((e as Error).message, true);
    } finally {
      setSaving(false);
      bump();
    }
  };

  const resolve = async (how: "mine" | "theirs" | "merged", text?: string) => {
    const c = conflict!;
    const tab = tabs.current.get(c.path);
    setConflict(null);
    if (!tab) return;
    if (how === "theirs") {
      if (c.deleted) { tabs.current.delete(c.path); setOrder((o) => o.filter((p) => p !== c.path)); activate(null); return; }
      setDoc(tab, c.theirs);
      Object.assign(tab, { base: c.theirs, sha: c.sha, dirty: false, stale: undefined });
      bump();
      return;
    }
    const mine = how === "mine" ? docOf(tab) : text ?? "";
    if (c.deleted) {
      try {
        const res = await capi.create(c.path, mine);
        Object.assign(tab, { base: mine, sha: res.sha, dirty: false, problems: res.problems });
        toast(t("code.saved"));
        void refreshFiles();
      } catch (e) { toast((e as Error).message, true); }
      bump();
      return;
    }
    Object.assign(tab, { base: c.theirs, sha: c.sha });
    setDoc(tab, mine);
    tab.dirty = true;
    bump();
    if (!hasMarkers(mine)) await save.current(c.path);
    else toast(t("code.markers_left"), true);
  };

  // ---- file actions ----
  const createFile = async (path: string, content: string) => {
    await capi.create(path, content);
    await refreshFiles();
    setDialog(null);
    await openFile(path);
    toast(t("code.created"));
  };
  const renameFile = async (from: string, to: string) => {
    if (tabs.current.get(from)?.dirty) throw new Error(t("code.save_first"));
    await capi.rename(from, to);
    const tab = tabs.current.get(from);
    if (tab) {
      tabs.current.delete(from);
      tab.path = to;
      tab.sha = (await capi.open(to)).sha;
      tabs.current.set(to, tab);
      setOrder((o) => o.map((p) => (p === from ? to : p)));
      if (activeRef.current === from) { activeRef.current = to; setActiveState(to); }
    }
    await refreshFiles();
    setDialog(null);
    toast(t("code.renamed"));
  };
  const duplicateFile = async (from: string, to: string) => {
    const tab = tabs.current.get(from);
    const content = tab && !tab.binary ? docOf(tab) : (await capi.open(from)).content;
    await createFile(to, content);
  };
  const deleteFile = async (path: string) => {
    await capi.remove(path);
    tabs.current.delete(path);
    setOrder((o) => o.filter((p) => p !== path));
    if (activeRef.current === path) { activeRef.current = null; activate(null); }
    await refreshFiles();
    setDialog(null);
    toast(t("code.deleted_toast"));
  };
  const upload = async (list: FileList | null) => {
    for (const f of Array.from(list ?? [])) {
      try {
        await capi.upload(f);
        toast(t("code.uploaded", { name: f.name }));
      } catch (e) { toast(`${f.name}: ${(e as Error).message}`, true); }
    }
    void refreshFiles();
  };
  const reloadTab = async (path: string) => {
    const tab = tabs.current.get(path);
    if (!tab || tab.binary) return;
    const f = await capi.open(path);
    setDoc(tab, f.content);
    Object.assign(tab, { base: f.content, sha: f.sha, dirty: false, problems: f.problems, stale: undefined });
    if (path === activeRef.current && view.current) showProblems(view.current, f.problems);
    bump();
  };

  // ---- theme check ----
  const runCheck = async () => {
    setPanel("problems");
    setThemeProblems(null);
    try { setThemeProblems(await capi.check()); } catch (e) { toast((e as Error).message, true); setThemeProblems([]); }
  };
  useEffect(() => { if (storeId) void runCheck(); }, [storeId, themeId]); // eslint-disable-line react-hooks/exhaustive-deps
  const errorFiles = useMemo(() => {
    const s = new Set((themeProblems ?? []).filter((p) => p.severity === "error").map((p) => p.path));
    for (const tab of tabs.current.values()) {
      if (tab.problems.some((p) => p.severity === "error")) s.add(tab.path); else if (themeProblems === null) s.delete(tab.path);
    }
    return s;
  }, [themeProblems, order, active, saving]); // eslint-disable-line react-hooks/exhaustive-deps

  // ---- presence & live updates ----
  const beat = useCallback(async (leaving = false) => {
    try { setOthers(await capi.presence(activeRef.current ?? "", leaving)); } catch { /* best effort */ }
  }, [capi]);
  useEffect(() => { void beat(); }, [active, beat]);
  useEffect(() => {
    const h = setInterval(() => void beat(), 20_000);
    return () => { clearInterval(h); void beat(true); };
  }, [beat]);
  useStoreEvents(storeId ?? undefined, (ev) => {
    const d = ev.data as { theme_id?: string; by_id?: string; by?: string; action?: string; meta?: { path?: string; new_path?: string } } | null;
    if (!d || d.theme_id !== themeId) return;
    if (ev.type === "theme.presence") { void beat(); return; }
    if (ev.type !== "theme.file_changed" || d.by_id === me.data?.id) return;
    void refreshFiles();
    const touched = [d.meta?.path, d.meta?.new_path].filter((x): x is string => !!x);
    for (const p of touched) {
      const tab = tabs.current.get(p);
      if (!tab) continue;
      if (tab.dirty) { tab.stale = personName(d.by ?? "") || t("code.someone"); bump(); } else void reloadTab(p).catch(() => {});
    }
    if (d.action === "theme.snapshot_restored") for (const p of tabs.current.keys()) if (!tabs.current.get(p)?.dirty) void reloadTab(p).catch(() => {});
  });

  // ---- keyboard ----
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const m = isMac ? e.metaKey : e.ctrlKey;
      if (!m) return;
      const k = e.key.toLowerCase();
      if (k === "p" && !e.shiftKey) { e.preventDefault(); setDialog({ kind: "goto" }); }
      else if (k === "s") { e.preventDefault(); void save.current(); }
      else if (k === "f" && e.shiftKey) { e.preventDefault(); setPanel("search"); }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  // ---- search across files ----
  const [q, setQ] = useState("");
  const [replace, setReplace] = useState("");
  const [matchCase, setMatchCase] = useState(false);
  const [hits, setHits] = useState<Hit[] | null>(null);
  const [searching, setSearching] = useState(false);
  const textOf = async (path: string) => {
    const tab = tabs.current.get(path);
    return tab && !tab.binary ? docOf(tab) : (await capi.open(path)).content;
  };
  const search = async () => {
    if (!q) return;
    setSearching(true);
    const list = (files.data ?? []).filter((f) => !isBinary(f.path)).map((f) => f.path);
    const out: Hit[] = [];
    const needle = matchCase ? q : q.toLowerCase();
    for (let i = 0; i < list.length; i += 8) {
      const chunk = await Promise.all(list.slice(i, i + 8).map(async (p) => [p, await textOf(p).catch(() => "")] as const));
      for (const [p, text] of chunk) {
        const hay = matchCase ? text : text.toLowerCase();
        let at = hay.indexOf(needle);
        while (at >= 0 && out.length < 2000) {
          const lineStart = text.lastIndexOf("\n", at - 1) + 1;
          const lineEnd = text.indexOf("\n", at);
          out.push({ path: p, line: text.slice(0, at).split("\n").length, from: at, to: at + q.length, text: text.slice(lineStart, lineEnd < 0 ? undefined : lineEnd).trim() });
          at = hay.indexOf(needle, at + needle.length);
        }
      }
    }
    setHits(out);
    setSearching(false);
  };
  const replaceAll = async () => {
    if (!hits?.length || !canEdit) return;
    const byFile = [...new Set(hits.map((h) => h.path))];
    if (!(await confirmDialog({ title: t("code.replace_all_title"), body: t("code.replace_all_body", { n: hits.length, files: byFile.length }), confirmLabel: t("code.replace_all") }))) return;
    for (const p of byFile) {
      await openFile(p);
      const tab = tabs.current.get(p)!;
      const text = docOf(tab);
      const re = new RegExp(q.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"), matchCase ? "g" : "gi");
      setDoc(tab, text.replace(re, () => replace));
      tab.dirty = docOf(tab) !== tab.base;
    }
    bump();
    setHits(null);
    toast(t("code.replaced", { files: byFile.length }));
  };

  // ---- preview ----
  const preview = useQuery({ queryKey: ["store", storeId, "theme", themeId, "preview"], enabled: showPreview && !!storeId, queryFn: capi.preview, staleTime: 60 * 60_000 });
  const samples = useQuery({
    queryKey: ["store", storeId, "code-preview-samples"], enabled: showPreview && !!storeId, staleTime: 5 * 60_000,
    queryFn: async () => {
      const first = async (p: string) => {
        try { return (await api<{ data: { handle: string }[] }>(storePath(storeId!, p))).data[0]?.handle; } catch { return undefined; }
      };
      const [product, page] = await Promise.all([first("/products?limit=1&status=active"), first("/pages?limit=1")]);
      return { product, page };
    },
  });
  const pages = useMemo(() => [
    { key: "home", path: "/" },
    { key: "product", path: samples.data?.product ? `/products/${samples.data.product}` : "/collections/all" },
    { key: "collection", path: "/collections/all" },
    { key: "cart", path: "/cart" },
    { key: "search", path: "/search?q=a" },
    { key: "page", path: samples.data?.page ? `/pages/${samples.data.page}` : "/pages/contact" },
    { key: "blog", path: "/blogs/news" },
    { key: "404", path: "/this-page-does-not-exist" },
  ], [samples.data]);
  const [previewPage, setPreviewPage] = useState("home");
  useEffect(() => {
    const p = active ?? "";
    const k = ["product", "collection", "cart", "search", "blog", "404"].find((x) => p.includes(x)) ??
      (p.includes("article") ? "blog" : p.includes("page") || p.startsWith("custom_pages/") ? "page" : p.includes("index") ? "home" : null);
    if (k) setPreviewPage(k);
  }, [active]);
  const previewSrc = useMemo(() => {
    if (!preview.data) return "";
    const u = new URL(preview.data.url);
    const token = u.searchParams.get("preview_theme") ?? "";
    const target = new URL(pages.find((x) => x.key === previewPage)?.path ?? "/", u.origin);
    target.searchParams.set("preview_theme", token);
    target.searchParams.set("_r", String(reloadKey));
    return target.toString();
  }, [preview.data, pages, previewPage, reloadKey]);

  useEffect(() => { document.title = `${theme.data?.name ?? "…"} · ${t("code.title")}`; }, [theme.data?.name, t]);

  // ---- render ----
  if (theme.isError) return <div className="p-6"><ErrorState error={theme.error} retry={() => theme.refetch()} /></div>;
  const tab = active ? tabs.current.get(active) : undefined;
  const live = theme.data?.role === "main";
  const storefront = summary.data?.storefront_url?.replace(/\/$/, "");
  const fileProblems = tab?.problems ?? [];
  const otherProblems = (themeProblems ?? []).filter((p) => p.path !== active);

  return (
    <div className="fixed inset-0 flex flex-col bg-white" aria-label={t("code.title")}>
      <input ref={uploadInput} type="file" multiple hidden onChange={(e) => { void upload(e.target.files); e.target.value = ""; }} />
      {/* header */}
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3">
        <Link to="/store/$handle/storefront/themes" params={{ handle }} className="flex size-9 items-center justify-center rounded-md text-ink-muted hover:bg-muted hover:text-ink" aria-label={t("code.back")} title={t("code.back")}>
          <ArrowLeft className="size-4 rtl:-scale-x-100" />
        </Link>
        <button type="button" className="flex size-9 items-center justify-center rounded-md text-ink-muted hover:bg-muted md:hidden" aria-label={t("code.files")} onClick={() => setShowTree(!showTree)}>
          <FolderTree className="size-4" />
        </button>
        <div className="flex min-w-0 items-center gap-2">
          <h1 className="truncate text-[15px] font-semibold text-ink">{theme.data?.name ?? "…"}</h1>
          {theme.data && <Badge tone={live ? "success" : undefined}>{live ? t("code.live") : theme.data.role === "development" ? t("code.development") : t("code.draft")}</Badge>}
          {!canEdit && <Badge>{t("code.read_only")}</Badge>}
        </div>
        {others.length > 0 && (
          <div className="ms-2 flex -space-x-1.5 rtl:space-x-reverse" aria-label={t("code.also_editing")}>
            {others.slice(0, 4).map((o) => (
              <span key={o.user_id} title={`${personName(o.name)} — ${o.file || t("code.no_file")}`}
                className="flex size-7 items-center justify-center rounded-full border-2 border-white bg-brand-tint text-[11px] font-semibold text-brand">{initial(o.name)}</span>
            ))}
          </div>
        )}
        <div className="flex-1" />
        <div className="hidden items-center gap-1 lg:flex">
          <IconBtn label={t("code.goto_file") + ` (${mod}+P)`} onClick={() => setDialog({ kind: "goto" })}><Search className="size-4" /></IconBtn>
          <IconBtn label={t("code.history")} disabled={!tab || tab.binary} onClick={() => tab && setDialog({ kind: "history", path: tab.path })}><History className="size-4" /></IconBtn>
          <IconBtn label={t("code.snapshots")} onClick={() => setDialog({ kind: "snapshots" })}><Archive className="size-4" /></IconBtn>
          <IconBtn label={wrap ? t("code.wrap_off") : t("code.wrap_on")} pressed={wrap} onClick={() => setWrap(!wrap)}><WrapText className="size-4" /></IconBtn>
          <IconBtn label={dark ? t("code.light") : t("code.dark")} onClick={() => setDark(!dark)}>{dark ? <Sun className="size-4" /> : <Moon className="size-4" />}</IconBtn>
          <IconBtn label={t("code.download")} onClick={() => void download(storePath(storeId!, `/themes/${themeId}/download`), `${theme.data?.name ?? "theme"}.zip`).catch((e) => toast((e as Error).message, true))}><Download className="size-4" /></IconBtn>
        </div>
        <Button size="sm" onClick={() => setShowPreview(!showPreview)} aria-pressed={showPreview}><Eye className="size-4" /><span className="hidden sm:inline">{t("code.preview")}</span></Button>
        {can("online_store.themes.customize") && (
          <Button size="sm" onClick={() => window.open(`/editor/${encodeURIComponent(handle)}/themes/${themeId}/customize`, "_blank", "noopener")}>
            <Paintbrush className="size-4" /><span className="hidden sm:inline">{t("themes.customize")}</span>
          </Button>
        )}
        {canPublish && theme.data && !live && theme.data.role !== "development" && (
          <Button size="sm" onClick={async () => {
            if (!(await confirmDialog({ title: t("code.publish_title"), body: t("code.publish_body", { name: theme.data!.name }), confirmLabel: t("code.publish") }))) return;
            try { await capi.publish(); toast(t("code.published")); void theme.refetch(); } catch (e) { toast((e as Error).message, true); }
          }}>{t("code.publish")}</Button>
        )}
        {canEdit && <Button size="sm" variant="primary" loading={saving} disabled={!tab?.dirty} onClick={() => void save.current()} title={`${mod}+S`}><Save className="size-4" />{t("code.save")}</Button>}
      </header>

      <div className="flex min-h-0 flex-1">
        {/* tree */}
        <aside className={cx("w-64 shrink-0 border-e border-line bg-subtle", showTree ? "absolute inset-y-14 start-0 z-10 md:static" : "hidden", "md:block")}>
          {files.isPending ? <div className="p-3"><Skeleton lines={8} /></div> : (
            <FileTree files={files.data ?? []} active={active} open={new Set(order)} errors={errorFiles} canEdit={canEdit}
              onOpen={(p) => { void openFile(p); if (window.innerWidth < 768) setShowTree(false); }}
              onAdd={(folder) => setDialog({ kind: "add", folder })} onUpload={() => uploadInput.current?.click()}
              onRename={(path) => setDialog({ kind: "rename", path })} onDuplicate={(path) => setDialog({ kind: "duplicate", path })}
              onDelete={(path) => setDialog({ kind: "delete", path })} onHistory={(path) => { void openFile(path); setDialog({ kind: "history", path }); }} />
          )}
        </aside>

        {/* editor column */}
        <section className="flex min-w-0 flex-1 flex-col">
          {/* tabs */}
          <div role="tablist" aria-label={t("code.open_files")} className="flex h-10 shrink-0 items-stretch overflow-x-auto border-b border-line bg-subtle">
            {order.map((p) => {
              const x = tabs.current.get(p);
              const on = p === active;
              return (
                <div key={p} role="tab" aria-selected={on} className={cx("group flex max-w-60 items-center gap-1.5 border-e border-line ps-3 pe-1 text-[13px]", on ? "bg-white text-ink" : "text-ink-muted hover:bg-white/60")}>
                  <button type="button" className="flex min-w-0 items-center gap-1.5" onClick={() => activate(p)} title={p}>
                    {x?.problems.some((y) => y.severity === "error") && <CircleAlert className="size-3.5 shrink-0 text-danger" aria-label={t("code.has_errors")} />}
                    <span className="truncate" dir="ltr">{p.split("/").pop()}</span>
                  </button>
                  {x?.dirty && <span className="size-2 shrink-0 rounded-full bg-brand" aria-label={t("code.unsaved")} />}
                  <button type="button" onClick={() => void closeTab(p)} aria-label={t("code.close_tab", { name: p })}
                    className="rounded p-0.5 text-ink-subtle opacity-60 hover:bg-muted hover:text-ink group-hover:opacity-100"><X className="size-3.5" /></button>
                </div>
              );
            })}
          </div>
          {/* toolbar for the open file */}
          {tab && !tab.binary && (
            <div className="flex h-9 shrink-0 items-center gap-1 border-b border-line px-2 text-xs text-ink-muted">
              <span className="truncate font-mono" dir="ltr">{tab.path}</span>
              {tab.stale && <span className="ms-2 flex items-center gap-1 text-warning"><TriangleAlert className="size-3.5" />{t("code.changed_by", { who: tab.stale })}
                <button type="button" className="underline" onClick={() => void reloadTab(tab.path)}>{t("code.load_theirs")}</button></span>}
              <div className="flex-1" />
              <ToolBtn onClick={() => view.current && openSearchPanel(view.current)} label={`${t("code.find")} (${mod}+F)`}><Search className="size-3.5" /></ToolBtn>
              <ToolBtn onClick={() => view.current && gotoLine(view.current)} label={`${t("code.goto_line")} (${mod}+Alt+G)`}><ListTree className="size-3.5" /></ToolBtn>
              <ToolBtn onClick={() => view.current && foldAll(view.current)} label={t("code.fold_all")}><ChevronDown className="size-3.5" /></ToolBtn>
              <ToolBtn onClick={() => view.current && unfoldAll(view.current)} label={t("code.unfold_all")}><ChevronDown className="size-3.5 rotate-180" /></ToolBtn>
              {canEdit && canFormat(tab.path) && (
                <ToolBtn label={t("code.format")} onClick={async () => {
                  try { const out = await format(tab.path, docOf(tab)); setDoc(tab, out); } catch (e) { toast(t("code.format_failed", { msg: (e as Error).message }), true); }
                }}><Sparkles className="size-3.5" /></ToolBtn>
              )}
            </div>
          )}
          {/* editor / asset / empty */}
          <div className="relative min-h-0 flex-1">
            <div ref={host} dir="ltr" className={cx("absolute inset-0", (!tab || tab.binary) && "invisible")} />
            {tab?.binary && <AssetView path={tab.path} url={storefront ? `${storefront}/cdn/shop/t/${themeId}/assets/${tab.path.slice(7)}` : ""} />}
            {!tab && <EmptyEditor live={live} />}
          </div>
          {/* bottom panel */}
          <div className="shrink-0 border-t border-line">
            <div role="tablist" className="flex h-9 items-center gap-1 px-2 text-xs">
              <PanelTab on={panel === "problems"} onClick={() => setPanel(panel === "problems" ? null : "problems")}>
                {t("code.problems")}
                <span className={cx("rounded-full px-1.5", fileProblems.length + otherProblems.length ? "bg-danger-bg text-danger" : "bg-muted")}>{fileProblems.length + otherProblems.length}</span>
              </PanelTab>
              <PanelTab on={panel === "search"} onClick={() => setPanel(panel === "search" ? null : "search")}>{t("code.search_all")}</PanelTab>
              <div className="flex-1" />
              {panel === "problems" && <button type="button" onClick={() => void runCheck()} className="flex items-center gap-1 rounded px-2 py-1 text-ink-muted hover:bg-muted hover:text-ink"><RefreshCw className="size-3.5" />{t("code.check_theme")}</button>}
            </div>
            {panel === "problems" && (
              <ul className="max-h-48 overflow-y-auto border-t border-line text-[13px]">
                {[...fileProblems, ...otherProblems].map((p, i) => (
                  <li key={i}>
                    <button type="button" className="flex w-full items-start gap-2 px-3 py-1.5 text-start hover:bg-subtle" onClick={async () => {
                      await openFile(p.path);
                      const v = view.current;
                      if (v && p.line) { const l = v.state.doc.line(Math.min(p.line, v.state.doc.lines)); v.dispatch({ selection: { anchor: l.from }, scrollIntoView: true }); v.focus(); }
                    }}>
                      {p.severity === "error" ? <CircleAlert className="mt-0.5 size-3.5 shrink-0 text-danger" /> : <TriangleAlert className="mt-0.5 size-3.5 shrink-0 text-warning" />}
                      <span className="flex-1">{p.message}</span>
                      <span className="shrink-0 font-mono text-xs text-ink-subtle" dir="ltr">{p.path}{p.line ? `:${p.line}` : ""}</span>
                    </button>
                  </li>
                ))}
                {themeProblems === null && <li className="px-3 py-2"><Skeleton lines={1} /></li>}
                {themeProblems !== null && !fileProblems.length && !otherProblems.length && <li className="px-3 py-2 text-ink-muted">{t("code.no_problems")}</li>}
              </ul>
            )}
            {panel === "search" && (
              <div className="max-h-72 overflow-y-auto border-t border-line p-2 text-[13px]">
                <form className="flex flex-wrap items-center gap-2" onSubmit={(e) => { e.preventDefault(); void search(); }}>
                  <input value={q} onChange={(e) => setQ(e.target.value)} placeholder={t("code.search_ph")} aria-label={t("code.search_all")} dir="ltr"
                    className="h-8 min-w-48 flex-1 rounded-md border border-line-strong px-2 font-mono text-[13px] outline-none focus:border-brand" />
                  {canEdit && <input value={replace} onChange={(e) => setReplace(e.target.value)} placeholder={t("code.replace_ph")} aria-label={t("code.replace_ph")} dir="ltr"
                    className="h-8 min-w-40 flex-1 rounded-md border border-line-strong px-2 font-mono text-[13px] outline-none focus:border-brand" />}
                  <label className="flex items-center gap-1 text-xs"><input type="checkbox" checked={matchCase} onChange={(e) => setMatchCase(e.target.checked)} />{t("code.match_case")}</label>
                  <Button size="sm" type="submit" loading={searching}>{t("code.search")}</Button>
                  {canEdit && hits && hits.length > 0 && <Button size="sm" onClick={() => void replaceAll()}>{t("code.replace_all")}</Button>}
                </form>
                {hits && <p className="mt-2 text-xs text-ink-muted">{t("code.n_results", { n: hits.length, files: new Set(hits.map((h) => h.path)).size })}</p>}
                <ul className="mt-1">
                  {hits?.slice(0, 500).map((h, i) => (
                    <li key={i}>
                      <button type="button" className="flex w-full gap-3 rounded px-2 py-1 text-start hover:bg-subtle" onClick={() => void openFile(h.path, { from: h.from, to: h.to })}>
                        <span className="w-56 shrink-0 truncate font-mono text-xs text-ink-muted" dir="ltr">{h.path}:{h.line}</span>
                        <span className="truncate font-mono text-xs" dir="ltr">{h.text}</span>
                      </button>
                    </li>
                  ))}
                </ul>
              </div>
            )}
          </div>
        </section>

        {/* preview */}
        {showPreview && (
          <aside className="hidden w-[42%] min-w-80 shrink-0 flex-col border-s border-line lg:flex" aria-label={t("code.preview")}>
            <div className="flex h-10 items-center gap-2 border-b border-line px-2">
              <select value={previewPage} onChange={(e) => setPreviewPage(e.target.value)} aria-label={t("code.preview_page")}
                className="h-8 rounded-md border border-line-strong bg-white px-2 text-[13px]">
                {pages.map((p) => <option key={p.key} value={p.key}>{t(`code.page.${p.key}` as Key)}</option>)}
              </select>
              <div className="flex-1" />
              <IconBtn label={t("code.reload")} onClick={() => setReloadKey((k) => k + 1)}><RefreshCw className="size-4" /></IconBtn>
              {previewSrc && <a href={previewSrc} target="_blank" rel="noreferrer" className="text-xs text-brand hover:underline">{t("code.open_new_tab")}</a>}
              <IconBtn label={t("code.close_preview")} onClick={() => setShowPreview(false)}><X className="size-4" /></IconBtn>
            </div>
            {previewSrc ? <iframe key={previewSrc} src={previewSrc} title={t("code.preview")} className="min-h-0 flex-1 bg-white" /> : <div className="p-4"><Skeleton lines={6} /></div>}
            <p className="border-t border-line px-3 py-1.5 text-xs text-ink-muted">{t("code.preview_hint")}</p>
          </aside>
        )}
      </div>

      {/* dialogs */}
      {dialog?.kind === "add" && <AddFileDialog folder={dialog.folder} paths={paths} onClose={() => setDialog(null)} onCreate={createFile} />}
      {(dialog?.kind === "rename" || dialog?.kind === "duplicate") && (
        <RenameDialog path={dialog.path} duplicate={dialog.kind === "duplicate"} paths={paths} onClose={() => setDialog(null)}
          onDone={(to) => (dialog.kind === "rename" ? renameFile(dialog.path, to) : duplicateFile(dialog.path, to))} />
      )}
      {dialog?.kind === "delete" && <DeleteDialog path={dialog.path} api={capi} onClose={() => setDialog(null)} onDone={() => deleteFile(dialog.path)} />}
      {dialog?.kind === "history" && (
        <HistoryDialog path={dialog.path} api={capi} dark={dark} canEdit={canEdit}
          current={tabs.current.get(dialog.path) ? docOf(tabs.current.get(dialog.path)!) : ""}
          onClose={() => setDialog(null)}
          onRestored={() => {
            const p = dialog.path;
            setDialog(null);
            toast(t("code.version_restored"));
            if (tabs.current.get(p)?.dirty) { tabs.current.get(p)!.stale = t("code.restore_label"); bump(); } else void reloadTab(p);
            void refreshFiles();
          }} />
      )}
      {dialog?.kind === "snapshots" && (
        <SnapshotsDialog api={capi} canEdit={canEdit} onClose={() => setDialog(null)} onRestored={() => {
          setDialog(null);
          toast(t("code.snapshot_restored"));
          for (const p of tabs.current.keys()) if (!tabs.current.get(p)?.dirty) void reloadTab(p).catch(() => void closeTab(p));
          void refreshFiles();
          void runCheck();
        }} />
      )}
      {dialog?.kind === "goto" && files.data && <GoToFile files={files.data} onClose={() => setDialog(null)} onOpen={(p) => void openFile(p)} />}
      {conflict && (
        <ConflictDialog path={conflict.path} theirs={conflict.theirs} merged={conflict.merged} conflicts={conflict.conflicts} author={conflict.author} dark={dark}
          onClose={() => setConflict(null)} onUseMine={() => void resolve("mine")} onUseTheirs={() => void resolve("theirs")} onUseMerged={(text) => void resolve("merged", text)} />
      )}
    </div>
  );
}

function IconBtn({ label, onClick, children, disabled, pressed }: { label: string; onClick: () => void; children: React.ReactNode; disabled?: boolean; pressed?: boolean }) {
  return (
    <button type="button" title={label} aria-label={label} aria-pressed={pressed} disabled={disabled} onClick={onClick}
      className={cx("flex size-8 items-center justify-center rounded-md text-ink-muted hover:bg-muted hover:text-ink disabled:opacity-40", pressed && "bg-brand-tint text-brand")}>
      {children}
    </button>
  );
}

function ToolBtn({ label, onClick, children }: { label: string; onClick: () => void; children: React.ReactNode }) {
  return (
    <button type="button" title={label} aria-label={label} onClick={onClick} className="flex size-7 items-center justify-center rounded text-ink-muted hover:bg-muted hover:text-ink">{children}</button>
  );
}

function PanelTab({ on, onClick, children }: { on: boolean; onClick: () => void; children: React.ReactNode }) {
  return (
    <button type="button" role="tab" aria-selected={on} onClick={onClick}
      className={cx("flex items-center gap-1.5 rounded-md px-2 py-1 font-medium", on ? "bg-brand-tint text-brand" : "text-ink-muted hover:bg-muted hover:text-ink")}>{children}</button>
  );
}

function AssetView({ path, url }: { path: string; url: string }) {
  const { t } = useI18n();
  const image = /\.(png|jpe?g|gif|webp|avif|ico|svg)$/i.test(path);
  const video = /\.(mp4|webm)$/i.test(path);
  return (
    <div className="absolute inset-0 flex flex-col items-center justify-center gap-3 overflow-auto bg-subtle p-6 text-sm">
      {url && image && <img src={url} alt={path} className="max-h-[70%] max-w-full rounded-lg border border-line bg-white object-contain" />}
      {url && video && <video src={url} controls className="max-h-[70%] max-w-full rounded-lg" />}
      <code dir="ltr" className="font-mono text-ink-muted">{path}</code>
      {url && <a href={url} target="_blank" rel="noreferrer" className="text-brand hover:underline">{t("code.open_asset")}</a>}
      <p className="text-xs text-ink-subtle">{t("code.asset_hint")}</p>
    </div>
  );
}

function EmptyEditor({ live }: { live: boolean }) {
  const { t } = useI18n();
  return (
    <div className="absolute inset-0 flex flex-col items-center justify-center gap-4 p-6 text-center">
      <div className="flex size-14 items-center justify-center rounded-full bg-brand-tint text-brand"><FolderTree className="size-6" /></div>
      <div>
        <h2 className="text-base font-semibold text-ink">{t("code.empty_title")}</h2>
        <p className="mt-1 max-w-md text-sm text-ink-muted">{live ? t("code.empty_live") : t("code.empty_draft")}</p>
      </div>
      <dl className="grid grid-cols-[auto_auto] gap-x-4 gap-y-1 text-start text-xs text-ink-muted">
        {([["P", "code.goto_file"], ["S", "code.save"], ["F", "code.find"], ["Shift+F", "code.search_all"]] as const).map(([k, l]) => (
          <div key={k} className="contents"><dt><kbd className="rounded border border-line bg-subtle px-1.5 py-0.5 font-mono">{mod}+{k}</kbd></dt><dd>{t(l)}</dd></div>
        ))}
      </dl>
    </div>
  );
}
