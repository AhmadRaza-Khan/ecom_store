// File tree and dialogs of the theme code editor (specs 19).
import { useEffect, useMemo, useRef, useState } from "react";
import { MergeView } from "@codemirror/merge";
import { EditorState } from "@codemirror/state";
import { EditorView } from "@codemirror/view";
import { ChevronDown, ChevronRight, CircleAlert, Copy, FilePlus2, FileText, History, Image as ImageIcon, MoreHorizontal, Pencil, Search, Trash2, Upload } from "lucide-react";
import { useI18n } from "../../../lib/i18n";
import { Banner, Button, cx, Field, Input, Modal, Select, Skeleton } from "../../../components/ui";
import { MenuButton } from "../../../components/FilterPill";
import type { Key } from "../../../locales/en";
import { FOLDERS, isBinary, personName, REQUIRED, type CodeApi, type FileInfo, type Folder, type Reference, type Snapshot, type Version } from "./api";
import { CREATABLE, pathFor, starter, TEMPLATE_TYPES } from "./starters";
import { themeExt } from "./cm";

// ---------- file tree ----------

export function FileTree({ files, active, open, errors, canEdit, onOpen, onAdd, onUpload, onRename, onDuplicate, onDelete, onHistory }: {
  files: FileInfo[]; active: string | null; open: Set<string>; errors: Set<string>; canEdit: boolean;
  onOpen: (p: string) => void; onAdd: (f: Folder) => void; onUpload: () => void; onRename: (p: string) => void;
  onDuplicate: (p: string) => void; onDelete: (p: string) => void; onHistory: (p: string) => void;
}) {
  const { t } = useI18n();
  const [filter, setFilter] = useState("");
  const [closed, setClosed] = useState<Set<string>>(() => new Set());
  const groups = useMemo(() => {
    const q = filter.trim().toLowerCase();
    const by = new Map<Folder, FileInfo[]>(FOLDERS.map((f) => [f, []]));
    for (const f of files) {
      if (q && !f.path.toLowerCase().includes(q)) continue;
      by.get(f.path.split("/")[0] as Folder)?.push(f);
    }
    return by;
  }, [files, filter]);
  return (
    <div className="flex h-full flex-col">
      <div className="border-b border-line p-2">
        <div className="relative">
          <Search className="pointer-events-none absolute start-2.5 top-1/2 size-3.5 -translate-y-1/2 text-ink-subtle" aria-hidden />
          <input type="search" value={filter} onChange={(e) => setFilter(e.target.value)} placeholder={t("code.filter_files")} aria-label={t("code.filter_files")}
            className="h-8 w-full rounded-md border border-line-strong bg-white ps-8 pe-2 text-[13px] outline-none focus:border-brand" />
        </div>
      </div>
      <nav className="flex-1 overflow-y-auto py-1 text-[13px]" aria-label={t("code.files")}>
        {FOLDERS.map((folder) => {
          const list = groups.get(folder) ?? [];
          if (filter && !list.length) return null;
          const isClosed = closed.has(folder) && !filter;
          return (
            <div key={folder}>
              <div className="group flex items-center gap-1 px-2 py-1">
                <button type="button" className="flex flex-1 items-center gap-1 rounded px-1 py-0.5 text-start font-medium text-ink hover:bg-muted"
                  aria-expanded={!isClosed} onClick={() => setClosed((s) => { const n = new Set(s); if (n.has(folder)) n.delete(folder); else n.add(folder); return n; })}>
                  {isClosed ? <ChevronRight className="size-3.5 text-ink-subtle rtl:-scale-x-100" aria-hidden /> : <ChevronDown className="size-3.5 text-ink-subtle" aria-hidden />}
                  <span dir="ltr">{folder}</span>
                  <span className="ms-auto text-xs font-normal text-ink-subtle">{list.length}</span>
                </button>
                {canEdit && folder === "assets" && (
                  <button type="button" title={t("code.upload_asset")} aria-label={t("code.upload_asset")} onClick={onUpload}
                    className="rounded p-1 text-ink-subtle opacity-0 hover:bg-muted hover:text-ink focus:opacity-100 group-hover:opacity-100"><Upload className="size-3.5" /></button>
                )}
                {canEdit && CREATABLE.includes(folder) && (
                  <button type="button" title={t("code.add_file")} aria-label={`${t("code.add_file")}: ${folder}`} onClick={() => onAdd(folder)}
                    className="rounded p-1 text-ink-subtle opacity-0 hover:bg-muted hover:text-ink focus:opacity-100 group-hover:opacity-100"><FilePlus2 className="size-3.5" /></button>
                )}
              </div>
              {!isClosed && list.map((f) => {
                const name = f.path.slice(folder.length + 1);
                const on = f.path === active;
                return (
                  <div key={f.path} className={cx("group/file flex items-center gap-1 ps-5 pe-1", on ? "bg-brand-tint" : "hover:bg-muted")}>
                    <button type="button" onClick={() => onOpen(f.path)} title={f.path}
                      className={cx("flex min-w-0 flex-1 items-center gap-1.5 py-1 text-start", on ? "font-medium text-brand" : "text-ink-muted hover:text-ink")}>
                      {isBinary(f.path) ? <ImageIcon className="size-3.5 shrink-0" aria-hidden /> : <FileText className="size-3.5 shrink-0" aria-hidden />}
                      <span className="truncate" dir="ltr">{name}</span>
                      {open.has(f.path) && !on && <span className="size-1.5 shrink-0 rounded-full bg-ink-subtle" aria-label={t("code.open_tab")} />}
                      {errors.has(f.path) && <CircleAlert className="size-3.5 shrink-0 text-danger" aria-label={t("code.has_errors")} />}
                      {f.modified && <span className="ms-auto shrink-0 text-[10px] uppercase tracking-wide text-ink-subtle" title={t("code.modified_hint")}>{t("code.modified")}</span>}
                    </button>
                    <div className="opacity-0 focus-within:opacity-100 group-hover/file:opacity-100">
                      <MenuButton label={<MoreHorizontal className="size-3.5" aria-label={t("code.file_actions")} />}>
                        {(close) => {
                          const item = (label: string, icon: React.ReactNode, run: () => void, danger = false) => (
                            <button type="button" role="menuitem" className={cx("flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-start text-sm hover:bg-subtle", danger && "text-danger")}
                              onClick={() => { close(); run(); }}>{icon}{label}</button>
                          );
                          return (
                            <>
                              {!isBinary(f.path) && item(t("code.history"), <History className="size-4" />, () => onHistory(f.path))}
                              {canEdit && !REQUIRED.has(f.path) && item(t("code.rename"), <Pencil className="size-4" />, () => onRename(f.path))}
                              {canEdit && !isBinary(f.path) && f.path.split("/")[0] !== "config" && item(t("code.duplicate"), <Copy className="size-4" />, () => onDuplicate(f.path))}
                              {canEdit && !REQUIRED.has(f.path) && item(t("code.delete"), <Trash2 className="size-4" />, () => onDelete(f.path), true)}
                            </>
                          );
                        }}
                      </MenuButton>
                    </div>
                  </div>
                );
              })}
            </div>
          );
        })}
      </nav>
    </div>
  );
}

