// Settings › Apps and API (specs 30): custom apps with their access,
// tokens, credentials, usage and webhooks; connected (partner) apps
// installed by OAuth; and the install consent screen.
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { Link, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Activity, BadgePercent, BookOpen, Boxes, ChartNoAxesCombined, Check, ExternalLink, FileText, Gift, Globe, Images, KeyRound, Languages,
  MoreHorizontal, Newspaper, Package, Palette, Plug, ReceiptText, ShieldAlert, Shapes, Truck, Undo2, UsersRound, Warehouse, type LucideIcon,
} from "lucide-react";
import { api, ApiError, isAuthPrompt, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore, type ChooserStore } from "../../lib/store";
import {
  accessOf, RESOURCE_GROUPS, resourceOf, SPECIAL_SCOPES, useApiCatalog, withAccess, type Access, type App, type Catalog, type InstallInfo, type Token,
} from "../../lib/apps";
import { LineChart } from "../../components/charts";
import { MenuButton } from "../../components/FilterPill";
import { Segmented } from "../../components/Picker";
import { TopBar } from "../../components/Shell";
import {
  Badge, Banner, Button, Card, confirmDialog, cx, EmptyState, ErrorState, Field, fieldError, Input, Modal, Page, SaveBar, SegmentedViews, SettingRow, SettingRows, Skeleton, Switch, useToast,
} from "../../components/ui";
import { BackToSettings } from "./Settings";
import { CopyValue, VersionPicker, WebhooksCard } from "./Webhooks";
import type { Key } from "../../locales/en";

const RESOURCE_ICONS: Record<string, LucideIcon> = {
  products: Package, inventory: Boxes, locations: Warehouse, metaobjects: Shapes, files: Images, orders: ReceiptText, draft_orders: FileText,
  fulfillments: Truck, returns: Undo2, shipping: Truck, customers: UsersRound, discounts: BadgePercent, gift_cards: Gift, content: Newspaper,
  themes: Palette, translations: Languages, markets: Globe, reports: ChartNoAxesCombined,
};

// scopeLabel names a scope in the UI language ("read_products" → "Products").
export function useScopeLabel() {
  const { t } = useI18n();
  return (scope: string) => t(`apps.scope.${SPECIAL_SCOPES[scope] ?? resourceOf(scope)}` as Key);
}

// AppIcon: the app's initial on a tinted tile (apps have no logo yet).
function AppIcon({ name, kind, size = "md" }: { name: string; kind: App["kind"]; size?: "md" | "lg" }) {
  return (
    <span aria-hidden className={cx("flex shrink-0 items-center justify-center rounded-lg font-semibold ring-1",
      size === "lg" ? "size-10 text-base" : "size-9 text-sm",
      kind === "partner" ? "bg-info-bg text-info ring-info/15" : "bg-brand-tint text-brand ring-brand/15")}>
      {(name.trim()[0] ?? "?").toUpperCase()}
    </span>
  );
}

// accessSummary: "Products, Orders and 3 more" style, in the UI language.
function useAccessSummary() {
  const { t } = useI18n();
  const label = useScopeLabel();
  return (scopes: string[]) => {
    const names = [...new Set(scopes.map(label))];
    if (names.length === 0) return t("apps.no_access");
    if (names.length <= 2) return names.join(t("apps.list_sep"));
    return t("apps.access_more", { first: names.slice(0, 2).join(t("apps.list_sep")), count: names.length - 2 });
  };
}

// ---------- list ----------

