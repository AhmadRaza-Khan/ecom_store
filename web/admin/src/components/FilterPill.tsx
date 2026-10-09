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

// FilterPill: a filter chip next to the search field. Shows the applied
// value; opens a searchable option list; × clears it.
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
      <div className={cx("inline-flex h-9 items-center rounded-full border text-sm", value ? "border-brand/30 bg-brand-tint text-brand" : "border-line-strong bg-white text-ink-muted hover:bg-subtle hover:text-ink")}>
        <button type="button" aria-haspopup="listbox" aria-expanded={open} onClick={() => setOpen(!open)} className="inline-flex h-full items-center gap-1 px-3.5">
          {value ? <>{label}: <span className="font-medium">{current?.label ?? value}</span></> : <><span aria-hidden className="text-ink-subtle">+</span> {label}</>}
        </button>
        {value && <button type="button" aria-label={`${clearLabel} ${label}`} onClick={() => onChange("")} className="flex h-full items-center pe-3 ps-0.5 hover:opacity-70">×</button>}
      </div>
      {open && (
        <div className="anim-pop absolute start-0 z-30 mt-1.5 w-64 rounded-xl border border-line bg-white p-2 text-ink shadow-pop">
          {options.length > 8 && <Input autoFocus className="mb-2" placeholder={searchPlaceholder} value={q} onChange={(e) => setQ(e.target.value)} />}
          <ul role="listbox" className="max-h-64 overflow-auto">
            {shown.map((o) => (
              <li key={o.value}>
                <label className="flex cursor-pointer items-center gap-2 rounded-lg px-2 py-1.5 text-sm hover:bg-subtle">
                  <input type="radio" name={label} checked={value === o.value} onChange={() => { onChange(o.value); setOpen(false); }} />
                  <span className="truncate">{o.label ?? o.value}</span>
                </label>
              </li>
            ))}
            {shown.length === 0 && <li className="px-2 py-1.5 text-sm text-ink-muted">—</li>}
          </ul>
          {value && <button type="button" className="mt-1 w-full rounded-lg px-2 py-1.5 text-start text-sm text-brand hover:bg-subtle" onClick={() => { onChange(""); setOpen(false); }}>{clearLabel}</button>}
        </div>
      )}
    </div>
  );
}

// MenuButton: a button with a popover of choices (used for Sort).
// placement "top" opens upward (inside the floating bulk-action bar).
export function MenuButton({ label, children, placement = "bottom" }: { label: ReactNode; children: (close: () => void) => ReactNode; placement?: "bottom" | "top" }) {
  const { open, setOpen, ref } = usePopover();
  return (
    <div ref={ref} className="relative">
      <button type="button" aria-haspopup="menu" aria-expanded={open} onClick={() => setOpen(!open)}
        className="inline-flex h-9 items-center gap-1.5 rounded-md border border-line-strong bg-white px-3 text-sm text-ink hover:bg-subtle">{label}</button>
      {open && <div role="menu" className={cx("anim-pop absolute end-0 z-30 w-56 rounded-xl border border-line bg-white p-2 text-ink shadow-pop", placement === "top" ? "bottom-full mb-1.5" : "mt-1.5")}>{children(() => setOpen(false))}</div>}
    </div>
  );
}
