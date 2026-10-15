import { useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowDown, ArrowUp, ChevronLeft, ChevronRight, CircleAlert, Link2, Pencil, Plus, Trash2 } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { LinkTarget, LinkType, Menu, MenuItem } from "../../lib/content";
import { Banner, Button, Card, confirmDialog, cx, ErrorState, Field, fieldError, Input, Modal, Page, SaveBar, Skeleton, useToast } from "../../components/ui";
import { useDebounced } from "../products/ProductList";
import type { Key } from "../../locales/en";

const protectedMenus = new Set(["main-menu", "footer"]);

// Storefront > Navigation menus.
export function MenuList() {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const navigate = useNavigate();
  const list = useQuery({ queryKey: ["store", id, "menus"], enabled: !!id, queryFn: () => api<{ data: Menu[] }>(storePath(id!, "/menus")) });
  return (
    <Page title={t("menus.title")} actions={<>
      <Link to="/store/$handle/storefront/menus/redirects" params={{ handle }}><Button>{t("menus.redirects")}</Button></Link>
      <Link to="/store/$handle/storefront/menus/$menuId" params={{ handle, menuId: "new" }}><Button variant="primary">{t("menus.add")}</Button></Link>
    </>}>
      <Card>
        <div className="-m-5">
          {list.isPending ? <div className="p-4"><Skeleton /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} /></div> : (
            <div className="overflow-x-auto"><table className="data-table w-full text-sm">
              <thead className="border-b border-stone-200 text-xs text-stone-500">
                <tr><th className="px-4 py-2 text-start font-medium">{t("menus.col.title")}</th><th className="px-4 py-2 text-start font-medium">{t("menus.col.items")}</th></tr>
              </thead>
              <tbody className="divide-y divide-line">
                {list.data.data.map((m) => (
                  <tr key={m.id} className="cursor-pointer hover:bg-stone-50" onClick={() => navigate({ to: "/store/$handle/storefront/menus/$menuId", params: { handle, menuId: m.id } })}>
                    <td className="px-4 py-3 font-medium">{m.title}</td>
                    <td className="px-4 py-3 text-stone-600"><span className="line-clamp-1">{m.items.map((i) => i.title).join(", ")}</span></td>
                  </tr>
                ))}
              </tbody>
            </table></div>
          )}
        </div>
      </Card>
    </Page>
  );
}

// The editor works on a flat list with depths (easy to move and nest);
// saving rebuilds the tree.
type Row = Omit<MenuItem, "items"> & { depth: number };
const flatten = (items: MenuItem[], depth = 0): Row[] =>
  items.flatMap(({ items: kids, ...it }) => [{ ...it, depth }, ...flatten(kids ?? [], depth + 1)]);
const toTree = (rows: Row[]): MenuItem[] => {
  const root: MenuItem[] = [];
  const stack: MenuItem[][] = [root];
  for (const { depth, href: _h, missing: _m, ...r } of rows) {
    const node: MenuItem = { ...r, items: [] };
    stack.length = depth + 1;
    (stack[depth] ?? root).push(node);
    stack[depth + 1] = node.items;
  }
  return root;
};
// end of the subtree starting at i (exclusive).
const subtreeEnd = (rows: Row[], i: number) => {
  let j = i + 1;
  while (j < rows.length && rows[j].depth > rows[i].depth) j++;
  return j;
};
const prevSibling = (rows: Row[], i: number) => {
  for (let j = i - 1; j >= 0; j--) {
    if (rows[j].depth === rows[i].depth) return j;
    if (rows[j].depth < rows[i].depth) return -1;
  }
  return -1;
};

type Form = { title: string; handle: string; rows: Row[]; version: number };
const toForm = (m: Menu): Form => ({ title: m.title, handle: m.handle, rows: flatten(m.items), version: m.version });

