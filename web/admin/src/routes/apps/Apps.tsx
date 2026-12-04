// Apps (specs-v2/43, pass 1): the store's installed apps and the App Store of
// Sooquna's free apps — optional store features, payment providers and
// couriers. Uninstalling switches an app off and keeps its data.
import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { ArrowLeft, Check, Code2, PackageOpen, Search } from "lucide-react";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import {
  APP_CATEGORIES, appDescription, appIcon, appLogo, appName, appPermission, useAppInstall, useApps, type App,
} from "../../lib/appstore";
import { FeatureOptions, FeatureRow, useOptionsParam, type Feature } from "../online-store/Features";
import { Badge, Banner, Button, Card, cx, EmptyState, ErrorState, Input, Modal, Page, Skeleton, useToast } from "../../components/ui";
import type { Key } from "../../locales/en";
import { PartnerAppsCard } from "./PartnerApps";
import { DeveloperApps } from "./Listings";

function AppTile({ a, size = "md" }: { a: App; size?: "md" | "lg" }) {
  const Icon = appIcon(a);
  const logo = appLogo(a);
  if (logo) {
    return <img src={logo} alt="" className={cx("shrink-0 rounded-xl border border-line bg-white object-cover", size === "lg" ? "size-14" : "size-10")} />;
  }
  return (
    <span className={cx("flex shrink-0 items-center justify-center rounded-xl",
      a.kind === "feature" ? "bg-brand-tint text-brand" : "bg-ink text-white", size === "lg" ? "size-14" : "size-10")}>
      <Icon className={size === "lg" ? "size-7" : "size-5"} strokeWidth={1.75} aria-hidden />
    </span>
  );
}

// The status of an installed app.
function AppStatus({ a }: { a: App }) {
  const { t } = useI18n();
  if (a.active) {
    const test = (a.payment?.test_mode || a.courier?.test_mode) ?? false;
    return <Badge tone={test ? "warning" : "success"}>{test ? t("pay.test_mode") : t("astore.active")}</Badge>;
  }
  if (a.kind !== "feature" && !(a.payment?.configured || a.courier?.configured)) return <Badge tone="warning">{t("astore.needs_setup")}</Badge>;
  return <Badge>{t("astore.off")}</Badge>;
}

// BuiltInBadge marks a feature every store has: it can be switched off, not uninstalled.
function BuiltInBadge() {
  const { t } = useI18n();
  return <span title={t("astore.built_in_hint")}><Badge tone="info">{t("astore.built_in")}</Badge></span>;
}

// Where an app is set up: payment providers and couriers in Settings.
function setupLink(a: App) {
  if (a.kind === "payment") return `/settings/payment-methods?manage=${a.key}`;
  if (a.kind === "courier") return "/settings/shipping";
  return a.manage;
}

