import { useEffect, useMemo, useRef, useState } from "react";
import { useNavigate } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { Inbox, Search, Tag, User } from "lucide-react";
import { api, storePath } from "../lib/api";
import { useI18n } from "../lib/i18n";
import { useStore } from "../lib/store";
import { useDebounced } from "../routes/products/ProductList";
import { cx, Spinner } from "./ui";
import type { Key } from "../locales/en";

type Hit = { type: "product" | "order" | "customer"; id: string; title: string; subtitle: string };
const order: Hit["type"][] = ["product", "order", "customer"];
const icons = { product: Tag, order: Inbox, customer: User };

// Cmd+K / Ctrl+K: search products, orders and customers (specs 25 §6).
export function CommandPalette() {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setOpen((o) => !o);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);
  const mac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)} aria-label={t("palette.open")}
        className="flex h-8 min-w-0 items-center gap-2 rounded-md border border-stone-200 bg-stone-50 px-2.5 text-sm text-stone-500 hover:border-stone-300 hover:text-stone-700 sm:w-72">
        <Search className="size-4 shrink-0" aria-hidden />
        <span className="hidden flex-1 truncate text-start sm:inline">{t("palette.open")}</span>
        <kbd className="hidden rounded border border-stone-200 bg-white px-1.5 font-sans text-[11px] text-stone-500 sm:inline">{mac ? "⌘K" : "Ctrl K"}</kbd>
      </button>
      {open && <Palette onClose={() => setOpen(false)} />}
    </>
  );
}

function Palette({ onClose }: { onClose: () => void }) {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const navigate = useNavigate();
  const input = useRef<HTMLInputElement>(null);
  const [q, setQ] = useState("");
  const [active, setActive] = useState(0);
  const dq = useDebounced(q.trim(), 150);
  useEffect(() => { input.current?.focus(); }, []);
  const res = useQuery({
    queryKey: ["store", id, "palette", dq], enabled: !!id && dq !== "", staleTime: 10_000,
    queryFn: () => api<{ results: Partial<Record<Hit["type"], Hit[]>> }>(storePath(id!, `/search?q=${encodeURIComponent(dq)}`)),
  });
  const hits = useMemo(() => order.flatMap((k) => res.data?.results[k] ?? []), [res.data]);
  useEffect(() => setActive(0), [dq]);
  const go = (h: Hit) => {
    onClose();
    const to = h.type === "product" ? "/store/$handle/products/$productId" : h.type === "order" ? "/store/$handle/orders/$orderId" : "/store/$handle/customers/$customerId";
    const params = h.type === "product" ? { handle, productId: h.id } : h.type === "order" ? { handle, orderId: h.id } : { handle, customerId: h.id };
    navigate({ to, params } as never);
  };
  const onKey = (e: React.KeyboardEvent) => {
    if (e.key === "Escape") onClose();
    if (e.key === "ArrowDown") { e.preventDefault(); setActive((a) => Math.min(a + 1, hits.length - 1)); }
    if (e.key === "ArrowUp") { e.preventDefault(); setActive((a) => Math.max(a - 1, 0)); }
    if (e.key === "Enter" && hits[active]) { e.preventDefault(); go(hits[active]); }
  };
  let i = -1;
  return (
    <div className="fixed inset-0 z-50 flex items-start justify-center bg-white/60 p-4 pt-[12vh] backdrop-blur-[2px]" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div role="dialog" aria-modal aria-label={t("palette.open")} className="w-full max-w-xl overflow-hidden rounded-xl bg-white shadow-[var(--shadow-pop)] ring-1 ring-stone-200" onKeyDown={onKey}>
        <div className="flex items-center gap-2 border-b border-stone-200 px-3">
          <Search className="size-4 shrink-0 text-stone-500" aria-hidden />
          <input ref={input} value={q} onChange={(e) => setQ(e.target.value)} placeholder={t("palette.placeholder")} dir="auto"
            role="combobox" aria-expanded={hits.length > 0} aria-controls="palette-results" aria-activedescendant={hits[active] ? `palette-${active}` : undefined}
            className="h-12 w-full bg-transparent text-sm outline-none placeholder:text-stone-400" />
          {res.isFetching && <Spinner className="size-4 text-stone-400" />}
          <kbd className="rounded border border-stone-200 px-1.5 text-[11px] text-stone-500">Esc</kbd>
        </div>
        <div id="palette-results" role="listbox" className="max-h-[60vh] overflow-y-auto p-1.5">
          {dq === "" && <p className="px-2.5 py-6 text-center text-sm text-stone-500">{t("palette.hint")}</p>}
          {res.isError && <p className="px-2.5 py-6 text-center text-sm text-stone-500">{t("palette.unavailable")}</p>}
          {dq !== "" && res.isSuccess && hits.length === 0 && <p className="px-2.5 py-6 text-center text-sm text-stone-500">{t("palette.empty", { q: dq })}</p>}
          {order.map((k) => {
            const list = res.data?.results[k] ?? [];
            if (list.length === 0) return null;
            const Icon = icons[k];
            return (
              <div key={k} className="pb-1">
                <p className="px-2.5 pb-1 pt-2 text-xs font-medium text-stone-500">{t(`palette.group.${k}` as Key)}</p>
                {list.map((h) => {
                  i += 1;
                  const idx = i;
                  return (
                    <button key={h.id} id={`palette-${idx}`} type="button" role="option" aria-selected={idx === active}
                      onMouseEnter={() => setActive(idx)} onClick={() => go(h)}
                      className={cx("flex w-full items-center gap-3 rounded-md px-2.5 py-2 text-start text-sm", idx === active ? "bg-stone-100" : "hover:bg-stone-50")}>
                      <Icon className="size-4 shrink-0 text-stone-500" aria-hidden />
                      <span className="min-w-0 flex-1">
                        <span className="block truncate font-medium text-stone-900" dir="auto">{h.title}</span>
                        {h.subtitle && <span className="block truncate text-xs text-stone-500" dir="auto">{h.subtitle}</span>}
                      </span>
                    </button>
                  );
                })}
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}