// ---------- add file ----------

export function AddFileDialog({ folder, paths, onClose, onCreate }: {
  folder: Folder; paths: Set<string>; onClose: () => void; onCreate: (path: string, content: string) => Promise<void>;
}) {
  const { t } = useI18n();
  const [name, setName] = useState("");
  const [templateType, setTemplateType] = useState<string>("page");
  const [format, setFormat] = useState<"json" | "liquid">(folder === "sections" ? "liquid" : "json");
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const path = pathFor({ folder, name, templateType, format });
  const exists = !!path && paths.has(path);
  const submit = async () => {
    if (!path || exists) return;
    setBusy(true);
    setErr("");
    try {
      await onCreate(path, starter(path, paths));
    } catch (e) {
      setErr((e as Error).message);
      setBusy(false);
    }
  };
  return (
    <Modal open size="sm" title={t("code.add_in", { folder })} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={busy} disabled={!path || exists} onClick={submit}>{t("code.create")}</Button></>}>
      <form className="space-y-4" onSubmit={(e) => { e.preventDefault(); void submit(); }}>
        {err && <Banner tone="critical">{err}</Banner>}
        {folder === "templates" && (
          <Field label={t("code.template_type")}>
            <Select value={templateType} onChange={(e) => setTemplateType(e.target.value)} dir="ltr">
              {TEMPLATE_TYPES.map((x) => <option key={x} value={x}>{x}</option>)}
            </Select>
          </Field>
        )}
        <Field label={folder === "templates" ? t("code.template_suffix") : t("code.file_name")} hint={t(`code.hint.${folder}` as Key)}
          error={name && !path ? t("code.name_invalid") : exists ? t("code.name_taken") : undefined} optional={folder === "templates"}>
          <Input autoFocus dir="ltr" value={name} onChange={(e) => setName(e.target.value)} spellCheck={false} />
        </Field>
        {(folder === "templates" || folder === "sections") && (
          <fieldset className="flex gap-5 text-sm">
            <legend className="sr-only">{t("code.format")}</legend>
            {(["json", "liquid"] as const).map((f) => (
              <label key={f} className="flex items-center gap-2"><input type="radio" checked={format === f} onChange={() => setFormat(f)} />
                {t(folder === "sections" ? (f === "json" ? "code.format.section_group" : "code.format.section") : (f === "json" ? "code.format.json" : "code.format.liquid"))}</label>
            ))}
          </fieldset>
        )}
        {path && <p className="text-xs text-ink-muted">{t("code.will_create")} <code dir="ltr" className="font-mono text-ink">{path}</code></p>}
      </form>
    </Modal>
  );
}

