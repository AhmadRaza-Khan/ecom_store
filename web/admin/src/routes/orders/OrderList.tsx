import { useEffect, useState } from "react";
import { Link, useNavigate } from "@tanstack/react-router";
import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { Inbox } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Page as PageT } from "../../lib/catalog";
import { financialTone, fulfillmentTone, type OrderSummary } from "../../lib/orders";
import { Badge, Button, Card, cx, EmptyState, ErrorState, Input, Page, Skeleton } from "../../components/ui";
import { FilterPill, MenuButton } from "../../components/FilterPill";
import { useDebounced } from "../products/ProductList";
import type { Key } from "../../locales/en";

const tabs = ["all", "unfulfilled", "unpaid", "open", "archived", "cod"] as const;
const sorts = ["-processed_at", "processed_at", "-total", "total", "-number", "number"] as const;
const financial = ["pending", "authorized", "partially_paid", "paid", "partially_refunded", "refunded", "voided"] as const;
const fulfillment = ["unfulfilled", "partially_fulfilled", "fulfilled", "on_hold"] as const;
const delivery = ["shipping", "local_delivery", "pickup", "none"] as const;

type Filter = { tab: string; q: string; financial_status: string; fulfillment_status: string; delivery_method: string; sort: string };

function query(f: Filter, after = "") {
  const q = new URLSearchParams({ limit: "50", sort: f.sort, tab: f.tab });
  for (const k of ["q", "financial_status", "fulfillment_status", "delivery_method"] as const) if (f[k]) q.set(k, f[k]);
  if (after) q.set("after", after);
  return q.toString();
}

export function PaymentBadge({ s }: { s: OrderSummary["financial_status"] }) {
  const { t } = useI18n();
  return <Badge tone={financialTone(s)}>{t(`ord.fin.${s}` as Key)}</Badge>;
}

export function FulfillmentBadge({ s }: { s: OrderSummary["fulfillment_status"] }) {
  const { t } = useI18n();
  return <Badge tone={fulfillmentTone(s)}>{t(`ord.ful.${s}` as Key)}</Badge>;
}

