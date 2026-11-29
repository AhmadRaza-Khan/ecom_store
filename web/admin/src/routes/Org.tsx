// The organization admin (specs-v2/65): one place to manage a brand's stores.
import { useEffect, useState } from "react";
import { Link, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../lib/api";
import { useI18n } from "../lib/i18n";
import type { Key } from "../locales/en";
import { TopBar } from "../components/Shell";
import {
  Badge, Banner, Button, Card, EmptyState, ErrorState, Field, Input, Modal, SegmentedViews, Select, SettingCheck, Skeleton, Switch, Textarea,
  confirmDialog, fieldError, useToast,
} from "../components/ui";

type OStore = { id: string; name: string; handle: string; currency: string; status: string };
type Settings = { id: string; name: string; role: string; reporting_currency: string; fx_rates: Record<string, string>; require_mfa: boolean; stores: OStore[] };
type KPI = OStore & { access: boolean; orders: number; sales: number; converted: number; sessions: number; customers: number };
type Overview = { currency: string; stores: KPI[]; totals: { orders: number; sales: number; sessions: number; customers: number } };
type Role = { id: string; name: string; role_key: string; permissions: string[]; members: number };
type Access = { store_id: string; role_id: string; role_name: string; status: string };
type Member = { user_id: string; name: string; email: string; org_role: string; mfa_enabled: boolean; access: Access[] };
type Conflict = { field: string; source: string; target: string };
type SyncLink = {
  id: string; source_store_id: string; source_product_id: string; target_store_id: string; target_product_id?: string; title: string;
  ownership: Record<string, string>; conflicts: Conflict[]; status: string; error?: string; last_synced_at?: string;
};
type Policy = { title: string; body_html: string };
type Template = { id: string; kind: string; name: string; policies: Record<string, Policy>; version: number; pushed_at?: string };
type PushResult = { store_id: string; name: string; pushed: boolean; reason?: string };
type Column = { key: string; type: string };
type CrossReport = {
  report: { key: string; columns: Column[] }; currency: string; rows: unknown[][]; totals: unknown[];
  stores: { store_id: string; name: string; currency: string; included: boolean; reason?: string }[];
};
type AuditEntry = { id: string; actor_name: string; action: string; store_id?: string; store_name: string; metadata: Record<string, unknown>; created_at: string };

type Tab = "overview" | "members" | "roles" | "reports" | "sync" | "templates" | "audit" | "settings";

const storeRoles = ["admin", "store_manager", "orders_fulfilment", "product_manager", "marketing", "support", "accountant", "warehouse", "pos_staff"];
const policyKinds = ["refund", "privacy", "terms", "shipping", "contact", "legal"];
const reportKeys = ["sales_over_time", "sales_by_product", "sales_by_vendor", "sales_by_channel", "sales_by_type"];
const syncFields = ["title", "description", "vendor", "product_type", "category", "tags", "seo", "images", "variants", "price"];

export function OrgAdmin() {
  const { t } = useI18n();
  const { org } = useParams({ strict: false }) as { org: string };
  const settings = useQuery({ queryKey: ["org", org], queryFn: () => api<Settings>(`/admin/v1/orgs/${org}`) });
  const [tab, setTab] = useState<Tab>("overview");
  const role = settings.data?.role ?? "";
  const manager = role === "owner" || role === "admin";
  const builder = manager || role === "builder";

  const tabs: { value: Tab; label: string }[] = [
    { value: "overview", label: t("org.tab.overview") },
    { value: "members", label: t("org.tab.members") },
    { value: "roles", label: t("org.tab.roles") },
    { value: "reports", label: t("org.tab.reports") },
    ...(builder ? [{ value: "sync" as Tab, label: t("org.tab.sync") }, { value: "templates" as Tab, label: t("org.tab.templates") }] : []),
    ...(manager ? [{ value: "audit" as Tab, label: t("org.tab.audit") }, { value: "settings" as Tab, label: t("org.tab.settings") }] : []),
  ];

  return (
    <div className="min-h-full">
      <TopBar />
      <div className="mx-auto max-w-5xl space-y-4 px-4 py-8">
        {settings.isPending ? <Skeleton /> : settings.isError ? <ErrorState error={settings.error} retry={() => settings.refetch()} /> : (
          <>
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div>
                <h1 className="text-xl font-semibold">{settings.data.name}</h1>
                <p className="text-sm text-ink-muted">{t("org.subtitle", { n: settings.data.stores.length })}</p>
              </div>
              <Link to="/stores"><Button>{t("org.all_stores")}</Button></Link>
            </div>
            <SegmentedViews items={tabs} value={tab} onChange={setTab} label={t("org.title")} />
            {!settings.data.reporting_currency && manager && tab !== "settings" && (
              <Banner tone="info" action={<Button size="sm" onClick={() => setTab("settings")}>{t("org.set_currency")}</Button>}>{t("org.no_currency")}</Banner>
            )}
            {tab === "overview" && <OverviewTab org={org} />}
            {tab === "members" && <MembersTab org={org} st={settings.data} manager={manager} />}
            {tab === "roles" && <RolesTab org={org} manager={manager} />}
            {tab === "reports" && <ReportsTab org={org} st={settings.data} />}
            {tab === "sync" && <SyncTab org={org} st={settings.data} />}
            {tab === "templates" && <TemplatesTab org={org} />}
            {tab === "audit" && <AuditTab org={org} />}
            {tab === "settings" && <SettingsTab org={org} st={settings.data} />}
          </>
        )}
      </div>
    </div>
  );
}

// Check: a compact checkbox row for store and product lists.
function Check({ label, checked, onChange }: { label: string; checked: boolean; onChange: (on: boolean) => void }) {
  return (
    <label className="flex cursor-pointer items-center gap-2 rounded px-1 py-1 text-sm hover:bg-muted">
      <input type="checkbox" className="size-4 accent-brand" checked={checked} onChange={(e) => onChange(e.target.checked)} />
      <span className="truncate">{label}</span>
    </label>
  );
}

function money(v: number, currency: string, locale: string) {
  try {
    return new Intl.NumberFormat(locale, { style: "currency", currency }).format(v);
  } catch {
    return `${v.toFixed(2)} ${currency}`;
  }
}

function OverviewTab({ org }: { org: string }) {
  const { t, locale } = useI18n();
  const [days, setDays] = useState("30");
  const q = useQuery({ queryKey: ["org", org, "overview", days], queryFn: () => api<Overview>(`/admin/v1/orgs/${org}/overview?days=${days}`) });
  return (
    <Card title={t("org.overview.title")} actions={
      <Select value={days} onChange={(e) => setDays(e.target.value)} aria-label={t("org.overview.range")}>
        {["7", "30", "90"].map((d) => <option key={d} value={d}>{t("org.overview.days", { n: d })}</option>)}
      </Select>}>
      {q.isPending ? <Skeleton /> : q.isError ? <ErrorState error={q.error} retry={() => q.refetch()} /> : (
        <div className="space-y-4">
          <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
            {([
              ["org.kpi.sales", q.data.currency ? money(q.data.totals.sales, q.data.currency, locale) : "—"],
              ["org.kpi.orders", q.data.totals.orders.toLocaleString(locale)],
              ["org.kpi.sessions", q.data.totals.sessions.toLocaleString(locale)],
              ["org.kpi.customers", q.data.totals.customers.toLocaleString(locale)],
            ] as const).map(([k, v]) => (
              <div key={k} className="rounded-lg bg-muted p-3">
                <div className="text-xs text-ink-muted">{t(k)}</div>
                <div className="mt-1 text-lg font-semibold tabular-nums">{v}</div>
              </div>
            ))}
          </div>
          <div className="overflow-x-auto">
            <table className="w-full text-sm">
              <thead className="text-start text-xs text-ink-muted">
                <tr><th className="py-2 text-start">{t("org.store")}</th><th className="text-end">{t("org.kpi.orders")}</th><th className="text-end">{t("org.kpi.sales")}</th>
                  <th className="text-end">{t("org.kpi.converted", { c: q.data.currency || "—" })}</th><th className="text-end">{t("org.kpi.sessions")}</th><th className="text-end">{t("org.kpi.customers")}</th></tr>
              </thead>
              <tbody className="divide-y divide-line">
                {q.data.stores.map((s) => (
                  <tr key={s.id}>
                    <td className="py-2"><Link to="/store/$handle" params={{ handle: s.handle }} className="font-medium hover:underline">{s.name}</Link></td>
                    {s.access ? (
                      <>
                        <td className="text-end tabular-nums">{s.orders.toLocaleString(locale)}</td>
                        <td className="text-end tabular-nums">{money(s.sales, s.currency, locale)}</td>
                        <td className="text-end tabular-nums">{s.converted < 0 ? <Badge tone="warning">{t("org.no_rate")}</Badge> : money(s.converted, q.data.currency, locale)}</td>
                        <td className="text-end tabular-nums">{s.sessions.toLocaleString(locale)}</td>
                        <td className="text-end tabular-nums">{s.customers.toLocaleString(locale)}</td>
                      </>
                    ) : <td colSpan={5} className="text-end text-ink-muted">{t("org.no_access")}</td>}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}
    </Card>
  );
}

function MembersTab({ org, st, manager }: { org: string; st: Settings; manager: boolean }) {
  const { t } = useI18n();
  const qc = useQueryClient();
  const toast = useToast();
  const members = useQuery({ queryKey: ["org", org, "members"], queryFn: () => api<{ data: Member[] }>(`/admin/v1/orgs/${org}/members`) });
  const roles = useQuery({ queryKey: ["org", org, "roles"], queryFn: () => api<{ data: Role[] }>(`/admin/v1/orgs/${org}/roles`) });
  const [granting, setGranting] = useState<Member | null>(null);
  const storeName = (id: string) => st.stores.find((s) => s.id === id)?.name ?? id;
  const revoke = useMutation({
    mutationFn: ({ user, stores }: { user: string; stores?: string[] }) =>
      api(`/admin/v1/orgs/${org}/members/${user}/revoke`, { body: { store_ids: stores ?? [] } }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["org", org] }); toast(t("org.members.revoked")); },
  });
  const ask = async (m: Member, stores?: string[]) => {
    if (await confirmDialog({ title: t("org.members.revoke_title"), body: t("org.members.revoke_body", { name: m.name || m.email }), confirmLabel: t("org.members.revoke"), tone: "critical" })) {
      revoke.mutate({ user: m.user_id, stores });
    }
  };
  return (
    <Card title={t("org.members.title")} description={t("org.members.description")}>
      {members.isPending ? <Skeleton /> : members.isError ? <ErrorState error={members.error} retry={() => members.refetch()} /> : (
        <ul className="-m-2 divide-y divide-line">
          {members.data.data.map((m) => (
            <li key={m.user_id} className="space-y-2 p-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="min-w-0">
                  <div className="truncate font-medium">{m.name || m.email}</div>
                  <div className="truncate text-xs text-ink-muted" dir="ltr">{m.email}</div>
                </div>
                <div className="flex flex-wrap items-center gap-2">
                  <Badge>{t(`org.role.${m.org_role}` as Key)}</Badge>
                  {!m.mfa_enabled && <Badge tone="warning">{t("org.members.no_mfa")}</Badge>}
                  {manager && m.org_role !== "owner" && <Button size="sm" onClick={() => setGranting(m)}>{t("org.members.grant")}</Button>}
                  {manager && m.access.length > 0 && <Button size="sm" variant="plain" onClick={() => ask(m)}>{t("org.members.revoke_all")}</Button>}
                </div>
              </div>
              {m.org_role === "owner" ? <p className="text-xs text-ink-muted">{t("org.members.owner_access")}</p> : m.access.length === 0 ? (
                <p className="text-xs text-ink-muted">{t("org.members.no_stores")}</p>
              ) : (
                <div className="flex flex-wrap gap-1.5">
                  {m.access.map((a) => (
                    <span key={a.store_id} className="inline-flex items-center gap-1 rounded-full bg-muted px-2.5 py-1 text-xs">
                      {storeName(a.store_id)} · {a.role_name}
                      {a.status === "suspended" && <Badge tone="warning">{t("org.members.suspended")}</Badge>}
                      {manager && <button type="button" className="text-ink-muted hover:text-ink" aria-label={t("org.members.revoke")} onClick={() => ask(m, [a.store_id])}>×</button>}
                    </span>
                  ))}
                </div>
              )}
            </li>
          ))}
        </ul>
      )}
      {manager && <InviteForm org={org} />}
      {granting && <GrantModal org={org} st={st} member={granting} roles={roles.data?.data ?? []} onClose={() => setGranting(null)} />}
    </Card>
  );
}

function InviteForm({ org }: { org: string }) {
  const { t } = useI18n();
  const toast = useToast();
  const [email, setEmail] = useState("");
  const [role, setRole] = useState("builder");
  const invite = useMutation({
    mutationFn: () => api(`/admin/v1/organizations/${org}/invitations`, { body: { email, role } }),
    onSuccess: () => { setEmail(""); toast(t("org.members.invited")); },
  });
  return (
    <form className="mt-4 flex flex-wrap items-end gap-2 border-t border-line pt-4" onSubmit={(e) => { e.preventDefault(); invite.mutate(); }}>
      <Field label={t("org.members.invite")} error={invite.isError ? (fieldError(invite.error, "email") ?? (invite.error as Error).message) : undefined}>
        <Input type="email" dir="ltr" value={email} onChange={(e) => setEmail(e.target.value)} placeholder="name@example.com" />
      </Field>
      <Field label={t("org.members.org_role")}>
        <Select value={role} onChange={(e) => setRole(e.target.value)}>{["admin", "builder", "finance"].map((r) => <option key={r} value={r}>{t(`org.role.${r}` as Key)}</option>)}</Select>
      </Field>
      <Button type="submit" loading={invite.isPending} disabled={!email.includes("@")}>{t("org.members.send_invite")}</Button>
    </form>
  );
}

function GrantModal({ org, st, member, roles, onClose }: { org: string; st: Settings; member: Member; roles: Role[]; onClose: () => void }) {
  const { t } = useI18n();
  const qc = useQueryClient();
  const [role, setRole] = useState(member.access[0]?.role_id ?? roles[0]?.id ?? "");
  const [stores, setStores] = useState<string[]>(member.access.map((a) => a.store_id));
  const grant = useMutation({
    mutationFn: () => api(`/admin/v1/orgs/${org}/access`, { body: { user_id: member.user_id, role_id: role, store_ids: stores } }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["org", org] }); onClose(); },
  });
  return (
    <Modal open title={t("org.members.grant_title", { name: member.name || member.email })} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={grant.isPending} disabled={!role || stores.length === 0} onClick={() => grant.mutate()}>{t("common.save")}</Button></>}>
      <div className="space-y-4">
        {grant.isError && !fieldError(grant.error, "store_ids") && <ErrorState error={grant.error} />}
        {roles.length === 0 ? <Banner tone="info">{t("org.members.no_roles")}</Banner> : (
          <Field label={t("org.members.role")}>
            <Select value={role} onChange={(e) => setRole(e.target.value)}>{roles.map((r) => <option key={r.id} value={r.id}>{r.name}</option>)}</Select>
          </Field>
        )}
        <Field label={t("org.members.stores")} error={fieldError(grant.error, "store_ids")}>
          <div className="space-y-1">
            {st.stores.map((s) => (
              <Check key={s.id} label={s.name} checked={stores.includes(s.id)}
                onChange={(on) => setStores(on ? [...stores, s.id] : stores.filter((x) => x !== s.id))} />
            ))}
          </div>
        </Field>
      </div>
    </Modal>
  );
}