// ---------- rename / duplicate ----------

export function RenameDialog({ path, duplicate, paths, onClose, onDone }: {
  path: string; duplicate?: boolean; paths: Set<string>; onClose: () => void; onDone: (newPath: string) => Promise<void>;
}) {
  const { t } = useI18n();
  const folder = path.split("/")[0];
  const file = path.slice(folder.length + 1);
  const [name, setName] = useState(duplicate ? file.replace(/(\.[a-z]+)$/, "-copy$1") : file);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  const next = `${folder}/${name.trim()}`;
  const ext = (p: string) => p.slice(p.lastIndexOf("."));
  const valid = /^[A-Za-z0-9_.-]+$/.test(name.trim()) && (folder === "templates" || folder === "assets" || ext(next) === ext(path)) && !paths.has(next);
  const submit = async () => {
    if (!valid) return;
    setBusy(true);
    setErr("");
    try {
      await onDone(next);
    } catch (e) {
      setErr((e as Error).message);
      setBusy(false);
    }
  };
  return (
    <Modal open size="sm" title={duplicate ? t("code.duplicate_title") : t("code.rename_title")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={busy} disabled={!valid} onClick={submit}>{duplicate ? t("code.duplicate") : t("code.rename")}</Button></>}>
      <form onSubmit={(e) => { e.preventDefault(); void submit(); }} className="space-y-3">
        {err && <Banner tone="critical">{err}</Banner>}
        <Field label={t("code.file_name")} error={name && !valid ? (paths.has(next) ? t("code.name_taken") : t("code.name_invalid")) : undefined}>
          <div className="flex items-center gap-1" dir="ltr"><span className="text-sm text-ink-muted">{folder}/</span>
            <Input autoFocus value={name} onChange={(e) => setName(e.target.value)} spellCheck={false} /></div>
        </Field>
        {!duplicate && <p className="text-xs text-ink-muted">{t("code.rename_hint")}</p>}
      </form>
    </Modal>
  );
}

// ---------- delete with references ----------

