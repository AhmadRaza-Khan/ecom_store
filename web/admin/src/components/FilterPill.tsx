import { useEffect, useRef, useState, type ReactNode } from "react";
import { cx, Input } from "./ui";

function usePopover() {
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => !ref.current?.contains(e.target as Node) && setOpen(false);
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && setOpen(false);
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => { document.removeEventListener("mousedown", onDown); document.removeEventListener("keydown", onKey); };
  }, [open]);
  return { open, setOpen, ref };
}

// FilterPill: a Shopify-style filter button under the search bar. Shows the
// applied value; opens a searchable option list; × clears it.
export function FilterPill({ label, value, options, onChange, searchPlaceholder, clearLabel }: {
  label: string; value: string; options: { value: string; label?: string }[]; onChange: (v: string) => void;
  searchPlaceholder: string; clearLabel: string;
}) {
  const { open, setOpen, ref } = usePopover();
  const [q, setQ] = useState("");
  const shown = options.filter((o) => (o.label ?? o.value).toLowerCase().includes(q.toLowerCase()));
  const current = options.find((o) => o.value === value);
  return (
    <div ref={ref} className="relative">
      <div className={cx("inline-flex items-center rounded-full border text-sm", value ? "border-stone-800 bg-stone-800 text-white" : "border-dashed border-stone-400 text-stone-700 hover:bg-stone-50")}>
        <button type="button" aria-haspopup="listbox" aria-expanded={open} onClick={() => setOpen(!open)} className="px-3 py-1">
          {value ? <>{label}: <span className="font-medium">{current?.label ?? value}</span></> : <>{label} ▾</>}
        </button>
        {value && <button type="button" aria-label={`${clearLabel} ${label}`} onClick={() => onChange("")} className="pe-2.5 ps-0.5 hover:opacity-70">×</button>}
      </div>
      {open && (
        <div className="absolute start-0 z-30 mt-1 w-64 rounded-xl bg-white p-2 text-stone-800 shadow-lg ring-1 ring-stone-200">
          {options.length > 8 && <Input autoFocus className="mb-2" placeholder={searchPlaceholder} value={q} onChange={(e) => setQ(e.target.value)} />}
          <ul role="listbox" className="max-h-64 overflow-auto">
            {shown.map((o) => (
              <li key={o.value}>
                <label className="flex cursor-pointer items-center gap-2 rounded-lg px-2 py-1.5 text-sm hover:bg-stone-50">
                  <input type="radio" name={label} checked={value === o.value} onChange={() => { onChange(o.value); setOpen(false); }} />
                  <span className="truncate">{o.label ?? o.value}</span>
                </label>
              </li>
            ))}
            {shown.length === 0 && <li className="px-2 py-1.5 text-sm text-stone-500">—</li>}
          </ul>
          {value && <button type="button" className="mt-1 w-full rounded-lg px-2 py-1.5 text-start text-sm text-blue-700 hover:bg-stone-50" onClick={() => { onChange(""); setOpen(false); }}>{clearLabel}</button>}
        </div>
      )}
    </div>
  );
}

// MenuButton: a button with a popover of choices (used for Sort).
export function MenuButton({ label, children }: { label: ReactNode; children: (close: () => void) => ReactNode }) {
  const { open, setOpen, ref } = usePopover();
  return (
    <div ref={ref} className="relative">
      <button type="button" aria-haspopup="menu" aria-expanded={open} onClick={() => setOpen(!open)}
        className="inline-flex h-full items-center gap-1 rounded-lg border border-stone-300 bg-white px-3 py-1.5 text-sm shadow-xs hover:bg-stone-50">{label}</button>
      {open && <div role="menu" className="absolute end-0 z-30 mt-1 w-56 rounded-xl bg-white p-2 text-stone-800 shadow-lg ring-1 ring-stone-200">{children(() => setOpen(false))}</div>}
    </div>
  );
}
