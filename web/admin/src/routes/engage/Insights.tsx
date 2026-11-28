// What customers want: most-wished products (store feature "wishlist") and
// sold-out variants customers wait for (store feature "back_in_stock").
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { BellRing, Download, Heart } from "lucide-react";
import { api, download, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Button, Card, confirmDialog, EmptyState, ErrorState, Page, Skeleton, useToast } from "../../components/ui";
import { FeatureOffBanner } from "../online-store/Features";

type Wished = { product_id: string; title: string; handle: string; saves: number; available: number; last_saved: string };
type Demand = { product_id: string; variant_id: string; title: string; variant: string; waiting: number; notified: number; clicked: number; converted: number; available: number; latest: string };

const back = (handle: string, label: string) => (
  <Link to="/store/$handle/storefront/features" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-muted" aria-label={label}>←</Link>
);

export function WishlistInsightsPage() {
  const { t, date, num } = useI18n();
  const { id, handle } = useStore();
  const q = useQuery({ queryKey: ["store", id, "wishlist-insights"], enabled: !!id,
    queryFn: () => api<{ data: Wished[]; customers: number }>(storePath(id!, "/features/wishlist/insights")) });
  return (
    <Page title={t("ins.wish_title")} description={q.data ? t("ins.wish_description", { n: num(q.data.customers) }) : undefined} back={back(handle, t("feat.title"))}>
      <FeatureOffBanner feature="wishlist" />
      {q.isError ? <ErrorState error={q.error} retry={() => q.refetch()} /> : !q.data ? <Card><Skeleton lines={5} /></Card> : q.data.data.length === 0 ? (
        <Card><EmptyState icon={<Heart className="size-5" />} title={t("ins.wish_empty")} body={t("ins.wish_empty_body")} /></Card>
      ) : (
        <Card className="overflow-hidden"><div className="-m-5 overflow-x-auto"><table className="data-table w-full text-sm">
          <thead className="bg-subtle text-xs text-ink-muted"><tr>
            <th className="px-4 py-2 text-start font-medium">{t("ins.product")}</th><th className="px-3 py-2 text-end font-medium">{t("ins.saves")}</th>
            <th className="px-3 py-2 text-end font-medium">{t("ins.in_stock")}</th><th className="px-4 py-2 text-end font-medium">{t("ins.last_saved")}</th></tr></thead>
          <tbody className="divide-y divide-line">
            {q.data.data.map((w) => (
              <tr key={w.product_id}>
                <td className="px-4 py-2.5"><Link to="/store/$handle/products/$productId" params={{ handle, productId: w.product_id }} className="font-medium hover:underline">{w.title}</Link></td>
                <td className="px-3 py-2.5 text-end font-medium">{num(w.saves)}</td>
                <td className="px-3 py-2.5 text-end">{w.available > 0 ? num(w.available) : <Badge tone="warning">{t("ins.sold_out")}</Badge>}</td>
                <td className="px-4 py-2.5 text-end text-ink-muted">{date(w.last_saved, { dateStyle: "medium" })}</td>
              </tr>
            ))}
          </tbody>
        </table></div></Card>
      )}
    </Page>
  );
}

export function StockInsightsPage() {
  const { t, date, num } = useI18n();
  const { id, handle, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const q = useQuery({ queryKey: ["store", id, "stock-insights"], enabled: !!id,
    queryFn: () => api<{ data: Demand[] }>(storePath(id!, "/features/back_in_stock/insights")).then((r) => r.data) });
  const send = useMutation({
    mutationFn: (variant: string) => api<{ notified: number }>(storePath(id!, `/features/back_in_stock/variants/${variant}/send`), { body: {} }),
    onSuccess: (r) => { toast(t("ins.sent", { n: num(r.notified) })); void qc.invalidateQueries({ queryKey: ["store", id, "stock-insights"] }); },
    onError: (e) => toast((e as Error).message, true),
  });
  const actions = can("customers.view_pii") && (
    <Button onClick={() => void download(storePath(id!, "/features/back_in_stock/export"), "back-in-stock.csv").catch((e) => toast((e as Error).message, true))}>
      <Download className="size-4" />{t("ins.export")}
    </Button>
  );
  return (
    <Page title={t("ins.stock_title")} description={t("ins.stock_description")} back={back(handle, t("feat.title"))} actions={actions}>
      <FeatureOffBanner feature="back_in_stock" />
      {q.isError ? <ErrorState error={q.error} retry={() => q.refetch()} /> : !q.data ? <Card><Skeleton lines={5} /></Card> : q.data.length === 0 ? (
        <Card><EmptyState icon={<BellRing className="size-5" />} title={t("ins.stock_empty")} body={t("ins.stock_empty_body")} /></Card>
      ) : (
        <Card className="overflow-hidden"><div className="-m-5 overflow-x-auto"><table className="data-table w-full min-w-[720px] text-sm">
          <thead className="bg-subtle text-xs text-ink-muted"><tr>
            <th className="px-4 py-2 text-start font-medium">{t("ins.product")}</th><th className="px-3 py-2 text-end font-medium">{t("ins.waiting")}</th>
            <th className="px-3 py-2 text-end font-medium">{t("ins.notified")}</th><th className="px-3 py-2 text-end font-medium">{t("ins.clicked")}</th>
            <th className="px-3 py-2 text-end font-medium">{t("ins.converted")}</th><th className="px-3 py-2 text-end font-medium">{t("ins.in_stock")}</th>
            <th className="px-3 py-2 text-end font-medium">{t("ins.latest")}</th><th className="px-4 py-2"><span className="sr-only">{t("ins.send_now")}</span></th></tr></thead>
          <tbody className="divide-y divide-line">
            {q.data.map((d) => (
              <tr key={d.variant_id}>
                <td className="px-4 py-2.5"><Link to="/store/$handle/products/$productId" params={{ handle, productId: d.product_id }} className="font-medium hover:underline">{d.title}</Link>
                  {d.variant && d.variant !== "Default Title" && <div className="text-xs text-ink-muted">{d.variant}</div>}</td>
                <td className="px-3 py-2.5 text-end font-medium">{num(d.waiting)}</td>
                <td className="px-3 py-2.5 text-end text-ink-muted">{num(d.notified)}</td>
                <td className="px-3 py-2.5 text-end text-ink-muted">{num(d.clicked)}</td>
                <td className="px-3 py-2.5 text-end text-ink-muted">{num(d.converted)}</td>
                <td className="px-3 py-2.5 text-end">{d.available > 0 ? num(d.available) : <Badge tone="warning">{t("ins.sold_out")}</Badge>}</td>
                <td className="px-3 py-2.5 text-end text-ink-muted">{date(d.latest, { dateStyle: "medium" })}</td>
                <td className="px-4 py-2.5 text-end">{can("products.edit") && d.waiting > 0 && (
                  <Button size="sm" loading={send.isPending && send.variables === d.variant_id} onClick={async () => {
                    const product = d.variant && d.variant !== "Default Title" ? `${d.title} (${d.variant})` : d.title;
                    if (await confirmDialog({ title: t("ins.send_now_title"), body: t("ins.send_now_body", { n: num(d.waiting), product }), confirmLabel: t("ins.send_now") }))
                      send.mutate(d.variant_id);
                  }}>{t("ins.send_now")}</Button>
                )}</td>
              </tr>
            ))}
          </tbody>
        </table></div></Card>
      )}
      <p className="mt-3 text-xs text-ink-muted">{t("ins.stock_report")}</p>
    </Page>
  );
}