export function DeleteDialog({ path, api, onClose, onDone }: { path: string; api: CodeApi; onClose: () => void; onDone: () => Promise<void> }) {
  const { t } = useI18n();
  const [refs, setRefs] = useState<Reference[] | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  useEffect(() => { api.references(path).then(setRefs).catch(() => setRefs([])); }, [api, path]);
  return (
    <Modal open size="sm" title={t("code.delete_title")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="critical" loading={busy} disabled={refs === null} onClick={async () => {
          setBusy(true);
          setErr("");
          try { await onDone(); } catch (e) { setErr((e as Error).message); setBusy(false); }
        }}>{t("code.delete")}</Button></>}>
      <div className="space-y-3 text-sm">
        {err && <Banner tone="critical">{err}</Banner>}
        <p>{t("code.delete_body")} <code dir="ltr" className="font-mono">{path}</code></p>
        {refs === null ? <Skeleton lines={2} /> : refs.length > 0 ? (
          <Banner tone="warning">
            <p className="font-medium">{t("code.used_by", { n: refs.length })}</p>
            <ul className="mt-1 max-h-40 space-y-0.5 overflow-y-auto text-xs">
              {refs.map((r, i) => <li key={i} dir="ltr">{r.page ? `${t("code.page")}: ${r.page}` : `${r.path}${r.line ? `:${r.line}` : ""} — ${r.text}`}</li>)}
            </ul>
          </Banner>
        ) : <p className="text-ink-muted">{t("code.no_references")}</p>}
        <p className="text-xs text-ink-muted">{t("code.delete_history")}</p>
      </div>
    </Modal>
  );
}

// ---------- side-by-side diff (history, conflicts) ----------

export function DiffView({ left, right, dark, leftLabel, rightLabel, editableRight, onRightChange }: {
  left: string; right: string; dark: boolean; leftLabel: string; rightLabel: string; editableRight?: boolean; onRightChange?: (s: string) => void;
}) {
  const host = useRef<HTMLDivElement>(null);
  const cb = useRef(onRightChange);
  cb.current = onRightChange;
  useEffect(() => {
    if (!host.current) return;
    const common = [themeExt(dark), EditorView.lineWrapping];
    const view = new MergeView({
      a: { doc: left, extensions: [...common, EditorState.readOnly.of(true), EditorView.editable.of(false)] },
      b: { doc: right, extensions: [...common, EditorState.readOnly.of(!editableRight), EditorView.updateListener.of((u) => { if (u.docChanged) cb.current?.(u.state.doc.toString()); })] },
      parent: host.current, highlightChanges: true, gutter: true, collapseUnchanged: { margin: 3, minSize: 6 },
    });
    return () => view.destroy();
  }, [left, right, dark, editableRight]);
  return (
    <div className="overflow-hidden rounded-lg border border-line">
      <div className="grid grid-cols-2 border-b border-line bg-subtle text-xs font-medium text-ink-muted" dir="ltr">
        <div className="px-3 py-1.5">{leftLabel}</div><div className="border-s border-line px-3 py-1.5">{rightLabel}</div>
      </div>
      <div ref={host} dir="ltr" className="max-h-[60vh] overflow-auto text-[13px] [&_.cm-mergeView]:min-h-40" />
    </div>
  );
}

// ---------- history ----------

export function HistoryDialog({ path, api, current, dark, canEdit, onClose, onRestored }: {
  path: string; api: CodeApi; current: string; dark: boolean; canEdit: boolean; onClose: () => void; onRestored: () => void;
}) {
  const { t, date } = useI18n();
  const [list, setList] = useState<Version[] | null>(null);
  const [sel, setSel] = useState<Version | null>(null);
  const [content, setContent] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState("");
  useEffect(() => { api.versions(path).then(setList).catch((e) => setErr((e as Error).message)); }, [api, path]);
  useEffect(() => {
    setContent(null);
    if (sel?.sha) api.version(path, sel.id).then(setContent).catch((e) => setErr((e as Error).message));
  }, [api, path, sel]);
  return (
    <Modal open title={<span>{t("code.history")} · <span dir="ltr" className="font-mono text-base">{path}</span></span>} onClose={onClose} size="md"
      footer={<><Button onClick={onClose}>{t("code.close")}</Button>
        {canEdit && sel?.sha && !sel.current && <Button variant="primary" loading={busy} onClick={async () => {
          setBusy(true);
          setErr("");
          try { await api.restoreVersion(path, sel.id); onRestored(); } catch (e) { setErr((e as Error).message); setBusy(false); }
        }}>{t("code.restore_version")}</Button>}</>}>
      <div className="space-y-3">
        {err && <Banner tone="critical">{err}</Banner>}
        {!list ? <Skeleton lines={4} /> : (
          <ul className="max-h-48 divide-y divide-line overflow-y-auto rounded-lg border border-line text-sm">
            {list.map((v) => (
              <li key={v.id}>
                <button type="button" disabled={!v.sha} onClick={() => setSel(v)} aria-pressed={sel?.id === v.id}
                  className={cx("flex w-full items-center gap-3 px-3 py-2 text-start", sel?.id === v.id ? "bg-brand-tint" : "hover:bg-subtle", !v.sha && "cursor-default text-ink-subtle")}>
                  <span className="flex-1">{date(v.created_at, { dateStyle: "medium", timeStyle: "short" })}</span>
                  <span className="text-xs text-ink-muted">{personName(v.author) || t("code.system")}</span>
                  <span className="w-16 text-end font-mono text-xs text-ink-subtle">{v.sha ? `${(v.size / 1024).toFixed(1)} KB` : t("code.deleted")}</span>
                  {v.current && <span className="rounded-full bg-success-bg px-2 text-xs text-success">{t("code.current")}</span>}
                </button>
              </li>
            ))}
          </ul>
        )}
        {sel && (content === null ? <Skeleton lines={6} /> :
          <DiffView left={content} right={current} dark={dark} leftLabel={t("code.this_version")} rightLabel={t("code.editor_now")} />)}
        {!sel && list && <p className="text-xs text-ink-muted">{t("code.history_hint")}</p>}
      </div>
    </Modal>
  );
}