export function MenuEditor() {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const { menuId } = useParams({ strict: false }) as { menuId: string };
  const isNew = menuId === "new";
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const menu = useQuery({ queryKey: ["store", id, "menu", menuId], enabled: !!id && !isNew, queryFn: () => api<Menu>(storePath(id!, `/menus/${menuId}`)) });
  const empty: Form = { title: "", handle: "", rows: [], version: 0 };
  const [form, setForm] = useState<Form>(empty);
  const [base, setBase] = useState<Form>(empty);
  const [editing, setEditing] = useState<{ index: number; row: Row; insertAt?: number } | null>(null);
  useEffect(() => { if (menu.data) { setForm(toForm(menu.data)); setBase(toForm(menu.data)); } }, [menu.data]);
  const dirty = JSON.stringify(form) !== JSON.stringify(base) || (isNew && form.title !== "");
  const setRows = (rows: Row[]) => setForm((f) => ({ ...f, rows }));

  const save = useMutation({
    mutationFn: () => {
      const body = { version: form.version, title: form.title, handle: form.handle, items: toTree(form.rows) };
      return isNew ? api<Menu>(storePath(id!, "/menus"), { body }) : api<Menu>(storePath(id!, `/menus/${menuId}`), { method: "PUT", body });
    },
    onSuccess: (m) => {
      toast(t("common.saved"));
      setForm(toForm(m)); setBase(toForm(m));
      qc.invalidateQueries({ queryKey: ["store", id, "menus"] });
      qc.setQueryData(["store", id, "menu", m.id], m);
      if (isNew) navigate({ to: "/store/$handle/storefront/menus/$menuId", params: { handle, menuId: m.id }, replace: true, ignoreBlocker: true });
    },
    onError: (e) => { if (!(e instanceof ApiError && e.errors.length)) toast(e.message, true); },
  });
  const remove = useMutation({
    mutationFn: () => api(storePath(id!, `/menus/${menuId}`), { method: "DELETE" }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["store", id, "menus"] }); navigate({ to: "/store/$handle/storefront/menus", params: { handle }, ignoreBlocker: true }); },
    onError: (e) => toast(e.message, true),
  });

  const rows = form.rows;
  const moveUp = (i: number) => {
    const p = prevSibling(rows, i);
    if (p < 0) return;
    const end = subtreeEnd(rows, i);
    setRows([...rows.slice(0, p), ...rows.slice(i, end), ...rows.slice(p, i), ...rows.slice(end)]);
  };
  const moveDown = (i: number) => {
    const end = subtreeEnd(rows, i);
    if (end >= rows.length || rows[end].depth !== rows[i].depth) return;
    const nextEnd = subtreeEnd(rows, end);
    setRows([...rows.slice(0, i), ...rows.slice(end, nextEnd), ...rows.slice(i, end), ...rows.slice(nextEnd)]);
  };
  const maxDepthIn = (i: number) => Math.max(...rows.slice(i, subtreeEnd(rows, i)).map((r) => r.depth));
  const canIndent = (i: number) => prevSibling(rows, i) >= 0 && maxDepthIn(i) < 2;
  const indent = (i: number) => {
    if (!canIndent(i)) return;
    const end = subtreeEnd(rows, i);
    setRows(rows.map((r, j) => (j >= i && j < end ? { ...r, depth: r.depth + 1 } : r)));
  };
  const outdent = (i: number) => {
    if (rows[i].depth === 0) return;
    // Becomes the next sibling of its parent: moves after the parent's subtree.
    let parent = i - 1;
    while (rows[parent].depth >= rows[i].depth) parent--;
    const end = subtreeEnd(rows, i);
    const block = rows.slice(i, end).map((r) => ({ ...r, depth: r.depth - 1 }));
    const rest = [...rows.slice(0, i), ...rows.slice(end)];
    const pEnd = subtreeEnd(rest, parent);
    setRows([...rest.slice(0, pEnd), ...block, ...rest.slice(pEnd)]);
  };
  const removeRow = (i: number) => setRows([...rows.slice(0, i), ...rows.slice(subtreeEnd(rows, i))]);
  const commitItem = (row: Row) => {
    if (!editing) return;
    if (editing.insertAt !== undefined) setRows([...rows.slice(0, editing.insertAt), row, ...rows.slice(editing.insertAt)]);
    else setRows(rows.map((r, j) => (j === editing.index ? row : r)));
    setEditing(null);
  };
  const newRow = (depth: number): Row => ({ id: "", title: "", type: "url", url: "", depth });

  if (!isNew && menu.isPending) return <Page title="…" narrow><Card><Skeleton lines={6} /></Card></Page>;
  if (!isNew && menu.isError) return <Page title={t("menus.title")} narrow><ErrorState error={menu.error} /></Page>;
  const err = save.error;
  const back = <Link to="/store/$handle/storefront/menus" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200">←</Link>;
  const iconBtn = "flex size-7 items-center justify-center rounded text-stone-500 hover:bg-stone-200 hover:text-stone-900 disabled:opacity-30 disabled:hover:bg-transparent";
  return (
    <Page sticky title={isNew ? t("menus.add") : base.title} back={back} narrow>
      <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setForm(base)} />
      {err && <Banner tone="critical">{err instanceof ApiError && err.status === 409 ? t("product.conflict") : err.message}</Banner>}
      <Card>
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label={t("menus.name")} error={fieldError(err, "title")}><Input value={form.title} onChange={(e) => setForm({ ...form, title: e.target.value })} /></Field>
          <Field label={t("menus.handle")} hint={t("menus.handle_hint")} error={fieldError(err, "handle")}>
            <Input dir="ltr" value={form.handle} disabled={protectedMenus.has(base.handle)} placeholder={isNew ? "…" : undefined}
              onChange={(e) => setForm({ ...form, handle: e.target.value.toLowerCase() })} />
          </Field>
        </div>
      </Card>
      <Card title={t("menus.items")}>
        {err && err instanceof ApiError && err.errors.some((e) => e.field.startsWith("items")) && (
          <div className="mb-3"><Banner tone="critical">{err.errors.find((e) => e.field.startsWith("items"))?.message}</Banner></div>
        )}
        {rows.length === 0 && <p className="mb-3 text-sm text-stone-500">{t("menus.empty_items")}</p>}
        <ul className="-mx-2 space-y-1">
          {rows.map((r, i) => (
            <li key={`${r.id}-${i}`} style={{ marginInlineStart: r.depth * 28 }}
              className={cx("group flex items-center gap-2 rounded-lg border px-2 py-1.5 text-sm", r.missing ? "border-amber-300 bg-amber-50" : "border-stone-200 bg-white")}>
              <div className="min-w-0 flex-1">
                <div className="truncate font-medium">{r.title}</div>
                <div className="flex items-center gap-1 truncate text-xs text-stone-500" dir="ltr">
                  {r.missing ? <span className="flex items-center gap-1 text-amber-700" dir="auto"><CircleAlert className="size-3" />{t("menus.missing")}</span> : r.href ?? r.url ?? ""}
                </div>
              </div>
              <div className="flex shrink-0 items-center opacity-70 group-hover:opacity-100">
                <button type="button" className={iconBtn} title={t("menus.move_up")} aria-label={t("menus.move_up")} disabled={prevSibling(rows, i) < 0} onClick={() => moveUp(i)}><ArrowUp className="size-3.5" /></button>
                <button type="button" className={iconBtn} title={t("menus.move_down")} aria-label={t("menus.move_down")} onClick={() => moveDown(i)}><ArrowDown className="size-3.5" /></button>
                <button type="button" className={iconBtn} title={t("menus.outdent")} aria-label={t("menus.outdent")} disabled={r.depth === 0} onClick={() => outdent(i)}><ChevronLeft className="size-3.5 rtl:-scale-x-100" /></button>
                <button type="button" className={iconBtn} title={t("menus.indent")} aria-label={t("menus.indent")} disabled={!canIndent(i)} onClick={() => indent(i)}><ChevronRight className="size-3.5 rtl:-scale-x-100" /></button>
                {r.depth < 2 && <button type="button" className={iconBtn} title={t("menus.add_child", { title: r.title })} aria-label={t("menus.add_child", { title: r.title })}
                  onClick={() => setEditing({ index: -1, row: newRow(r.depth + 1), insertAt: subtreeEnd(rows, i) })}><Plus className="size-3.5" /></button>}
                <button type="button" className={iconBtn} title={t("common.edit")} aria-label={t("common.edit")} onClick={() => setEditing({ index: i, row: r })}><Pencil className="size-3.5" /></button>
                <button type="button" className={iconBtn} title={t("common.remove")} aria-label={t("common.remove")} onClick={() => removeRow(i)}><Trash2 className="size-3.5" /></button>
              </div>
            </li>
          ))}
        </ul>
        <div className="mt-3 flex items-center justify-between gap-2">
          <Button onClick={() => setEditing({ index: -1, row: newRow(0), insertAt: rows.length })}><Plus className="size-4" />{t("menus.add_item")}</Button>
          <span className="text-xs text-stone-500">{t("menus.depth_hint")}</span>
        </div>
      </Card>
      {!isNew && (protectedMenus.has(base.handle)
        ? <p className="text-sm text-stone-500">{t("menus.protected")}</p>
        : <div><Button variant="critical" onClick={async () => {
          if (await confirmDialog({ title: t("menus.delete_confirm", { title: base.title }), confirmLabel: t("common.delete"), tone: "critical" })) remove.mutate();
        }}>{t("menus.delete")}</Button></div>)}
      {editing && <ItemModal row={editing.row} onClose={() => setEditing(null)} onSave={commitItem} />}
    </Page>
  );
}

