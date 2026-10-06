import { createContext, useCallback, useContext, useEffect, useRef, useState, type ButtonHTMLAttributes, type ComponentProps, type ReactNode, type SelectHTMLAttributes } from "react";
import { useBlocker } from "@tanstack/react-router";
import { CircleAlert, CircleCheck, Inbox, Info, ShieldCheck, TriangleAlert, X } from "lucide-react";
import { onAuthPrompt } from "../lib/api";
import { redirectToLogin } from "../lib/auth";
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
        "inline-flex h-8 items-center justify-center gap-1.5 whitespace-nowrap rounded-md px-3 text-sm font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-50",
        variant === "primary" && "btn-primary",
        variant === "secondary" && "btn-secondary",
        variant === "plain" && "text-stone-600 hover:bg-stone-100 hover:text-stone-900",
        variant === "critical" && "btn-critical",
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
    <section className={cx("surface", className)}>
      {(title || actions) && (
        <header className="flex min-h-9 items-center justify-between gap-3 px-5 pt-4">
          {title && <h2 className="text-base font-semibold text-stone-900">{title}</h2>}
          {actions}
        </header>
      )}
      <div className="p-5">{children}</div>
    </section>
  );
}

export function Page({ title, back, actions, children, narrow }: { title: ReactNode; back?: ReactNode; actions?: ReactNode; children: ReactNode; narrow?: boolean }) {
  return (
    <div className={cx("mx-auto w-full space-y-5 px-4 py-6 sm:px-8 sm:py-8", narrow ? "max-w-3xl" : "max-w-6xl")}>
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex min-w-0 items-center gap-1.5">
          {back}
          <h1 className="truncate text-xl font-semibold tracking-tight text-stone-900">{title}</h1>
        </div>
        {actions && <div className="flex flex-wrap items-center gap-2">{actions}</div>}
      </div>
      {children}
    </div>
  );
}

type Tone = "info" | "warning" | "critical" | "success";
const tones: Record<Tone, string> = {
  info: "bg-sky-50 ring-sky-800/15 text-stone-900 [&_svg]:text-sky-800",
  warning: "bg-amber-50 ring-amber-700/20 text-stone-900 [&_svg]:text-amber-700",
  critical: "bg-red-50 ring-red-600/20 text-stone-900 [&_svg]:text-red-600",
  success: "bg-emerald-50 ring-emerald-600/20 text-stone-900 [&_svg]:text-emerald-600",
};
const toneIcon: Record<Tone, ReactNode> = {
  info: <Info className="size-5 shrink-0" />, warning: <TriangleAlert className="size-5 shrink-0" />,
  critical: <CircleAlert className="size-5 shrink-0" />, success: <CircleCheck className="size-5 shrink-0" />,
};
export function Banner({ tone = "info", children, action }: { tone?: Tone; children: ReactNode; action?: ReactNode }) {
  return (
    <div role={tone === "critical" ? "alert" : "status"} className={cx("flex flex-wrap items-center justify-between gap-3 rounded-xl px-3 py-2.5 text-sm ring-1", tones[tone])}>
      <div className="flex items-start gap-2">{toneIcon[tone]}<div className="pt-0.5">{children}</div></div>
      {action}
    </div>
  );
}

export function Badge({ tone, children }: { tone?: Tone | "neutral"; children: ReactNode }) {
  return (
    <span className={cx("inline-flex h-5 items-center gap-1.5 whitespace-nowrap rounded-full px-2 text-xs font-medium",
      tone === "success" && "bg-emerald-100 text-emerald-800",
      tone === "warning" && "bg-amber-100 text-amber-800",
      tone === "critical" && "bg-red-100 text-red-700",
      tone === "info" && "bg-sky-100 text-sky-800",
      (!tone || tone === "neutral") && "bg-stone-100 text-stone-600")}>
      {tone && tone !== "neutral" && <span aria-hidden className="size-1.5 rounded-full bg-current opacity-80" />}
      {children}
    </span>
  );
}

