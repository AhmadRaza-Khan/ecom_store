import { useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Copy, MailCheck, MessageCircle, Send, Settings2, ShoppingCart } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Page as PageT } from "../../lib/catalog";
import { Badge, Button, Card, EmptyState, ErrorState, Input, Page, Skeleton, useToast } from "../../components/ui";
import { FeatureOffBanner } from "../online-store/Features";
import { useDebounced } from "../products/ProductList";

type Abandoned = {
  id: string; token: string; created_at: string; abandoned_at: string; name: string; email: string; phone: string; customer_id: string | null;
  country: string; region: string; total: string; currency: string; item_count: number; recovered: boolean; recovery_url: string;
  recovery_steps: number; recovery_sent_at: string | null; recovery_clicked_at: string | null;
};
type Line = { key: string; product_title: string; variant_title: string; sku: string; image?: string; quantity: number; final_line_price: number; original_line_price: number };
type Detail = Abandoned & {
  shipping_address: { first_name: string; last_name: string; address1: string; city: string; country_code: string } | null;
  pricing: { lines: Line[]; subtotal: number; order_discount: number; shipping_total: number; tax: number; total: number; prices_include_tax: boolean; shipping: { title: string } | null } | null;
  marketing_email: boolean; locale: string; last_activity_at: string;
};

// Orders > Recovered carts — buyers who gave contact details
// and left. The recovery link takes them back to their checkout.
export function AbandonedCheckoutList() {
  const { t, date, money } = useI18n();
  const { id, handle } = useStore();
  const navigate = useNavigate();
  const [search, setSearch] = useState("");
  const q = useDebounced(search);
  const list = useInfiniteQuery({
    queryKey: ["store", id, "abandoned", q], enabled: !!id, initialPageParam: "",
    queryFn: ({ pageParam }) => api<PageT<Abandoned>>(storePath(id!, `/abandoned-checkouts?limit=50&q=${encodeURIComponent(q)}${pageParam ? `&after=${pageParam}` : ""}`)),
    getNextPageParam: (last) => (last.page_info.has_next_page ? last.page_info.end_cursor : undefined),
  });
  const rows = list.data?.pages.flatMap((p) => p.data) ?? [];
  const settings = <Link to="/store/$handle/storefront/features" params={{ handle }} search={{ options: "abandoned_cart" } as never}>
    <Button><Settings2 className="size-4" />{t("ab.reminder_settings")}</Button></Link>;
  if (list.isSuccess && rows.length === 0 && !q) {
    return <Page title={t("ab.title")} actions={settings}><FeatureOffBanner feature="abandoned_cart" />
      <Card><EmptyState icon={<ShoppingCart className="size-5" />} title={t("ab.empty_title")} body={t("ab.empty_body")} /></Card></Page>;
  }
  return (
    <Page title={t("ab.title")} actions={settings}>
      <FeatureOffBanner feature="abandoned_cart" />
      <Card className="overflow-hidden">
        <div className="-m-5">
          <div className="border-b border-stone-200 p-3"><Input type="search" placeholder={t("ab.search")} value={search} onChange={(e) => setSearch(e.target.value)} /></div>
          {list.isPending ? <div className="p-4"><Skeleton lines={5} /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} /></div> : rows.length === 0 ? (
            <p className="p-6 text-center text-sm text-stone-500">{t("ab.none")}</p>
          ) : (
            <div className="overflow-x-auto"><table className="data-table w-full text-sm">
              <thead className="hidden bg-stone-50 text-xs text-stone-500 md:table-header-group">
                <tr>
                  <th className="px-4 py-2 text-start font-medium">{t("ab.col.checkout")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("ab.col.date")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("ab.col.placed_by")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("ab.col.status")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("ab.col.reminders")}</th>
                  <th className="px-4 py-2 text-end font-medium">{t("ab.col.total")}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line">
                {rows.map((r) => (
                  <tr key={r.id} className="cursor-pointer hover:bg-stone-50" onClick={() => navigate({ to: "/store/$handle/orders/recovered/$checkoutId", params: { handle, checkoutId: r.id } })}>
                    <td className="px-4 py-2.5 font-medium" dir="ltr">#{r.token.slice(0, 8)}</td>
                    <td className="px-3 py-2.5 text-stone-600">{date(r.abandoned_at)}</td>
                    <td className="px-3 py-2.5"><div className="truncate">{r.name || r.email || r.phone}</div>{r.name && <div className="truncate text-xs text-stone-500" dir="ltr">{r.email || r.phone}</div>}</td>
                    <td className="px-3 py-2.5"><Badge tone={r.recovered ? "success" : "neutral"}>{r.recovered ? t("ab.recovered") : t("ab.not_recovered")}</Badge></td>
                    <td className="px-3 py-2.5 text-stone-600">{r.recovery_steps > 0
                      ? <span className="inline-flex items-center gap-1.5">{t("ab.reminders_sent", { n: String(r.recovery_steps) })}{r.recovery_clicked_at && <Badge tone="info">{t("ab.clicked")}</Badge>}</span>
                      : <span className="text-stone-400">{t("ab.no_reminders")}</span>}</td>
                    <td className="px-4 py-2.5 text-end font-medium">{money(Number(r.total), r.currency)}</td>
                  </tr>
                ))}
              </tbody>
            </table></div>
          )}
          {list.hasNextPage && <div className="border-t border-stone-200 p-3 text-center"><Button onClick={() => list.fetchNextPage()} loading={list.isFetchingNextPage}>{t("products.load_more")}</Button></div>}
        </div>
      </Card>
    </Page>
  );
}

