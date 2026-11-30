import { useEffect, useState } from "react";
import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Download, Upload, UserPlus, Users } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { initials, placeOf, useSegments, type Customer } from "../../lib/customers";
import type { Page as PageT } from "../../lib/catalog";
import { Badge, BulkBar, Button, Card, confirmDialog, cx, EmptyState, ErrorState, Input, Page, SegmentedViews, Skeleton, useToast } from "../../components/ui";
import { RunWorkflowDialog } from "../../components/RunWorkflow";
import { FilterPill, MenuButton } from "../../components/FilterPill";
import { BulkTagsModal, useDebounced } from "../products/ProductList";
import { CustomerExportDialog, CustomerImportDialog } from "./ImportExport";
import type { Key } from "../../locales/en";
import { SampleBadge, useSampleIds } from "../../components/SampleData";

const sorts = ["-created_at", "created_at", "-updated_at", "name", "-amount_spent", "-orders_count"] as const;

type Filter = { q: string; tag: string; email_marketing: string; state: string; sort: string; segment_id: string };

function query(f: Filter, after = "") {
  const q = new URLSearchParams({ limit: "50", sort: f.sort });
  for (const k of ["q", "tag", "email_marketing", "state", "segment_id"] as const) if (f[k]) q.set(k, f[k]);
  if (after) q.set("after", after);
  return q.toString();
}

export function Avatar({ c, size = "md" }: { c: Pick<Customer, "first_name" | "last_name" | "display_name">; size?: "md" | "lg" }) {
  return (
    <div className={cx("flex shrink-0 items-center justify-center rounded-full bg-gradient-to-br from-stone-100 to-stone-300 font-semibold text-stone-700 ring-1 ring-stone-200",
      size === "lg" ? "size-12 text-base" : "size-8 text-xs")} aria-hidden>{initials(c)}</div>
  );
}

export function SubscriptionBadge({ c }: { c: Customer }) {
  const { t } = useI18n();
  const s = c.email_marketing.state;
  return <Badge tone={s === "subscribed" ? "success" : s === "pending" ? "info" : "neutral"}>{t(`cust.sub.${s}` as Key)}</Badge>;
}

