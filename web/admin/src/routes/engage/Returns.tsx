// Orders › Returns (store feature "returns_requests"): requests customers
// made from their order page, newest first.
import { useState } from "react";
import { Link } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { Undo2 } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Card, EmptyState, ErrorState, Page, SegmentedViews, Skeleton } from "../../components/ui";
import { FeatureOffBanner } from "../online-store/Features";
import { ReturnModal, returnTone, useReasonLabel, type ReturnRequest } from "../orders/OrderFeatures";
import type { Key } from "../../locales/en";

type Status = "" | "requested" | "approved" | "received" | "closed" | "declined";

export function ReturnsPage() {
  const { t, date } = useI18n();
  const { id, handle } = useStore();
  const [status, setStatus] = useState<Status>("requested");
  const [open, setOpen] = useState<ReturnRequest | null>(null);
  const reason = useReasonLabel();
  const q = useQuery({ queryKey: ["store", id, "returns", "list", status], enabled: !!id,
    queryFn: () => api<{ data: ReturnRequest[] }>(storePath(id!, `/returns?status=${status}`)).then((r) => r.data) });
  return (
    <Page title={t("ret.title")} description={t("ret.description")}>
      <FeatureOffBanner feature="returns_requests" />
      <SegmentedViews<Status> value={status} onChange={setStatus} label={t("ret.title")} items={[
        { value: "requested", label: t("ret.status.requested") }, { value: "approved", label: t("ret.status.approved") },
        { value: "received", label: t("ret.status.received") }, { value: "closed", label: t("ret.status.closed") },
        { value: "declined", label: t("ret.status.declined") }, { value: "", label: t("rev.all") },
      ]} />
      {q.isError ? <ErrorState error={q.error} retry={() => q.refetch()} /> : !q.data ? <Card><Skeleton lines={5} /></Card> : q.data.length === 0 ? (
        <Card><EmptyState icon={<Undo2 className="size-5" />} title={t("ret.empty")} body={t("ret.empty_body")} /></Card>
      ) : (
        <Card className="overflow-hidden">
          <div className="-m-5 overflow-x-auto">
            <table className="data-table w-full text-sm">
              <thead className="hidden bg-subtle text-xs text-ink-muted md:table-header-group">
                <tr><th className="px-4 py-2 text-start font-medium">{t("ret.col.return")}</th><th className="px-3 py-2 text-start font-medium">{t("ret.col.order")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("ret.col.items")}</th><th className="px-3 py-2 text-start font-medium">{t("ret.col.status")}</th>
                  <th className="px-4 py-2 text-end font-medium">{t("ret.col.date")}</th></tr>
              </thead>
              <tbody className="divide-y divide-line">
                {q.data.map((r) => (
                  <tr key={r.id} className="cursor-pointer hover:bg-subtle" onClick={() => setOpen(r)}>
                    <td className="px-4 py-2.5 font-medium" dir="ltr">{r.name}</td>
                    <td className="px-3 py-2.5"><Link to="/store/$handle/orders/$orderId" params={{ handle, orderId: r.order_id }} onClick={(e) => e.stopPropagation()}
                      className="text-brand hover:underline" dir="ltr">{r.order_name}</Link><div className="text-xs text-ink-muted">{r.customer_name}</div></td>
                    <td className="px-3 py-2.5 text-[13px]">{r.lines.map((l) => `${l.title} × ${l.quantity} (${reason(l.reason)})`).join(", ")}</td>
                    <td className="px-3 py-2.5"><Badge tone={returnTone(r.status)}>{t(`ret.status.${r.status}` as Key)}</Badge>{r.kind === "exchange" && <span className="ms-1.5 text-xs text-ink-muted">{t("ret.kind.exchange")}</span>}</td>
                    <td className="px-4 py-2.5 text-end text-ink-muted">{date(r.created_at, { dateStyle: "medium" })}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      )}
      {open && <ReturnModal r={open} onClose={() => setOpen(null)} />}
    </Page>
  );
}
