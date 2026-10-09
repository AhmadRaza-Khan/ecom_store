import { useEffect, useState, type ComponentType, type ReactNode } from "react";
import {
  ArrowLeftRight, Bell as BellIcon, ChevronsUpDown, ClipboardList, ExternalLink, FileText, House, Inbox, Layers, Megaphone, Menu,
  Package, Percent, Settings, Store, Tag, TrendingUp, Users, Eye,
} from "lucide-react";
import { Link, Outlet, useNavigate, useRouterState } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, storePath } from "../lib/api";
import { logout } from "../lib/auth";
import { useI18n } from "../lib/i18n";
import { meQuery, useStore } from "../lib/store";
import { useStoreEvents } from "../lib/realtime";
import { Banner, Button, cx, ErrorState, Skeleton, useToast } from "./ui";
import { CommandPalette } from "./CommandPalette";
import type { Key } from "../locales/en";

type NavItem = { to: string; label: Key; icon: ComponentType<{ className?: string }>; perm?: string; soon?: boolean; sub?: boolean };
const nav: NavItem[] = [
  { to: "", label: "nav.home", icon: House },
  { to: "/orders", label: "nav.orders", icon: Inbox, perm: "orders.view" },
  { to: "/draft_orders", label: "nav.drafts", icon: Inbox, perm: "orders.view", sub: true },
  { to: "/orders/abandoned", label: "nav.abandoned", icon: Inbox, perm: "orders.view", sub: true },
  { to: "/products", label: "nav.products", icon: Tag, perm: "products.view" },
  { to: "/collections", label: "nav.collections", icon: Layers, perm: "products.view", sub: true },
  { to: "/inventory", label: "nav.inventory", icon: Package, perm: "inventory.view", sub: true },
  { to: "/purchase-orders", label: "nav.purchase_orders", icon: ClipboardList, perm: "purchase_orders.manage", sub: true },
  { to: "/transfers", label: "nav.transfers", icon: ArrowLeftRight, perm: "inventory.view", sub: true },
  { to: "/gift_cards", label: "nav.gift_cards", icon: Tag, perm: "products.view", soon: true, sub: true },
  { to: "/customers", label: "nav.customers", icon: Users, perm: "customers.view" },
  { to: "/customers/segments", label: "nav.segments", icon: Users, perm: "customers.view", sub: true },
  { to: "/content", label: "nav.content", icon: FileText },
  { to: "/content/metaobjects", label: "nav.metaobjects", icon: FileText, perm: "online_store.content", sub: true },
  { to: "/content/files", label: "nav.files", icon: FileText, sub: true },
  { to: "/content/menus", label: "nav.menus", icon: FileText, perm: "online_store.content", sub: true },
  { to: "/content/blog-posts", label: "nav.blog_posts", icon: FileText, perm: "online_store.content", sub: true },
  { to: "/content/forms", label: "nav.form_submissions", icon: FileText, perm: "online_store.content", sub: true },
  { to: "/analytics", label: "nav.analytics", icon: TrendingUp, perm: "analytics.view", soon: true },
  { to: "/marketing", label: "nav.marketing", icon: Megaphone, perm: "marketing.view", soon: true },
  { to: "/discounts", label: "nav.discounts", icon: Percent, perm: "discounts.view" },
  { to: "/online-store/themes", label: "nav.online_store", icon: Store, perm: "online_store.themes.view" },
  { to: "/online-store/pages", label: "nav.pages", icon: Store, perm: "online_store.content", sub: true },
  { to: "/online-store/preferences", label: "nav.preferences", icon: Store, perm: "online_store.content", sub: true },
  { to: "/online-store/search", label: "nav.search_discovery", icon: Store, perm: "online_store.content", sub: true },
];

const navItemCls = "group flex h-8 items-center gap-2.5 rounded-md px-2.5 text-stone-600 transition-colors hover:bg-stone-100 hover:text-stone-900";
const navActive = { className: "bg-stone-100 font-medium !text-stone-900" };