// ---------- conflict (3-way merge) ----------

export function ConflictDialog({ path, theirs, merged, conflicts, author, dark, onClose, onUseMine, onUseTheirs, onUseMerged }: {
  path: string; theirs: string; merged: string; conflicts: number; author: string; dark: boolean;
  onClose: () => void; onUseMine: () => void; onUseTheirs: () => void; onUseMerged: (text: string) => void;
}) {
  const { t } = useI18n();
  const [text, setText] = useState(merged);
  return (
    <Modal open title={t("code.conflict_title")} onClose={onClose}
      footer={<>
        <Button onClick={onUseTheirs}>{t("code.conflict_theirs")}</Button>
        <Button onClick={onUseMine}>{t("code.conflict_mine")}</Button>
        <Button variant="primary" onClick={() => onUseMerged(text)}>{t("code.conflict_use_merged")}</Button>
      </>}>
      <div className="space-y-3 text-sm">
        <p>{t("code.conflict_body", { who: author || t("code.someone") })} <code dir="ltr" className="font-mono">{path}</code></p>
        {conflicts > 0 ? <Banner tone="warning">{t("code.conflict_markers", { n: conflicts })}</Banner> : <Banner tone="success">{t("code.conflict_clean")}</Banner>}
        <DiffView left={theirs} right={merged} dark={dark} leftLabel={t("code.conflict_saved", { who: author || t("code.someone") })} rightLabel={t("code.conflict_merged")}
          editableRight onRightChange={setText} />
      </div>
    </Modal>
  );
}

// ---------- restore points ----------

