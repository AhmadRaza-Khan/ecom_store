// Sooquna's apps (specs-v2/43, pass 1): the App Store and the store's
// installed apps. Optional store features, card and pay-later providers and
// couriers are apps; built-in features stay under Online store › Features.
import { useMemo } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  BadgeCheck, BellRing, CalendarClock, MapPin, Palette, CalendarPlus, CreditCard, Eye, Gift, Heart, Inbox, Mail, Megaphone, MessageCircle, PackageCheck, PenLine,
  Radio, RotateCcw, Ruler, Search, Settings2, Share2, ShoppingBag, ShoppingCart, Sparkles, Star, Tag, TicketPercent, Truck, Undo2, ZoomIn, type LucideIcon,
} from "lucide-react";
import { api, requireStepUp, storePath } from "./api";
import { useStore } from "./store";
import type { Feature } from "../routes/online-store/Features";
import type { Key } from "../locales/en";

export type AppKind = "feature" | "payment" | "courier";

export type GatewayInfo = {
  provider: string; name: string; kind: "cards" | "pay_later"; countries: string[]; currencies: string[]; methods: string[]; signup_url: string; docs_url: string;
};
export type CarrierInfo = {
  carrier: string; name: string; countries: string[]; services: { code: string; name: string }[]; rates: boolean; cod: boolean; cancel: boolean;
  webhook: boolean; signup_url: string; docs_url: string;
};

export type App = {
  key: string; kind: AppKind; category: string; name?: string; developer: string; price: number;
  installed: boolean; active: boolean; preinstalled: boolean; available: boolean; unavailable?: "plan" | "locked" | "platform" | "currency";
  // built_in: a feature every store has (search, swatches, stock status…). Shown with the
  // apps so every feature is in one place; it can be switched off but not uninstalled.
  built_in?: boolean;
  manage?: string;
  feature?: Feature; gateway?: GatewayInfo; payment?: { enabled: boolean; test_mode: boolean; configured: boolean };
  carrier?: CarrierInfo; courier?: { enabled: boolean; test_mode: boolean; configured: boolean };
};

export const APP_CATEGORIES = ["shopping", "conversion", "orders", "engagement", "payments", "shipping"] as const;

// Feature icons, shared with Online store › Features.
export const featureIcons: Record<string, LucideIcon> = {
  wishlist: Heart, product_search: Search, variants_display: Palette, reviews: Star, related_products: Sparkles, back_in_stock: BellRing,
  abandoned_cart: ShoppingCart, discounts_storefront: TicketPercent, cod_confirmation: BadgeCheck, whatsapp_share: Share2,
  order_notifications: MessageCircle, product_badges: Tag, announcement_bar: Megaphone, newsletter_capture: Mail, stock_status: PackageCheck,
  size_guide: Ruler, order_tracking: MapPin, returns_requests: Undo2, reorder: RotateCcw, gift_cards: Gift, gift_message: PenLine,
  quick_view: Eye, image_zoom: ZoomIn, whatsapp_inbox: Inbox, whatsapp_catalog: ShoppingBag, whatsapp_broadcasts: Radio,
  post_purchase_offers: Gift, preorders: CalendarPlus,
};

// Official logos of the providers and couriers behind payment and courier
// apps (src/assets/app-logos/<key>.png, 128 px), shown on their App Store tiles.
const logoFiles = import.meta.glob<string>("../assets/app-logos/*.png", { eager: true, query: "?url", import: "default" });
const appLogos: Record<string, string> = Object.fromEntries(
  Object.entries(logoFiles).map(([path, url]) => [path.slice(path.lastIndexOf("/") + 1, -".png".length), url]),
);

export function appLogo(a: Pick<App, "key" | "kind">): string | undefined {
  return a.kind === "feature" ? undefined : appLogos[a.key];
}

export function appIcon(a: App): LucideIcon {
  if (a.kind === "payment") return a.gateway?.kind === "pay_later" ? CalendarClock : CreditCard;
  if (a.kind === "courier") return Truck;
  return featureIcons[a.key] ?? Settings2;
}

export function appName(a: App, t: (k: Key) => string) {
  return a.kind === "feature" ? t(`feat.${a.key}.name` as Key) : a.name ?? a.key;
}

export function appDescription(a: App, t: (k: Key) => string) {
  if (a.kind === "payment") return t(`pay.gw.${a.key}.hint` as Key);
  if (a.kind === "courier") return t(`cour.${a.key}.hint` as Key);
  return t(`feat.${a.key}.description` as Key);
}

export const appsQuery = (id: string | undefined) => ({
  queryKey: ["store", id, "apps"], enabled: !!id, staleTime: 30_000,
  queryFn: () => api<{ data: App[] }>(storePath(id!, "/app-store/apps")).then((r) => r.data),
});

// The store's features, the same query as Online store pages use (built-in
// ones are listed with the apps).
const featuresListQuery = (id: string | undefined) => ({
  queryKey: ["store", id, "features"], enabled: !!id, staleTime: 30_000,
  queryFn: () => api<{ data: Feature[] }>(storePath(id!, "/features")).then((r) => r.data),
});

// builtInApps: the built-in features as apps, always installed.
function builtInApps(features: Feature[]): App[] {
  return features.filter((f) => f.built_in).map((f) => ({
    key: f.key, kind: "feature", category: f.category, developer: "Sooquna", price: 0, installed: true, active: f.enabled, preinstalled: true,
    available: f.available && !f.locked, unavailable: f.locked ? "locked" : !f.available ? "plan" : undefined, manage: f.admin, feature: f, built_in: true,
  }));
}

// useApps: Sooquna's apps and the built-in features, in one list.
export function useApps() {
  const { id } = useStore();
  const apps = useQuery(appsQuery(id));
  const features = useQuery(featuresListQuery(id));
  const data = useMemo(() => (apps.data && features.data ? [...builtInApps(features.data), ...apps.data] : undefined), [apps.data, features.data]);
  return {
    data, isError: apps.isError || features.isError, error: apps.error ?? features.error,
    refetch: () => Promise.all([apps.refetch(), features.refetch()]),
  };
}

// useInstalledApps: the installed app keys (undefined while loading). The
// sidebar shows an app's own pages only while it's installed.
export function useInstalledApps(): Set<string> | undefined {
  const q = useApps();
  if (!q.data) return undefined;
  return new Set(q.data.filter((a) => a.installed).map((a) => a.key));
}

// Who may install or uninstall each kind.
export const appPermission: Record<AppKind, string> = { feature: "settings.general", payment: "settings.payments", courier: "settings.shipping" };

// useAppInstall installs or uninstalls an app. Payment apps need a recent
// second factor first; verifying leaves the page and comes back to retry.
export function useAppInstall() {
  const { id } = useStore();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async ({ app, install, returnTo }: { app: App; install: boolean; returnTo: string }) => {
      if (app.kind === "payment" && !(await requireStepUp(returnTo))) return null;
      return api<App>(storePath(id!, `/app-store/${app.kind}s/${app.key}/${install ? "install" : "uninstall"}`), { method: "POST" });
    },
    onSuccess: (a) => {
      if (!a) return;
      qc.setQueryData<App[]>(["store", id, "apps"], (old) => old?.map((x) => (x.key === a.key ? a : x)));
      for (const k of ["apps", "features", "payments", "couriers"]) void qc.invalidateQueries({ queryKey: ["store", id, k] });
    },
  });
}