function RolesTab({ org, manager }: { org: string; manager: boolean }) {
  const { t } = useI18n();
  const qc = useQueryClient();
  const toast = useToast();
  const roles = useQuery({ queryKey: ["org", org, "roles"], queryFn: () => api<{ data: Role[] }>(`/admin/v1/orgs/${org}/roles`) });
  const [name, setName] = useState("");
  const [key, setKey] = useState("store_manager");
  const save = useMutation({
    mutationFn: () => api(`/admin/v1/orgs/${org}/roles`, { body: { name, role_key: key } }),
    onSuccess: () => { setName(""); qc.invalidateQueries({ queryKey: ["org", org] }); },
  });
  const del = useMutation({
    mutationFn: (id: string) => api(`/admin/v1/orgs/${org}/roles/${id}`, { method: "DELETE" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["org", org] }),
    onError: (e) => toast((e as Error).message, true),
  });
  return (
    <Card title={t("org.roles.title")} description={t("org.roles.description")}>
      {roles.isPending ? <Skeleton /> : roles.isError ? <ErrorState error={roles.error} retry={() => roles.refetch()} /> : roles.data.data.length === 0 ? (
        <EmptyState title={t("org.roles.empty")} />
      ) : (
        <ul className="-m-2 divide-y divide-line">
          {roles.data.data.map((r) => (
            <li key={r.id} className="flex items-center justify-between gap-3 p-3">
              <div>
                <div className="font-medium">{r.name}</div>
                <div className="text-xs text-ink-muted">{r.role_key ? t(`org.storerole.${r.role_key}` as Key) : t("org.roles.custom", { n: r.permissions.length })} · {t("org.roles.members", { n: r.members })}</div>
              </div>
              {manager && <Button size="sm" variant="plain" loading={del.isPending && del.variables === r.id} onClick={async () => {
                if (await confirmDialog({ title: t("org.roles.delete_title"), body: t("org.roles.delete_body"), confirmLabel: t("common.delete"), tone: "critical" })) del.mutate(r.id);
              }}>{t("common.delete")}</Button>}
            </li>
          ))}
        </ul>
      )}
      {manager && (
        <form className="mt-4 flex flex-wrap items-end gap-2 border-t border-line pt-4" onSubmit={(e) => { e.preventDefault(); save.mutate(); }}>
          <Field label={t("org.roles.name")} error={fieldError(save.error, "name")}><Input value={name} onChange={(e) => setName(e.target.value)} placeholder={t("org.roles.name_ph")} /></Field>
          <Field label={t("org.roles.store_role")}>
            <Select value={key} onChange={(e) => setKey(e.target.value)}>{storeRoles.map((k) => <option key={k} value={k}>{t(`org.storerole.${k}` as Key)}</option>)}</Select>
          </Field>
          <Button type="submit" variant="primary" loading={save.isPending} disabled={!name.trim()}>{t("org.roles.add")}</Button>
        </form>
      )}
    </Card>
  );
}

