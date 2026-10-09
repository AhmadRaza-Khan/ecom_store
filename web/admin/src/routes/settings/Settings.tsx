import { useEffect, useState, type ComponentType } from "react";
import { Link, Outlet } from "@tanstack/react-router";
import { BellRing, CreditCard, Database, FileText, Globe, History, Landmark, MapPin, Package, Power, ShieldCheck, ShoppingCart, Store, Truck, UserCog, UserRound, Wallet } from "lucide-react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore, useStoreQuery, type Plan, type Subscription } from "../../lib/store";
import { Badge, Banner, Button, Card, ErrorState, Field, fieldError, Input, Page, SaveBar, Select, Skeleton, useToast } from "../../components/ui";
import type { Key } from "../../locales/en";

// On wide screens settings has its own side list (Shopify), so the back
// arrow is only for phones, where each settings page is full screen.
export function BackToSettings() {
  const { handle } = useStore();
  const { dir } = useI18n();
  return <Link to="/store/$handle/settings" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200 md:hidden" aria-label="Settings">{dir === "rtl" ? "→" : "←"}</Link>;
}

// Shopify's settings order.
const sections: { to: string; label: Key; hint: Key; icon: ComponentType<{ className?: string }>; perm?: string }[] = [
  { to: "/store-profile", label: "settings.general", hint: "settings.general_hint", icon: Store, perm: "settings.general" },
  { to: "/subscription", label: "settings.plan", hint: "settings.plan_hint", icon: CreditCard, perm: "billing.view" },
  { to: "/team", label: "settings.users", hint: "settings.users_hint", icon: UserCog, perm: "staff.view" },
  { to: "/payment-methods", label: "settings.payments", hint: "settings.payments_hint", icon: Wallet, perm: "settings.payments" },
  { to: "/checkout", label: "settings.checkout", hint: "settings.checkout_hint", icon: ShoppingCart, perm: "settings.checkout" },
  { to: "/customer-accounts", label: "settings.customer_accounts", hint: "settings.customer_accounts_hint", icon: UserRound, perm: "customers.view" },
  { to: "/shipping", label: "settings.shipping", hint: "settings.shipping_hint", icon: Truck, perm: "settings.shipping" },
  { to: "/taxes", label: "settings.taxes", hint: "settings.taxes_hint", icon: Landmark, perm: "settings.taxes" },
  { to: "/warehouses", label: "settings.locations", hint: "settings.locations_hint", icon: MapPin, perm: "settings.general" },
  { to: "/inventory", label: "settings.inventory", hint: "settings.inventory_hint", icon: Package, perm: "inventory.view" },
  { to: "/domains", label: "settings.domains", hint: "settings.domains_hint", icon: Globe, perm: "domains.manage" },
  { to: "/policies", label: "policies.title", hint: "policies.settings_hint", icon: FileText, perm: "settings.general" },
  { to: "/notifications", label: "settings.notifications", hint: "settings.notifications_hint", icon: BellRing, perm: "settings.notifications" },
  { to: "/custom-fields", label: "settings.custom_data", hint: "settings.custom_data_hint", icon: Database, perm: "products.view" },
  { to: "/customer-privacy", label: "settings.customer_privacy", hint: "settings.customer_privacy_hint", icon: ShieldCheck, perm: "customers.view" },
  { to: "/activity", label: "settings.activity", hint: "settings.activity_hint", icon: History, perm: "settings.general" },
  { to: "/store-status", label: "settings.status", hint: "settings.status_hint", icon: Power, perm: "settings.general" },
];

function useWide() {
  const query = "(min-width: 768px)";
  const [wide, setWide] = useState(() => typeof window !== "undefined" && window.matchMedia(query).matches);
  useEffect(() => {
    const m = window.matchMedia(query);
    const on = () => setWide(m.matches);
    m.addEventListener("change", on);
    return () => m.removeEventListener("change", on);
  }, []);
  return wide;
}

// SettingsLayout: the section list beside the open settings page.
export function SettingsLayout() {
  const { t } = useI18n();
  const { handle, can } = useStore();
  return (
    <div className="flex min-h-full">
      <aside className="sticky top-0 hidden w-60 shrink-0 self-start border-e border-stone-200 p-3 md:block">
        <div className="px-2.5 pb-2 text-sm font-semibold">{t("settings.title")}</div>
        <nav className="flex flex-col gap-px text-sm" aria-label={t("settings.title")}>
          {sections.filter((s) => !s.perm || can(s.perm)).map((s) => (
            <Link key={s.to} to={`/store/$handle/settings${s.to}`} params={{ handle }}
              className="flex h-8 items-center gap-2.5 rounded-md px-2.5 text-stone-600 hover:bg-stone-100 hover:text-stone-900"
              activeProps={{ className: "bg-stone-100 font-medium !text-stone-900" }}>
              <s.icon className="size-4 shrink-0" aria-hidden /><span className="truncate">{t(s.label)}</span>
            </Link>
          ))}
        </nav>
      </aside>
      <div className="min-w-0 flex-1"><Outlet /></div>
    </div>
  );
}

