import { useEffect, useState } from "react";
import { Link, Outlet, useRouterState } from "@tanstack/react-router";
import { ChevronRight } from "lucide-react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api, ApiError, isAuthPrompt, storePath } from "../../lib/api";
import { jobDone, useJob } from "../../lib/jobs";
import { useI18n } from "../../lib/i18n";
import { useStore, useStoreQuery, type Plan, type Subscription } from "../../lib/store";
import { Badge, Banner, Button, Card, ErrorState, Field, fieldError, Input, Page, SaveBar, Select, SettingRow, SettingRows, Skeleton, useToast } from "../../components/ui";
import { settingsGroups } from "../../lib/navigation";
import { NAV_STROKE, navIcons } from "../../components/nav-icons";
import type { Key } from "../../locales/en";

// On wide screens a settings section has the grouped list beside it, so the
// back arrow is only for phones, where each section is full screen.
export function BackToSettings() {
  const { handle } = useStore();
  const { dir } = useI18n();
  return <Link to="/store/$handle/settings" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200 md:hidden" aria-label="Settings">{dir === "rtl" ? "→" : "←"}</Link>;
}

// Settings is a page inside the shell (redesign.md §7): the landing shows
// the groups as cards; a section opens with the grouped list on the start
// side (wide screens) or a back arrow (phones).
export function SettingsLayout() {
  const { t } = useI18n();
  const { handle, can } = useStore();
  const pathname = useRouterState({ select: (st) => st.location.pathname });
  const landing = /\/settings\/?$/.test(pathname);
  return (
    <div className="flex min-h-full">
      {!landing && (
        <aside className="sticky top-14 hidden h-[calc(100dvh-3.5rem)] w-60 shrink-0 self-start overflow-y-auto border-e border-line p-3 md:block">
          <Link to="/store/$handle/settings" params={{ handle }} className="block rounded-md px-2.5 pb-3 pt-1 text-sm font-semibold text-ink hover:text-brand">{t("settings.title")}</Link>
          <nav className="space-y-4 text-sm" aria-label={t("settings.title")}>
            {settingsGroups.map((g) => {
              const sections = g.sections.filter((x) => !x.perm || can(x.perm));
              if (sections.length === 0) return null;
              return (
                <div key={g.id} className="space-y-0.5">
                  <div className="px-2.5 pb-1 text-[11px] font-semibold uppercase tracking-[0.06em] text-ink-subtle">{t(g.label)}</div>
                  {sections.map((x) => {
                    const Icon = navIcons[x.icon];
                    return (
                      <Link key={x.to} to={`/store/$handle/settings${x.to}`} params={{ handle }}
                        className="flex h-8 items-center gap-2.5 rounded-lg px-2.5 text-ink-muted hover:bg-muted hover:text-ink"
                        activeProps={{ className: "bg-brand-tint font-medium !text-brand" }}>
                        <Icon className="size-4 shrink-0" strokeWidth={NAV_STROKE} aria-hidden /><span className="truncate">{t(x.label)}</span>
                      </Link>
                    );
                  })}
                </div>
              );
            })}
          </nav>
        </aside>
      )}
      <div className="min-w-0 flex-1"><Outlet /></div>
    </div>
  );
}