function cell(v: unknown, type: string, currency: string, locale: string) {
  if (v === null || v === undefined) return "—";
  if (type === "money" && typeof v === "number") return money(v, currency, locale);
  if (typeof v === "number") return v.toLocaleString(locale);
  return String(v);
}

function ReportsTab({ org, st }: { org: string; st: Settings }) {
  const { t, locale } = useI18n();
  const today = new Date().toISOString().slice(0, 10);
  const monthAgo = new Date(Date.now() - 29 * 86400e3).toISOString().slice(0, 10);
  const [key, setKey] = useState(reportKeys[0]);
  const [from, setFrom] = useState(monthAgo);
  const [to, setTo] = useState(today);
  const q = useQuery({
    queryKey: ["org", org, "report", key, from, to],
    queryFn: () => api<CrossReport>(`/admin/v1/orgs/${org}/reports/${key}?from=${from}&to=${to}`),
  });
  return (
    <Card title={t("org.reports.title")} description={t("org.reports.description", { c: st.reporting_currency || "—" })}>
      <div className="mb-4 flex flex-wrap items-end gap-2">
        <Field label={t("org.reports.report")}>
          <Select value={key} onChange={(e) => setKey(e.target.value)}>{reportKeys.map((k) => <option key={k} value={k}>{t(`org.report.${k}` as Key)}</option>)}</Select>
        </Field>
        <Field label={t("org.reports.from")}><Input type="date" value={from} onChange={(e) => setFrom(e.target.value)} /></Field>
        <Field label={t("org.reports.to")}><Input type="date" value={to} onChange={(e) => setTo(e.target.value)} /></Field>
      </div>
      {q.isPending ? <Skeleton /> : q.isError ? <ErrorState error={q.error} retry={() => q.refetch()} /> : (
        <div className="space-y-3">
          {q.data.stores.some((s) => !s.included) && (
            <Banner tone="warning">
              {t("org.reports.left_out")}{" "}
              {q.data.stores.filter((s) => !s.included).map((s) => `${s.name} (${t(`org.reason.${s.reason}` as Key)})`).join(", ")}
            </Banner>
          )}
          {q.data.rows.length === 0 ? <p className="text-sm text-ink-muted">{t("common.none")}</p> : (
            <div className="max-h-[32rem] overflow-auto">
              <table className="w-full text-sm">
                <thead className="sticky top-0 bg-white text-xs text-ink-muted">
                  <tr>{q.data.report.columns.map((c, i) => <th key={c.key} className={i === 0 ? "py-2 text-start" : "text-end"}>{t(`an.col.${c.key}` as Key)}</th>)}</tr>
                </thead>
                <tbody className="divide-y divide-line">
                  {q.data.rows.map((r, i) => (
                    <tr key={i}>{r.map((v, j) => <td key={j} className={j === 0 ? "py-1.5" : "text-end tabular-nums"}>{cell(v, q.data.report.columns[j]?.type ?? "", q.data.currency, locale)}</td>)}</tr>
                  ))}
                </tbody>
                <tfoot className="font-semibold">
                  <tr className="border-t border-line">{q.data.totals.map((v, j) => (
                    <td key={j} className={j === 0 ? "py-2" : "text-end tabular-nums"}>{j === 0 ? t("org.reports.total") : cell(v, q.data.report.columns[j]?.type ?? "", q.data.currency, locale)}</td>
                  ))}</tr>
                </tfoot>
              </table>
            </div>
          )}
        </div>
      )}
    </Card>
  );
}