// /settings: the list on phones; General on wide screens (Shopify opens there).
export function SettingsIndex() {
  return useWide() ? <GeneralSettings /> : <SettingsHub />;
}

export function SettingsHub() {
  const { t } = useI18n();
  const { handle, can } = useStore();
  return (
    <Page title={t("settings.title")} narrow>
      <Card>
        <ul className="-m-2 divide-y divide-stone-100">
          {sections.filter((s) => !s.perm || can(s.perm)).map((s) => (
            <li key={s.to}>
              <Link to={`/store/$handle/settings${s.to}`} params={{ handle }} className="flex items-start gap-3 rounded-lg p-3 hover:bg-stone-50">
                <s.icon className="mt-0.5 size-4 shrink-0 text-stone-500" aria-hidden />
                <div>
                  <div className="text-sm font-medium">{t(s.label)}</div>
                  <div className="text-sm text-stone-600">{t(s.hint)}</div>
                </div>
              </Link>
            </li>
          ))}
        </ul>
      </Card>
      <p className="text-sm text-stone-500">{t("settings.other")}</p>
    </Page>
  );
}

// ---------- General ----------

type General = {
  name: string; handle: string; country: string; currency: string; timezone: string; weight_unit: string; unit_system: string;
  legal_name: string; tax_registration_no: string; contact_email: string; sender_name: string; support_phone: string;
  order_prefix: string; order_suffix: string; store_version: number; settings_version: number;
  address: unknown; brand: unknown;
};

export function GeneralSettings() {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const q = useStoreQuery<General>(id, "/settings/store-profile");
  const [form, setForm] = useState<General | null>(null);
  useEffect(() => { if (q.data) setForm(q.data); }, [q.data]);
  const dirty = !!form && !!q.data && JSON.stringify(form) !== JSON.stringify(q.data);

  const save = useMutation({
    mutationFn: (g: General) => api<General>(storePath(id!, "/settings/store-profile"), { method: "PATCH", body: g }),
    onSuccess: (g) => {
      qc.setQueryData(["store", id, "/settings/store-profile"], g);
      qc.invalidateQueries({ queryKey: ["store", id, "summary"] });
      toast(t("common.saved"));
    },
  });

  if (q.isPending || !form) return <Page title={t("settings.general")} back={<BackToSettings />} narrow><Card><Skeleton lines={6} /></Card></Page>;
  if (q.isError) return <ErrorState error={q.error} />;
  const set = <K extends keyof General>(k: K) => (e: { target: { value: string } }) => setForm({ ...form, [k]: e.target.value });
  const err = save.error;
  const conflict = err instanceof ApiError && err.status === 409;

  return (
    <Page title={t("settings.general")} back={<BackToSettings />} narrow>
      <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate(form)} onDiscard={() => setForm(q.data!)} />
      {conflict ? <Banner tone="critical" action={<Button onClick={() => q.refetch()}>{t("common.retry")}</Button>}>{t("general.conflict")}</Banner>
        : err && <Banner tone="critical">{err.message}</Banner>}
      <Card title={t("general.details")}>
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label={t("general.name")} error={fieldError(err, "name")}><Input value={form.name} onChange={set("name")} /></Field>
          <Field label={t("general.legal_name")} error={fieldError(err, "legal_name")}><Input value={form.legal_name} onChange={set("legal_name")} /></Field>
          <Field label={t("general.contact_email")} error={fieldError(err, "contact_email")}><Input type="email" dir="ltr" value={form.contact_email} onChange={set("contact_email")} /></Field>
          <Field label={t("general.sender_name")}><Input value={form.sender_name} onChange={set("sender_name")} /></Field>
          <Field label={t("general.phone")} optional error={fieldError(err, "support_phone")}><Input type="tel" dir="ltr" value={form.support_phone} onChange={set("support_phone")} /></Field>
          <Field label={t("general.tax_no")} optional><Input value={form.tax_registration_no} onChange={set("tax_registration_no")} /></Field>
        </div>
      </Card>
      <Card title={t("general.formats")}>
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label={t("general.timezone")} error={fieldError(err, "timezone")}><Input dir="ltr" value={form.timezone} onChange={set("timezone")} /></Field>
          <Field label={t("general.currency")}><Input value={form.currency} disabled /></Field>
          <Field label={t("general.unit_system")}>
            <Select value={form.unit_system} onChange={set("unit_system")}>
              <option value="metric">{t("general.metric")}</option><option value="imperial">{t("general.imperial")}</option>
            </Select>
          </Field>
          <Field label={t("general.weight_unit")}>
            <Select value={form.weight_unit} onChange={set("weight_unit")}>{["kg", "g", "lb", "oz"].map((u) => <option key={u}>{u}</option>)}</Select>
          </Field>
        </div>
      </Card>
      <Card title={t("general.order_ids")}>
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label={t("general.prefix")}><Input dir="ltr" value={form.order_prefix} onChange={set("order_prefix")} /></Field>
          <Field label={t("general.suffix")}><Input dir="ltr" value={form.order_suffix} onChange={set("order_suffix")} /></Field>
        </div>
        <p className="mt-2 text-sm text-stone-500" dir="ltr">{form.order_prefix}1001{form.order_suffix}</p>
      </Card>
    </Page>
  );
}

