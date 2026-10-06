import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate } from "@tanstack/react-router";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Page as PageT, ProductSummary } from "../../lib/catalog";
import { Badge, Button, Card, confirmDialog, cx, EmptyState, ErrorState, Input, Page, Select, Skeleton, useToast } from "../../components/ui";
import { FilterPill, MenuButton } from "../../components/FilterPill";
import { ImportDialog, ExportDialog } from "./ImportExport";
import type { Key } from "../../locales/en";

const tabs = ["", "active", "draft", "archived"] as const;
const sorts = ["-updated_at", "-created_at", "created_at", "title", "-title"] as const;

export const statusTone = (s: string) => (s === "active" ? "success" : s === "draft" ? "info" : s === "archived" ? "neutral" : "warning") as "success";

export type ListFilter = { status: string; q: string; vendor: string; product_type: string; tag: string; sort: string };

export function useDebounced<T>(v: T, ms = 300) {
  const [d, setD] = useState(v);
  useEffect(() => {
    const id = setTimeout(() => setD(v), ms);
    return () => clearTimeout(id);
  }, [v, ms]);
  return d;
}

function query(f: ListFilter, after = "") {
  const q = new URLSearchParams({ limit: "50", sort: f.sort });
  for (const k of ["status", "q", "vendor", "product_type", "tag"] as const) if (f[k]) q.set(k, f[k]);
  if (after) q.set("after", after);
  return q.toString();
}