type PItem = { id: string; title: string };

function SyncTab({ org, st }: { org: string; st: Settings }) {
  const { t, relative } = useI18n();
  const qc = useQueryClient();
  const links = useQuery({ queryKey: ["org", org, "sync"], queryFn: () => api<{ data: SyncLink[] }>(`/admin/v1/orgs/${org}/product-sync`) });
  const [creating, setCreating] = useState(false);
  const storeName = (id: string) => st.stores.find((s) => s.id === id)?.name ?? "—";
  const handle = (id: string) => st.stores.find((s) => s.id === id)?.handle ?? "";
  const resolve = useMutation({
    mutationFn: (v: { id: string; field: string; decision: string }) => api(`/admin/v1/orgs/${org}/product-sync/${v.id}/resolve`, { body: { field: v.field, decision: v.decision } }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["org", org, "sync"] }),
  });
  const remove = useMutation({
    mutationFn: (id: string) => api(`/admin/v1/orgs/${org}/product-sync/${id}`, { method: "DELETE" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["org", org, "sync"] }),
  });
  const tone = (s: string) => (s === "synced" ? "success" : s === "conflict" || s === "error" ? "warning" : "info") as "success" | "warning" | "info";
  return (
    <Card title={t("org.sync.title")} description={t("org.sync.description")} actions={st.stores.length > 1 && <Button variant="primary" onClick={() => setCreating(true)}>{t("org.sync.new")}</Button>}>
      {links.isPending ? <Skeleton /> : links.isError ? <ErrorState error={links.error} retry={() => links.refetch()} /> : links.data.data.length === 0 ? (
        <EmptyState title={t("org.sync.empty")} body={t("org.sync.empty_body")} />
      ) : (
        <ul className="-m-2 divide-y divide-line">
          {links.data.data.map((l) => (
            <li key={l.id} className="space-y-2 p-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="min-w-0">
                  <div className="truncate font-medium">{l.title}</div>
                  <div className="text-xs text-ink-muted">
                    {storeName(l.source_store_id)} → {l.target_product_id ? (
                      <Link to="/store/$handle/products/$productId" params={{ handle: handle(l.target_store_id), productId: l.target_product_id } as never} className="hover:underline">{storeName(l.target_store_id)}</Link>
                    ) : storeName(l.target_store_id)}
                    {l.last_synced_at && ` · ${t("org.sync.synced_when", { when: relative(l.last_synced_at) })}`}
                  </div>
                </div>
                <div className="flex items-center gap-2">
                  <Badge tone={tone(l.status)}>{t(`org.sync.status.${l.status}` as Key)}</Badge>
                  <Button size="sm" variant="plain" onClick={async () => {
                    if (await confirmDialog({ title: t("org.sync.remove_title"), body: t("org.sync.remove_body"), confirmLabel: t("org.sync.remove"), tone: "critical" })) remove.mutate(l.id);
                  }}>{t("org.sync.remove")}</Button>
                </div>
              </div>
              {l.error && <p className="text-xs text-red-700">{l.error}</p>}
              {l.conflicts.map((c) => (
                <div key={c.field} className="rounded-lg border border-line p-3 text-sm">
                  <div className="mb-1 font-medium">{t("org.sync.conflict", { field: t(`org.field.${c.field}` as Key) })}</div>
                  <div className="grid gap-2 sm:grid-cols-2">
                    <div><div className="text-xs text-ink-muted">{t("org.sync.source_value")}</div><div className="line-clamp-3 break-words">{c.source || "—"}</div></div>
                    <div><div className="text-xs text-ink-muted">{t("org.sync.target_value")}</div><div className="line-clamp-3 break-words">{c.target || "—"}</div></div>
                  </div>
                  <div className="mt-2 flex flex-wrap gap-2">
                    <Button size="sm" onClick={() => resolve.mutate({ id: l.id, field: c.field, decision: "source" })}>{t("org.sync.use_source")}</Button>
                    <Button size="sm" onClick={() => resolve.mutate({ id: l.id, field: c.field, decision: "target" })}>{t("org.sync.keep_target")}</Button>
                  </div>
                </div>
              ))}
            </li>
          ))}
        </ul>
      )}
      {creating && <SyncModal org={org} st={st} onClose={() => setCreating(false)} />}
    </Card>
  );
}

