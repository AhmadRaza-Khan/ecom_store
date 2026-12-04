// An order's digital downloads (specs 13 §5): what each file bought allows,
// how often it was downloaded, and Reset for support. Hidden when the order
// has none.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { FileDown } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Button, Card, useToast } from "../../components/ui";
import type { Key } from "../../locales/en";

type Download = {
  id: string; order_line_id: string; name: string; downloads: number; max_downloads: number; expires_days: number;
  expires_at?: string; last_downloaded_at?: string; state: "available" | "unpaid" | "expired" | "used_up" | "cancelled" | "refunded";
};

const tone = { available: "success", unpaid: "warning", expired: "neutral", used_up: "neutral", cancelled: "neutral", refunded: "neutral" } as const;

export function DownloadsCard({ orderId }: { orderId: string }) {
  const { t, date } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "order", orderId, "downloads"];
  const q = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<{ data: Download[] }>(storePath(id!, `/orders/${orderId}/downloads`)).then((r) => r.data) });
  const reset = useMutation({
    mutationFn: (d: Download) => api<Download>(storePath(id!, `/orders/${orderId}/downloads/${d.id}/reset`), { method: "POST" }),
    onSuccess: () => { toast(t("dl.reset_done")); void qc.invalidateQueries({ queryKey: key }); },
    onError: (e: Error) => toast(e.message, true),
  });
  if (!q.data?.length) return null;
  return (
    <Card title={t("dl.order_title")} description={t("dl.order_hint")}>
      <ul className="-my-3 divide-y divide-line">
        {q.data.map((d) => (
          <li key={d.id} className="flex flex-wrap items-center gap-3 py-3">
            <FileDown className="size-4 shrink-0 text-ink-muted" aria-hidden />
            <div className="min-w-0 flex-1">
              <p className="truncate text-sm font-medium text-ink" dir="auto">{d.name}</p>
              <p className="text-xs text-ink-muted">
                {d.max_downloads > 0 ? t("dl.used_of", { used: d.downloads, max: d.max_downloads }) : t("dl.used", { used: d.downloads })}
                {d.expires_at && ` · ${t("dl.expires_on", { date: date(d.expires_at) })}`}
              </p>
            </div>
            <Badge tone={tone[d.state]}>{t(`dl.state.${d.state}` as Key)}</Badge>
            {can("orders.edit") && (d.state === "expired" || d.state === "used_up") && (
              <Button size="sm" loading={reset.isPending && reset.variables?.id === d.id} onClick={() => reset.mutate(d)}>{t("dl.reset")}</Button>
            )}
          </li>
        ))}
      </ul>
    </Card>
  );
}
