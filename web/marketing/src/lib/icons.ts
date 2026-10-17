// Lucide icons (the admin's set), by name. Astro pages render them with
// components/Icon.astro, islands with islands/Icon.tsx: no icon font, only
// the icons used ship.
import {
  ArrowRight, BarChart3, Boxes, Check, ChevronDown, CircleAlert, CreditCard, Eye, FileText, Globe, GripVertical,
  Handshake, Languages, LayoutDashboard, Mail, Menu, MessageCircle, Monitor, Package, Palette, Plus, Search,
  Settings, Shirt, ShoppingBag, Smartphone, Sparkles, Store, Truck, Users, Wallet, X, Megaphone, Receipt,
  Code, Clock, MapPin, Banknote, ShieldCheck, BadgePercent, Layers,
} from "lucide";

export const icons = {
  "arrow-right": ArrowRight, chart: BarChart3, boxes: Boxes, check: Check, "chevron-down": ChevronDown,
  alert: CircleAlert, "credit-card": CreditCard, eye: Eye, file: FileText, globe: Globe, grip: GripVertical,
  handshake: Handshake, languages: Languages, dashboard: LayoutDashboard, mail: Mail, menu: Menu,
  message: MessageCircle, monitor: Monitor, package: Package, palette: Palette, plus: Plus, search: Search,
  settings: Settings, shirt: Shirt, bag: ShoppingBag, phone: Smartphone, sparkles: Sparkles, store: Store,
  truck: Truck, users: Users, wallet: Wallet, x: X, megaphone: Megaphone, receipt: Receipt, code: Code,
  clock: Clock, pin: MapPin, cash: Banknote, shield: ShieldCheck, percent: BadgePercent, layers: Layers,
} as const;

export type IconName = keyof typeof icons;
/** Icons that point somewhere: mirrored in right-to-left pages. */
export const directional = new Set<IconName>(["arrow-right"]);