// UninstallModal confirms an uninstall, saying what stops and what stays.
function UninstallModal({ a, onClose, onDone }: { a: App; onClose: () => void; onDone?: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const m = useAppInstall();
  const name = appName(a, t);
  return (
    <Modal open title={t("astore.uninstall_title", { name })} onClose={onClose} size="sm"
      footer={<>
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="critical" loading={m.isPending} onClick={() => m.mutate({ app: a, install: false, returnTo: location.pathname },
          { onSuccess: (r) => { if (r) { toast(t("astore.uninstalled", { name })); onClose(); onDone?.(); } }, onError: (e) => toast((e as Error).message, true) })}>
          {t("astore.uninstall")}
        </Button>
      </>}>
      <p className="text-sm text-ink-muted">{t(`astore.uninstall_${a.kind}` as Key, { name })}</p>
    </Modal>
  );
}

// Installed apps.
export function InstalledAppsPage() {
  const { t } = useI18n();
  const { handle, can } = useStore();
  const q = useApps();
  const [configuring, setConfiguring] = useState<Feature | null>(null);
  const [removing, setRemoving] = useState<App | null>(null);
  const installed = useMemo(() => (q.data ?? []).filter((a) => a.installed), [q.data]);
  const features = installed.filter((a) => a.kind === "feature");
  useOptionsParam(features.map((a) => a.feature!), setConfiguring);
  const storeLink = <Link to="/store/$handle/apps/store" params={{ handle }}><Button variant="primary">{t("astore.browse")}</Button></Link>;
  if (q.isError) return <Page title={t("astore.title")}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!q.data) return <Page title={t("astore.title")}><Card><Skeleton lines={8} /></Card></Page>;
  const uninstallBtn = (a: App) => a.built_in ? <BuiltInBadge /> : can(appPermission[a.kind]) && (
    <button type="button" className="font-medium text-ink-muted hover:text-danger hover:underline" onClick={() => setRemoving(a)}>{t("astore.uninstall")}</button>
  );
  const others = (kind: "payment" | "courier", title: Key, hint: Key) => {
    const items = installed.filter((a) => a.kind === kind);
    if (!items.length) return null;
    return (
      <Card title={t(title)} description={t(hint)}>
        <ul className="-my-3 divide-y divide-line">
          {items.map((a) => (
            <li key={a.key} className="flex flex-wrap items-start gap-3 py-3 sm:flex-nowrap">
              <AppTile a={a} />
              <div className="min-w-0 flex-1">
                <div className="flex flex-wrap items-center gap-2"><span className="text-sm font-medium text-ink">{appName(a, t)}</span><AppStatus a={a} /></div>
                <p className="mt-0.5 text-[13px] text-ink-muted">{appDescription(a, t)}</p>
                <div className="mt-2 flex flex-wrap gap-x-4 gap-y-1 text-[13px]">
                  {can(appPermission[a.kind]) && (
                    <Link to={`/store/$handle${setupLink(a)}` as never} params={{ handle } as never} className="font-medium text-brand hover:underline">
                      {a.active || a.payment?.configured || a.courier?.configured ? t("astore.manage") : t("astore.set_up")}
                    </Link>
                  )}
                  <Link to="/store/$handle/apps/store/$appKey" params={{ handle, appKey: a.key }} className="font-medium text-brand hover:underline">{t("astore.details")}</Link>
                  {uninstallBtn(a)}
                </div>
              </div>
            </li>
          ))}
        </ul>
      </Card>
    );
  };

  return (
    <Page title={t("astore.title")} description={t("astore.description")} actions={storeLink}>
      {installed.length === 0 ? (
        <Card><EmptyState icon={<PackageOpen />} title={t("astore.none_title")} body={t("astore.none_body")} action={storeLink} /></Card>
      ) : (<>
        {features.length > 0 && (
          <Card title={t("astore.group.features")} description={t("astore.group.features_hint")}>
            <ul className="-my-3 divide-y divide-line">
              {features.map((a) => (
                <FeatureRow key={a.key} f={a.feature!} edit={can("settings.general")} onOptions={() => setConfiguring(a.feature!)} extra={uninstallBtn(a)} />
              ))}
            </ul>
          </Card>
        )}
        {others("payment", "astore.group.payments", "astore.group.payments_hint")}
        {others("courier", "astore.group.shipping", "astore.group.shipping_hint")}
      </>)}
      <PartnerAppsCard />
      {can("astore.manage") && (
        <Card>
          <div className="flex flex-wrap items-center gap-3">
            <span className="flex size-9 items-center justify-center rounded-lg bg-muted text-ink-muted"><Code2 className="size-[18px]" /></span>
            <div className="min-w-0 flex-1">
              <p className="text-sm font-medium text-ink">{t("astore.develop")}</p>
              <p className="text-[13px] text-ink-muted">{t("astore.develop_hint")}</p>
            </div>
            <Link to="/store/$handle/settings/apps" params={{ handle }}><Button>{t("astore.develop_open")}</Button></Link>
          </div>
        </Card>
      )}
      {configuring && <FeatureOptions feature={configuring} edit={can("settings.general")} onClose={() => setConfiguring(null)} />}
      {removing && <UninstallModal a={removing} onClose={() => setRemoving(null)} />}
    </Page>
  );
}

// InstallButton installs an app, then takes payment providers and couriers
// to where they're set up.
function InstallButton({ a, size }: { a: App; size?: "sm" }) {
  const { t } = useI18n();
  const { handle, can } = useStore();
  const toast = useToast();
  const navigate = useNavigate();
  const m = useAppInstall();
  if (a.built_in) return <BuiltInBadge />;
  if (a.installed) return <Badge tone="success"><Check className="size-3" />{t("astore.installed")}</Badge>;
  if (!a.available) return <span className="text-xs text-ink-muted">{t(`astore.unavailable.${a.unavailable ?? "platform"}` as Key)}</span>;
  if (!can(appPermission[a.kind])) return null;
  const install = () => m.mutate({ app: a, install: true, returnTo: `/store/${handle}/apps/store/${a.key}?install=1` }, {
    onSuccess: (r) => {
      if (!r) return;
      const name = appName(a, t);
      if (a.kind === "feature") {
        toast(t("astore.installed_on", { name }));
        return;
      }
      toast(t("astore.installed_setup", { name }));
      void navigate({ to: `/store/$handle${setupLink(a)}` as never, params: { handle } as never });
    },
    onError: (e) => toast((e as Error).message, true),
  });
  return <Button size={size} variant="primary" loading={m.isPending} onClick={(e) => { e.preventDefault(); e.stopPropagation(); install(); }}>{t("astore.install")}</Button>;
}