const resourceTypes: LinkType[] = ["collection", "product", "page", "blog", "article", "policy", "custom_page"];
const fixedLinks: { type: LinkType; href: string }[] = [
  { type: "home", href: "/" }, { type: "catalog", href: "/collections/all" }, { type: "collections", href: "/collections" }, { type: "search", href: "/search" },
];

function ItemModal({ row, onClose, onSave }: { row: Row; onClose: () => void; onSave: (r: Row) => void }) {
  const { t } = useI18n();
  const [r, setR] = useState<Row>(row);
  const [picking, setPicking] = useState(!row.title);
  const linkLabel = r.missing ? t("menus.missing") : r.type === "url" ? r.url : r.href || t(`link.type.${r.type}` as Key);
  return (
    <Modal open variant="sheet" title={row.title ? t("menus.edit_item") : t("menus.add_item")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" disabled={!r.title.trim() || (r.type === "url" ? !r.url : resourceTypes.includes(r.type) && !r.ref)} onClick={() => onSave(r)}>{t("common.save")}</Button></>}>
      <Field label={t("menus.item_title")}><Input autoFocus value={r.title} onChange={(e) => setR({ ...r, title: e.target.value })} /></Field>
      <div className="space-y-1">
        <span className="text-sm font-medium">{t("menus.item_link")}</span>
        {picking ? (
          <LinkPicker onPick={(x) => { setR({ ...r, ...x, title: r.title || x.title, missing: false }); setPicking(false); }} />
        ) : (
          <button type="button" onClick={() => setPicking(true)} className="field flex w-full items-center gap-2 text-start">
            <Link2 className="size-4 shrink-0 text-stone-500" /><span className="truncate" dir="ltr">{linkLabel}</span>
          </button>
        )}
      </div>
    </Modal>
  );
}

// LinkPicker: the link field — fixed pages, resources by type, or a
// typed web address.
function LinkPicker({ onPick }: { onPick: (x: { type: LinkType; ref?: string; url?: string; href?: string; title: string }) => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const [type, setType] = useState<LinkType | null>(null);
  const [search, setSearch] = useState("");
  const q = useDebounced(search);
  const targets = useQuery({ queryKey: ["store", id, "link-targets", type, q], enabled: !!id && !!type,
    queryFn: () => api<{ data: LinkTarget[] }>(storePath(id!, `/link-targets?type=${type}&q=${encodeURIComponent(q)}`)) });
  const looksLikeURL = /^(\/|https?:\/\/|mailto:|tel:)/i.test(search.trim());
  const item = "flex w-full items-center justify-between gap-2 rounded-md px-2 py-1.5 text-start text-sm hover:bg-stone-100";
  return (
    <div className="rounded-lg border border-stone-200">
      <div className="border-b border-stone-200 p-2">
        <Input type="search" autoFocus placeholder={type ? t("common.search") : t("link.search")} value={search} onChange={(e) => setSearch(e.target.value)} />
      </div>
      <div className="max-h-64 overflow-y-auto p-1">
        {!type && looksLikeURL && (
          <button type="button" className={item} onClick={() => onPick({ type: "url", url: search.trim(), title: "" })}>
            <span className="truncate" dir="ltr">{search.trim()}</span><Link2 className="size-4 text-stone-500" /></button>
        )}
        {!type && !looksLikeURL && (<>
          {fixedLinks.map((f) => (
            <button key={f.type} type="button" className={item} onClick={() => onPick({ type: f.type, href: f.href, title: t(`link.type.${f.type}` as Key) })}>
              {t(`link.type.${f.type}` as Key)}<span className="text-xs text-stone-500" dir="ltr">{f.href}</span></button>
          ))}
          {resourceTypes.map((rt) => (
            <button key={rt} type="button" className={item} onClick={() => { setType(rt); setSearch(""); }}>
              {t(`link.type.${rt}` as Key)}<ChevronRight className="size-4 text-stone-400 rtl:-scale-x-100" /></button>
          ))}
        </>)}
        {type && (<>
          <button type="button" className={cx(item, "text-stone-600")} onClick={() => { setType(null); setSearch(""); }}>
            <span className="flex items-center gap-1"><ChevronLeft className="size-4 rtl:-scale-x-100" />{t(`link.type.${type}` as Key)}</span></button>
          {targets.isPending ? <div className="p-2"><Skeleton lines={2} /></div>
            : targets.data?.data.length === 0 ? <p className="p-2 text-sm text-stone-500">{t("link.none")}</p>
              : targets.data?.data.map((x) => (
                <button key={x.ref} type="button" className={item} onClick={() => onPick({ type: x.type, ref: x.ref, href: x.url, title: x.title })}>
                  <span className="truncate">{x.title}</span><span className="truncate text-xs text-stone-500" dir="ltr">{x.url}</span></button>
              ))}
        </>)}
      </div>
    </div>
  );
}
