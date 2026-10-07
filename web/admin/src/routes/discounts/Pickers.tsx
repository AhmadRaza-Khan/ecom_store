import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Search, X } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Ref } from "../../lib/discounts";
import { Button, Input, Modal, Skeleton } from "../../components/ui";
import { useDebounced } from "../products/ProductList";

export type PickKind = "product" | "collection" | "segment" | "customer";

type Row = Ref & { sub?: string; image?: string };

function useSearchRows(kind: PickKind, q: string, enabled: boolean) {
  const { id } = useStore();
  return useQuery({
    queryKey: ["store", id, "picker", kind, q], enabled: !!id && enabled,
    queryFn: async (): Promise<Row[]> => {
      const enc = encodeURIComponent(q);
      switch (kind) {
        case "product": {
          const r = await api<{ data: { id: string; title: string; image?: string; status: string }[] }>(storePath(id!, `/products?limit=30&q=${enc}`));
          return r.data.map((p) => ({ id: p.id, title: p.title, image: p.image, sub: p.status }));
        }
        case "collection": {
          const r = await api<{ data: { id: string; title: string; products_count?: number }[] }>(storePath(id!, `/collections?limit=30&q=${enc}`));
          return r.data.map((c) => ({ id: c.id, title: c.title }));
        }
        case "segment": {
          const r = await api<{ data: { id: string; name: string; count: number | null }[] }>(storePath(id!, "/segments"));
          return r.data.filter((s) => s.name.toLowerCase().includes(q.toLowerCase())).map((s) => ({ id: s.id, title: s.name, sub: s.count != null ? String(s.count) : "" }));
        }
        case "customer": {
          const r = await api<{ data: { id: string; display_name: string; email: string | null; phone: string | null }[] }>(storePath(id!, `/customers?limit=30&q=${enc}`));
          return r.data.map((c) => ({ id: c.id, title: c.display_name, sub: c.email ?? c.phone ?? "" }));
        }
      }
    },
  });
}

const searchKey = { product: "picker.search_products", collection: "picker.search_collections", segment: "picker.search_segments", customer: "picker.search_customers" } as const;

// ResourcePicker: Shopify's "Browse" pattern — a search field that opens a
// modal list with checkboxes, and the chosen items listed underneath.
export function ResourcePicker({ kind, value, onChange, disabled }: { kind: PickKind; value: Ref[]; onChange: (v: Ref[]) => void; disabled?: boolean }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const [q, setQ] = useState("");
  return (
    <div className="space-y-2">
      <div className="flex gap-2">
        <div className="relative flex-1">
          <Search className="pointer-events-none absolute start-2.5 top-1/2 size-4 -translate-y-1/2 text-stone-400" />
          <Input className="ps-8" placeholder={t(searchKey[kind])} value={q} disabled={disabled}
            onChange={(e) => { setQ(e.target.value); setOpen(true); }} onFocus={() => q && setOpen(true)} />
        </div>
        <Button disabled={disabled} onClick={() => setOpen(true)}>{t("picker.browse")}</Button>
      </div>
      {value.length > 0 && (
        <ul className="divide-y divide-stone-100 rounded-lg border border-stone-200">
          {value.map((r) => (
            <li key={r.id} className="flex items-center gap-2 px-3 py-2 text-sm">
              <span className="min-w-0 flex-1 truncate">{r.title || "—"}</span>
              {!disabled && <button type="button" aria-label={t("common.remove")} className="rounded p-1 text-stone-500 hover:bg-stone-100 hover:text-stone-900"
                onClick={() => onChange(value.filter((x) => x.id !== r.id))}><X className="size-4" /></button>}
            </li>
          ))}
        </ul>
      )}
      {open && <PickerModal kind={kind} initialQuery={q} value={value} onClose={() => setOpen(false)} onDone={(v) => { onChange(v); setOpen(false); setQ(""); }} />}
    </div>
  );
}

function PickerModal({ kind, initialQuery, value, onClose, onDone }: { kind: PickKind; initialQuery: string; value: Ref[]; onClose: () => void; onDone: (v: Ref[]) => void }) {
  const { t } = useI18n();
  const [q, setQ] = useState(initialQuery);
  const dq = useDebounced(q);
  const rows = useSearchRows(kind, dq, true);
  const [picked, setPicked] = useState<Map<string, Ref>>(() => new Map(value.map((r) => [r.id, r])));
  return (
    <Modal open title={t(`picker.title.${kind}` as "picker.title.product")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" onClick={() => onDone([...picked.values()])}>{t("picker.done", { n: picked.size })}</Button></>}>
      <Input type="search" autoFocus placeholder={t(searchKey[kind])} value={q} onChange={(e) => setQ(e.target.value)} />
      {rows.isPending ? <Skeleton /> : (
        <ul className="-mx-5 max-h-80 divide-y divide-stone-100 overflow-auto border-y border-stone-100">
          {rows.data?.map((r) => (
            <li key={r.id}>
              <label className="flex cursor-pointer items-center gap-3 px-5 py-2.5 text-sm hover:bg-stone-50">
                <input type="checkbox" className="accent-stone-900" checked={picked.has(r.id)} onChange={(e) => {
                  const n = new Map(picked);
                  if (e.target.checked) n.set(r.id, { id: r.id, title: r.title }); else n.delete(r.id);
                  setPicked(n);
                }} />
                {kind === "product" && <div className="size-8 shrink-0 overflow-hidden rounded-md bg-stone-100">{r.image && <img src={r.image} alt="" className="size-full object-cover" />}</div>}
                <span className="min-w-0 flex-1"><span className="block truncate">{r.title}</span>{r.sub && <span className="block truncate text-xs text-stone-500">{r.sub}</span>}</span>
              </label>
            </li>
          ))}
          {rows.data?.length === 0 && <li className="px-5 py-4 text-sm text-stone-500">{t("picker.none")}</li>}
        </ul>
      )}
    </Modal>
  );
}