// Shopify: Orders — tabs for what needs attention, search, filters, and a
// dense table with payment and fulfillment badges.
export function OrderList() {
  const { t, money, date, num } = useI18n();
  const { id, handle, can } = useStore();
  const navigate = useNavigate();
  const [f, setF] = useState<Filter>({ tab: "all", q: "", financial_status: "", fulfillment_status: "", delivery_method: "", sort: "-processed_at" });
  const [text, setText] = useState("");
  const q = useDebounced(text);
  useEffect(() => setF((x) => ({ ...x, q })), [q]);
  const list = useInfiniteQuery({
    queryKey: ["store", id, "orders", "list", f], enabled: !!id, initialPageParam: "",
    queryFn: ({ pageParam }) => api<PageT<OrderSummary>>(storePath(id!, `/orders?${query(f, pageParam)}`)),
    getNextPageParam: (last) => (last.page_info.has_next_page ? last.page_info.end_cursor : undefined),
  });
  const counts = useQuery({ queryKey: ["store", id, "orders", "counts"], enabled: !!id,
    queryFn: () => api<Record<string, number>>(storePath(id!, "/orders/counts")) });
  const rows = list.data?.pages.flatMap((p) => p.data) ?? [];
  const filtered = f.q || f.financial_status || f.fulfillment_status || f.delivery_method || f.tab !== "all";
  const actions = can("orders.create") && <Link to="/store/$handle/orders/manual/$draftId" params={{ handle, draftId: "new" }}><Button variant="primary">{t("ord.create")}</Button></Link>;

  if (list.isSuccess && rows.length === 0 && !filtered) {
    return (
      <Page title={t("ord.title")} actions={actions}>
        <Card><EmptyState icon={<Inbox className="size-5" />} title={t("ord.empty_title")} body={t("ord.empty_body")} action={actions} /></Card>
      </Page>
    );
  }
  const pill = (label: Key, key: "financial_status" | "fulfillment_status" | "delivery_method", values: readonly string[], prefix: string) => (
    <FilterPill label={t(label)} value={f[key]} onChange={(v) => setF({ ...f, [key]: v })} searchPlaceholder={t("common.search")} clearLabel={t("products.filter.clear")}
      options={values.map((v) => ({ value: v, label: t(`${prefix}.${v}` as Key) }))} />
  );
  return (
    <Page title={t("ord.title")} actions={actions}>
      <Card className="overflow-hidden">
        <div className="-m-5">
          <div className="flex gap-1 overflow-x-auto border-b border-stone-200 px-2 pt-2" role="tablist">
            {tabs.map((s) => (
              <button key={s} role="tab" aria-selected={f.tab === s} onClick={() => setF({ ...f, tab: s })}
                className={cx("flex items-center gap-1.5 whitespace-nowrap rounded-t-lg px-3 py-2 text-sm", f.tab === s ? "bg-stone-100 font-semibold" : "text-stone-600 hover:bg-stone-50")}>
                {t(`ord.tab.${s}` as Key)}
                {!!counts.data?.[s] && <span className="rounded-full bg-stone-200 px-1.5 text-[11px] leading-4 text-stone-700">{num(counts.data[s])}</span>}
              </button>
            ))}
          </div>
          <div className="space-y-2 border-b border-stone-200 p-3">
            <div className="flex gap-2">
              <Input type="search" className="flex-1" placeholder={t("ord.search")} value={text} onChange={(e) => setText(e.target.value)} aria-label={t("ord.search")} />
              <MenuButton label={<>⇅ <span className="hidden sm:inline">{t(`ord.sort.${f.sort}` as Key)}</span></>}>
                {(close) => sorts.map((s) => (
                  <label key={s} className="flex cursor-pointer items-center gap-2 rounded-lg px-2 py-1.5 text-sm hover:bg-stone-50">
                    <input type="radio" name="sort" checked={f.sort === s} onChange={() => { setF({ ...f, sort: s }); close(); }} />
                    {t(`ord.sort.${s}` as Key)}
                  </label>
                ))}
              </MenuButton>
            </div>
            <div className="flex flex-wrap items-center gap-2">
              {pill("ord.filter.payment", "financial_status", financial, "ord.fin")}
              {pill("ord.filter.fulfillment", "fulfillment_status", fulfillment, "ord.ful")}
              {pill("ord.filter.delivery", "delivery_method", delivery, "ord.delivery")}
            </div>
          </div>
          {list.isPending ? <div className="p-4"><Skeleton lines={6} /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} retry={() => list.refetch()} /></div> : rows.length === 0 ? (
            <p className="p-8 text-center text-sm text-stone-500">{t("ord.none")}</p>
          ) : (
            <div className="overflow-x-auto">
              <table className="w-full text-sm">
                <thead className="hidden bg-stone-50 text-xs text-stone-500 md:table-header-group">
                  <tr>
                    <th className="px-4 py-2 text-start font-medium">{t("ord.col.order")}</th>
                    <th className="px-3 py-2 text-start font-medium">{t("ord.col.date")}</th>
                    <th className="px-3 py-2 text-start font-medium">{t("ord.col.customer")}</th>
                    <th className="px-3 py-2 text-end font-medium">{t("ord.col.total")}</th>
                    <th className="px-3 py-2 text-start font-medium">{t("ord.col.payment")}</th>
                    <th className="px-3 py-2 text-start font-medium">{t("ord.col.fulfillment")}</th>
                    <th className="hidden px-3 py-2 text-start font-medium lg:table-cell">{t("ord.col.items")}</th>
                    <th className="hidden px-3 py-2 text-start font-medium xl:table-cell">{t("ord.col.delivery")}</th>
                    <th className="hidden px-4 py-2 text-start font-medium xl:table-cell">{t("ord.col.tags")}</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-stone-100">
                  {rows.map((r) => (
                    <tr key={r.id} className={cx("cursor-pointer hover:bg-stone-50", r.state === "cancelled" && "text-stone-500")}
                      onClick={() => navigate({ to: "/store/$handle/orders/$orderId", params: { handle, orderId: r.id } })}>
                      <td className="px-4 py-2.5 font-semibold" dir="ltr">
                        <span className={cx(r.state === "cancelled" && "line-through")}>{r.name}</span>
                        {/* phones: everything in one cell */}
                        <div className="mt-1 flex flex-wrap gap-1 font-normal md:hidden">
                          <PaymentBadge s={r.financial_status} /><FulfillmentBadge s={r.fulfillment_status} />
                        </div>
                      </td>
                      <td className="whitespace-nowrap px-3 py-2.5 text-stone-600">{date(r.processed_at, { dateStyle: "medium", timeStyle: "short" })}</td>
                      <td className="max-w-48 truncate px-3 py-2.5">{r.customer?.name || r.email || r.phone || <span className="text-stone-400">{t("ord.no_customer")}</span>}</td>
                      <td className="whitespace-nowrap px-3 py-2.5 text-end">{money(Number(r.total), r.currency)}</td>
                      <td className="hidden px-3 py-2.5 md:table-cell">
                        <PaymentBadge s={r.financial_status} />
                        {r.state === "cancelled" && <span className="ms-1"><Badge>{t("ord.cancelled")}</Badge></span>}
                      </td>
                      <td className="hidden px-3 py-2.5 md:table-cell"><FulfillmentBadge s={r.fulfillment_status} /></td>
                      <td className="hidden px-3 py-2.5 text-stone-600 lg:table-cell">{t("ord.items", { n: r.item_count })}</td>
                      <td className="hidden max-w-40 truncate px-3 py-2.5 text-stone-600 xl:table-cell">{r.delivery_title || t(`ord.delivery.${r.delivery_method}` as Key)}</td>
                      <td className="hidden px-4 py-2.5 xl:table-cell">
                        <div className="flex max-w-48 flex-wrap gap-1">{r.tags.slice(0, 3).map((g) => <Badge key={g}>{g}</Badge>)}</div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {list.hasNextPage && <div className="border-t border-stone-200 p-3 text-center"><Button onClick={() => list.fetchNextPage()} loading={list.isFetchingNextPage}>{t("products.load_more")}</Button></div>}
        </div>
      </Card>
    </Page>
  );
}
