import { useEffect, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { CreditCard, Download, FileText } from "lucide-react";
import { api, download, isAuthPrompt, openAuthed, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore, useStoreQuery, type Plan, type Subscription } from "../../lib/store";
import { Badge, Banner, Button, Card, confirmDialog, ErrorState, Field, fieldError, Input, Modal, Page, Skeleton, useToast } from "../../components/ui";
import { BackToSettings } from "./Settings";

// Settings > Plan and Settings > Billing (specs 29 §6). Paying happens on
// SkipCash's page: the store is sent there and comes back with ?checkout=…,
// which this page settles and reports.

export type BillingState = {
  subscription: Subscription;
  plans: Plan[];
  gateway?: string;
  online_payment: boolean;
  card?: { brand: string; last4: string };
  next_charge?: { at: string; amount_minor: number };
  credits_minor: number;
  amount_due_minor: number;
  currency: string;
  past_due_since?: string;
  freezes_at?: string;
  closes_at?: string;
  cancel_at?: string;
  can_resume: boolean;
  promo_code?: string;
  usage: { staff_seats: number; locations: number; locales: number; files_bytes: number };
  limits: Record<string, number>;
};

type Line = { description: string; kind: string; amount_minor: number };
type Quote = { lines: Line[]; total_minor: number; recurring_minor: number; proration_minor: number; credit_left_minor: number; currency: string };
type Preview = { kind: string; plan: string; quote: Quote; promo_code: string; next_charge_at: string };
type Checkout = { id: string; status: string; pay_url?: string; plan: string; first_amount_minor: number; currency: string; failure_reason?: string };

const minor = (m: number) => m / 100;

function useBilling() {
  const { id } = useStore();
  return useStoreQuery<BillingState>(id, "/billing/subscription");
}

// The banner every billing page shows for an unpaid, frozen or ending subscription.
export function BillingStatusBanner({ s }: { s: BillingState }) {
  const { t, money, date } = useI18n();
  const sub = s.subscription;
  if (sub.status === "frozen")
    return <Banner tone="critical">{t("bill.frozen", { amount: money(minor(s.amount_due_minor || sub.plan.price_minor), s.currency), date: s.closes_at ? date(s.closes_at) : "" })}</Banner>;
  if (sub.status === "past_due")
    return <Banner tone="warning">{t("bill.past_due", { date: s.freezes_at ? date(s.freezes_at) : "" })}</Banner>;
  if (s.cancel_at) return <Banner tone="info">{t("bill.cancelling", { date: date(s.cancel_at) })}</Banner>;
  return null;
}

// Back from SkipCash: settle the checkout and say how it went.
function useCheckoutReturn() {
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const { t } = useI18n();
  const [checking, setChecking] = useState(false);
  useEffect(() => {
    const params = new URLSearchParams(location.search);
    const co = params.get("checkout");
    if (!co || !id) return;
    history.replaceState(history.state, "", location.pathname);
    setChecking(true);
    let tries = 0;
    const poll = async () => {
      try {
        const c = await api<Checkout>(storePath(id, `/billing/checkouts/${co}`));
        if (c.status === "pending" && tries++ < 10) return void setTimeout(poll, 2000);
        if (c.status === "paid") toast(t("bill.paid_done"));
        else if (c.status === "pending") toast(t("bill.paid_pending"));
        else toast(t("bill.paid_failed"), true);
      } catch {
        toast(t("bill.paid_pending"));
      }
      setChecking(false);
      qc.invalidateQueries({ queryKey: ["store", id] });
    };
    void poll();
  }, [id]);
  return checking;
}

export function PlanSettings() {
  const { t, money, date } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const q = useBilling();
  const checking = useCheckoutReturn();
  const [choose, setChoose] = useState<Plan | null>(null);
  const act = useMutation({
    mutationFn: (path: string) => api<BillingState>(storePath(id!, path), { method: "POST" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["store", id] }),
    onError: (e: Error) => toast(e.message, true),
  });
  if (q.isPending) return <Page title={t("settings.plan")} back={<BackToSettings />}><Card><Skeleton /></Card></Page>;
  if (q.isError) return <ErrorState error={q.error} />;
  const s = q.data;
  const sub = s.subscription;
  const manage = can("billing.manage");
  const paying = !!s.gateway && sub.status === "active";
  const statusTone = sub.status === "active" ? "success" : sub.status === "trialing" ? "warning" : sub.status === "cancelled" ? "neutral" : "critical";
  const meters: [string, number, number | undefined, (n: number) => string][] = [
    [t("bill.meter_staff"), s.usage.staff_seats, s.limits.staff_seats, (n) => String(n)],
    [t("bill.meter_locations"), s.usage.locations, s.limits.locations, (n) => String(n)],
    [t("bill.meter_languages"), s.usage.locales, s.limits.locales, (n) => String(n)],
    [t("bill.meter_storage"), s.usage.files_bytes / 2 ** 30, s.limits.files_gb, (n) => `${n.toFixed(n < 10 ? 1 : 0)} GB`],
  ];
  return (
    <Page title={t("settings.plan")} back={<BackToSettings />}>
      <div className="space-y-4">
        {checking && <Banner tone="info">{t("bill.checking")}</Banner>}
        <BillingStatusBanner s={s} />
        <Card title={t("plan.current")}>
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-lg font-semibold">{sub.plan.name}</span>
            <Badge tone={statusTone}>{t(`bill.status.${sub.status}` as never)}</Badge>
            {paying && <span className="text-sm text-ink-muted">{t("plan.per_month", { price: money(minor(sub.plan.price_minor), sub.plan.currency) })}</span>}
          </div>
          <div className="mt-2 space-y-1 text-sm text-ink-muted">
            {sub.plan.key === "development" ? <p>{t("plan.development")}</p>
              : sub.status === "trialing" && sub.trial_ends_at ? <p>{t("plan.trial_until", { date: date(sub.trial_ends_at) })}</p> : null}
            {s.next_charge && <p>{t("bill.next_charge", { amount: money(minor(s.next_charge.amount_minor), s.currency), date: date(s.next_charge.at) })}</p>}
            {s.card && <p className="flex items-center gap-1.5"><CreditCard className="size-4" aria-hidden />{t("bill.card", { brand: s.card.brand, last4: s.card.last4 })}</p>}
            {!s.online_payment && sub.plan.key !== "development" && <p>{t("bill.offline")}</p>}
          </div>
          {manage && sub.plan.key !== "development" && (
            <div className="mt-4 flex flex-wrap gap-2">
              {(sub.status === "past_due" || sub.status === "frozen") && s.online_payment && (
                <Button variant="primary" onClick={() => setChoose(sub.plan)}>{t("bill.pay_now")}</Button>
              )}
              {s.cancel_at && s.can_resume && <Button loading={act.isPending} onClick={() => act.mutate("/billing/subscription/resume")}>{t("bill.resume")}</Button>}
              {!s.cancel_at && sub.status !== "cancelled" && (
                <Button variant="plain" onClick={async () => {
                  if (await confirmDialog({ title: t("bill.cancel_title"), body: t("bill.cancel_confirm"), confirmLabel: t("bill.cancel"), tone: "critical" }))
                    act.mutate("/billing/subscription/cancel");
                }}>{t("bill.cancel")}</Button>
              )}
            </div>
          )}
        </Card>

        <Card title={t("bill.usage")}>
          <div className="grid gap-4 sm:grid-cols-2">
            {meters.map(([label, used, limit, fmt]) => (
              <div key={label}>
                <div className="flex justify-between text-sm"><span>{label}</span>
                  <span className="text-ink-muted">{fmt(used)}{limit !== undefined ? ` / ${label === t("bill.meter_storage") ? `${limit} GB` : limit}` : ""}</span></div>
                {limit !== undefined && limit > 0 && (
                  <div className="mt-1 h-1.5 overflow-hidden rounded-full bg-muted" role="meter" aria-label={label} aria-valuemin={0} aria-valuemax={limit} aria-valuenow={Math.min(used, limit)}>
                    <div className={`h-full rounded-full ${used > limit ? "bg-danger" : used / limit > 0.8 ? "bg-warning" : "bg-brand"}`} style={{ width: `${Math.min(100, (used / limit) * 100)}%` }} />
                  </div>
                )}
              </div>
            ))}
          </div>
        </Card>

        <div className="grid gap-4 md:grid-cols-2 lg:grid-cols-4">
          {s.plans.map((p) => {
            const current = p.id === sub.plan.id;
            return (
              <Card key={p.id} className={current ? "ring-2 ring-brand" : ""}>
                <div className="flex h-full flex-col gap-2">
                  <div className="font-semibold">{p.name}</div>
                  <div className="text-sm">{t("plan.per_month", { price: money(minor(p.price_minor), p.currency) })}</div>
                  <ul className="flex-1 space-y-1 text-sm text-ink-muted">
                    {p.limits.staff_seats !== undefined && <li>{t("plan.staff", { n: p.limits.staff_seats })}</li>}
                    {p.limits.locations !== undefined && <li>{t("bill.plan_locations", { n: p.limits.locations })}</li>}
                    {p.limits.files_gb !== undefined && <li>{t("plan.storage", { n: p.limits.files_gb })}</li>}
                  </ul>
                  {manage && s.online_payment && sub.plan.key !== "development" && (current && paying && !s.cancel_at
                    ? <span className="text-sm font-medium text-brand">{t("bill.your_plan")}</span>
                    : <Button variant={current ? "primary" : "secondary"} onClick={() => setChoose(p)}>
                        {current ? t("bill.subscribe") : paying ? t("bill.switch") : t("bill.choose")}</Button>)}
                </div>
              </Card>
            );
          })}
          <Card>
            <div className="space-y-2">
              <div className="font-semibold">{t("plan.enterprise")}</div>
              <div className="text-sm">{t("plan.enterprise_price")}</div>
              <p className="text-sm text-stone-600">{t("plan.enterprise_body")}</p>
              <a href="https://sooquna.com/contact?topic=enterprise" target="_blank" rel="noreferrer"
                className="inline-flex text-sm font-medium text-brand hover:underline">{t("plan.enterprise_cta")}</a>
            </div>
          </Card>
        </div>
      </div>
      {choose && <ChoosePlan plan={choose} state={s} onClose={() => setChoose(null)} />}
    </Page>
  );
}

// ChoosePlan previews what the change costs (proration, promo, credit) and
// sends the merchant to SkipCash to pay.
function ChoosePlan({ plan, state, onClose }: { plan: Plan; state: BillingState; onClose: () => void }) {
  const { t, money, date } = useI18n();
  const { id } = useStore();
  const [promo, setPromo] = useState(state.promo_code ?? "");
  const [applied, setApplied] = useState(state.promo_code ?? "");
  const [quote, setQuote] = useState<Preview | null>(null);
  const [err, setErr] = useState<unknown>(null);
  useEffect(() => {
    setErr(null);
    api<Preview>(storePath(id!, "/billing/subscription?preview=true"), { method: "POST", body: { plan: plan.key, promo_code: applied } })
      .then(setQuote, (e) => { setQuote(null); setErr(e); });
  }, [plan.key, applied]);
  const pay = useMutation({
    mutationFn: () => api<Checkout>(storePath(id!, "/billing/subscription"), { method: "POST", body: { plan: plan.key, promo_code: applied } }),
    onSuccess: (c) => { if (c.pay_url) window.location.assign(c.pay_url); },
  });
  const cur = quote?.quote.currency ?? plan.currency;
  return (
    <Modal open title={t("bill.choose_title", { plan: plan.name })} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" disabled={!quote} loading={pay.isPending} onClick={() => pay.mutate()}>
          {quote ? t("bill.pay_amount", { amount: money(minor(quote.quote.total_minor), cur) }) : t("bill.pay_now")}</Button></>}>
      <div className="space-y-4 text-sm">
        {err ? <Banner tone="critical">{(err as Error).message}</Banner> : !quote ? <Skeleton /> : (
          <>
            <dl className="space-y-1.5">
              {quote.quote.lines.map((l, i) => (
                <div key={i} className="flex justify-between gap-4"><dt>{l.description}</dt><dd className="tabular-nums">{money(minor(l.amount_minor), cur)}</dd></div>
              ))}
              <div className="flex justify-between gap-4 border-t border-line pt-2 font-semibold"><dt>{t("bill.due_now")}</dt><dd className="tabular-nums">{money(minor(quote.quote.total_minor), cur)}</dd></div>
            </dl>
            <p className="text-ink-muted">{t("bill.then", { amount: money(minor(quote.quote.recurring_minor), cur), date: date(quote.next_charge_at) })}</p>
            {quote.quote.credit_left_minor > 0 && <p className="text-ink-muted">{t("bill.credit_left", { amount: money(minor(quote.quote.credit_left_minor), cur) })}</p>}
          </>
        )}
        <Field label={t("bill.promo")} error={fieldError(err, "promo_code")} optional>
          <div className="flex gap-2">
            <Input value={promo} onChange={(e) => setPromo(e.target.value)} dir="ltr" />
            <Button onClick={() => setApplied(promo.trim())}>{t("bill.apply")}</Button>
          </div>
        </Field>
        <p className="text-xs text-ink-muted">{t("bill.redirect_note")}</p>
        {pay.error && <Banner tone="critical">{(pay.error as Error).message}</Banner>}
      </div>
    </Modal>
  );
}