function SyncModal({ org, st, onClose }: { org: string; st: Settings; onClose: () => void }) {
  const { t } = useI18n();
  const qc = useQueryClient();
  const [source, setSource] = useState(st.stores[0]?.id ?? "");
  const [targets, setTargets] = useState<string[]>([]);
  const [q, setQ] = useState("");
  const [picked, setPicked] = useState<PItem[]>([]);
  const [own, setOwn] = useState<Record<string, string>>({});
  useEffect(() => { setTargets((ts) => ts.filter((x) => x !== source)); setPicked([]); }, [source]);
  const products = useQuery({
    queryKey: ["org", org, "sync-products", source, q],
    enabled: !!source,
    queryFn: () => api<{ data: PItem[] }>(`/admin/v1/stores/${source}/products?limit=20&q=${encodeURIComponent(q)}`),
  });
  const create = useMutation({
    mutationFn: () => api(`/admin/v1/orgs/${org}/product-sync`, {
      body: { source_store_id: source, target_store_ids: targets, product_ids: picked.map((p) => p.id), ownership: own },
    }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["org", org, "sync"] }); onClose(); },
  });
  const defaults: Record<string, string> = { price: "target" };
  return (
    <Modal open size="md" title={t("org.sync.new")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={create.isPending} disabled={!source || targets.length === 0 || picked.length === 0} onClick={() => create.mutate()}>{t("org.sync.start")}</Button></>}>
      <div className="space-y-4">
        {create.isError && <ErrorState error={create.error} />}
        <Field label={t("org.sync.source")}>
          <Select value={source} onChange={(e) => setSource(e.target.value)}>{st.stores.map((s) => <option key={s.id} value={s.id}>{s.name} ({s.currency})</option>)}</Select>
        </Field>
        <Field label={t("org.sync.targets")} hint={t("org.sync.targets_hint")}>
          <div className="space-y-1">
            {st.stores.filter((s) => s.id !== source).map((s) => (
              <Check key={s.id} label={`${s.name} (${s.currency})`} checked={targets.includes(s.id)}
                onChange={(on) => setTargets(on ? [...targets, s.id] : targets.filter((x) => x !== s.id))} />
            ))}
          </div>
        </Field>
        <Field label={t("org.sync.products")}>
          <div className="space-y-2">
            <Input type="search" value={q} onChange={(e) => setQ(e.target.value)} placeholder={t("org.sync.search")} aria-label={t("org.sync.search")} />
            {products.isError ? <ErrorState error={products.error} /> : (
              <div className="max-h-48 space-y-1 overflow-auto">
                {(products.data?.data ?? []).map((p) => (
                  <Check key={p.id} label={p.title} checked={picked.some((x) => x.id === p.id)}
                    onChange={(on) => setPicked(on ? [...picked, p] : picked.filter((x) => x.id !== p.id))} />
                ))}
              </div>
            )}
            {picked.length > 0 && <p className="text-xs text-ink-muted">{t("org.sync.picked", { n: picked.length })}</p>}
          </div>
        </Field>
        <Field label={t("org.sync.ownership")} hint={t("org.sync.ownership_hint")}>
          <div className="grid gap-x-4 gap-y-1 sm:grid-cols-2">
            {syncFields.map((f) => {
              const v = own[f] ?? defaults[f] ?? "source";
              return (
                <div key={f} className="flex items-center justify-between gap-2 text-sm">
                  <span>{t(`org.field.${f}` as Key)}</span>
                  <Switch label={t("org.sync.from_source", { field: t(`org.field.${f}` as Key) })} checked={v === "source"} onChange={(on) => setOwn({ ...own, [f]: on ? "source" : "target" })} />
                </div>
              );
            })}
          </div>
        </Field>
      </div>
    </Modal>
  );
}

