import { useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { ArrowRight } from "lucide-react";
import { api, isAuthPrompt, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Customer } from "../../lib/customers";
import { Banner, Button, cx, Modal, Skeleton } from "../../components/ui";
import { Avatar } from "./CustomerList";
import type { Key } from "../../locales/en";

type Conflict = { field: string; target: unknown; source: unknown };
type Preview = { target: Customer; source: Customer; conflicts: Conflict[]; metafields: Conflict[] };

const show = (v: unknown) => (v == null || v === "" ? "—" : typeof v === "boolean" ? (v ? "✓" : "✗") : typeof v === "string" ? v : JSON.stringify(v));

// MergeDialog merges sourceId into targetId: the target stays, the source's
// orders, addresses, tags, notes and history move into it.
export function MergeDialog({ targetId, sourceId, onClose, onMerged }: { targetId: string; sourceId: string; onClose: () => void; onMerged: (c: Customer) => void }) {
  const { t, money } = useI18n();
  const { id } = useStore();
  const [ids, setIds] = useState({ target: targetId, source: sourceId });
  const [keep, setKeep] = useState<Record<string, "target" | "source">>({});
  const preview = useQuery({
    queryKey: ["store", id, "merge-preview", ids.target, ids.source], enabled: !!id,
    queryFn: () => api<Preview>(storePath(id!, `/customers/${ids.target}/merge-preview?source_id=${ids.source}`)),
  });
  const merge = useMutation({
    mutationFn: () => api<Customer>(storePath(id!, `/customers/${ids.target}/merge`), { body: { source_id: ids.source, keep } }),
    onSuccess: onMerged,
  });
  const p = preview.data;
  const card = (c: Customer, role: "target" | "source") => (
    <div className={cx("flex-1 rounded-lg border p-3 text-sm", role === "target" ? "border-stone-900" : "border-stone-200")}>
      <div className="mb-2 text-xs font-medium uppercase tracking-wide text-stone-500">{t(`merge.${role}` as Key)}</div>
      <div className="flex items-center gap-2"><Avatar c={c} /><div className="min-w-0"><div className="truncate font-medium">{c.display_name}</div>
        <div className="truncate text-xs text-stone-500" dir="ltr">{c.email ?? c.phone}</div></div></div>
      <div className="mt-2 text-xs text-stone-500">{t("merge.stats", { orders: c.orders_count, spent: money(Number(c.amount_spent), c.currency) })}</div>
    </div>
  );
  const choice = (key: string, c: Conflict) => (
    <div key={key} className="grid grid-cols-[8rem_1fr] items-start gap-2 py-2 text-sm">
      <div className="pt-1.5 font-medium">{key.startsWith("metafield:") ? key.slice(10) : t(`merge.field.${c.field}` as Key)}</div>
      <div className="grid gap-1.5 sm:grid-cols-2">
        {(["target", "source"] as const).map((side) => (
          <label key={side} className={cx("flex cursor-pointer items-start gap-2 rounded-md border px-2 py-1.5",
            (keep[key] ?? "target") === side ? "border-stone-900 bg-stone-50" : "border-stone-200 hover:border-stone-300")}>
            <input type="radio" className="mt-1 accent-stone-900" name={key} checked={(keep[key] ?? "target") === side} onChange={() => setKeep({ ...keep, [key]: side })} />
            <span className="min-w-0 break-words" dir="auto">{show(c[side])}</span>
          </label>
        ))}
      </div>
    </div>
  );

  return (
    <Modal open title={t("merge.title")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="critical" disabled={!p} loading={merge.isPending} onClick={() => merge.mutate()}>{t("merge.confirm")}</Button></>}>
      {preview.isPending ? <Skeleton lines={5} /> : preview.isError ? <Banner tone="critical">{preview.error.message}</Banner> : p && (
        <div className="space-y-4">
          <div className="flex items-stretch gap-2">
            {card(p.source, "source")}
            <ArrowRight className="size-4 shrink-0 self-center text-stone-400 rtl:-scale-x-100" />
            {card(p.target, "target")}
          </div>
          <button type="button" className="text-sm text-blue-600 hover:underline" onClick={() => { setIds({ target: ids.source, source: ids.target }); setKeep({}); }}>
            {t("merge.swap")}
          </button>
          {p.conflicts.length + p.metafields.length > 0 && (
            <div>
              <h3 className="text-sm font-medium">{t("merge.choose")}</h3>
              <div className="divide-y divide-stone-100">
                {p.conflicts.map((c) => choice(c.field, c))}
                {p.metafields.map((c) => choice(`metafield:${c.field}`, c))}
              </div>
            </div>
          )}
          <ul className="list-disc space-y-1 ps-5 text-sm text-stone-600">
            <li>{t("merge.moves")}</li>
            <li>{t("merge.notes")}</li>
            <li>{t("merge.consent")}</li>
          </ul>
          <Banner tone="warning">{t("merge.irreversible", { name: p.source.display_name })}</Banner>
          {merge.error && !isAuthPrompt(merge.error) && <Banner tone="critical">{merge.error.message}</Banner>}
        </div>
      )}
    </Modal>
  );
}
