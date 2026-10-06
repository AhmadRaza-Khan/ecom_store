import { createContext, useCallback, useContext, useEffect, useState, type ButtonHTMLAttributes, type InputHTMLAttributes, type ReactNode, type SelectHTMLAttributes } from "react";
import { useBlocker } from "@tanstack/react-router";
import { useI18n } from "../lib/i18n";
import { ApiError } from "../lib/api";

export const cx = (...c: (string | false | null | undefined)[]) => c.filter(Boolean).join(" ");

type Variant = "primary" | "secondary" | "plain" | "critical";
export function Button({ variant = "secondary", loading, className, children, ...rest }:
  ButtonHTMLAttributes<HTMLButtonElement> & { variant?: Variant; loading?: boolean }) {
  return (
    <button
      {...rest}
      disabled={rest.disabled || loading}
      className={cx(
        "inline-flex items-center justify-center gap-2 rounded-lg px-3 py-1.5 text-sm font-medium transition disabled:cursor-not-allowed disabled:opacity-50",
        variant === "primary" && "bg-stone-900 text-white shadow-sm hover:bg-stone-700",
        variant === "secondary" && "border border-stone-300 bg-white text-stone-800 shadow-sm hover:bg-stone-50",
        variant === "plain" && "text-stone-700 hover:bg-stone-200/60",
        variant === "critical" && "bg-red-600 text-white shadow-sm hover:bg-red-700",
        className,
      )}
    >
      {loading && <Spinner className="size-3.5" />}
      {children}
    </button>
  );
}

export function Spinner({ className = "size-5" }: { className?: string }) {
  return <span role="status" aria-label="loading" className={cx("inline-block animate-spin rounded-full border-2 border-current border-t-transparent", className)} />;
}

export function Card({ title, actions, children, className }: { title?: ReactNode; actions?: ReactNode; children: ReactNode; className?: string }) {
  return (
    <section className={cx("rounded-xl bg-white shadow-sm ring-1 ring-stone-200", className)}>
      {(title || actions) && (
        <header className="flex items-center justify-between gap-3 px-4 pt-4">
          {title && <h2 className="text-sm font-semibold">{title}</h2>}
          {actions}
        </header>
      )}
      <div className="p-4">{children}</div>
    </section>
  );
}

export function Page({ title, back, actions, children, narrow }: { title: ReactNode; back?: ReactNode; actions?: ReactNode; children: ReactNode; narrow?: boolean }) {
  return (
    <div className={cx("mx-auto w-full space-y-4 px-4 py-6", narrow ? "max-w-3xl" : "max-w-5xl")}>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex items-center gap-2">
          {back}
          <h1 className="text-xl font-semibold">{title}</h1>
        </div>
        {actions && <div className="flex gap-2">{actions}</div>}
      </div>
      {children}
    </div>
  );
}

type Tone = "info" | "warning" | "critical" | "success";
const tones: Record<Tone, string> = {
  info: "bg-sky-50 ring-sky-200 text-sky-950",
  warning: "bg-amber-50 ring-amber-200 text-amber-950",
  critical: "bg-red-50 ring-red-200 text-red-950",
  success: "bg-emerald-50 ring-emerald-200 text-emerald-950",
};
export function Banner({ tone = "info", children, action }: { tone?: Tone; children: ReactNode; action?: ReactNode }) {
  return (
    <div role={tone === "critical" ? "alert" : "status"} className={cx("flex flex-wrap items-center justify-between gap-3 rounded-xl px-4 py-3 text-sm ring-1", tones[tone])}>
      <div>{children}</div>
      {action}
    </div>
  );
}

export function Badge({ tone, children }: { tone?: Tone | "neutral"; children: ReactNode }) {
  return (
    <span className={cx("inline-flex items-center rounded-full px-2 py-0.5 text-xs font-medium",
      tone === "success" && "bg-emerald-100 text-emerald-800",
      tone === "warning" && "bg-amber-100 text-amber-800",
      tone === "critical" && "bg-red-100 text-red-800",
      tone === "info" && "bg-sky-100 text-sky-800",
      (!tone || tone === "neutral") && "bg-stone-100 text-stone-700")}>
      {children}
    </span>
  );
}

export function Field({ label, hint, error, children, optional }: { label: ReactNode; hint?: ReactNode; error?: string; children: ReactNode; optional?: boolean }) {
  const { t } = useI18n();
  return (
    <label className="block space-y-1">
      <span className="text-sm font-medium">
        {label} {optional && <span className="font-normal text-stone-500">({t("common.optional")})</span>}
      </span>
      {children}
      {hint && !error && <span className="block text-xs text-stone-500">{hint}</span>}
      {error && <span className="block text-xs text-red-700">{error}</span>}
    </label>
  );
}