export function ProductList() {
  const { t, money } = useI18n();
  const { id, handle, summary, can } = useStore();
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const [f, setF] = useState<ListFilter>({ status: "", q: "", vendor: "", product_type: "", tag: "", sort: "-updated_at" });
  const [search, setSearch] = useState("");
  const q = useDebounced(search);
  useEffect(() => setF((x) => ({ ...x, q })), [q]);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [allMatching, setAllMatching] = useState(false);
  const [dialog, setDialog] = useState<"" | "import" | "export">("");
  useEffect(() => { setSelected(new Set()); setAllMatching(false); }, [f]);

  const facets = useQuery({
    queryKey: ["store", id, "products", "facets"], enabled: !!id,
    queryFn: () => api<{ vendors: string[]; product_types: string[]; tags: { tag: string }[] }>(storePath(id!, "/products/facets")),
  });
  const list = useInfiniteQuery({
    queryKey: ["store", id, "products", f], enabled: !!id, initialPageParam: "",
    queryFn: ({ pageParam }) => api<PageT<ProductSummary>>(storePath(id!, `/products?${query(f, pageParam)}`)),
    getNextPageParam: (last) => (last.page_info.has_next_page ? last.page_info.end_cursor : undefined),
  });
  const rows = list.data?.pages.flatMap((p) => p.data) ?? [];
  const currency = summary.data?.currency ?? "QAR";
  const filtered = !!(f.status || f.q || f.vendor || f.product_type || f.tag);

  const bulk = useMutation({
    mutationFn: (body: Record<string, unknown>) => {
      const sel = allMatching
        ? { filter: { status: f.status ? [f.status] : undefined, vendor: f.vendor || undefined, product_type: f.product_type || undefined, tag: f.tag || undefined, q: f.q || undefined } }
        : { ids: [...selected] };
      return api<{ updated?: number; job_id?: string }>(storePath(id!, "/products/bulk"), { body: { ...body, ...sel } });
    },
    onSuccess: (r) => {
      toast(r.job_id ? t("products.bulk.started") : t("products.bulk.done", { n: r.updated ?? 0 }));
      setSelected(new Set());
      setAllMatching(false);
      qc.invalidateQueries({ queryKey: ["store", id, "products"] });
    },
    onError: (e) => toast(e.message, true),
  });
  const tagsAction = (action: string) => {
    const raw = prompt(t("products.bulk.tags_prompt"));
    const tags = raw?.split(",").map((x) => x.trim()).filter(Boolean);
    if (tags?.length) bulk.mutate({ action, tags });
  };
  const count = allMatching ? Infinity : selected.size;
  const toggleAll = () => setSelected(selected.size === rows.length ? new Set() : new Set(rows.map((r) => r.id)));
  const priceRange = (p: ProductSummary) => {
    const a = money(Number(p.price_min), currency), b = money(Number(p.price_max), currency);
    return a === b ? a : `${a} – ${b}`;
  };
  const sel = useMemo(() => selected, [selected]);

  const actions = (
    <>
      {can("products.edit") && <Button onClick={() => setDialog("import")}>{t("products.import")}</Button>}
      <Button onClick={() => setDialog("export")}>{t("products.export")}</Button>
      {can("products.edit") && <Link to="/store/$handle/products/new" params={{ handle }}><Button variant="primary">{t("products.add")}</Button></Link>}
    </>
  );

  if (list.isSuccess && rows.length === 0 && !filtered) {
    return (
      <Page title={t("products.title")} actions={actions}>
        <Card><EmptyState title={t("products.empty_title")} body={t("products.empty_body")}
          action={can("products.edit") && <div className="flex gap-2"><Link to="/store/$handle/products/new" params={{ handle }}><Button variant="primary">{t("products.add")}</Button></Link><Button onClick={() => setDialog("import")}>{t("products.import")}</Button></div>} /></Card>
        {dialog === "import" && <ImportDialog onClose={() => setDialog("")} />}
      </Page>
    );
  }

  return (
    <Page title={t("products.title")} actions={actions}>
      <Card className="overflow-hidden">
        <div className="-m-5">
          <div className="flex gap-1 overflow-x-auto border-b border-stone-200 px-2 pt-2">
            {tabs.map((s) => (
              <button key={s} onClick={() => setF({ ...f, status: s })}
                className={cx("whitespace-nowrap rounded-t-lg px-3 py-2 text-sm", f.status === s ? "bg-stone-100 font-semibold" : "text-stone-600 hover:bg-stone-50")}>
                {t(`products.tab.${s || "all"}` as Key)}
              </button>
            ))}
          </div>
          <div className="space-y-2 border-b border-stone-200 p-3">
            <div className="flex gap-2">
              <Input type="search" className="flex-1" placeholder={t("products.search")} value={search} onChange={(e) => setSearch(e.target.value)} aria-label={t("products.search")} />
              <MenuButton label={<>⇅ <span className="hidden sm:inline">{t(`products.sort.${f.sort}` as Key)}</span></>}>
                {(close) => sorts.map((s) => (
                  <label key={s} className="flex cursor-pointer items-center gap-2 rounded-lg px-2 py-1.5 text-sm hover:bg-stone-50">
                    <input type="radio" name="sort" checked={f.sort === s} onChange={() => { setF({ ...f, sort: s }); close(); }} />
                    {t(`products.sort.${s}` as Key)}
                  </label>
                ))}
              </MenuButton>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <FilterPill label={t("products.filter.vendor")} value={f.vendor} onChange={(v) => setF({ ...f, vendor: v })}
                options={(facets.data?.vendors ?? []).map((v) => ({ value: v }))} searchPlaceholder={t("common.search")} clearLabel={t("products.filter.clear")} />
              <FilterPill label={t("products.filter.type")} value={f.product_type} onChange={(v) => setF({ ...f, product_type: v })}
                options={(facets.data?.product_types ?? []).map((v) => ({ value: v }))} searchPlaceholder={t("common.search")} clearLabel={t("products.filter.clear")} />
              <FilterPill label={t("products.filter.tag")} value={f.tag} onChange={(v) => setF({ ...f, tag: v })}
                options={(facets.data?.tags ?? []).map((v) => ({ value: v.tag }))} searchPlaceholder={t("common.search")} clearLabel={t("products.filter.clear")} />
              {(f.vendor || f.product_type || f.tag || search) && (
                <button type="button" className="text-sm text-blue-700 hover:underline" onClick={() => { setSearch(""); setF({ ...f, vendor: "", product_type: "", tag: "", q: "" }); }}>{t("products.filter.clear_all")}</button>
              )}
            </div>
          </div>

          {(selected.size > 0 || allMatching) && (
            <div className="flex flex-wrap items-center gap-2 border-b border-stone-200 bg-stone-50 px-3 py-2 text-sm">
              <span className="font-medium">{allMatching ? t("products.all_matching_selected") : t("products.selected", { n: selected.size })}</span>
              {!allMatching && selected.size === rows.length && list.hasNextPage && (
                <Button variant="plain" onClick={() => setAllMatching(true)}>{t("products.select_all_matching")}</Button>
              )}
              <div className="flex-1" />
              {can("products.edit") && (
                <Select className="w-auto" value="" disabled={bulk.isPending} onChange={(e) => {
                  const a = e.target.value;
                  e.target.value = "";
                  if (a === "add_tags" || a === "remove_tags") tagsAction(a);
                  else if (a.startsWith("status:")) bulk.mutate({ action: "set_status", status: a.slice(7) });
                  else if (a === "delete") { void confirmDialog({ title: t("products.bulk.delete_confirm", { n: count === Infinity ? "…" : count }), confirmLabel: t("common.delete"), tone: "critical" }).then((ok) => ok && bulk.mutate({ action: "delete" })); }
                  else if (a) bulk.mutate({ action: a });
                }}>
                  <option value="">…</option>
                  <option value="add_tags">{t("products.bulk.add_tags")}</option>
                  <option value="remove_tags">{t("products.bulk.remove_tags")}</option>
                  <option value="status:active">{t("products.bulk.active")}</option>
                  <option value="status:draft">{t("products.bulk.draft")}</option>
                  <option value="status:archived">{t("products.bulk.archived")}</option>
                  <option value="publish">{t("products.bulk.publish")}</option>
                  <option value="unpublish">{t("products.bulk.unpublish")}</option>
                  {can("products.delete") && <option value="delete">{t("products.bulk.delete")}</option>}
                </Select>
              )}
            </div>
          )}

          {list.isPending ? <div className="p-4"><Skeleton lines={6} /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} retry={() => list.refetch()} /></div> : rows.length === 0 ? (
            <p className="p-6 text-center text-sm text-stone-500">{t("products.none_match")}</p>
          ) : (
            <table className="w-full text-sm">
              <thead className="hidden bg-stone-50 text-start text-xs text-stone-500 md:table-header-group">
                <tr>
                  <th className="w-10 px-3 py-2"><input type="checkbox" aria-label="select all" checked={selected.size === rows.length || allMatching} onChange={toggleAll} /></th>
                  <th className="px-3 py-2 text-start font-medium">{t("products.col.product")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("products.col.status")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("products.col.price")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("products.col.variants")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("products.col.vendor")}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-stone-100">
                {rows.map((p) => (
                  <tr key={p.id} className="cursor-pointer hover:bg-stone-50" onClick={() => navigate({ to: "/store/$handle/products/$productId", params: { handle, productId: p.id } })}>
                    <td className="px-3 py-2" onClick={(e) => e.stopPropagation()}>
                      <input type="checkbox" aria-label={p.title} checked={allMatching || sel.has(p.id)} onChange={(e) => {
                        const n = new Set(selected);
                        if (e.target.checked) n.add(p.id); else n.delete(p.id);
                        setSelected(n);
                        setAllMatching(false);
                      }} />
                    </td>
                    <td className="px-3 py-2">
                      <div className="flex items-center gap-3">
                        <div className="size-10 shrink-0 overflow-hidden rounded-md bg-stone-100 ring-1 ring-stone-200">
                          {p.image && <img src={p.image} alt={p.image_alt ?? ""} className="size-full object-cover" loading="lazy" />}
                        </div>
                        <div className="min-w-0">
                          <div className="truncate font-medium">{p.title}</div>
                          <div className="flex flex-wrap gap-1 md:hidden"><Badge tone={statusTone(p.status)}>{t(`status.${p.status}` as Key)}</Badge><span className="text-xs text-stone-500">{priceRange(p)}</span></div>
                        </div>
                      </div>
                    </td>
                    <td className="hidden px-3 py-2 md:table-cell"><Badge tone={statusTone(p.status)}>{t(`status.${p.status}` as Key)}</Badge></td>
                    <td className="hidden whitespace-nowrap px-3 py-2 md:table-cell">{priceRange(p)}</td>
                    <td className="hidden px-3 py-2 text-stone-600 md:table-cell">{t("products.variants_count", { n: p.variants_count })}</td>
                    <td className="hidden px-3 py-2 text-stone-600 md:table-cell">{p.vendor}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
          {list.hasNextPage && <div className="border-t border-stone-200 p-3 text-center"><Button onClick={() => list.fetchNextPage()} loading={list.isFetchingNextPage}>{t("products.load_more")}</Button></div>}
        </div>
      </Card>
      {dialog === "import" && <ImportDialog onClose={() => setDialog("")} />}
      {dialog === "export" && <ExportDialog filter={filtered ? f : null} selected={[...selected]} onClose={() => setDialog("")} />}
    </Page>
  );
}