type Invoice = { id: string; number: string; status: string; kind: string; total_minor: number; refunded_minor: number; currency: string;
  issued_at: string; paid_at?: string; due_at?: string; period_start?: string; period_end?: string };
type Profile = { billing_email: string; legal_name: string; tax_id: string; phone: string; address: Record<string, string> };

export function BillingSettings() {
  const { t, money, date } = useI18n();
  const { id, can } = useStore();
  const toast = useToast();
  const qc = useQueryClient();
  const q = useBilling();
  const inv = useStoreQuery<{ data: Invoice[] }>(id, "/billing/invoices");
  const prof = useStoreQuery<Profile>(id, "/billing/profile");
  const checking = useCheckoutReturn(); // back from paying an apps bill (specs-v2/43 §6)
  const pay = useMutation({
    mutationFn: (inv: Invoice) => api<Checkout>(storePath(id!, `/billing/invoices/${inv.id}/pay`), { method: "POST" }),
    onSuccess: (c) => { if (c.pay_url) window.location.assign(c.pay_url); },
    onError: (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const [form, setForm] = useState<Profile | null>(null);
  useEffect(() => { if (prof.data && !form) setForm(prof.data); }, [prof.data]);
  const card = useMutation({
    mutationFn: () => api<{ pay_url: string }>(storePath(id!, "/billing/payment-method"), { method: "POST" }),
    onSuccess: (r) => window.location.assign(r.pay_url),
    onError: (e: Error) => toast(e.message, true),
  });
  const save = useMutation({
    mutationFn: (p: Profile) => api<Profile>(storePath(id!, "/billing/profile"), { method: "PUT", body: p }),
    onSuccess: (p) => { setForm(p); toast(t("common.saved")); qc.invalidateQueries({ queryKey: ["store", id] }); },
  });
  if (q.isPending) return <Page title={t("settings.billing")} back={<BackToSettings />}><Card><Skeleton /></Card></Page>;
  if (q.isError) return <ErrorState error={q.error} />;
  const s = q.data;
  const manage = can("billing.manage");
  const tone = (st: string) => (st === "paid" ? "success" : st === "open" ? "warning" : "neutral") as "success" | "warning" | "neutral";
  return (
    <Page title={t("settings.billing")} back={<BackToSettings />}>
      <div className="space-y-4">
        <BillingStatusBanner s={s} />
        {checking && <Banner tone="info">{t("bill.checking")}</Banner>}
        <div className="grid gap-4 md:grid-cols-3">
          <Card title={t("bill.payment_method")}>
            {s.card ? <p className="flex items-center gap-2 text-sm"><CreditCard className="size-4" aria-hidden />{t("bill.card", { brand: s.card.brand, last4: s.card.last4 })}</p>
              : <p className="text-sm text-ink-muted">{s.gateway === "bank_transfer" ? t("bill.by_transfer") : t("bill.no_card")}</p>}
            {manage && s.card && s.online_payment && <Button className="mt-3" loading={card.isPending} onClick={() => card.mutate()}>{t("bill.update_card")}</Button>}
            {s.card && <p className="mt-2 text-xs text-ink-muted">{t("bill.update_card_note")}</p>}
          </Card>
          <Card title={t("bill.upcoming")}>
            {s.next_charge ? <p className="text-sm">{t("bill.next_charge", { amount: money(minor(s.next_charge.amount_minor), s.currency), date: date(s.next_charge.at) })}</p>
              : <p className="text-sm text-ink-muted">{t("bill.no_upcoming")}</p>}
            {s.amount_due_minor > 0 && <p className="mt-2 text-sm font-semibold text-danger">{t("bill.amount_due", { amount: money(minor(s.amount_due_minor), s.currency) })}</p>}
          </Card>
          <Card title={t("bill.credits")}>
            <p className="text-2xl font-semibold tabular-nums">{money(minor(s.credits_minor), s.currency)}</p>
            <p className="mt-1 text-xs text-ink-muted">{t("bill.credits_note")}</p>
          </Card>
        </div>

        <Card title={t("bill.invoices")}>
          {inv.isPending ? <Skeleton /> : !inv.data?.data.length ? <p className="text-sm text-ink-muted">{t("bill.no_invoices")}</p> : (
            <div className="-mx-5 overflow-x-auto">
              <table className="w-full text-sm">
                <thead><tr className="border-b border-line text-start text-ink-muted">
                  <th className="px-5 py-2 text-start font-medium">{t("bill.inv_number")}</th><th className="px-2 py-2 text-start font-medium">{t("bill.inv_date")}</th>
                  <th className="px-2 py-2 text-start font-medium">{t("bill.inv_status")}</th><th className="px-2 py-2 text-end font-medium">{t("bill.inv_total")}</th><th className="px-5 py-2" /></tr></thead>
                <tbody>
                  {inv.data.data.map((v) => (
                    <tr key={v.id} className="border-b border-line last:border-0">
                      <td className="px-5 py-2 font-medium"><span dir="ltr">{v.number}</span>{v.kind === "apps" && <span className="ms-2"><Badge>{t("bill.inv_kind.apps")}</Badge></span>}</td>
                      <td className="px-2 py-2">{date(v.issued_at)}</td>
                      <td className="px-2 py-2"><Badge tone={tone(v.status)}>{t(`bill.inv.${v.status}` as never)}</Badge>{v.refunded_minor > 0 && <span className="ms-2 text-xs text-ink-muted">{t("bill.refunded", { amount: money(minor(v.refunded_minor), v.currency) })}</span>}</td>
                      <td className="px-2 py-2 text-end tabular-nums">{money(minor(v.total_minor), v.currency)}</td>
                      <td className="px-5 py-2 text-end">
                        <div className="flex justify-end gap-1">
                          {manage && v.status === "open" && (v.kind === "apps" || v.kind === "manual") && s.online_payment && (
                            <Button size="sm" variant="primary" loading={pay.isPending && pay.variables?.id === v.id} onClick={() => pay.mutate(v)}>{t("bill.pay")}</Button>
                          )}
                          <Button variant="plain" aria-label={t("bill.view")} onClick={() => openAuthed(storePath(id!, `/billing/invoices/${v.id}/pdf?format=html`)).catch((e) => toast(e.message, true))}><FileText className="size-4" /></Button>
                          <Button variant="plain" aria-label={t("bill.download")} onClick={() => download(storePath(id!, `/billing/invoices/${v.id}/pdf`), `sooquna-${v.number}.pdf`).catch((e) => toast(e.message, true))}><Download className="size-4" /></Button>
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>

        {form && (
          <Card title={t("bill.profile")} description={t("bill.profile_hint")}>
            <form className="grid gap-3 sm:grid-cols-2" onSubmit={(e) => { e.preventDefault(); save.mutate(form); }}>
              <Field label={t("bill.legal_name")} error={fieldError(save.error, "legal_name")} optional><Input value={form.legal_name} disabled={!manage} onChange={(e) => setForm({ ...form, legal_name: e.target.value })} /></Field>
              <Field label={t("bill.billing_email")} error={fieldError(save.error, "billing_email")} optional><Input type="email" dir="ltr" value={form.billing_email} disabled={!manage} onChange={(e) => setForm({ ...form, billing_email: e.target.value })} /></Field>
              <Field label={t("bill.tax_id")} error={fieldError(save.error, "tax_id")} optional><Input dir="ltr" value={form.tax_id} disabled={!manage} onChange={(e) => setForm({ ...form, tax_id: e.target.value })} /></Field>
              <Field label={t("bill.phone")} optional><Input dir="ltr" value={form.phone} disabled={!manage} onChange={(e) => setForm({ ...form, phone: e.target.value })} /></Field>
              <Field label={t("bill.address")} optional><Input value={form.address.address1 ?? ""} disabled={!manage} onChange={(e) => setForm({ ...form, address: { ...form.address, address1: e.target.value } })} /></Field>
              <Field label={t("bill.city")} optional><Input value={form.address.city ?? ""} disabled={!manage} onChange={(e) => setForm({ ...form, address: { ...form.address, city: e.target.value, country: form.address.country || "QA" } })} /></Field>
              {manage && <div className="sm:col-span-2"><Button variant="primary" type="submit" loading={save.isPending}>{t("common.save")}</Button></div>}
            </form>
          </Card>
        )}
      </div>
    </Page>
  );
}
