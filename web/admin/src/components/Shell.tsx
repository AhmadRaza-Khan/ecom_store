import { useEffect, useState, type ReactNode } from "react";
import { Link, Outlet, useNavigate } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, storePath } from "../lib/api";
import { logout } from "../lib/auth";
import { useI18n } from "../lib/i18n";
import { meQuery, useStore } from "../lib/store";
import { useStoreEvents } from "../lib/realtime";
import { Banner, Button, cx, ErrorState, Skeleton, useToast } from "./ui";
import type { Key } from "../locales/en";

type NavItem = { to: string; label: Key; perm?: string; soon?: boolean; sub?: boolean };
const nav: NavItem[] = [
  { to: "", label: "nav.home" },
  { to: "/orders", label: "nav.orders", perm: "orders.view", soon: true },
  { to: "/products", label: "nav.products", perm: "products.view" },
  { to: "/collections", label: "nav.collections", perm: "products.view", sub: true },
  { to: "/inventory", label: "nav.inventory", perm: "inventory.view", sub: true },
  { to: "/transfers", label: "nav.transfers", perm: "inventory.view", sub: true },
  { to: "/purchase-orders", label: "nav.purchase_orders", perm: "purchase_orders.manage", sub: true },
  { to: "/customers", label: "nav.customers", perm: "customers.view", soon: true },
  { to: "/content", label: "nav.content", perm: "online_store.content", soon: true },
  { to: "/analytics", label: "nav.analytics", perm: "analytics.view", soon: true },
  { to: "/marketing", label: "nav.marketing", perm: "marketing.view", soon: true },
  { to: "/discounts", label: "nav.discounts", perm: "discounts.view", soon: true },
  { to: "/online-store/themes", label: "nav.online_store", perm: "online_store.themes.view", soon: true },
];

export function LanguageSwitch({ className }: { className?: string }) {
  const { locale, setLocale } = useI18n();
  return (
    <button className={cx("rounded-md px-2 py-1 text-sm hover:bg-stone-200/60", className)} onClick={() => setLocale(locale === "ar" ? "en" : "ar")}>
      {locale === "ar" ? "English" : "العربية"}
    </button>
  );
}

function UserMenu() {
  const { t } = useI18n();
  const me = useQuery(meQuery);
  const [open, setOpen] = useState(false);
  const initials = (me.data?.name || me.data?.email || "?").slice(0, 1).toUpperCase();
  return (
    <div className="relative">
      <button aria-haspopup="menu" aria-expanded={open} onClick={() => setOpen(!open)}
        className="flex size-8 items-center justify-center rounded-full bg-stone-700 text-sm font-semibold text-white">{initials}</button>
      {open && (
        <div role="menu" className="absolute end-0 z-30 mt-2 w-60 rounded-xl bg-white p-1 text-sm text-stone-800 shadow-lg ring-1 ring-stone-200" onMouseLeave={() => setOpen(false)}>
          <div className="px-3 py-2">
            <div className="font-medium">{me.data?.name}</div>
            <div className="truncate text-stone-500">{me.data?.email}</div>
          </div>
          <Link to="/stores" className="block rounded-lg px-3 py-2 hover:bg-stone-100">{t("user.stores")}</Link>
          <a href={`${import.meta.env.VITE_ACCOUNTS_URL}/account`} className="block rounded-lg px-3 py-2 hover:bg-stone-100">{t("user.account")}</a>
          <button onClick={logout} className="block w-full rounded-lg px-3 py-2 text-start hover:bg-stone-100">{t("user.logout")}</button>
        </div>
      )}
    </div>
  );
}

type Notification = { id: string; type: string; title: string; body: string; link: string; severity: string; read: boolean; created_at: string };