export function SnapshotsDialog({ api, canEdit, onClose, onRestored }: { api: CodeApi; canEdit: boolean; onClose: () => void; onRestored: () => void }) {
  const { t, date } = useI18n();
  const [list, setList] = useState<Snapshot[] | null>(null);
  const [name, setName] = useState("");
  const [busy, setBusy] = useState("");
  const [err, setErr] = useState("");
  const load = () => api.snapshots().then(setList).catch((e) => setErr((e as Error).message));
  useEffect(() => { void load(); }, []); // eslint-disable-line react-hooks/exhaustive-deps
  const run = async (key: string, fn: () => Promise<unknown>) => {
    setBusy(key);
    setErr("");
    try { await fn(); } catch (e) { setErr((e as Error).message); } finally { setBusy(""); }
  };
  const [confirm, setConfirm] = useState<Snapshot | null>(null);
  return (
    <Modal open variant="sheet" title={t("code.snapshots")} onClose={onClose}>
      <div className="space-y-4">
        {err && <Banner tone="critical">{err}</Banner>}
        <p className="text-sm text-ink-muted">{t("code.snapshots_hint")}</p>
        {canEdit && (
          <form className="flex gap-2" onSubmit={(e) => { e.preventDefault(); void run("create", async () => { await api.createSnapshot(name); setName(""); await load(); }); }}>
            <Input value={name} onChange={(e) => setName(e.target.value)} placeholder={t("code.snapshot_name")} aria-label={t("code.snapshot_name")} maxLength={100} />
            <Button type="submit" loading={busy === "create"}>{t("code.snapshot_create")}</Button>
          </form>
        )}
        {!list ? <Skeleton lines={4} /> : list.length === 0 ? <p className="text-sm text-ink-muted">{t("code.snapshots_none")}</p> : (
          <ul className="divide-y divide-line rounded-lg border border-line text-sm">
            {list.map((s) => (
              <li key={s.id} className="flex items-center gap-3 px-3 py-2.5">
                <div className="min-w-0 flex-1">
                  <div className="truncate font-medium">{s.name}</div>
                  <div className="text-xs text-ink-muted">{date(s.created_at, { dateStyle: "medium", timeStyle: "short" })} · {s.automatic ? t("code.snapshot_auto") : personName(s.author) || t("code.system")} · {t("code.n_files", { n: s.files })}</div>
                </div>
                {canEdit && <Button size="sm" onClick={() => setConfirm(s)}>{t("code.restore")}</Button>}
              </li>
            ))}
          </ul>
        )}
      </div>
      {confirm && (
        <Modal open size="sm" title={t("code.snapshot_restore_title")} onClose={() => setConfirm(null)}
          footer={<><Button onClick={() => setConfirm(null)}>{t("common.cancel")}</Button>
            <Button variant="primary" loading={busy === confirm.id} onClick={() => run(confirm.id, async () => { await api.restoreSnapshot(confirm.id); setConfirm(null); onRestored(); })}>{t("code.restore")}</Button></>}>
          <p className="text-sm">{t("code.snapshot_restore_body", { name: confirm.name })}</p>
        </Modal>
      )}
    </Modal>
  );
}

// ---------- go to file (Ctrl+P) ----------

export function GoToFile({ files, onClose, onOpen }: { files: FileInfo[]; onClose: () => void; onOpen: (p: string) => void }) {
  const { t } = useI18n();
  const [q, setQ] = useState("");
  const [i, setI] = useState(0);
  const hits = useMemo(() => {
    const s = q.toLowerCase().replace(/\s+/g, "");
    // Fuzzy: the query's characters in order.
    const score = (p: string) => {
      let j = 0, gaps = 0;
      for (const c of p.toLowerCase()) { if (c === s[j]) j++; else if (j > 0 && j < s.length) gaps++; }
      return j === s.length ? gaps : -1;
    };
    return files.filter((f) => !isBinary(f.path)).map((f) => ({ f, s: score(f.path) })).filter((x) => x.s >= 0)
      .sort((a, b) => a.s - b.s || a.f.path.length - b.f.path.length).slice(0, 30).map((x) => x.f.path);
  }, [files, q]);
  return (
    <Modal open size="sm" title={t("code.goto_file")} onClose={onClose}>
      <Input autoFocus dir="ltr" value={q} placeholder={t("code.goto_file_ph")} aria-label={t("code.goto_file")} role="combobox" aria-expanded aria-controls="goto-list"
        onChange={(e) => { setQ(e.target.value); setI(0); }}
        onKeyDown={(e) => {
          if (e.key === "ArrowDown") { e.preventDefault(); setI((x) => Math.min(x + 1, hits.length - 1)); }
          if (e.key === "ArrowUp") { e.preventDefault(); setI((x) => Math.max(x - 1, 0)); }
          if (e.key === "Enter" && hits[i]) { onOpen(hits[i]); onClose(); }
        }} />
      <ul id="goto-list" role="listbox" className="max-h-80 overflow-y-auto text-sm" dir="ltr">
        {hits.map((p, k) => (
          <li key={p} role="option" aria-selected={k === i}>
            <button type="button" className={cx("w-full truncate rounded-md px-2 py-1.5 text-start font-mono text-[13px]", k === i ? "bg-brand-tint text-brand" : "hover:bg-subtle")}
              onMouseEnter={() => setI(k)} onClick={() => { onOpen(p); onClose(); }}>{p}</button>
          </li>
        ))}
        {hits.length === 0 && <li className="px-2 py-3 text-ink-muted">{t("code.no_matches")}</li>}
      </ul>
    </Modal>
  );
}
