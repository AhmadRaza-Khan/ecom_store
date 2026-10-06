import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Category } from "../../lib/catalog";
import { Input } from "../../components/ui";
import { useDebounced } from "./ProductList";

export function CategoryPicker({ value, onChange }: { value: string | null; onChange: (id: string | null) => void }) {
  const { t, locale } = useI18n();
  const { id } = useStore();
  const [q, setQ] = useState("");
  const [open, setOpen] = useState(false);
  const dq = useDebounced(q);
  const current = useQuery({
    queryKey: ["taxonomy", value, locale], enabled: !!id && !!value,
    queryFn: () => api<Category>(storePath(id!, `/taxonomy/${encodeURIComponent(value!)}?locale=${locale}`)), staleTime: Infinity,
  });
  const results = useQuery({
    queryKey: ["taxonomy-search", dq, locale], enabled: !!id && open && dq.length >= 2,
    queryFn: () => api<{ data: Category[] }>(storePath(id!, `/taxonomy?locale=${locale}&q=${encodeURIComponent(dq)}`)), staleTime: 60_000,
  });
  return (
    <div className="relative space-y-1">
      {value && current.data && (
        <div className="flex items-start justify-between gap-2 rounded-lg bg-stone-50 px-2 py-1.5 text-xs">
          <span>{current.data.full_name}</span>
          <button type="button" aria-label="clear" onClick={() => onChange(null)} className="text-stone-500">×</button>
        </div>
      )}
      <Input value={q} placeholder={t("product.category_search")} onFocus={() => setOpen(true)} onBlur={() => setTimeout(() => setOpen(false), 150)}
        onChange={(e) => { setQ(e.target.value); setOpen(true); }} />
      {open && (results.data?.data.length ?? 0) > 0 && (
        <ul className="absolute z-20 max-h-64 w-full overflow-auto rounded-lg bg-white text-sm shadow-lg ring-1 ring-stone-200">
          {results.data!.data.map((c) => (
            <li key={c.id}>
              <button type="button" className="block w-full px-3 py-2 text-start hover:bg-stone-50" onMouseDown={(e) => e.preventDefault()}
                onClick={() => { onChange(c.id); setQ(""); setOpen(false); }}>
                <div className="font-medium">{c.name}</div>
                <div className="text-xs text-stone-500">{c.full_name}</div>
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