// /settings: the groups as cards (icon, title, description, sections).
export function SettingsIndex() {
  const { t } = useI18n();
  const { handle, can } = useStore();
  return (
    <Page title={t("settings.title")} description={t("settings.landing_hint")}>
      <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
        {settingsGroups.map((g) => {
          const sections = g.sections.filter((x) => !x.perm || can(x.perm));
          if (sections.length === 0) return null;
          const Icon = navIcons[g.icon];
          return (
            <section key={g.id} className="surface flex flex-col p-5">
              <div className="flex items-start gap-3">
                <span className="flex size-10 shrink-0 items-center justify-center rounded-xl bg-brand-tint text-brand" aria-hidden>
                  <Icon className="size-5" strokeWidth={NAV_STROKE} />
                </span>
                <div className="min-w-0">
                  <h2 className="text-lg font-semibold text-ink">{t(g.label)}</h2>
                  <p className="text-[13px] text-ink-muted">{t(g.hint)}</p>
                </div>
              </div>
              <ul className="mt-4 divide-y divide-line border-t border-line">
                {sections.map((x) => {
                  const SIcon = navIcons[x.icon];
                  return (
                    <li key={x.to}>
                      <Link to={`/store/$handle/settings${x.to}`} params={{ handle }} className="group flex items-center gap-3 py-2.5 text-sm">
                        <SIcon className="size-4 shrink-0 text-ink-muted group-hover:text-brand" strokeWidth={NAV_STROKE} aria-hidden />
                        <span className="min-w-0 flex-1">
                          <span className="block font-medium text-ink group-hover:text-brand">{t(x.label)}</span>
                          <span className="block truncate text-xs text-ink-muted">{t(x.hint)}</span>
                        </span>
                        <ChevronRight className="size-4 shrink-0 text-ink-subtle rtl:-scale-x-100" aria-hidden />
                      </Link>
                    </li>
                  );
                })}
              </ul>
            </section>
          );
        })}
      </div>
      <p className="text-sm text-ink-muted">{t("settings.other")}</p>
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
  const q = useStoreQuery<General>(id, "/settings/general");
  const [form, setForm] = useState<General | null>(null);
  useEffect(() => { if (q.data) setForm(q.data); }, [q.data]);
  const dirty = !!form && !!q.data && JSON.stringify(form) !== JSON.stringify(q.data);

  const save = useMutation({
    mutationFn: (g: General) => api<General>(storePath(id!, "/settings/general"), { method: "PATCH", body: g }),
    onSuccess: (g) => {
      qc.setQueryData(["store", id, "/settings/general"], g);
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
        <SettingRows>
          <SettingRow label={t("general.name")} error={fieldError(err, "name")}><Input value={form.name} onChange={set("name")} /></SettingRow>
          <SettingRow label={t("general.legal_name")} error={fieldError(err, "legal_name")}><Input value={form.legal_name} onChange={set("legal_name")} /></SettingRow>
          <SettingRow label={t("general.contact_email")} error={fieldError(err, "contact_email")}><Input type="email" dir="ltr" value={form.contact_email} onChange={set("contact_email")} /></SettingRow>
          <SettingRow label={t("general.sender_name")}><Input value={form.sender_name} onChange={set("sender_name")} /></SettingRow>
          <SettingRow label={t("general.phone")} optional error={fieldError(err, "support_phone")}><Input type="tel" dir="ltr" value={form.support_phone} onChange={set("support_phone")} /></SettingRow>
          <SettingRow label={t("general.tax_no")} optional><Input value={form.tax_registration_no} onChange={set("tax_registration_no")} /></SettingRow>
        </SettingRows>
      </Card>
      <Card title={t("general.formats")}>
        <SettingRows>
          <SettingRow label={t("general.timezone")} error={fieldError(err, "timezone")}><Input dir="ltr" value={form.timezone} onChange={set("timezone")} /></SettingRow>
          <SettingRow label={t("general.currency")}><Input value={form.currency} disabled /></SettingRow>
          <SettingRow label={t("general.unit_system")}>
            <Select value={form.unit_system} onChange={set("unit_system")}>
              <option value="metric">{t("general.metric")}</option><option value="imperial">{t("general.imperial")}</option>
            </Select>
          </SettingRow>
          <SettingRow label={t("general.weight_unit")}>
            <Select value={form.weight_unit} onChange={set("weight_unit")}>{["kg", "g", "lb", "oz"].map((u) => <option key={u}>{u}</option>)}</Select>
          </SettingRow>
        </SettingRows>
      </Card>
      <Card title={t("general.order_ids")}>
        <SettingRows>
          <SettingRow label={t("general.prefix")}><Input dir="ltr" value={form.order_prefix} onChange={set("order_prefix")} /></SettingRow>
          <SettingRow label={t("general.suffix")}><Input dir="ltr" value={form.order_suffix} onChange={set("order_suffix")} /></SettingRow>
        </SettingRows>
        <p className="pt-4 text-sm text-ink-muted" dir="ltr">{form.order_prefix}1001{form.order_suffix}</p>
      </Card>
    </Page>
  );
}

// ---------- Plan ----------

export function PlanSettings() {
  const { t, money, date, locale } = useI18n();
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
          <Card key={p.id} className={p.id === sub.plan.id ? "ring-2 ring-brand" : ""}>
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
        {/* Enterprise is priced by quote: the website's contact form, topic preselected. */}
        <Card>
          <div className="space-y-2">
            <div className="font-semibold">{t("plan.enterprise")}</div>
            <div className="text-sm">{t("plan.enterprise_price")}</div>
            <p className="text-sm text-stone-600">{t("plan.enterprise_body")}</p>
            <a href={`https://sooquna.com${locale === "ar" ? "/ar" : ""}/contact?topic=enterprise`} target="_blank" rel="noreferrer"
              className="inline-flex text-sm font-medium text-brand hover:underline">{t("plan.enterprise_cta")}</a>
          </div>
        </Card>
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
      {summary.data?.me.owner && <ExportCard />}
      {summary.data?.is_development && summary.data.me.owner && <TransferCard />}
    </Page>
  );
}

// ExportCard: the owner's full store export (specs 34 §5), built in the
// background; the download link is fetched when it's ready.
function ExportCard() {
  const { t } = useI18n();
  const { id } = useStore();
  const [jobId, setJobId] = useState<string | null>(null);
  const job = useJob(id, jobId);
  const start = useMutation({
    mutationFn: () => api<{ job_id: string }>(storePath(id!, "/store-exports"), { method: "POST" }),
    onSuccess: (r) => setJobId(r.job_id),
  });
  const save = useMutation({
    mutationFn: async () => {
      const { url } = await api<{ url: string }>(storePath(id!, `/store-exports/${jobId}/download`));
      window.location.assign(url);
    },
  });
  const running = !!jobId && !jobDone(job.data);
  return (
    <Card title={t("export.store_title")}>
      <div className="space-y-3">
        <p className="text-sm text-stone-600">{t("export.store_hint")}</p>
        {start.error && !isAuthPrompt(start.error) && <Banner tone="critical">{start.error.message}</Banner>}
        {save.error && <Banner tone="critical">{save.error.message}</Banner>}
        {job.data?.status === "failed" && <Banner tone="critical">{t("export.store_failed")}</Banner>}
        {running && <p className="text-sm text-stone-600" role="status">{t("export.store_preparing", { done: job.data?.progress ?? 0, total: job.data?.total ?? 0 })}</p>}
        {job.data?.status === "succeeded"
          ? <Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("export.download")}</Button>
          : <Button variant="primary" loading={start.isPending || running} onClick={() => start.mutate()}>{t("export.store_start")}</Button>}
      </div>
    </Card>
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