// ---------- Plan ----------

export function PlanSettings() {
  const { t, money, date } = useI18n();
  const { id } = useStore();
  const q = useStoreQuery<{ subscription: Subscription; plans: Plan[] }>(id, "/billing/subscription");
  if (q.isPending) return <Page title={t("settings.plan")} back={<BackToSettings />}><Card><Skeleton /></Card></Page>;
  if (q.isError) return <ErrorState error={q.error} />;
  const { subscription: sub, plans } = q.data;
  const price = (p: Plan) => money(p.price_minor / 100, p.currency);
  return (
    <Page title={t("settings.plan")} back={<BackToSettings />}>
      <Card title={t("plan.current")}>
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-lg font-semibold">{sub.plan.name}</span>
          <Badge tone={sub.status === "trialing" ? "warning" : "success"}>{sub.status}</Badge>
        </div>
        {sub.plan.key === "development" ? <p className="text-sm text-stone-600">{t("plan.development")}</p>
          : sub.trial_ends_at && <p className="text-sm text-stone-600">{t("plan.trial_until", { date: date(sub.trial_ends_at) })}</p>}
      </Card>
      <Banner tone="info">{t("plan.paid_soon")}</Banner>
      <div className="grid gap-4 md:grid-cols-2 lg:grid-cols-4">
        {plans.map((p) => (
          <Card key={p.id} className={p.id === sub.plan.id ? "ring-2 ring-stone-900" : ""}>
            <div className="space-y-2">
              <div className="font-semibold">{p.name}</div>
              <div className="text-sm">{t("plan.per_month", { price: price(p) })}</div>
              <ul className="space-y-1 text-sm text-stone-600">
                {p.limits.staff_seats !== undefined && <li>{t("plan.staff", { n: p.limits.staff_seats })}</li>}
                {p.limits.files_gb !== undefined && <li>{t("plan.storage", { n: p.limits.files_gb })}</li>}
              </ul>
            </div>
          </Card>
        ))}
      </div>
    </Page>
  );
}

// ---------- Store status (launch) ----------

export function StoreStatus() {
  const { t } = useI18n();
  const { id, summary } = useStore();
  const qc = useQueryClient();
  const q = useStoreQuery<{ ready: boolean; blockers: string[] }>(id, "/launch");
  const launch = useMutation({
    mutationFn: () => api(storePath(id!, "/launch"), { method: "POST" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["store", id] }),
  });
  return (
    <Page title={t("settings.status")} back={<BackToSettings />} narrow>
      <Card title={t("launch.title")}>
        {q.isPending ? <Skeleton /> : q.data?.ready ? (
          <div className="space-y-3">
            <p className="text-sm">{t("launch.ready")}</p>
            <Button variant="primary" loading={launch.isPending} onClick={() => launch.mutate()}>{t("launch.button")}</Button>
          </div>
        ) : (
          <div className="space-y-2">
            <p className="text-sm">{t("launch.blocked")}</p>
            <ul className="list-disc space-y-1 ps-5 text-sm text-stone-700">
              {q.data?.blockers.map((b) => <li key={b}>{t(`launch.blocker.${b}` as Key)}</li>)}
            </ul>
          </div>
        )}
        {launch.error && <div className="mt-3"><Banner tone="critical">{launch.error.message}</Banner></div>}
      </Card>
      {summary.data?.is_development && summary.data.me.owner && <TransferCard />}
    </Page>
  );
}

function TransferCard() {
  const { t } = useI18n();
  const { id } = useStore();
  const toast = useToast();
  const [email, setEmail] = useState("");
  const [keep, setKeep] = useState(true);
  const send = useMutation({
    mutationFn: () => api(storePath(id!, "/transfers"), { body: { email, keep_collaborator: keep } }),
    onSuccess: () => { toast(t("users.transfer_sent")); setEmail(""); },
  });
  return (
    <Card title={t("users.transfer")}>
      <form className="space-y-3" onSubmit={(e) => { e.preventDefault(); send.mutate(); }}>
        <p className="text-sm text-stone-600">{t("users.transfer_hint")}</p>
        {send.error && <Banner tone="critical">{send.error.message}</Banner>}
        <Field label={t("users.transfer_email")}><Input type="email" dir="ltr" required value={email} onChange={(e) => setEmail(e.target.value)} /></Field>
        <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={keep} onChange={(e) => setKeep(e.target.checked)} />{t("users.transfer_keep")}</label>
        <Button variant="primary" type="submit" loading={send.isPending}>{t("users.transfer")}</Button>
      </form>
    </Card>
  );
}