// The App Store.
export function AppStorePage() {
  const { t } = useI18n();
  const { handle } = useStore();
  const q = useApps();
  const [filter, setFilter] = useState("");
  const [cat, setCat] = useState<string>(() => new URLSearchParams(location.search).get("category") ?? "");
  const list = useMemo(() => (q.data ?? []).filter((a) => (!cat || a.category === cat) &&
    (!filter || `${appName(a, t)} ${appDescription(a, t)}`.toLowerCase().includes(filter.toLowerCase()))), [q.data, cat, filter, t]);
  if (q.isError) return <Page title={t("astore.store_title")}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  const chip = (value: string, label: string) => (
    <button key={value || "all"} type="button" aria-pressed={cat === value} onClick={() => setCat(value)}
      className={cx("h-8 rounded-full border px-3 text-[13px] font-medium", cat === value ? "border-brand bg-brand-tint text-brand" : "border-line text-ink-muted hover:bg-muted")}>
      {label}
    </button>
  );
  return (
    <Page title={t("astore.store_title")} description={t("astore.store_description")}
      actions={<Link to="/store/$handle/apps" params={{ handle }}><Button>{t("astore.title")}</Button></Link>}>
      <div className="flex flex-wrap items-center gap-3">
        <div className="relative w-full max-w-sm">
          <Search className="pointer-events-none absolute start-3 top-1/2 size-4 -translate-y-1/2 text-ink-subtle" aria-hidden />
          <Input type="search" value={filter} onChange={(e) => setFilter(e.target.value)} placeholder={t("astore.search")} aria-label={t("astore.search")} className="ps-9" />
        </div>
        <div className="flex flex-wrap gap-2" role="group" aria-label={t("astore.categories")}>
          {chip("", t("astore.all"))}
          {APP_CATEGORIES.map((c) => chip(c, t(`astore.category.${c}` as Key)))}
        </div>
      </div>
      {!q.data ? <Card><Skeleton lines={8} /></Card> : list.length === 0 ? (
        <Card><EmptyState icon={<Search />} title={t("astore.no_results")} /></Card>
      ) : (
        <ul className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
          {list.map((a) => (
            <li key={a.key}>
              <Link to="/store/$handle/apps/store/$appKey" params={{ handle, appKey: a.key }}
                className="surface flex h-full flex-col gap-3 p-4 transition-shadow hover:shadow-md">
                <div className="flex items-start gap-3">
                  <AppTile a={a} />
                  <div className="min-w-0 flex-1">
                    <p className="truncate text-sm font-semibold text-ink">{appName(a, t)}</p>
                    <p className="text-xs text-ink-muted">{t("astore.by", { developer: a.developer })} · {t(`astore.category.${a.category}` as Key)}</p>
                  </div>
                </div>
                <p className="line-clamp-2 flex-1 text-[13px] text-ink-muted">{appDescription(a, t)}</p>
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[13px] font-medium text-ink">{t("astore.free")}</span>
                  <InstallButton a={a} size="sm" />
                </div>
              </Link>
            </li>
          ))}
        </ul>
      )}
      <DeveloperApps />
    </Page>
  );
}