export function LanguageSwitch({ className }: { className?: string }) {
  const { locale, setLocale } = useI18n();
  return (
    <button className={cx("h-8 rounded-md px-2.5 text-sm text-stone-600 hover:bg-stone-100 hover:text-stone-900", className)} onClick={() => setLocale(locale === "ar" ? "en" : "ar")}>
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
        className="flex size-8 items-center justify-center rounded-full bg-gradient-to-br from-stone-200 to-stone-400 text-xs font-semibold text-stone-900 ring-1 ring-stone-200">{initials}</button>
      {open && (
        <div role="menu" className="absolute end-0 z-30 mt-2 w-60 rounded-xl bg-white p-1 text-sm text-stone-800 shadow-[var(--shadow-pop)]" onMouseLeave={() => setOpen(false)}>
          <div className="px-3 py-2">
            <div className="font-medium">{me.data?.name}</div>
            <div className="truncate text-stone-500">{me.data?.email}</div>
          </div>
          <Link to="/stores" className="block rounded-md px-3 py-2 text-stone-600 hover:bg-stone-100 hover:text-stone-900">{t("user.stores")}</Link>
          <a href={`${import.meta.env.VITE_ACCOUNTS_URL}/account`} className="block rounded-md px-3 py-2 text-stone-600 hover:bg-stone-100 hover:text-stone-900">{t("user.account")}</a>
          <button onClick={logout} className="block w-full rounded-md px-3 py-2 text-start text-stone-600 hover:bg-stone-100 hover:text-stone-900">{t("user.logout")}</button>
        </div>
      )}
    </div>
  );
}

type Notification = { id: string; type: string; title: string; body: string; link: string; severity: string; read: boolean; created_at: string };