export function CustomerList() {
  const { t, money, num, locale } = useI18n();
  const { id, handle, can } = useStore();
  const sampleIds = useSampleIds("customer");
  const navigate = useNavigate();
  const search = useSearch({ strict: false }) as { segment?: string };
  const [f, setF] = useState<Filter>({ q: "", tag: "", email_marketing: "", state: "", sort: "-created_at", segment_id: search.segment ?? "" });
  const [text, setText] = useState("");
  const q = useDebounced(text);
  useEffect(() => setF((x) => ({ ...x, q })), [q]);
  useEffect(() => setF((x) => ({ ...x, segment_id: search.segment ?? "" })), [search.segment]);
  const [dialog, setDialog] = useState<"" | "import" | "export" | "add_tags" | "remove_tags" | "workflow">("");
  const qc = useQueryClient();
  const toast = useToast();
  const [selected, setSelected] = useState<Set<string>>(new Set());
  useEffect(() => setSelected(new Set()), [f]);
  const bulk = useMutation({
    mutationFn: (body: Record<string, unknown>) => api<{ updated: number; skipped: number }>(storePath(id!, "/customers/bulk"), { body: { ...body, ids: [...selected] } }),
    onSuccess: (r) => {
      toast(r.skipped ? t("cust.bulk.done_skipped", { n: r.updated, skipped: r.skipped }) : t("cust.bulk.done", { n: r.updated }));
      setSelected(new Set());
      setDialog("");
      qc.invalidateQueries({ queryKey: ["store", id, "customers"] });
    },
    onError: (e) => toast(e.message, true),
  });

  const segments = useSegments(id);
  const tags = useQuery({
    queryKey: ["store", id, "customers", "tags"], enabled: !!id,
    queryFn: () => api<{ data: { tag: string; customers: number }[] }>(storePath(id!, "/customers/tags")).then((r) => r.data),
  });
  const list = useInfiniteQuery({
    queryKey: ["store", id, "customers", "list", f], enabled: !!id, initialPageParam: "",
    queryFn: ({ pageParam }) => api<PageT<Customer>>(storePath(id!, `/customers?${query(f, pageParam)}`)),
    getNextPageParam: (last) => (last.page_info.has_next_page ? last.page_info.end_cursor : undefined),
  });
  const count = useQuery({
    queryKey: ["store", id, "customers", "count", f], enabled: !!id,
    queryFn: () => api<{ count: number }>(storePath(id!, `/customers/count?${query(f)}`)).then((r) => r.count),
  });
  const rows = list.data?.pages.flatMap((p) => p.data) ?? [];
  const filtered = !!(f.q || f.tag || f.email_marketing || f.state || f.segment_id);
  const setSegment = (segment: string) => navigate({ to: "/store/$handle/customers", params: { handle }, search: segment ? { segment } : {} });

  const actions = (
    <>
      {can("customers.edit") && <Button onClick={() => setDialog("import")}><Upload className="size-4" />{t("cust.import")}</Button>}
      {can("customers.export") && <Button onClick={() => setDialog("export")}><Download className="size-4" />{t("cust.export")}</Button>}
      {can("customers.edit") && <Link to="/store/$handle/customers/$customerId" params={{ handle, customerId: "new" }}><Button variant="primary"><UserPlus className="size-4" />{t("cust.add")}</Button></Link>}
    </>
  );
  const dialogs = (
    <>
      {dialog === "workflow" && <RunWorkflowDialog resource="customer" ids={[...selected]} onClose={() => setDialog("")} />}
      {dialog === "import" && <CustomerImportDialog onClose={() => setDialog("")} />}
      {dialog === "export" && <CustomerExportDialog filter={filtered ? f : null} count={count.data} onClose={() => setDialog("")} />}
      {(dialog === "add_tags" || dialog === "remove_tags") && (
        <BulkTagsModal remove={dialog === "remove_tags"} title={t(dialog === "add_tags" ? "cust.bulk.add_tags_title" : "cust.bulk.remove_tags_title", { n: selected.size })}
          suggestions={(tags.data ?? []).map((x) => x.tag)} saving={bulk.isPending} onClose={() => setDialog("")} onSave={(tg) => bulk.mutate({ action: dialog, tags: tg })} />
      )}
    </>
  );

  if (list.isSuccess && rows.length === 0 && !filtered) {
    return (
      <Page title={t("cust.title")} actions={actions}>
        <Card><EmptyState icon={<Users className="size-5" />} title={t("cust.empty_title")} body={t("cust.empty_body")}
          action={can("customers.edit") && <div className="flex gap-2">
            <Link to="/store/$handle/customers/$customerId" params={{ handle, customerId: "new" }}><Button variant="primary">{t("cust.add")}</Button></Link>
            <Button onClick={() => setDialog("import")}>{t("cust.import")}</Button></div>} /></Card>
        {dialogs}
      </Page>
    );
  }

  // Segment views: All plus the first segments, as a segmented control.
  const views = [{ value: "", label: t("cust.all") }, ...(segments.data ?? []).filter((s) => s.default_key !== "abandoned_checkouts").slice(0, 6)
    .map((s) => ({ value: s.id, label: s.default_key ? t(`seg.default.${s.default_key}` as Key) : s.name, count: s.count != null ? num(s.count) : undefined }))];

  return (
    <Page title={t("cust.title")} actions={actions}>
      <Card className="overflow-hidden">
        <div className="-m-5">
          <div className="space-y-3 border-b border-line p-4">
            <div className="flex flex-wrap items-center gap-2">
              <SegmentedViews label={t("cust.title")} value={f.segment_id} onChange={setSegment} items={views} className="min-w-0" />
              <Link to="/store/$handle/customers/segments" params={{ handle }} className="shrink-0 px-2 text-sm text-brand hover:underline">{t("seg.all")}</Link>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              <Input type="search" className="min-w-48 flex-1" placeholder={t("cust.search")} value={text} onChange={(e) => setText(e.target.value)} aria-label={t("cust.search")} />
              <FilterPill label={t("cust.filter.tag")} value={f.tag} onChange={(v) => setF({ ...f, tag: v })}
                options={(tags.data ?? []).map((x) => ({ value: x.tag }))} searchPlaceholder={t("common.search")} clearLabel={t("products.filter.clear")} />
              <FilterPill label={t("cust.filter.email")} value={f.email_marketing} onChange={(v) => setF({ ...f, email_marketing: v })}
                options={["subscribed", "not_subscribed", "pending", "unsubscribed"].map((v) => ({ value: v, label: t(`cust.sub.${v}` as Key) }))}
                searchPlaceholder={t("common.search")} clearLabel={t("products.filter.clear")} />
              <FilterPill label={t("cust.filter.state")} value={f.state} onChange={(v) => setF({ ...f, state: v })}
                options={["enabled", "disabled", "invited", "declined"].map((v) => ({ value: v, label: t(`cust.state.${v}` as Key) }))}
                searchPlaceholder={t("common.search")} clearLabel={t("products.filter.clear")} />
              <MenuButton label={<>⇅ <span className="hidden sm:inline">{t(`cust.sort.${f.sort}` as Key)}</span></>}>
                {(close) => sorts.map((s) => (
                  <label key={s} className="flex cursor-pointer items-center gap-2 rounded-lg px-2 py-1.5 text-sm hover:bg-stone-50">
                    <input type="radio" name="sort" checked={f.sort === s} onChange={() => { setF({ ...f, sort: s }); close(); }} />
                    {t(`cust.sort.${s}` as Key)}
                  </label>
                ))}
              </MenuButton>
            </div>
            {((f.tag || f.email_marketing || f.state || text) || count.data != null) && (
              <div className="flex flex-wrap items-center gap-2">
                {(f.tag || f.email_marketing || f.state || text) && (
                  <button type="button" className="text-sm text-brand hover:underline" onClick={() => { setText(""); setF({ ...f, tag: "", email_marketing: "", state: "", q: "" }); }}>
                    {t("products.filter.clear_all")}
                  </button>
                )}
                <div className="flex-1" />
                {count.data != null && <span className="text-xs text-ink-muted">{t("cust.count", { n: num(count.data) })}</span>}
              </div>
            )}
          </div>

          {selected.size > 0 && can("customers.edit") && (
            <BulkBar label={t("products.selected", { n: selected.size })} onClear={() => setSelected(new Set())}>
              <Button disabled={bulk.isPending} onClick={() => setDialog("add_tags")}>{t("products.bulk.add_tags")}</Button>
              <Button disabled={bulk.isPending} onClick={() => setDialog("remove_tags")}>{t("products.bulk.remove_tags")}</Button>
              {can("automation.manage") && <Button onClick={() => setDialog("workflow")}>{t("flows.run_workflow")}</Button>}
              {can("customers.delete") && (
                <Button variant="critical" disabled={bulk.isPending} onClick={async () => {
                  if (await confirmDialog({ title: t("cust.bulk.delete_title", { n: selected.size }), body: t("cust.bulk.delete_body"), confirmLabel: t("common.delete"), tone: "critical" })) bulk.mutate({ action: "delete" });
                }}>{t("common.delete")}</Button>
              )}
            </BulkBar>
          )}
          {list.isPending ? <div className="p-4"><Skeleton lines={6} /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} retry={() => list.refetch()} /></div> : rows.length === 0 ? (
            <p className="p-8 text-center text-sm text-stone-500">{t("cust.none_match")}</p>
          ) : (
            <div className="overflow-x-auto"><table className="data-table w-full text-sm">
              <thead className="hidden md:table-header-group">
                <tr>
                  {can("customers.edit") && <th className="w-10 ps-4"><input type="checkbox" aria-label="select all" checked={rows.length > 0 && selected.size === rows.length}
                    onChange={() => setSelected(selected.size === rows.length ? new Set() : new Set(rows.map((r) => r.id)))} /></th>}
                  <th className="px-4 py-2 text-start font-medium">{t("cust.col.name")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("cust.col.subscription")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("cust.col.location")}</th>
                  <th className="px-3 py-2 text-end font-medium">{t("cust.col.orders")}</th>
                  <th className="px-4 py-2 text-end font-medium">{t("cust.col.spent")}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line">
                {rows.map((c) => (
                  <tr key={c.id} className="cursor-pointer" aria-selected={selected.has(c.id)} onClick={() => navigate({ to: "/store/$handle/customers/$customerId", params: { handle, customerId: c.id } })}>
                    {can("customers.edit") && (
                      <td className="w-10 ps-4" onClick={(e) => e.stopPropagation()}>
                        <input type="checkbox" aria-label={c.display_name} checked={selected.has(c.id)} onChange={(e) => {
                          const n = new Set(selected);
                          if (e.target.checked) n.add(c.id); else n.delete(c.id);
                          setSelected(n);
                        }} />
                      </td>
                    )}
                    <td className="px-4 py-2.5">
                      <div className="flex items-center gap-3">
                        <Avatar c={c} />
                        <div className="min-w-0">
                          <div className="flex items-center gap-2 truncate font-medium">
                            {c.display_name || t("cust.no_name")}
                            {c.state !== "enabled" && <Badge tone={c.state === "disabled" ? "critical" : "info"}>{t(`cust.state.${c.state}` as Key)}</Badge>}
                            <SampleBadge show={sampleIds.has(c.id)} />
                          </div>
                          <div className="truncate text-xs text-stone-500" dir="ltr">{c.email ?? c.phone}</div>
                        </div>
                      </div>
                    </td>
                    <td className="hidden px-3 py-2.5 md:table-cell"><SubscriptionBadge c={c} /></td>
                    <td className="hidden px-3 py-2.5 text-stone-600 md:table-cell">{placeOf(c.default_address, locale)}</td>
                    <td className="hidden px-3 py-2.5 text-end text-stone-600 md:table-cell">{num(c.orders_count)}</td>
                    <td className="px-4 py-2.5 text-end font-medium">{money(Number(c.amount_spent), c.currency)}</td>
                  </tr>
                ))}
              </tbody>
            </table></div>
          )}
          {list.hasNextPage && <div className="border-t border-stone-200 p-3 text-center"><Button onClick={() => list.fetchNextPage()} loading={list.isFetchingNextPage}>{t("products.load_more")}</Button></div>}
        </div>
      </Card>
      {dialogs}
    </Page>
  );
}