// One app in the App Store.
export function AppDetailPage() {
  const { t } = useI18n();
  const { handle, can } = useStore();
  const { appKey } = useParams({ strict: false }) as { appKey: string };
  const q = useApps();
  const m = useAppInstall();
  const toast = useToast();
  const navigate = useNavigate();
  const [removing, setRemoving] = useState(false);
  const a = q.data?.find((x) => x.key === appKey);
  // Back from a second-factor check (payment apps): finish the install.
  useEffect(() => {
    if (!a || a.installed || new URLSearchParams(location.search).get("install") !== "1") return;
    history.replaceState(history.state, "", location.pathname);
    m.mutate({ app: a, install: true, returnTo: location.pathname }, {
      onSuccess: (r) => { if (r) { toast(t("astore.installed_setup", { name: appName(a, t) })); void navigate({ to: `/store/$handle${setupLink(a)}` as never, params: { handle } as never }); } },
      onError: (e) => toast((e as Error).message, true),
    });
  }, [a?.key]);
  const back = <Link to="/store/$handle/apps/store" params={{ handle }} className="inline-flex items-center gap-1 text-sm text-ink-muted hover:text-ink"><ArrowLeft className="size-4 rtl:rotate-180" />{t("astore.store_title")}</Link>;
  if (q.isError) return <Page title={t("astore.store_title")} back={back}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!q.data) return <Page title={t("astore.store_title")} back={back}><Card><Skeleton lines={6} /></Card></Page>;
  if (!a) return <Page title={t("astore.store_title")} back={back}><Card><EmptyState title={t("astore.not_found")} /></Card></Page>;
  const name = appName(a, t);
  const row = (label: Key, value: React.ReactNode) => (
    <div className="flex flex-wrap justify-between gap-2 py-2.5 text-sm"><dt className="text-ink-muted">{t(label)}</dt><dd className="text-end text-ink" dir="auto">{value}</dd></div>
  );
  const does: string[] = [];
  if (a.kind === "feature" && a.feature?.theme) does.push(t("astore.does.theme"));
  if (a.kind === "feature" && (a.feature?.fields ?? []).length > 0) does.push(t("astore.does.options"));
  if (a.carrier) {
    does.push(t("cour.labels"), t("cour.tracking"));
    if (a.carrier.rates) does.push(t("cour.rates"));
    if (a.carrier.cod) does.push(t("cour.cod"));
  }
  return (
    <Page title={name} back={back} narrow
      actions={<div className="flex flex-wrap items-center gap-2">
        {a.installed && !a.built_in && can(appPermission[a.kind]) && <Button onClick={() => setRemoving(true)}>{t("astore.uninstall")}</Button>}
        {a.installed && (a.kind === "feature"
          ? <Link to="/store/$handle/apps" params={{ handle }}><Button variant="primary">{t("astore.open_installed")}</Button></Link>
          : can(appPermission[a.kind]) && <Link to={`/store/$handle${setupLink(a)}` as never} params={{ handle } as never}><Button variant="primary">{t("astore.manage")}</Button></Link>)}
        {!a.installed && <InstallButton a={a} />}
      </div>}>
      <Card>
        <div className="flex flex-wrap items-start gap-4">
          <AppTile a={a} size="lg" />
          <div className="min-w-0 flex-1">
            <p className="text-sm text-ink-muted">{t("astore.by", { developer: a.developer })} · {t("astore.free")}</p>
            <div className="mt-1 flex flex-wrap items-center gap-2">
              <Badge>{t(`astore.category.${a.category}` as Key)}</Badge>
              {a.built_in && <BuiltInBadge />}
              {a.installed && <AppStatus a={a} />}
            </div>
            <p className="mt-3 text-sm text-ink">{appDescription(a, t)}</p>
          </div>
        </div>
      </Card>
      {!a.available && !a.installed && <Banner tone="warning">{t(`astore.unavailable.${a.unavailable ?? "platform"}_long` as Key)}</Banner>}
      {does.length > 0 && (
        <Card title={t("astore.what_it_does")}>
          <ul className="space-y-1.5 text-sm text-ink">{does.map((d) => <li key={d} className="flex items-center gap-2"><Check className="size-4 text-success" />{d}</li>)}</ul>
        </Card>
      )}
      <Card title={t("astore.details")}>
        <dl className="-my-2.5 divide-y divide-line">
          {row("astore.developer", a.developer)}
          {row("astore.price", t("astore.free"))}
          {a.kind === "feature" && (a.built_in ? row("astore.preinstalled", t("astore.built_in"))
            : row("astore.preinstalled", a.preinstalled ? t("astore.yes") : t("astore.no")))}
          {a.gateway && a.gateway.methods.length > 0 && row("astore.accepts", a.gateway.methods.join(", "))}
          {a.gateway && row("astore.currencies", a.gateway.currencies.join(", "))}
          {(a.gateway ?? a.carrier) && row("astore.countries", (a.gateway ?? a.carrier)!.countries.join(", ") || t("astore.worldwide"))}
          {a.carrier && a.carrier.services.length > 0 && row("astore.services", a.carrier.services.map((s) => s.name).join(", "))}
        </dl>
        {(a.gateway ?? a.carrier)?.signup_url && (
          <p className="mt-4 text-[13px] text-ink-muted">{t("astore.needs_account", { name })}{" "}
            <a href={(a.gateway ?? a.carrier)!.signup_url} target="_blank" rel="noreferrer" className="font-medium text-brand hover:underline">{t("astore.get_account")}</a>
          </p>
        )}
      </Card>
      <p className="text-[13px] text-ink-muted">{t(a.built_in ? "astore.built_in_hint" : "astore.keeps_data")}</p>
      {removing && <UninstallModal a={a} onClose={() => setRemoving(false)} />}
    </Page>
  );
}
