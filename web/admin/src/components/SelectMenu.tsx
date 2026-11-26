// SelectMenu: a dropdown in the admin's style, for choices that deserve more
// than a native <select> — an icon on the button, a hint under each option
// (a location's stock, a badge), a check on the chosen one. Keyboard: ↑ ↓
// Home End move, Enter or Space choose, Esc closes; typing jumps to an option.
import { Check, ChevronDown, type LucideIcon } from "lucide-react";
import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { cx } from "./ui";

export type SelectOption = { value: string; label: string; hint?: ReactNode; badge?: ReactNode; icon?: LucideIcon };

export function SelectMenu({ value, options, onChange, icon: Icon, label, className, align = "start" }: {
  value: string; options: SelectOption[]; onChange: (v: string) => void;
  /** Shown on the button before the chosen option. */
  icon?: LucideIcon;
  /** The accessible name (what is being chosen). */
  label: string;
  className?: string; align?: "start" | "end";
}) {
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(0);
  const root = useRef<HTMLDivElement>(null);
  const list = useRef<HTMLUListElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const id = useId();
  const current = options.find((o) => o.value === value) ?? options[0];

  useEffect(() => {
    if (!open) return;
    setActive(Math.max(0, options.findIndex((o) => o.value === value)));
    const onDown = (e: MouseEvent) => !root.current?.contains(e.target as Node) && setOpen(false);
    document.addEventListener("mousedown", onDown);
    requestAnimationFrame(() => list.current?.focus());
    return () => document.removeEventListener("mousedown", onDown);
  }, [open]); // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    if (open) list.current?.querySelector<HTMLElement>(`[data-i="${active}"]`)?.scrollIntoView({ block: "nearest" });
  }, [open, active]);

  const choose = (i: number) => {
    const o = options[i];
    if (o) onChange(o.value);
    setOpen(false);
    button.current?.focus();
  };

  const onKey = (e: React.KeyboardEvent) => {
    const last = options.length - 1;
    const move: Record<string, number> = { ArrowDown: Math.min(last, active + 1), ArrowUp: Math.max(0, active - 1), Home: 0, End: last };
    if (e.key in move) { e.preventDefault(); setActive(move[e.key]); }
    else if (e.key === "Enter" || e.key === " ") { e.preventDefault(); choose(active); }
    else if (e.key === "Escape" || e.key === "Tab") { setOpen(false); if (e.key === "Escape") button.current?.focus(); }
    else if (e.key.length === 1) {
      const k = e.key.toLowerCase();
      const i = options.findIndex((o, j) => j > active && o.label.toLowerCase().startsWith(k));
      const j = i >= 0 ? i : options.findIndex((o) => o.label.toLowerCase().startsWith(k));
      if (j >= 0) setActive(j);
    }
  };

  const CurrentIcon = current?.icon ?? Icon;
  return (
    <div ref={root} className={cx("relative", className)}>
      <button ref={button} type="button" aria-haspopup="listbox" aria-expanded={open} aria-label={`${label}: ${current?.label ?? ""}`}
        onClick={() => setOpen(!open)}
        onKeyDown={(e) => { if (e.key === "ArrowDown" || e.key === "ArrowUp") { e.preventDefault(); setOpen(true); } }}
        className={cx("flex h-[38px] w-full items-center gap-2 rounded-md border bg-white ps-3 pe-2.5 text-sm text-ink transition-colors",
          open ? "border-brand ring-2 ring-brand/40" : "border-line-strong hover:border-ink-subtle",
          "focus:border-brand focus:outline-none focus:ring-2 focus:ring-brand/40")}>
        {CurrentIcon && <CurrentIcon className="size-4 shrink-0 text-ink-muted" aria-hidden />}
        <span className="min-w-0 flex-1 truncate text-start font-medium">{current?.label}</span>
        <ChevronDown className={cx("size-4 shrink-0 text-ink-subtle transition-transform", open && "rotate-180")} aria-hidden />
      </button>
      {open && (
        <ul ref={list} role="listbox" id={id} tabIndex={-1} aria-label={label} aria-activedescendant={`${id}-${active}`} onKeyDown={onKey}
          className={cx("anim-pop absolute z-30 mt-1.5 max-h-80 min-w-full w-max max-w-[min(22rem,90vw)] overflow-auto rounded-xl border border-line bg-white p-1.5 shadow-pop focus:outline-none",
            align === "end" ? "end-0" : "start-0")}>
          {options.map((o, i) => {
            const selected = o.value === current?.value;
            const OIcon = o.icon ?? Icon;
            return (
              <li key={o.value} id={`${id}-${i}`} data-i={i} role="option" aria-selected={selected}
                onMouseEnter={() => setActive(i)} onClick={() => choose(i)}
                className={cx("flex cursor-pointer items-start gap-2.5 rounded-lg px-2.5 py-2 text-sm", i === active ? "bg-muted" : "", selected && "text-brand")}>
                {OIcon && <OIcon className={cx("mt-0.5 size-4 shrink-0", selected ? "text-brand" : "text-ink-subtle")} aria-hidden />}
                <span className="min-w-0 flex-1">
                  <span className="flex items-center gap-2">
                    <span className={cx("truncate", selected ? "font-semibold" : "font-medium text-ink")}>{o.label}</span>
                    {o.badge}
                  </span>
                  {o.hint && <span className="mt-0.5 block text-xs text-ink-muted">{o.hint}</span>}
                </span>
                <Check className={cx("mt-0.5 size-4 shrink-0", selected ? "text-brand" : "invisible")} aria-hidden />
              </li>
            );
          })}
        </ul>
      )}
    </div>
  );
}