function Bell({ storeId }: { storeId: string }) {
  const { t, relative } = useI18n();
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [open, setOpen] = useState(false);
  const key = ["store", storeId, "/notifications"];
  const list = useQuery({ queryKey: key, queryFn: () => api<{ data: Notification[]; unread_count: number }>(storePath(storeId, "/notifications")) });
  const readAll = useMutation({
    mutationFn: () => api(storePath(storeId, "/notifications/read-all"), { method: "POST" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: key }),
  });
  const openItem = async (n: Notification) => {
    setOpen(false);
    if (!n.read) api(storePath(storeId, `/notifications/${n.id}/read`), { method: "POST" }).then(() => qc.invalidateQueries({ queryKey: key }));
    try {
      const u = new URL(n.link);
      if (u.origin === location.origin) navigate({ to: u.pathname });
      else location.assign(n.link);
    } catch {
      /* no link */
    }
  };
  const unread = list.data?.unread_count ?? 0;
  return (
    <div className="relative">
      <button aria-label={t("bell.title")} onClick={() => setOpen(!open)} className="relative rounded-lg p-1.5 hover:bg-white/10">
        <svg viewBox="0 0 20 20" className="size-5" fill="currentColor" aria-hidden><path d="M10 2a5 5 0 0 0-5 5v3.2L3.6 13a1 1 0 0 0 .9 1.5h11a1 1 0 0 0 .9-1.5L15 10.2V7a5 5 0 0 0-5-5Zm-2 14a2 2 0 1 0 4 0H8Z" /></svg>
        {unread > 0 && <span className="absolute -end-0.5 -top-0.5 min-w-4 rounded-full bg-red-600 px-1 text-[10px] font-bold leading-4">{unread}</span>}
      </button>
      {open && (
        <div className="absolute end-0 z-30 mt-2 w-80 rounded-xl bg-white text-stone-800 shadow-lg ring-1 ring-stone-200">
          <header className="flex items-center justify-between border-b border-stone-200 px-3 py-2">
            <span className="text-sm font-semibold">{t("bell.title")}</span>
            {unread > 0 && <Button variant="plain" onClick={() => readAll.mutate()}>{t("bell.mark_all")}</Button>}
          </header>
          <ul className="max-h-96 overflow-y-auto">
            {list.data?.data.length === 0 && <li className="p-4 text-sm text-stone-500">{t("bell.empty")}</li>}
            {list.data?.data.map((n) => (
              <li key={n.id}>
                <button onClick={() => openItem(n)} className={cx("block w-full px-3 py-2 text-start text-sm hover:bg-stone-50", !n.read && "bg-sky-50/60")}>
                  <div className={cx(!n.read && "font-semibold")}>{n.title}</div>
                  {n.body && <div className="text-stone-600">{n.body}</div>}
                  <div className="text-xs text-stone-500">{relative(n.created_at)}</div>
                </button>
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  );
}

export function TopBar({ children }: { children?: ReactNode }) {
  return (
    <header className="sticky top-0 z-20 flex h-14 items-center gap-3 bg-stone-900 px-3 text-white">
      <Link to="/stores" className="text-lg font-bold tracking-tight">ecom</Link>
      <div className="flex flex-1 items-center gap-2">{children}</div>
      <LanguageSwitch className="hover:bg-white/10" />
      <UserMenu />
    </header>
  );
}

function TrialBanner() {
  const { t } = useI18n();
  const { summary, handle } = useStore();
  const s = summary.data;
  if (!s) return null;
  if (s.is_development) return <div className="px-4 pt-4"><Banner tone="info">{t("dev.banner")}</Banner></div>;
  const sub = s.subscription;
  if (sub.status !== "trialing" || sub.trial_days_left === undefined || sub.trial_days_left > 7) return null;
  const days = sub.trial_days_left;
  const text = days <= 0 ? (sub.trial_ends_at && new Date(sub.trial_ends_at) < new Date() ? t("trial.banner_ended") : t("trial.banner_today")) : t("trial.banner", { days });
  return (
    <div className="px-4 pt-4">
      <Banner tone={days <= 1 ? "critical" : "warning"} action={<Link to="/store/$handle/settings/plan" params={{ handle }}><Button>{t("trial.choose_plan")}</Button></Link>}>{text}</Banner>
    </div>
  );
}

export function StoreLayout() {
  const { t } = useI18n();
  const { handle, id, summary, lookup, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [menu, setMenu] = useState(false);

  useEffect(() => {
    if (id) api(`/admin/v1/me/stores/${id}/visit`, { method: "POST" }).catch(() => {});
  }, [id]);

  useStoreEvents(id, (e) => {
    if (e.type === "notification.created") {
      qc.invalidateQueries({ queryKey: ["store", id, "/notifications"] });
      const d = e.data as { title?: string } | null;
      if (d?.title) toast(d.title);
    }
    if (e.type.startsWith("asset.")) {
      qc.invalidateQueries({ queryKey: ["store", id, "files"] });
      qc.invalidateQueries({ queryKey: ["store", id, "product"] });
    }
    if (e.type.startsWith("job.")) qc.invalidateQueries({ queryKey: ["store", id, "jobs", (e.data as { id?: string } | null)?.id] });
    if (e.type.startsWith("provisioning.")) qc.invalidateQueries({ queryKey: ["store", id] });
  });

  if (lookup.isError) return (<><TopBar /><div className="p-6"><ErrorState error={lookup.error} /></div></>);
  const s = summary.data;
  const visible = nav.filter((n) => !n.perm || can(n.perm));

  const navList = (
    <nav className="flex h-full flex-col gap-0.5 p-2 text-sm" aria-label={t("nav.menu")}>
      {visible.map((n) => (
        <Link key={n.to} to={`/store/$handle${n.to}`} params={{ handle }} onClick={() => setMenu(false)}
          activeOptions={{ exact: n.to === "" }}
          activeProps={{ className: "bg-white font-semibold shadow-sm" }}
          className={cx("flex items-center justify-between rounded-lg px-3 py-2 hover:bg-stone-200/70", n.sub && "ms-4 py-1.5 text-stone-700")}>
          <span>{t(n.label)}</span>
          {n.soon && <span className="text-[10px] uppercase text-stone-400">{t("common.coming_soon")}</span>}
        </Link>
      ))}
      <div className="flex-1" />
      <Link to="/store/$handle/settings" params={{ handle }} onClick={() => setMenu(false)}
        activeProps={{ className: "bg-white font-semibold shadow-sm" }} className="rounded-lg px-3 py-2 hover:bg-stone-200/70">{t("nav.settings")}</Link>
    </nav>
  );

  return (
    <div className="flex min-h-full flex-col">
      <TopBar>
        <button className="rounded-lg p-1.5 hover:bg-white/10 md:hidden" aria-label={t("nav.menu")} onClick={() => setMenu(!menu)}>☰</button>
        <Link to="/stores" className="truncate rounded-lg px-2 py-1 text-sm hover:bg-white/10" title={t("user.stores")}>{s?.name ?? lookup.data?.name ?? "…"} ▾</Link>
        <div className="flex-1" />
        {s && <a href={s.storefront_url} target="_blank" rel="noreferrer" className="hidden rounded-lg px-2 py-1 text-sm hover:bg-white/10 sm:block">{t("nav.view_store")} ↗</a>}
        {id && <Bell storeId={id} />}
      </TopBar>
      <div className="flex flex-1">
        <aside className="hidden w-60 shrink-0 border-e border-stone-200 bg-stone-100 md:block">{navList}</aside>
        {menu && (
          <div className="fixed inset-0 z-30 bg-black/30 md:hidden" onClick={() => setMenu(false)}>
            <aside className="h-full w-64 bg-stone-100" onClick={(e) => e.stopPropagation()}>{navList}</aside>
          </div>
        )}
        <main className="min-w-0 flex-1">
          <TrialBanner />
          {summary.isPending ? <div className="p-6"><Skeleton lines={5} /></div> : summary.isError ? <div className="p-6"><ErrorState error={summary.error} retry={() => summary.refetch()} /></div> : <Outlet />}
        </main>
      </div>
    </div>
  );
}
