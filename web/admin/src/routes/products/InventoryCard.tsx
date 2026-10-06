import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, newKey, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Level } from "../../lib/inventory";
import { Button, Input, useToast } from "../../components/ui";

type LocLevel = Level & { location_name: string };

export function useItemLevels(itemIds: string[]) {
  const { id, can } = useStore();
  return useQuery({
    queryKey: ["store", id, "inventory", "levels", itemIds.join(",")],
    enabled: !!id && itemIds.length > 0 && can("inventory.view"),
    queryFn: () => api<{ data: Record<string, LocLevel[]> }>(storePath(id!, `/inventory/levels?item_ids=${itemIds.join(",")}`)).then((r) => r.data),
  });
}

// Per-location quantities for one variant (single-variant products).
export function StockEditor({ itemId, tracked: initialTracked, threshold }: { itemId: string; tracked: boolean; threshold?: number | null }) {
  const { t, num } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const levels = useItemLevels([itemId]);
  const [edits, setEdits] = useState<Record<string, number>>({});
  const [tracked, setTracked] = useState(initialTracked);
  useEffect(() => setTracked(initialTracked), [initialTracked]);
  const rows = levels.data?.[itemId] ?? [];
  const canAdjust = can("inventory.adjust");
  const invalidate = () => qc.invalidateQueries({ queryKey: ["store", id, "inventory"] });
  const save = useMutation({
    mutationFn: () => api(storePath(id!, "/inventory/adjust"), { headers: { "Idempotency-Key": newKey() },
      body: { changes: Object.entries(edits).map(([location_id, set]) => ({ inventory_item_id: itemId, location_id, state: "available", set })) } }),
    onSuccess: () => { setEdits({}); toast(t("inv.saved")); invalidate(); },
    onError: (e) => toast(e.message, true),
  });
  const setTracking = useMutation({
    mutationFn: (v: boolean) => api(storePath(id!, `/inventory/items/${itemId}`), { method: "PATCH", body: { tracked: v, low_stock_threshold: threshold ?? null } }),
    onSuccess: (_, v) => { setTracked(v); invalidate(); qc.invalidateQueries({ queryKey: ["store", id, "product"] }); },
    onError: (e) => toast(e.message, true),
  });
  if (!can("inventory.view")) return null;
  return (
    <div className="mt-3 space-y-2">
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" checked={tracked} disabled={!canAdjust} onChange={(e) => setTracking.mutate(e.target.checked)} />{t("inv.track")}
      </label>
      {tracked && (
        <>
          <div className="text-sm font-medium">{t("inv.per_location")}</div>
          <ul className="divide-y divide-stone-100 rounded-lg ring-1 ring-stone-200">
            {rows.map((l) => (
              <li key={l.location_id} className="flex items-center justify-between gap-3 px-3 py-2 text-sm">
                <span>{l.location_name}</span>
                <span className="flex items-center gap-2">
                  {l.committed > 0 && <span className="text-xs text-stone-500">{t("inv.col.committed")}: {num(l.committed)}</span>}
                  {canAdjust ? <Input type="number" min={0} dir="ltr" className="w-24 text-end" aria-label={`${t("inv.col.available")} ${l.location_name}`}
                    value={edits[l.location_id] ?? l.available} onChange={(e) => {
                      const v = Math.max(0, Math.trunc(Number(e.target.value) || 0));
                      const next = { ...edits };
                      if (v === l.available) delete next[l.location_id]; else next[l.location_id] = v;
                      setEdits(next);
                    }} /> : <span className="font-medium">{num(l.available)}</span>}
                </span>
              </li>
            ))}
          </ul>
          {Object.keys(edits).length > 0 && (
            <div className="flex justify-end gap-2">
              <Button variant="plain" onClick={() => setEdits({})}>{t("common.discard")}</Button>
              <Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>
            </div>
          )}
        </>
      )}
    </div>
  );
}