function Bell({ storeId }: { storeId: string }) {
  const { t, relative, locale } = useI18n();
  const qc = useQueryClient();
  const navigate = useNavigate();
  const [open, setOpen] = useState(false);
  const key = ["store", storeId, "/notifications", locale];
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
      <button aria-label={t("bell.title")} onClick={() => setOpen(!open)} className="relative flex size-8 items-center justify-center rounded-full border border-stone-200 text-stone-600 hover:bg-stone-100 hover:text-stone-900">
        <BellIcon className="size-4" aria-hidden />
        {unread > 0 && <span className="absolute -end-1 -top-1 min-w-4 rounded-full bg-blue-600 px-1 text-[10px] font-semibold leading-4 text-white">{unread}</span>}
      </button>
      {open && (
        <div className="absolute end-0 z-30 mt-2 w-80 overflow-hidden rounded-xl bg-white text-stone-800 shadow-[var(--shadow-pop)]">
          <header className="flex items-center justify-between border-b border-stone-200 px-3 py-2">
            <span className="text-sm font-semibold">{t("bell.title")}</span>
            {unread > 0 && <Button variant="plain" onClick={() => readAll.mutate()}>{t("bell.mark_all")}</Button>}
          </header>
          <ul className="max-h-96 overflow-y-auto">
            {list.data?.data.length === 0 && <li className="p-4 text-sm text-stone-500">{t("bell.empty")}</li>}
            {list.data?.data.map((n) => (
              <li key={n.id}>
                <button onClick={() => openItem(n)} className={cx("block w-full px-3 py-2 text-start text-sm hover:bg-stone-50", !n.read && "bg-sky-50")}>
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
    <header className="sticky top-0 z-20 flex h-14 items-center gap-2 border-b border-stone-200 bg-white/85 px-3 backdrop-blur sm:px-4">
      <Link to="/stores" className="flex items-center gap-2 text-[15px] font-semibold tracking-tight text-stone-900">
        <span className="flex size-6 items-center justify-center rounded-md bg-stone-900 text-[11px] font-bold text-white" aria-hidden>S</span>
        <span className="hidden sm:inline">Sooquna</span>
      </Link>
      <div className="flex flex-1 items-center gap-1">{children}</div>
      <LanguageSwitch />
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
  const pathname = useRouterState({ select: (st) => st.location.pathname });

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
    if (e.type === "domain.updated") qc.invalidateQueries({ queryKey: ["store", id, "domains"] });
  });

  if (lookup.isError) return (<><TopBar /><div className="p-6"><ErrorState error={lookup.error} /></div></>);
  const s = summary.data;
  const visible = nav.filter((n) => !n.perm || can(n.perm));
  // Highlight only the most specific item: /customers/segments is Segments, not also Customers.
  const rel = pathname.slice(`/store/${handle}`.length).replace(/\/$/, "");
  const activeTo = visible.map((n) => n.to).filter((to) => (to === "" ? rel === "" : rel === to || rel.startsWith(to + "/")))
    .sort((a, b) => b.length - a.length)[0];

  // Shopify shows a section's sub-items only while that section is open.
  const groupOf = new Map<string, string>();
  let parent = "";
  for (const n of nav) {
    if (!n.sub) parent = n.to;
    groupOf.set(n.to, parent);
  }
  const openGroup = activeTo === undefined ? undefined : groupOf.get(activeTo);
  // "/content" itself isn't a page: it opens Metaobjects (or Files without that permission).
  const shown = visible.filter((n) => !n.sub || groupOf.get(n.to) === openGroup)
    .map((n) => (n.to === "/content" ? { ...n, to: can("online_store.content") ? "/content/metaobjects" : "/content/files", group: "/content" } : { ...n, group: n.to }));

  // Opens the live storefront through a staff preview link. The tab opens
  // first (popup blockers allow it), then goes to the link.
  const viewStore = async () => {
    const tab = window.open("about:blank", "_blank");
    try {
      const p = await api<{ url: string }>(storePath(id!, "/themes/live/preview"), { body: {} });
      if (tab) tab.location.href = p.url; else window.open(p.url, "_blank");
    } catch {
      tab?.close();
      if (summary.data?.storefront_url) window.open(summary.data.storefront_url, "_blank", "noopener");
    }
  };

  const navList = (
    <nav className="flex h-full flex-col gap-px p-3 text-sm" aria-label={t("nav.menu")}>
      {shown.map((n) => {
        const eye = n.to === "/online-store/themes";
        const link = (
          <Link key={n.group} to={`/store/$handle${n.to}`} params={{ handle }} onClick={() => setMenu(false)}
            aria-current={activeTo === n.group ? "page" : undefined}
            className={cx(navItemCls, eye && "pe-9", n.sub && "ms-[18px] border-s border-stone-200 !rounded-s-none ps-4", n.soon && "text-stone-500", activeTo === n.group && navActive.className)}>
            {!n.sub && <n.icon className="size-4 shrink-0" aria-hidden />}
            <span className="flex-1 truncate">{t(n.label)}</span>
            {n.soon && <span className="rounded-full border border-stone-200 px-1.5 text-[10px] leading-4 text-stone-500">{t("common.coming_soon")}</span>}
          </Link>
        );
        if (!eye) return link;
        // Shopify's eye icon: opens the storefront as staff (past the password).
        return (
          <div key={n.group} className="group/eye relative">
            {link}
            <button type="button" onClick={() => void viewStore()} title={t("nav.view_store")} aria-label={t("nav.view_store")}
              className="absolute inset-y-0 end-1 my-auto flex size-6 items-center justify-center rounded text-stone-600 hover:bg-stone-200 hover:text-stone-900">
              <Eye className="size-3.5" />
            </button>
          </div>
        );
      })}
      <div className="flex-1" />
      <Link to="/store/$handle/settings" params={{ handle }} onClick={() => setMenu(false)} activeProps={navActive} className={navItemCls}>
        <Settings className="size-4 shrink-0" aria-hidden /><span>{t("nav.settings")}</span>
      </Link>
    </nav>
  );

  return (
    <div className="flex min-h-full flex-col">
      <TopBar>
        <button className="flex size-8 items-center justify-center rounded-md text-stone-600 hover:bg-stone-100 md:hidden" aria-label={t("nav.menu")} onClick={() => setMenu(!menu)}><Menu className="size-4" /></button>
        <span className="hidden text-stone-300 sm:inline" aria-hidden>/</span>
        <Link to="/stores" className="flex h-8 min-w-0 items-center gap-1.5 rounded-md px-2 text-sm font-medium text-stone-900 hover:bg-stone-100" title={t("user.stores")}>
          <span className="truncate">{s?.name ?? lookup.data?.name ?? "…"}</span><ChevronsUpDown className="size-3.5 shrink-0 text-stone-500" aria-hidden />
        </Link>
        <div className="flex flex-1 justify-center px-2"><CommandPalette /></div>
        {s && <a href={s.storefront_url} target="_blank" rel="noreferrer" className="hidden h-8 items-center gap-1.5 rounded-md border border-stone-200 px-2.5 text-sm text-stone-700 hover:bg-stone-50 hover:text-stone-900 sm:flex">{t("nav.view_store")}<ExternalLink className="size-3.5 rtl:-scale-x-100" aria-hidden /></a>}
        {id && <Bell storeId={id} />}
      </TopBar>
      <div className="flex flex-1">
        <aside className="sticky top-14 hidden h-[calc(100dvh-3.5rem)] w-60 shrink-0 overflow-y-auto border-e border-stone-200 bg-white md:block">{navList}</aside>
        {menu && (
          <div className="fixed inset-0 z-30 bg-white/60 backdrop-blur-[2px] md:hidden" onClick={() => setMenu(false)}>
            <aside className="h-full w-64 border-e border-stone-200 bg-white" onClick={(e) => e.stopPropagation()}>{navList}</aside>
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