export function AbandonedCheckoutDetail() {
  const { t, date, money } = useI18n();
  const { id, handle, can } = useStore();
  const toast = useToast();
  const qc = useQueryClient();
  const { checkoutId } = useParams({ strict: false }) as { checkoutId: string };
  const send = useMutation({
    mutationFn: () => api(storePath(id!, `/abandoned-checkouts/${checkoutId}/send-recovery`), { method: "POST" }),
    onSuccess: () => { toast(t("ab.reminder_sent")); void qc.invalidateQueries({ queryKey: ["store", id, "abandoned"] }); },
    onError: (e) => toast((e as Error).message, true),
  });
  const q = useQuery({ queryKey: ["store", id, "abandoned", "one", checkoutId], enabled: !!id,
    queryFn: () => api<Detail>(storePath(id!, `/abandoned-checkouts/${checkoutId}`)) });
  const back = <Link to="/store/$handle/orders/recovered" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200" aria-label={t("ab.title")}>←</Link>;
  if (q.isError) return <Page title={t("ab.title")} back={back}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!q.data) return <Page title="…" back={back}><Card><Skeleton lines={6} /></Card></Page>;
  const d = q.data;
  const cur = d.currency;
  const minor = (n: number) => money(n / (["KWD", "BHD", "OMR", "JOD"].includes(cur) ? 1000 : 100), cur);
  return (
    <Page sticky back={back} title={<span className="flex items-center gap-3"><span dir="ltr">#{d.token.slice(0, 8)}</span>
      <Badge tone={d.recovered ? "success" : "neutral"}>{d.recovered ? t("ab.recovered") : t("ab.not_recovered")}</Badge></span>}>
      <p className="-mt-3 text-sm text-stone-600">{t("ab.abandoned_on", { when: date(d.abandoned_at) })}</p>
      <div className="grid gap-5 lg:grid-cols-3">
        <div className="space-y-5 lg:col-span-2">
          <Card title={t("ab.details")}>
            <ul className="-mx-5 divide-y divide-line border-y border-stone-100">
              {d.pricing?.lines.map((l) => (
                <li key={l.key} className="flex items-center gap-3 px-5 py-3 text-sm">
                  <div className="size-10 shrink-0 overflow-hidden rounded-md bg-stone-100 ring-1 ring-stone-200">{l.image && <img src={l.image} alt="" className="size-full object-cover" />}</div>
                  <div className="min-w-0 flex-1"><div className="truncate font-medium">{l.product_title}</div>
                    {(l.variant_title || l.sku) && <div className="truncate text-xs text-stone-500">{[l.variant_title, l.sku].filter(Boolean).join(" · ")}</div>}</div>
                  <div className="text-stone-600">{minor(l.final_line_price / l.quantity)} × {l.quantity}</div>
                  <div className="w-24 text-end font-medium">{minor(l.final_line_price)}</div>
                </li>
              ))}
            </ul>
            {d.pricing && (
              <dl className="mt-4 space-y-1.5 text-sm">
                <div className="flex justify-between"><dt>{t("ab.subtotal")}</dt><dd>{minor(d.pricing.subtotal)}</dd></div>
                {d.pricing.order_discount > 0 && <div className="flex justify-between"><dt>{t("ab.discount")}</dt><dd>−{minor(d.pricing.order_discount)}</dd></div>}
                {d.pricing.shipping && <div className="flex justify-between"><dt>{t("ab.shipping")} · {d.pricing.shipping.title}</dt><dd>{minor(d.pricing.shipping_total)}</dd></div>}
                {d.pricing.tax > 0 && <div className="flex justify-between"><dt>{d.pricing.prices_include_tax ? t("ab.tax_included") : t("ab.tax")}</dt><dd>{minor(d.pricing.tax)}</dd></div>}
                <div className="flex justify-between border-t border-stone-200 pt-2 font-semibold"><dt>{t("ab.total")}</dt><dd>{money(Number(d.total), cur)}</dd></div>
              </dl>
            )}
          </Card>
          <Card title={t("ab.recover")}>
            <p className="-mt-2 mb-3 text-sm text-stone-600">{t("ab.recover_hint")}</p>
            <div className="flex gap-2">
              <Input readOnly dir="ltr" value={d.recovery_url} onFocus={(e) => e.target.select()} />
              <Button onClick={() => { void navigator.clipboard.writeText(d.recovery_url); toast(t("ab.copied")); }}><Copy className="size-4" />{t("ab.copy")}</Button>
            </div>
            <div className="mt-3 flex flex-wrap gap-2">
              {!d.recovered && d.email && can("orders.edit") && <Button variant="primary" loading={send.isPending} onClick={() => send.mutate()}><Send className="size-4" />{t("ab.send_reminder")}</Button>}
              {!d.recovered && d.phone && (
                <a className="inline-flex" target="_blank" rel="noreferrer"
                  href={`https://wa.me/${d.phone.replace(/[^0-9]/g, "")}?text=${encodeURIComponent(t("ab.whatsapp_text", { name: d.shipping_address?.first_name || "", url: d.recovery_url }))}`}>
                  <Button><MessageCircle className="size-4" />{t("ab.whatsapp")}</Button></a>
              )}
            </div>
            {d.recovery_steps > 0 && (
              <p className="mt-3 flex items-center gap-1.5 text-[13px] text-stone-600"><MailCheck className="size-4" />
                {t("ab.reminder_status", { n: String(d.recovery_steps), when: d.recovery_sent_at ? date(d.recovery_sent_at) : "" })}
                {d.recovery_clicked_at && <> · {t("ab.clicked_on", { when: date(d.recovery_clicked_at) })}</>}</p>
            )}
          </Card>
        </div>
        <div className="space-y-5">
          <Card title={t("ab.customer")}>
            <div className="space-y-1 text-sm">
              {d.name && <div className="font-medium">{d.name}</div>}
              {d.email && <div dir="ltr" className="text-stone-600">{d.email}</div>}
              {d.phone && <div dir="ltr" className="text-stone-600">{d.phone}</div>}
              {d.customer_id && <Link to="/store/$handle/customers/$customerId" params={{ handle, customerId: d.customer_id }} className="text-blue-700 hover:underline">{t("ab.view_customer")}</Link>}
              <div className="pt-2 text-xs text-stone-500">{d.marketing_email ? t("ab.subscribed") : t("ab.not_subscribed")}</div>
            </div>
          </Card>
          {d.shipping_address && (
            <Card title={t("ab.shipping_address")}>
              <p className="text-sm text-stone-600">{d.shipping_address.first_name} {d.shipping_address.last_name}<br />{d.shipping_address.address1}<br />{d.shipping_address.city} {d.shipping_address.country_code}</p>
            </Card>
          )}
          <Card title={t("ab.activity")}>
            <p className="text-sm text-stone-600">{t("ab.started", { when: date(d.created_at) })}<br />{t("ab.last_seen", { when: date(d.last_activity_at) })}</p>
          </Card>
        </div>
      </div>
    </Page>
  );
}
