import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { variantLabel, type InvRow } from "../../lib/inventory";
import { Button, Input, Modal } from "../../components/ui";
import { useDebounced } from "../products/ProductList";

// ItemPicker chooses variants (inventory items) for transfers and purchase orders.
export function ItemPicker({ exclude, onClose, onPick, locationId, includeUntracked }: {
  exclude: Set<string>; onClose: () => void; onPick: (rows: InvRow[]) => void; locationId?: string; includeUntracked?: boolean;
}) {
  const { t } = useI18n();
  const { id } = useStore();
  const [q, setQ] = useState("");
  const dq = useDebounced(q);
  const [picked, setPicked] = useState<Map<string, InvRow>>(new Map());
  const list = useQuery({
    queryKey: ["store", id, "inventory", "picker", dq, locationId], enabled: !!id,
    queryFn: () => api<{ data: InvRow[] }>(storePath(id!, `/inventory?limit=100&q=${encodeURIComponent(dq)}${locationId ? `&location_id=${locationId}` : ""}`)),
  });
  const rows = (list.data?.data ?? []).filter((r) => (includeUntracked || r.tracked) && !exclude.has(r.inventory_item_id));
  return (
    <Modal open title={t("picker.title")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" disabled={picked.size === 0} onClick={() => onPick([...picked.values()])}>{t("picker.add", { n: picked.size })}</Button></>}>
      <Input type="search" autoFocus placeholder={t("inv.search")} value={q} onChange={(e) => setQ(e.target.value)} />
      <ul className="max-h-80 divide-y divide-stone-100 overflow-auto">
        {rows.map((r) => (
          <li key={r.inventory_item_id}>
            <label className="flex items-center gap-3 py-2 text-sm">
              <input type="checkbox" checked={picked.has(r.inventory_item_id)} onChange={(e) => {
                const n = new Map(picked);
                if (e.target.checked) n.set(r.inventory_item_id, r); else n.delete(r.inventory_item_id);
                setPicked(n);
              }} />
              <div className="size-8 shrink-0 overflow-hidden rounded bg-stone-100">{r.image && <img src={r.image} alt="" className="size-full object-cover" />}</div>
              <div className="min-w-0 flex-1">
                <div className="truncate">{variantLabel(r.product_title, r.variant_title)}</div>
                {r.sku && <div className="text-xs text-stone-500" dir="ltr">{r.sku}</div>}
              </div>
              {locationId && <span className="text-xs text-stone-500">{t("inv.total_available", { n: r.available })}</span>}
            </label>
          </li>
        ))}
      </ul>
    </Modal>
  );
}