export function Field({ label, hint, error, children, optional }: { label: ReactNode; hint?: ReactNode; error?: string; children: ReactNode; optional?: boolean }) {
  const { t } = useI18n();
  return (
    <label className="block space-y-1">
      <span className="text-sm font-medium text-stone-900">
        {label} {optional && <span className="font-normal text-stone-500">({t("common.optional")})</span>}
      </span>
      {children}
      {hint && !error && <span className="block text-xs text-stone-500">{hint}</span>}
      {error && <span className="flex items-center gap-1 text-xs text-red-700"><CircleAlert className="size-3.5" />{error}</span>}
    </label>
  );
}

const inputCls = "field";
export function Input(props: ComponentProps<"input">) {
  return <input {...props} className={cx(inputCls, props.className)} />;
}
export function Select(props: SelectHTMLAttributes<HTMLSelectElement>) {
  return <select {...props} className={cx(inputCls, props.className)} />;
}
export function Textarea(props: React.TextareaHTMLAttributes<HTMLTextAreaElement>) {
  return <textarea {...props} className={cx(inputCls, props.className)} />;
}

export function EmptyState({ title, body, action, icon }: { title: ReactNode; body?: ReactNode; action?: ReactNode; icon?: ReactNode }) {
  return (
    <div className="flex flex-col items-center gap-3 px-4 py-16 text-center">
      <div className="flex size-12 items-center justify-center rounded-xl border border-stone-200 bg-white text-stone-600 shadow-sm" aria-hidden>{icon ?? <Inbox className="size-5" strokeWidth={1.75} />}</div>
      <h2 className="text-base font-semibold text-stone-900">{title}</h2>
      {body && <p className="max-w-sm text-sm text-stone-600">{body}</p>}
      {action && <div className="pt-1">{action}</div>}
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

const modalStack: object[] = [];

export function Modal({ open, title, onClose, children, footer, size = "md" }: { open: boolean; title: ReactNode; onClose: () => void; children: ReactNode; footer?: ReactNode; size?: "sm" | "md" }) {
  const closeRef = useRef(onClose);
  closeRef.current = onClose;
  useEffect(() => {
    if (!open) return;
    // Escape closes only the top-most modal (a confirm over a wizard).
    const token = {};
    modalStack.push(token);
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && modalStack.at(-1) === token && closeRef.current();
    window.addEventListener("keydown", onKey);
    return () => {
      window.removeEventListener("keydown", onKey);
      modalStack.splice(modalStack.indexOf(token), 1);
    };
  }, [open]);
  if (!open) return null;
  return (
    <div className="fixed inset-0 z-50 flex items-end justify-center bg-white/60 p-0 backdrop-blur-[2px] sm:items-center sm:p-4" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div role="dialog" aria-modal aria-label={typeof title === "string" ? title : undefined} className={cx("w-full overflow-hidden rounded-t-xl bg-white shadow-[var(--shadow-pop)] sm:rounded-xl", size === "sm" ? "max-w-md" : "max-w-lg")}>
        <header className="flex items-center justify-between gap-3 px-5 py-4 text-base font-semibold">
          {title}
          <button type="button" aria-label="Close" onClick={onClose} className="rounded-md p-1 text-stone-600 hover:bg-stone-200"><X className="size-4" /></button>
        </header>
        <div className="max-h-[70vh] space-y-4 overflow-y-auto px-5 pb-5">{children}</div>
        {footer && <footer className="flex justify-end gap-2 border-t border-stone-200 bg-stone-50 px-5 py-3">{footer}</footer>}
      </div>
    </div>
  );
}

// ---------- confirm dialog (replaces window.confirm) ----------
export type ConfirmOptions = { title: ReactNode; body?: ReactNode; confirmLabel?: string; tone?: "primary" | "critical" };

let openConfirm: ((o: ConfirmOptions) => Promise<boolean>) | null = null;

// confirmDialog asks in an in-app dialog and resolves true on confirm.
export function confirmDialog(o: ConfirmOptions): Promise<boolean> {
  return openConfirm ? openConfirm(o) : Promise.resolve(window.confirm(String(o.title)));
}

type AuthPrompt = "step_up_required" | "mfa_required";

// DialogProvider hosts confirmDialog and the security prompts the api raises
// (re-authenticate for sensitive actions, or turn on two-step verification).
export function DialogProvider({ children }: { children: ReactNode }) {
  const { t } = useI18n();
  const [confirm, setConfirm] = useState<ConfirmOptions | null>(null);
  const resolver = useRef<((ok: boolean) => void) | null>(null);
  const [auth, setAuth] = useState<AuthPrompt | null>(null);

  useEffect(() => {
    openConfirm = (o) => new Promise<boolean>((resolve) => {
      resolver.current?.(false);
      resolver.current = resolve;
      setConfirm(o);
    });
    const off = onAuthPrompt((code) => setAuth(code));
    return () => { openConfirm = null; off(); };
  }, []);

  const settle = useCallback((ok: boolean) => {
    resolver.current?.(ok);
    resolver.current = null;
    setConfirm(null);
  }, []);
  const closeAuth = useCallback(() => setAuth(null), []);

  return (
    <>
      {children}
      {confirm && (
        <Modal open size="sm" title={confirm.title} onClose={() => settle(false)}
          footer={<>
            <Button onClick={() => settle(false)}>{t("common.cancel")}</Button>
            <Button autoFocus variant={confirm.tone === "critical" ? "critical" : "primary"} onClick={() => settle(true)}>{confirm.confirmLabel ?? t("common.continue")}</Button>
          </>}>
          {confirm.body && <div className="text-sm text-stone-600">{confirm.body}</div>}
        </Modal>
      )}
      {auth && (
        <Modal open size="sm" title={t(auth === "mfa_required" ? "security.mfa_title" : "security.stepup_title")} onClose={closeAuth}
          footer={<>
            <Button onClick={closeAuth}>{t("common.cancel")}</Button>
            {auth === "mfa_required"
              ? <a href={`${import.meta.env.VITE_ACCOUNTS_URL}/account`} className="inline-flex h-8 items-center rounded-md px-3 text-sm font-medium btn-primary">{t("security.mfa_action")}</a>
              : <Button autoFocus variant="primary" onClick={() => redirectToLogin({ stepUp: true })}>{t("security.stepup_action")}</Button>}
          </>}>
          <div className="flex gap-3">
            <div className="flex size-9 shrink-0 items-center justify-center rounded-full border border-stone-200 text-stone-700" aria-hidden><ShieldCheck className="size-4" /></div>
            <p className="text-sm text-stone-600">{t(auth === "mfa_required" ? "security.mfa_body" : "security.stepup_body")}</p>
          </div>
        </Modal>
      )}
    </>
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
          <div key={m.id} className={cx("flex items-center gap-2 rounded-lg border bg-white px-4 py-3 text-sm font-medium shadow-[var(--shadow-pop)]", m.error ? "border-red-100 text-red-700" : "border-stone-200 text-stone-900")}>
            {m.error ? <CircleAlert className="size-4" /> : <CircleCheck className="size-4 text-emerald-600" />}{m.text}</div>
        ))}
      </div>
    </ToastCtx.Provider>
  );
}

// ---------- save bar (dirty forms) ----------
export function SaveBar({ dirty, saving, onSave, onDiscard }: { dirty: boolean; saving?: boolean; onSave: () => void; onDiscard: () => void }) {
  const { t } = useI18n();
  useBlocker({
    shouldBlockFn: async () => !(await confirmDialog({ title: t("common.leave_title"), body: t("common.leave_confirm"), confirmLabel: t("common.leave"), tone: "critical" })),
    disabled: !dirty, enableBeforeUnload: dirty,
  });
  if (!dirty) return null;
  return (
    <div className="fixed inset-x-0 top-0 z-40 flex h-14 items-center justify-between gap-3 border-b border-stone-200 bg-white/90 px-4 backdrop-blur sm:px-6">
      <span className="flex items-center gap-2 text-sm font-medium text-stone-900"><span className="size-2 rounded-full bg-amber-400" aria-hidden />{t("common.unsaved")}</span>
      <div className="flex gap-2">
        <Button variant="secondary" onClick={onDiscard} disabled={saving}>{t("common.discard")}</Button>
        <Button variant="primary" onClick={onSave} loading={saving}>{t("common.save")}</Button>
      </div>
    </div>
  );
}