export function AppsSettings() {
  const { t, date } = useI18n();
  const { id, handle } = useStore();
  const navigate = useNavigate();
  const qc = useQueryClient();
  const list = useQuery({ queryKey: ["store", id, "/apps"], enabled: !!id, queryFn: () => api<{ data: App[] }>(storePath(id!, "/apps")) });
  const catalog = useApiCatalog(id);
  const summary = useAccessSummary();
  const [creating, setCreating] = useState(false);
  const apps = list.data?.data ?? [];
  const create = <Button variant="primary" onClick={() => setCreating(true)}>{t("apps.create")}</Button>;
  const docs = catalog.data?.docs_url
    ? <a href={catalog.data.docs_url} target="_blank" rel="noreferrer"><Button><BookOpen className="size-4" />{t("apps.docs")}</Button></a> : null;
  const open = (a: App) => void navigate({ to: "/store/$handle/settings/apps/$appId", params: { handle, appId: a.id } });
  return (
    <Page title={t("apps.title")} description={t("apps.description")} back={<BackToSettings />} actions={<>{docs}
      <Link to="/store/$handle/settings/apps/graphql" params={{ handle }}><Button>{t("gql.title")}</Button></Link>{apps.length > 0 && create}</>}>
      {list.isError ? <ErrorState error={list.error} retry={() => list.refetch()} /> : list.isPending ? <Card><Skeleton lines={4} /></Card> : apps.length === 0 ? (
        <Card><EmptyState icon={<Plug />} title={t("apps.empty")} body={t("apps.empty_body")} action={create} /></Card>
      ) : (
        <section className="surface overflow-hidden">
          <div className="overflow-x-auto">
            <table className="data-table w-full text-sm">
              <thead>
                <tr>
                  <th className="px-5 text-start">{t("apps.col.app")}</th>
                  <th className="px-3 text-start">{t("apps.col.access")}</th>
                  <th className="px-3 text-start">{t("apps.col.installed")}</th>
                  <th className="px-5 text-start">{t("apps.col.status")}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line">
                {apps.map((a) => (
                  <tr key={a.id} className="cursor-pointer" onClick={() => open(a)}>
                    <td className="px-5 py-2.5">
                      <Link to="/store/$handle/settings/apps/$appId" params={{ handle, appId: a.id }} className="flex items-center gap-3" onClick={(e) => e.stopPropagation()}>
                        <AppIcon name={a.name} kind={a.kind} />
                        <span className="min-w-0">
                          <span className="block truncate font-medium text-ink">{a.name}</span>
                          <span className="block max-w-[16rem] truncate text-xs text-ink-muted">{t(`apps.kind.${a.kind}`)}{a.developer_email && <> · <span dir="ltr">{a.developer_email}</span></>}</span>
                        </span>
                      </Link>
                    </td>
                    <td className="max-w-[14rem] px-3 py-2.5"><span className="block truncate text-ink-muted">{summary(a.scopes)}</span>
                      {a.webhooks > 0 && <span className="block text-xs text-ink-subtle">{t("apps.webhooks_count", { count: a.webhooks })}</span>}</td>
                    <td className="whitespace-nowrap px-3 py-2.5 text-ink-muted">{date(a.installed_at)}</td>
                    <td className="px-5 py-2.5"><Badge tone={a.status === "active" ? "success" : "neutral"}>{t(`apps.status.${a.status}`)}</Badge></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </section>
      )}
      {catalog.data && <DeveloperCard c={catalog.data} />}
      {creating && <CreateAppSheet onClose={() => setCreating(false)} onCreated={(a) => {
        setCreating(false);
        if (a.tokens[0]?.value) qc.setQueryData(["new-app-token", a.id], a.tokens[0]);
        void list.refetch();
        void navigate({ to: "/store/$handle/settings/apps/$appId", params: { handle, appId: a.id }, search: { tab: "configuration" } });
      }} />}
    </Page>
  );
}

function DeveloperCard({ c }: { c: Catalog }) {
  const { t } = useI18n();
  const rows: [string, string, string][] = [
    [t("apps.admin_api"), t("apps.admin_api_hint"), `${c.api_url}/admin/api/${c.current}`],
    [t("apps.storefront_api"), t("apps.storefront_api_hint"), `${c.api_url}/api/storefront/${c.current}`],
    [t("apps.openapi"), t("apps.openapi_hint"), `${c.api_url}/admin/api/${c.current}/openapi.json`],
  ];
  return (
    <Card title={t("apps.endpoints")} description={t("apps.endpoints_hint")}>
      <div className="-my-5 divide-y divide-line">
        {rows.map(([label, hint, value]) => (
          <div key={label} className="grid gap-x-8 gap-y-2 py-4 md:grid-cols-[minmax(0,2fr)_minmax(0,3fr)] md:items-center">
            <div><p className="text-sm font-medium text-ink">{label}</p><p className="text-[13px] text-ink-muted">{hint}</p></div>
            <CopyValue value={value} />
          </div>
        ))}
      </div>
    </Card>
  );
}

function CreateAppSheet({ onClose, onCreated }: { onClose: () => void; onCreated: (a: App) => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const [f, setF] = useState({ name: "", developer_email: "" });
  const save = useMutation({ mutationFn: () => api<App>(storePath(id!, "/apps"), { body: { ...f, scopes: [] } }), onSuccess: onCreated });
  const err = save.error;
  return (
    <Modal open variant="sheet" title={t("apps.create")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("apps.create_action")}</Button></>}>
      <form className="space-y-5" onSubmit={(e) => { e.preventDefault(); save.mutate(); }}>
        <p className="text-[13px] text-ink-muted">{t("apps.create_hint")}</p>
        {err && !(err instanceof ApiError && err.errors.length) && !isAuthPrompt(err) && <Banner tone="critical">{err.message}</Banner>}
        <Field label={t("apps.name")} hint={t("apps.name_hint")} error={fieldError(err, "name")}>
          <Input value={f.name} maxLength={100} autoFocus onChange={(e) => setF({ ...f, name: e.target.value })} placeholder={t("apps.name_placeholder")} />
        </Field>
        <Field label={t("apps.developer_email")} hint={t("apps.developer_email_hint")} optional error={fieldError(err, "developer_email")}>
          <Input type="email" dir="ltr" value={f.developer_email} onChange={(e) => setF({ ...f, developer_email: e.target.value })} />
        </Field>
        <button type="submit" hidden />
      </form>
    </Modal>
  );
}

// ---------- access matrix ----------

function AccessMatrix({ catalog, value, onChange, disabled }: { catalog: Catalog; value: string[]; onChange: (v: string[]) => void; disabled?: boolean }) {
  const { t } = useI18n();
  const known = new Map(catalog.scopes.filter((s) => !s.special).map((s) => [s.key, s]));
  const levels = (readOnly: boolean) => [
    { value: "none" as Access, label: t("apps.access.none") },
    { value: "read" as Access, label: t("apps.access.read") },
    ...(readOnly ? [] : [{ value: "write" as Access, label: t("apps.access.write") }]),
  ];
  return (
    <div className="space-y-6">
      {RESOURCE_GROUPS.map((g) => {
        const rows = g.resources.filter((r) => known.has(r));
        if (rows.length === 0) return null;
        const granted = rows.filter((r) => accessOf(value, r) !== "none").length;
        return (
          <div key={g.id}>
            <div className="mb-2 flex items-center justify-between">
              <h3 className="text-xs font-semibold uppercase tracking-wide text-ink-subtle">{t(`apps.group.${g.id}` as Key)}</h3>
              {granted > 0 && <span className="text-xs text-ink-muted">{t("apps.granted", { count: granted })}</span>}
            </div>
            <ul className="divide-y divide-line overflow-hidden rounded-lg border border-line">
              {rows.map((r) => {
                const Icon = RESOURCE_ICONS[r] ?? Activity;
                const a = accessOf(value, r);
                return (
                  <li key={r} className={cx("flex flex-wrap items-center gap-x-4 gap-y-2 px-4 py-3 sm:flex-nowrap", a !== "none" && "bg-brand-tint/40")}>
                    <span className={cx("flex size-8 shrink-0 items-center justify-center rounded-lg ring-1", a === "none" ? "bg-subtle text-ink-muted ring-line" : "bg-white text-brand ring-brand/20")}>
                      <Icon className="size-4" strokeWidth={1.75} />
                    </span>
                    <span className="min-w-0 flex-1 basis-56">
                      <span className="block text-sm font-medium text-ink">{t(`apps.scope.${r}` as Key)}</span>
                      <span className="block text-[13px] text-ink-muted">{t(`apps.scope_desc.${r}` as Key)}</span>
                    </span>
                    <Segmented size="sm" label={t(`apps.scope.${r}` as Key)} disabled={disabled} value={a} options={levels(!!known.get(r)?.read_only)}
                      onChange={(v) => onChange(withAccess(value, r, v))} />
                  </li>
                );
              })}
            </ul>
          </div>
        );
      })}
    </div>
  );
}

function SensitiveData({ value, onChange, disabled }: { value: string[]; onChange: (v: string[]) => void; disabled?: boolean }) {
  const { t } = useI18n();
  return (
    <div className="-my-5 divide-y divide-line">
      {Object.entries(SPECIAL_SCOPES).map(([scope, k]) => (
        <div key={scope} className="flex items-start justify-between gap-6 py-4">
          <span className="flex min-w-0 items-start gap-3">
            <ShieldAlert className="mt-0.5 size-4 shrink-0 text-warning" />
            <span><span className="block text-sm font-medium text-ink">{t(`apps.scope.${k}` as Key)}</span>
              <span className="block text-[13px] text-ink-muted">{t(`apps.scope_desc.${k}` as Key)}</span></span>
          </span>
          <Switch label={t(`apps.scope.${k}` as Key)} disabled={disabled} checked={value.includes(scope)}
            onChange={(on) => onChange(on ? [...value, scope] : value.filter((x) => x !== scope))} />
        </div>
      ))}
    </div>
  );
}

// ---------- detail ----------

type UsageDay = { day: string; requests: number; errors: number };
export type AppTab = "overview" | "configuration" | "credentials" | "webhooks";
const TABS: AppTab[] = ["overview", "configuration", "credentials", "webhooks"];

export function AppDetail() {
  const { t, date } = useI18n();
  const { id, handle } = useStore();
  const { appId } = useParams({ strict: false }) as { appId: string };
  const search = useSearch({ strict: false }) as { tab?: AppTab };
  const tab: AppTab = TABS.includes(search.tab as AppTab) ? search.tab! : "overview";
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "/apps", appId];
  const q = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<App>(storePath(id!, `/apps/${appId}`)) });
  const [fresh, setFresh] = useState<Token | null>(() => qc.getQueryData<Token>(["new-app-token", appId]) ?? null);
  useEffect(() => { qc.removeQueries({ queryKey: ["new-app-token", appId] }); }, [qc, appId]);
  const setTab = (next: AppTab) => void navigate({ to: "/store/$handle/settings/apps/$appId", params: { handle, appId }, search: { tab: next }, replace: true });
  const uninstall = useMutation({
    mutationFn: () => api(storePath(id!, `/apps/${appId}`), { method: "DELETE" }),
    onSuccess: () => {
      toast(t("apps.uninstalled"));
      void qc.invalidateQueries({ queryKey: ["store", id, "/apps"] });
      void navigate({ to: "/store/$handle/settings/apps", params: { handle } });
    },
    onError: (e) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const back = <Link to="/store/$handle/settings/apps" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-subtle" aria-label={t("apps.title")}>←</Link>;
  if (q.isError) return <Page title={t("apps.title")} back={back}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!q.data) return <Page title="…" back={back}><Card><Skeleton lines={6} /></Card></Page>;
  const a = q.data;
  const active = a.status === "active";
  return (
    <Page back={back}
      title={<span className="flex items-center gap-3"><AppIcon name={a.name} kind={a.kind} size="lg" /><span className="truncate">{a.name}</span>
        <Badge tone={active ? "success" : "neutral"}>{t(`apps.status.${a.status}`)}</Badge></span>}
      description={<>{t(`apps.kind.${a.kind}`)} · {t("apps.installed_on", { date: date(a.installed_at) })}{a.developer_email && <> · <span dir="ltr">{a.developer_email}</span></>}</>}
      actions={active ? (
        <MenuButton label={<><MoreHorizontal className="size-4" />{t("apps.more")}</>}>
          {(close) => (
            <button type="button" role="menuitem" className="w-full rounded-md px-2.5 py-1.5 text-start text-sm text-danger hover:bg-subtle" onClick={async () => {
              close();
              if (await confirmDialog({ title: t("apps.uninstall_title", { name: a.name }), body: t("apps.uninstall_body"), tone: "critical", confirmLabel: t("apps.uninstall") })) uninstall.mutate();
            }}>{t("apps.uninstall")}</button>
          )}
        </MenuButton>
      ) : undefined}>
      {!active && <Banner tone="warning">{t("apps.uninstalled_banner", { date: date(a.uninstalled_at ?? a.created_at) })}</Banner>}
      <SegmentedViews label={t("apps.title")} value={tab} onChange={setTab} items={TABS.map((x) => ({ value: x, label: t(`apps.tab.${x}`) }))} />
      {tab === "overview" && <Overview app={a} onTab={setTab} />}
      {tab === "configuration" && <Configuration app={a} onSaved={(x) => { qc.setQueryData(key, x); void qc.invalidateQueries({ queryKey: ["store", id, "/apps"], exact: true }); }} />}
      {tab === "credentials" && <Credentials app={a} onFresh={setFresh} />}
      {tab === "webhooks" && <WebhooksCard app={a} disabled={!active} onShowCredentials={a.kind === "custom" ? () => setTab("credentials") : undefined} />}
      {fresh?.value && <TokenModal token={fresh} onClose={() => setFresh(null)} />}
    </Page>
  );
}

function Stat({ label, value, sub, tone }: { label: string; value: ReactNode; sub?: ReactNode; tone?: "danger" }) {
  return (
    <div className="surface p-4">
      <p className="text-xs text-ink-muted">{label}</p>
      <p className={cx("mt-1 text-xl font-semibold tabular-nums text-ink", tone === "danger" && "text-danger")}>{value}</p>
      {sub && <p className="mt-0.5 truncate text-xs text-ink-subtle">{sub}</p>}
    </div>
  );
}

function Overview({ app, onTab }: { app: App; onTab: (t: AppTab) => void }) {
  const { t, date, num, relative } = useI18n();
  const { id } = useStore();
  const label = useScopeLabel();
  const usage = useQuery({ queryKey: ["store", id, "/apps", app.id, "usage"], enabled: !!id,
    queryFn: () => api<{ data: UsageDay[] }>(storePath(id!, `/apps/${app.id}/usage`)) });
  const days = useMemo(() => usage.data?.data ?? [], [usage.data]);
  const total = days.reduce((n, d) => n + d.requests, 0);
  const failed = days.reduce((n, d) => n + d.errors, 0);
  const lastUsed = app.tokens.filter((x) => !x.revoked_at && x.last_used_at).map((x) => x.last_used_at!).sort().pop();
  const editable = app.kind === "custom" && app.status === "active";
  const points = useMemo(() => {
    // 30 days ending today, zeros where nothing was logged.
    const by = new Map(days.map((d) => [d.day, d.requests]));
    return Array.from({ length: 30 }, (_, i) => {
      const k = new Date(Date.now() - (29 - i) * 864e5).toISOString().slice(0, 10);
      return { label: date(k + "T12:00:00", { month: "short", day: "numeric" }), value: by.get(k) ?? 0 };
    });
  }, [days, date]);
  return (
    <div className="space-y-6">
      <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <Stat label={t("apps.stat.requests")} value={num(total)} sub={t("apps.last_30")} />
        <Stat label={t("apps.stat.failed")} value={num(failed)} tone={failed > 0 ? "danger" : undefined}
          sub={total > 0 ? t("apps.stat.rate", { pct: num(Math.round((failed / total) * 1000) / 10) }) : t("apps.last_30")} />
        <Stat label={t("apps.stat.last_used")} value={lastUsed ? relative(lastUsed) : "—"} sub={lastUsed ? date(lastUsed, { dateStyle: "medium", timeStyle: "short" }) : t("apps.token_never_used")} />
        <Stat label={t("apps.stat.webhooks")} value={num(app.webhooks)} sub={<span dir="ltr" className="font-mono">{app.api_version}</span>} />
      </div>
      <div className="grid gap-6 lg:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]">
        <Card title={t("apps.usage")}>
          {usage.isPending ? <Skeleton /> : <LineChart points={points} format={num} label={t("apps.usage_requests")} height={200} />}
        </Card>
        <Card title={t("apps.access")} actions={<Button size="sm" variant="plain" onClick={() => onTab("configuration")}>{t(editable ? "apps.edit" : "apps.view")}</Button>}>
          {app.scopes.length === 0 ? (
            <div className="space-y-3">
              <p className="text-sm text-ink-muted">{t("apps.no_access_yet")}</p>
              {editable && <Button size="sm" variant="primary" onClick={() => onTab("configuration")}>{t("apps.configure")}</Button>}
            </div>
          ) : (
            <ul className="-my-1.5 divide-y divide-line text-sm">
              {app.scopes.map((s) => (
                <li key={s} className="flex items-center justify-between gap-2 py-2">
                  <span className="text-ink">{label(s)}</span>
                  <span className="text-xs text-ink-muted">{t(s.startsWith("write_") ? "apps.access.write" : "apps.access.read")}</span>
                </li>
              ))}
            </ul>
          )}
        </Card>
      </div>
    </div>
  );
}

function Configuration({ app, onSaved }: { app: App; onSaved: (a: App) => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const toast = useToast();
  const catalog = useApiCatalog(id);
  const initial = useMemo(() => ({ scopes: [...app.scopes].sort(), api_version: app.api_version, name: app.name, developer_email: app.developer_email }), [app]);
  const [f, setF] = useState(initial);
  useEffect(() => setF(initial), [initial]);
  const dirty = JSON.stringify({ ...f, scopes: [...f.scopes].sort() }) !== JSON.stringify(initial);
  const save = useMutation({
    mutationFn: () => api<App>(storePath(id!, `/apps/${app.id}`), { method: "PUT", body: { ...f, version: app.version } }),
    onSuccess: (x) => { onSaved(x); toast(t("apps.saved")); },
  });
  const err = save.error;
  const partner = app.kind === "partner";
  const locked = partner || app.status !== "active";
  if (!catalog.data) return <Card><Skeleton lines={6} /></Card>;
  return (
    <div className="space-y-6 pb-16">
      {err && !(err instanceof ApiError && err.errors.length) && !isAuthPrompt(err) && <Banner tone="critical">{err.message}</Banner>}
      {partner && <Banner tone="info">{t("apps.scopes_readonly")}</Banner>}
      <Card title={t("apps.admin_access")} description={t("apps.access_hint")}>
        {fieldError(err, "scopes") && <div className="mb-4"><Banner tone="critical">{fieldError(err, "scopes")}</Banner></div>}
          <AccessMatrix catalog={catalog.data} value={f.scopes} disabled={locked} onChange={(scopes) => setF({ ...f, scopes })} />
      </Card>
      <Card title={t("apps.special")} description={t("apps.special_hint")}>
        <SensitiveData value={f.scopes} disabled={locked} onChange={(scopes) => setF({ ...f, scopes })} />
      </Card>
      <Card title={t("apps.details")}>
        <SettingRows>
          {!partner && <SettingRow label={t("apps.name")} description={t("apps.name_hint")} error={fieldError(err, "name")}>
            <Input value={f.name} maxLength={100} disabled={locked} onChange={(e) => setF({ ...f, name: e.target.value })} />
          </SettingRow>}
          {!partner && <SettingRow label={t("apps.developer_email")} description={t("apps.developer_email_hint")} optional error={fieldError(err, "developer_email")}>
            <Input type="email" dir="ltr" disabled={locked} value={f.developer_email} onChange={(e) => setF({ ...f, developer_email: e.target.value })} />
          </SettingRow>}
          <SettingRow group label={t("apps.api_version")} description={t("apps.api_version_hint")} error={fieldError(err, "api_version")}>
            <VersionPicker catalog={catalog.data} value={f.api_version} disabled={app.status !== "active"} onChange={(api_version) => setF({ ...f, api_version })} />
          </SettingRow>
        </SettingRows>
      </Card>
      <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setF(initial)} />
    </div>
  );
}

function Credentials({ app, onFresh }: { app: App; onFresh: (t: Token) => void }) {
  const { t, date } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [secret, setSecret] = useState<string | null>(null);
  const key = ["store", id, "/apps", app.id];
  const refresh = () => void qc.invalidateQueries({ queryKey: key });
  const onError = (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); };
  const issue = useMutation({
    mutationFn: (body: { kind: string; rotate?: boolean }) => api<Token>(storePath(id!, `/apps/${app.id}/tokens`), { body }),
    onSuccess: (tok) => { onFresh(tok); refresh(); }, onError,
  });
  const revoke = useMutation({
    mutationFn: (tokenId: string) => api(storePath(id!, `/apps/${app.id}/tokens/${tokenId}/revoke`), { method: "POST" }),
    onSuccess: () => { toast(t("apps.revoked")); refresh(); }, onError,
  });
  const creds = useMutation({
    mutationFn: (rotate: boolean) => api<{ client_id: string; client_secret: string }>(storePath(id!, `/apps/${app.id}/credentials`), { body: { rotate } }),
    onSuccess: (c, rotate) => { setSecret(c.client_secret); if (rotate) toast(t("apps.secret_rotated")); }, onError,
  });
  const active = app.status === "active";
  const custom = app.kind === "custom";
  const tokens = app.tokens.filter((x) => !x.revoked_at);
  return (
    <div className="space-y-6">
      <Card title={t("apps.tokens")} description={t("apps.tokens_hint")}
        actions={active ? <div className="flex flex-wrap gap-2">
          {custom && <Button size="sm" onClick={async () => {
            if (await confirmDialog({ title: t("apps.rotate_admin"), body: t("apps.rotate_admin_body"), confirmLabel: t("apps.rotate_admin"), tone: "critical" })) issue.mutate({ kind: "admin", rotate: true });
          }}>{t("apps.rotate_admin")}</Button>}
          <Button size="sm" onClick={() => issue.mutate({ kind: "storefront" })} loading={issue.isPending && issue.variables?.kind === "storefront"}>{t("apps.add_storefront")}</Button>
        </div> : undefined}>
        {tokens.length === 0 ? <p className="text-sm text-ink-muted">{t("apps.no_tokens")}</p> : (
          <div className="-mx-5 -mt-1 overflow-x-auto border-y border-line">
            <table className="data-table w-full text-sm">
              <thead>
                <tr>
                  <th className="px-5 text-start">{t("apps.col.token")}</th>
                  <th className="px-3 text-start">{t("apps.col.created")}</th>
                  <th className="px-3 text-start">{t("apps.col.last_used")}</th>
                  <th className="w-24 px-5"><span className="sr-only">{t("wh.actions")}</span></th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line">
                {tokens.map((x) => (
                  <tr key={x.id}>
                    <td className="px-5 py-2.5">
                      <span className="flex items-center gap-3">
                        <span className="flex size-8 shrink-0 items-center justify-center rounded-lg bg-subtle text-ink-muted ring-1 ring-line"><KeyRound className="size-4" /></span>
                        <span className="min-w-0">
                          <span className="block font-medium text-ink">{t(`apps.token.${x.kind}`)}</span>
                          <code dir="ltr" className="block font-mono text-xs text-ink-muted">{x.prefix}••••{x.last4}</code>
                        </span>
                      </span>
                    </td>
                    <td className="whitespace-nowrap px-3 py-2.5 text-ink-muted">{date(x.created_at)}{x.created_by && <span className="block text-xs text-ink-subtle">{x.created_by}</span>}</td>
                    <td className="whitespace-nowrap px-3 py-2.5 text-ink-muted">{x.last_used_at ? date(x.last_used_at, { dateStyle: "medium", timeStyle: "short" }) : t("apps.token_never_used")}</td>
                    <td className="px-5 py-2.5 text-end">
                      {active && <Button size="sm" variant="plain" onClick={async () => {
                        if (await confirmDialog({ title: t("apps.revoke_title"), body: t("apps.revoke_body"), tone: "critical", confirmLabel: t("apps.revoke") })) revoke.mutate(x.id);
                      }}><span className="text-danger">{t("apps.revoke")}</span></Button>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      {custom && (
        <Card title={t("apps.credentials")} description={t("apps.credentials_hint")}>
          <div className="-my-5 divide-y divide-line">
            <div className="grid gap-x-8 gap-y-2 py-4 md:grid-cols-[minmax(0,2fr)_minmax(0,3fr)] md:items-center">
              <div><p className="text-sm font-medium text-ink">{t("apps.client_id")}</p><p className="text-[13px] text-ink-muted">{t("apps.client_id_hint")}</p></div>
              <CopyValue value={app.client_id} />
            </div>
            <div className="grid gap-x-8 gap-y-2 py-4 md:grid-cols-[minmax(0,2fr)_minmax(0,3fr)] md:items-start">
              <div>
                <p className="flex flex-wrap items-center gap-2 text-sm font-medium text-ink">{t("apps.client_secret")}<Badge tone="info">{t("wh.key_title")}</Badge></p>
                <p className="text-[13px] text-ink-muted">{t("apps.client_secret_hint")}</p>
              </div>
              <div className="space-y-2">
                {secret ? <CopyValue value={secret} secret /> : (
                  <div className="flex h-[38px] items-center justify-between rounded-md border border-line-strong bg-subtle ps-3">
                    <span className="font-mono text-[13px] text-ink-subtle" dir="ltr">••••••••••••••••••••••••</span>
                    <button type="button" className="h-full rounded-e-md border-s border-line-strong px-3 text-[13px] font-medium text-ink hover:bg-white disabled:opacity-50"
                      disabled={!active || creds.isPending} onClick={() => creds.mutate(false)}>{t("apps.reveal")}</button>
                  </div>
                )}
                {active && <button type="button" className="text-[13px] font-medium text-brand hover:underline" onClick={async () => {
                  if (await confirmDialog({ title: t("apps.rotate_secret"), body: t("apps.rotate_secret_body"), confirmLabel: t("apps.rotate_secret"), tone: "critical" })) creds.mutate(true);
                }}>{t("apps.rotate_secret")}</button>}
              </div>
            </div>
          </div>
        </Card>
      )}
    </div>
  );
}

function TokenModal({ token, onClose }: { token: Token; onClose: () => void }) {
  const { t } = useI18n();
  if (!token.value) return null;
  return (
    <Modal open title={t("apps.token_title")} onClose={onClose} footer={<Button variant="primary" onClick={onClose}>{t("apps.token_saved")}</Button>}>
      <div className="space-y-4">
        <Banner tone="warning">{t("apps.token_once")}</Banner>
        <div className="space-y-1">
          <p className="text-sm font-medium text-ink">{t(`apps.token.${token.kind}`)}</p>
          <CopyValue value={token.value} />
          <p className="text-xs text-ink-muted">{t(token.kind === "admin" ? "apps.token_admin_use" : "apps.token_storefront_use")}</p>
        </div>
      </div>
    </Modal>
  );
}

// ---------- install (OAuth consent) ----------

type InstallSearch = { client_id?: string; scope?: string; redirect_uri?: string; state?: string };

// InstallChooser is the partner's install link (/apps/install): pick the
// store, then confirm there.
export function InstallChooser() {
  const { t } = useI18n();
  const search = useSearch({ strict: false }) as InstallSearch;
  const navigate = useNavigate();
  const stores = useQuery({ queryKey: ["me", "stores", "install"], queryFn: () => api<{ stores: ChooserStore[] }>("/admin/v1/me/stores?limit=100") });
  const list = stores.data?.stores ?? [];
  const only = list.length === 1 ? list[0].handle : undefined;
  useEffect(() => {
    if (only) void navigate({ to: "/store/$handle/settings/apps/install", params: { handle: only }, search, replace: true });
  }, [only, navigate, search]);
  return (
    <div className="min-h-full">
      <TopBar />
      <div className="mx-auto max-w-lg space-y-4 px-4 py-10">
        <h1 className="text-xl font-semibold text-ink">{t("install.title")}</h1>
        <Card title={t("install.choose_store")}>
          {stores.isPending ? <Skeleton /> : list.length === 0 ? <p className="text-sm text-ink-muted">{t("install.no_stores")}</p> : (
            <ul className="-m-2 divide-y divide-line">
              {list.map((s) => (
                <li key={s.id}>
                  <Link to="/store/$handle/settings/apps/install" params={{ handle: s.handle }} search={search} className="flex items-center justify-between rounded-lg p-3 hover:bg-subtle">
                    <span className="font-medium text-ink">{s.name}</span><span dir="ltr" className="text-xs text-ink-muted">{s.handle}</span>
                  </Link>
                </li>
              ))}
            </ul>
          )}
        </Card>
      </div>
    </div>
  );
}

// AppInstall shows what the app asks for; installing sends the merchant back
// to the app with an authorization code.
export function AppInstall() {
  const { t } = useI18n();
  const { id, handle, summary } = useStore();
  const search = useSearch({ strict: false }) as InstallSearch;
  const navigate = useNavigate();
  const label = useScopeLabel();
  const info = useQuery({ queryKey: ["store", id, "install", search.client_id, search.scope, search.redirect_uri], enabled: !!id && !!search.client_id, retry: false,
    queryFn: () => api<InstallInfo>(storePath(id!, `/apps/install-info?${new URLSearchParams({ client_id: search.client_id ?? "", scope: search.scope ?? "", redirect_uri: search.redirect_uri ?? "" })}`)) });
  const install = useMutation({
    mutationFn: () => api<{ redirect: string }>(storePath(id!, "/apps/install"), { body: search }),
    onSuccess: (r) => { window.location.assign(r.redirect); },
  });
  const cancel = () => void navigate({ to: "/store/$handle/settings/apps", params: { handle } });
  const back = <Link to="/store/$handle/settings/apps" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-subtle" aria-label={t("apps.title")}>←</Link>;
  if (!search.client_id || info.isError) {
    return <Page narrow title={t("install.title")} back={back}><Banner tone="critical">{info.error instanceof ApiError && info.error.code !== "not_found" ? info.error.message : t("install.invalid")}</Banner></Page>;
  }
  const i = info.data;
  const sensitive = i?.scopes.filter((s) => SPECIAL_SCOPES[s.key]) ?? [];
  const regular = i?.scopes.filter((s) => !SPECIAL_SCOPES[s.key]) ?? [];
  return (
    <Page narrow title={t("install.title")} back={back}>
      {!i ? <Card><Skeleton lines={5} /></Card> : (
        <section className="surface overflow-hidden">
          <div className="flex items-center gap-4 border-b border-line p-5">
            <AppIcon name={i.name} kind="partner" size="lg" />
            <div className="min-w-0">
              <h2 className="text-lg font-semibold text-ink">{t("install.wants", { name: i.name })}</h2>
              <p className="truncate text-sm text-ink-muted">{summary.data?.name}{i.developer_email && <> · {t("install.by", { email: i.developer_email })}</>}</p>
            </div>
          </div>
          <div className="space-y-5 p-5">
            {i.installed && <Banner tone="info">{t("install.reinstall")}</Banner>}
            <div>
              <p className="mb-2 text-sm font-medium text-ink">{t("install.access")}</p>
              <ul className="divide-y divide-line rounded-lg border border-line text-sm">
                {regular.map((s) => {
                  const Icon = RESOURCE_ICONS[resourceOf(s.key)] ?? Activity;
                  return (
                    <li key={s.key} className="flex items-center gap-3 px-4 py-2.5">
                      <Icon className="size-4 shrink-0 text-ink-muted" strokeWidth={1.75} />
                      <span className="flex-1 text-ink">{t(s.write ? "install.write" : "install.read", { resource: label(s.key) })}</span>
                      {s.write && <Badge tone="warning">{t("apps.access.write")}</Badge>}
                    </li>
                  );
                })}
                {sensitive.map((s) => (
                  <li key={s.key} className="flex items-center gap-3 px-4 py-2.5">
                    <ShieldAlert className="size-4 shrink-0 text-warning" />
                    <span className="flex-1 text-ink">{t(`apps.scope_desc.${SPECIAL_SCOPES[s.key]}` as Key)}</span>
                  </li>
                ))}
              </ul>
            </div>
            {i.app_url && <p className="text-xs"><a href={i.app_url} target="_blank" rel="noreferrer" dir="ltr" className="inline-flex items-center gap-1 text-brand hover:underline">{i.app_url}<ExternalLink className="size-3" /></a></p>}
            {install.error && !isAuthPrompt(install.error) && <Banner tone="critical">{install.error.message}</Banner>}
            {install.isSuccess && <Banner tone="success">{t("install.redirecting")}</Banner>}
          </div>
          <div className="flex justify-end gap-2 border-t border-line bg-subtle/60 px-5 py-4">
            <Button onClick={cancel}>{t("install.cancel")}</Button>
            <Button variant="primary" loading={install.isPending || install.isSuccess} onClick={() => install.mutate()}><Check className="size-4" />{t("install.install")}</Button>
          </div>
        </section>
      )}
    </Page>
  );
}