const inputCls = "block w-full rounded-lg border border-stone-300 bg-white px-3 py-1.5 text-sm shadow-xs focus:border-stone-500 focus:outline-none focus:ring-2 focus:ring-stone-200 disabled:bg-stone-50";
export function Input(props: InputHTMLAttributes<HTMLInputElement>) {
  return <input {...props} className={cx(inputCls, props.className)} />;
}
export function Select(props: SelectHTMLAttributes<HTMLSelectElement>) {
  return <select {...props} className={cx(inputCls, props.className)} />;
}
export function Textarea(props: React.TextareaHTMLAttributes<HTMLTextAreaElement>) {
  return <textarea {...props} className={cx(inputCls, props.className)} />;
}

export function EmptyState({ title, body, action }: { title: ReactNode; body?: ReactNode; action?: ReactNode }) {
  return (
    <div className="flex flex-col items-center gap-3 px-4 py-12 text-center">
      <div className="size-12 rounded-full bg-stone-100" aria-hidden />
      <h2 className="text-base font-semibold">{title}</h2>
      {body && <p className="max-w-sm text-sm text-stone-600">{body}</p>}
      {action}
    </div>
  );
}

export function Skeleton({ lines = 3 }: { lines?: number }) {
  return (
    <div className="animate-pulse space-y-3" aria-busy>
      {Array.from({ length: lines }, (_, i) => <div key={i} className="h-4 rounded bg-stone-200" style={{ width: `${90 - i * 15}%` }} />)}
    </div>
  );
}

export function ErrorState({ error, retry }: { error: unknown; retry?: () => void }) {
  const { t } = useI18n();
  return (
    <Banner tone="critical" action={retry && <Button onClick={retry}>{t("common.retry")}</Button>}>
      {error instanceof Error ? error.message : t("common.error")}
    </Banner>
  );
}

export function fieldError(err: unknown, field: string): string | undefined {
  if (!(err instanceof ApiError)) return undefined;
  const fe = err.errors.find((e) => e.field === field);
  return fe ? fe.message || err.message : undefined;
}

export function Modal({ open, title, onClose, children, footer }: { open: boolean; title: ReactNode; onClose: () => void; children: ReactNode; footer?: ReactNode }) {
  useEffect(() => {
    if (!open) return;
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && onClose();
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [open, onClose]);
  if (!open) return null;
  return (
    <div className="fixed inset-0 z-50 flex items-end justify-center bg-black/40 p-0 sm:items-center sm:p-4" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div role="dialog" aria-modal aria-label={typeof title === "string" ? title : undefined} className="w-full max-w-lg rounded-t-2xl bg-white shadow-xl sm:rounded-2xl">
        <header className="border-b border-stone-200 px-4 py-3 text-base font-semibold">{title}</header>
        <div className="max-h-[70vh] space-y-4 overflow-y-auto p-4">{children}</div>
        {footer && <footer className="flex justify-end gap-2 border-t border-stone-200 px-4 py-3">{footer}</footer>}
      </div>
    </div>
  );
}

// ---------- toast ----------
type ToastMsg = { id: number; text: string; error?: boolean };
const ToastCtx = createContext<(text: string, error?: boolean) => void>(() => {});
export const useToast = () => useContext(ToastCtx);

export function ToastProvider({ children }: { children: ReactNode }) {
  const [items, setItems] = useState<ToastMsg[]>([]);
  const show = useCallback((text: string, error = false) => {
    const id = Date.now() + Math.random();
    setItems((xs) => [...xs, { id, text, error }]);
    setTimeout(() => setItems((xs) => xs.filter((x) => x.id !== id)), 4000);
  }, []);
  return (
    <ToastCtx.Provider value={show}>
      {children}
      <div aria-live="polite" className="pointer-events-none fixed inset-x-0 bottom-4 z-50 flex flex-col items-center gap-2">
        {items.map((m) => (
          <div key={m.id} className={cx("rounded-lg px-4 py-2 text-sm text-white shadow-lg", m.error ? "bg-red-700" : "bg-stone-900")}>{m.text}</div>
        ))}
      </div>
    </ToastCtx.Provider>
  );
}

// ---------- save bar (dirty forms) ----------
export function SaveBar({ dirty, saving, onSave, onDiscard }: { dirty: boolean; saving?: boolean; onSave: () => void; onDiscard: () => void }) {
  const { t } = useI18n();
  useBlocker({ shouldBlockFn: () => !window.confirm(t("common.leave_confirm")), disabled: !dirty, enableBeforeUnload: dirty });
  if (!dirty) return null;
  return (
    <div className="fixed inset-x-0 top-0 z-40 flex items-center justify-between gap-3 bg-stone-900 px-4 py-2.5 text-white shadow-lg">
      <span className="text-sm font-medium">{t("common.unsaved")}</span>
      <div className="flex gap-2">
        <Button variant="plain" className="text-white hover:bg-white/10" onClick={onDiscard} disabled={saving}>{t("common.discard")}</Button>
        <Button className="bg-white text-stone-900" onClick={onSave} loading={saving}>{t("common.save")}</Button>
      </div>
    </div>
  );
}