function TemplatesTab({ org }: { org: string }) {
  const { t, date } = useI18n();
  const qc = useQueryClient();
  const toast = useToast();
  const list = useQuery({ queryKey: ["org", org, "templates"], queryFn: () => api<{ data: Template[] }>(`/admin/v1/orgs/${org}/templates`) });
  const [editing, setEditing] = useState<Template | "new" | null>(null);
  const [results, setResults] = useState<PushResult[] | null>(null);
  const push = useMutation({
    mutationFn: (id: string) => api<{ data: PushResult[] }>(`/admin/v1/orgs/${org}/templates/${id}/push`, { body: {} }),
    onSuccess: (r) => { setResults(r.data); qc.invalidateQueries({ queryKey: ["org", org, "templates"] }); toast(t("org.templates.pushed")); },
  });
  return (
    <Card title={t("org.templates.title")} description={t("org.templates.description")} actions={<Button variant="primary" onClick={() => setEditing("new")}>{t("org.templates.new")}</Button>}>
      {list.isPending ? <Skeleton /> : list.isError ? <ErrorState error={list.error} retry={() => list.refetch()} /> : list.data.data.length === 0 ? (
        <EmptyState title={t("org.templates.empty")} />
      ) : (
        <ul className="-m-2 divide-y divide-line">
          {list.data.data.map((tp) => (
            <li key={tp.id} className="flex flex-wrap items-center justify-between gap-2 p-3">
              <div>
                <div className="font-medium">{tp.name}</div>
                <div className="text-xs text-ink-muted">
                  {Object.keys(tp.policies).map((k) => t(`org.policy.${k}` as Key)).join(", ")}
                  {tp.pushed_at ? ` · ${t("org.templates.pushed_at", { when: date(tp.pushed_at) })}` : ` · ${t("org.templates.never_pushed")}`}
                </div>
              </div>
              <div className="flex gap-2">
                <Button size="sm" onClick={() => setEditing(tp)}>{t("org.templates.edit")}</Button>
                <Button size="sm" variant="primary" loading={push.isPending && push.variables === tp.id} onClick={async () => {
                  if (await confirmDialog({ title: t("org.templates.push_title"), body: t("org.templates.push_body"), confirmLabel: t("org.templates.push") })) push.mutate(tp.id);
                }}>{t("org.templates.push")}</Button>
              </div>
            </li>
          ))}
        </ul>
      )}
      {results && (
        <div className="mt-4 space-y-1 border-t border-line pt-4 text-sm">
          {results.map((r) => (
            <div key={r.store_id} className="flex items-center justify-between">
              <span>{r.name}</span>
              {r.pushed ? <Badge tone="success">{t("org.templates.done")}</Badge> : <Badge tone="warning">{r.reason === "no_access" ? t("org.reason.no_access") : r.reason}</Badge>}
            </div>
          ))}
        </div>
      )}
      {editing && <TemplateModal org={org} tpl={editing === "new" ? null : editing} onClose={() => setEditing(null)} />}
    </Card>
  );
}

function TemplateModal({ org, tpl, onClose }: { org: string; tpl: Template | null; onClose: () => void }) {
  const { t } = useI18n();
  const qc = useQueryClient();
  const [name, setName] = useState(tpl?.name ?? "");
  const [policies, setPolicies] = useState<Record<string, Policy>>(tpl?.policies ?? {});
  const [kind, setKind] = useState(policyKinds[0]);
  const save = useMutation({
    mutationFn: () => {
      const body = { name, policies: Object.fromEntries(Object.entries(policies).filter(([, p]) => p.title.trim() || p.body_html.trim())) };
      return tpl ? api(`/admin/v1/orgs/${org}/templates/${tpl.id}`, { method: "PUT", body }) : api(`/admin/v1/orgs/${org}/templates`, { body });
    },
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["org", org, "templates"] }); onClose(); },
  });
  const cur = policies[kind] ?? { title: "", body_html: "" };
  const set = (p: Partial<Policy>) => setPolicies({ ...policies, [kind]: { ...cur, ...p } });
  return (
    <Modal open size="md" title={tpl ? tpl.name : t("org.templates.new")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} disabled={!name.trim()} onClick={() => save.mutate()}>{t("common.save")}</Button></>}>
      <div className="space-y-4">
        {save.isError && !fieldError(save.error, "name") && <ErrorState error={save.error} />}
        <Field label={t("org.templates.name")} error={fieldError(save.error, "name")}><Input value={name} onChange={(e) => setName(e.target.value)} /></Field>
        <SegmentedViews items={policyKinds.map((k) => ({ value: k, label: t(`org.policy.${k}` as Key), count: policies[k]?.body_html ? "✓" : undefined }))} value={kind} onChange={setKind} />
        <Field label={t("org.templates.policy_title")}><Input value={cur.title} onChange={(e) => set({ title: e.target.value })} /></Field>
        <Field label={t("org.templates.policy_body")} hint={t("org.templates.policy_hint")}><Textarea rows={10} value={cur.body_html} onChange={(e) => set({ body_html: e.target.value })} /></Field>
      </div>
    </Modal>
  );
}

function AuditTab({ org }: { org: string }) {
  const { t, relative } = useI18n();
  const q = useQuery({ queryKey: ["org", org, "audit"], queryFn: () => api<{ data: AuditEntry[] }>(`/admin/v1/orgs/${org}/audit-log`) });
  return (
    <Card title={t("org.audit.title")} description={t("org.audit.description")}>
      {q.isPending ? <Skeleton /> : q.isError ? <ErrorState error={q.error} retry={() => q.refetch()} /> : q.data.data.length === 0 ? (
        <p className="text-sm text-ink-muted">{t("common.none")}</p>
      ) : (
        <ul className="-m-2 divide-y divide-line text-sm">
          {q.data.data.map((a) => (
            <li key={a.id} className="flex flex-wrap items-baseline justify-between gap-2 p-3">
              <span><span className="font-medium">{a.actor_name || t("org.audit.system")}</span> {t(`org.action.${a.action}` as Key)}{a.store_name ? ` · ${a.store_name}` : ""}</span>
              <span className="text-xs text-ink-muted">{relative(a.created_at)}</span>
            </li>
          ))}
        </ul>
      )}
    </Card>
  );
}

function SettingsTab({ org, st }: { org: string; st: Settings }) {
  const { t } = useI18n();
  const qc = useQueryClient();
  const toast = useToast();
  const [currency, setCurrency] = useState(st.reporting_currency || st.stores[0]?.currency || "");
  const [rates, setRates] = useState<Record<string, string>>(st.fx_rates ?? {});
  const [mfa, setMfa] = useState(st.require_mfa);
  const currencies = [...new Set(st.stores.map((s) => s.currency))];
  const save = useMutation({
    mutationFn: () => api(`/admin/v1/orgs/${org}`.concat("/settings"), {
      method: "PUT", body: { reporting_currency: currency, fx_rates: Object.fromEntries(Object.entries(rates).filter(([c, v]) => c !== currency && v.trim())), require_mfa: mfa },
    }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["org", org] }); toast(t("common.saved")); },
  });
  return (
    <Card title={t("org.settings.title")}>
      <form className="space-y-4" onSubmit={(e) => { e.preventDefault(); save.mutate(); }}>
        {save.isError && !fieldError(save.error, "reporting_currency") && !fieldError(save.error, "fx_rates") && <ErrorState error={save.error} />}
        <Field label={t("org.settings.currency")} hint={t("org.settings.currency_hint")} error={fieldError(save.error, "reporting_currency")}>
          <Input value={currency} maxLength={3} dir="ltr" className="w-28 uppercase" onChange={(e) => setCurrency(e.target.value.toUpperCase())} />
        </Field>
        <Field label={t("org.settings.rates")} hint={t("org.settings.rates_hint", { c: currency || "—" })} error={fieldError(save.error, "fx_rates")}>
          <div className="space-y-2">
            {currencies.filter((c) => c !== currency).map((c) => (
              <div key={c} className="flex items-center gap-2 text-sm" dir="ltr">
                <span className="w-20">1 {c} =</span>
                <Input inputMode="decimal" className="w-32" value={rates[c] ?? ""} onChange={(e) => setRates({ ...rates, [c]: e.target.value })} aria-label={t("org.settings.rate_for", { c })} />
                <span>{currency}</span>
              </div>
            ))}
            {currencies.filter((c) => c !== currency).length === 0 && <p className="text-sm text-ink-muted">{t("org.settings.one_currency")}</p>}
          </div>
        </Field>
        <SettingCheck label={t("org.settings.mfa")} description={t("org.settings.mfa_hint")} checked={mfa} onChange={setMfa} />
        <div className="flex justify-end"><Button type="submit" variant="primary" loading={save.isPending}>{t("common.save")}</Button></div>
      </form>
    </Card>
  );
}
