import { createRootRoute, createRoute, createRouter, lazyRouteComponent, Outlet, redirect } from "@tanstack/react-router";
import { Chooser } from "./routes/Chooser";
import { Onboarding } from "./routes/Onboarding";
import { CreateStore } from "./routes/CreateStore";
import { Home, ComingSoon } from "./routes/Home";
import { PartnerDashboard } from "./routes/Partner";
import { Accept } from "./routes/Accept";
import { StoreLayout } from "./components/Shell";

// Feature pages load on demand (specs 07 §9: route-level code splitting).
const GeneralSettings = lazyRouteComponent(() => import("./routes/settings/Settings"), "GeneralSettings");
const PlanSettings = lazyRouteComponent(() => import("./routes/settings/Settings"), "PlanSettings");
const SettingsIndex = lazyRouteComponent(() => import("./routes/settings/Settings"), "SettingsIndex");
const SettingsLayout = lazyRouteComponent(() => import("./routes/settings/Settings"), "SettingsLayout");
const MetaobjectsIndex = lazyRouteComponent(() => import("./routes/content/Metaobjects"), "MetaobjectsIndex");
const StoreStatus = lazyRouteComponent(() => import("./routes/settings/Settings"), "StoreStatus");
const UsersSettings = lazyRouteComponent(() => import("./routes/settings/Users"), "UsersSettings");
const NotificationSettings = lazyRouteComponent(() => import("./routes/settings/Notifications"), "NotificationSettings");
const FilesSettings = lazyRouteComponent(() => import("./routes/settings/Files"), "FilesSettings");
const ActivitySettings = lazyRouteComponent(() => import("./routes/settings/Activity"), "ActivitySettings");
const CustomDataSettings = lazyRouteComponent(() => import("./routes/settings/CustomData"), "CustomDataSettings");
const MetaobjectEntries = lazyRouteComponent(() => import("./routes/settings/CustomData"), "MetaobjectEntries");
const ProductList = lazyRouteComponent(() => import("./routes/products/ProductList"), "ProductList");
const ProductEditor = lazyRouteComponent(() => import("./routes/products/ProductEditor"), "ProductEditor");
const CollectionEditor = lazyRouteComponent(() => import("./routes/products/Collections"), "CollectionEditor");
const CollectionList = lazyRouteComponent(() => import("./routes/products/Collections"), "CollectionList");
const InventoryPage = lazyRouteComponent(() => import("./routes/inventory/InventoryPage"), "InventoryPage");
const TransferDetail = lazyRouteComponent(() => import("./routes/inventory/Transfers"), "TransferDetail");
const TransferList = lazyRouteComponent(() => import("./routes/inventory/Transfers"), "TransferList");
const PurchaseOrderDetail = lazyRouteComponent(() => import("./routes/inventory/PurchaseOrders"), "PurchaseOrderDetail");
const PurchaseOrderList = lazyRouteComponent(() => import("./routes/inventory/PurchaseOrders"), "PurchaseOrderList");
const CountDetail = lazyRouteComponent(() => import("./routes/inventory/Counts"), "CountDetail");
const CountList = lazyRouteComponent(() => import("./routes/inventory/Counts"), "CountList");
const InventorySettings = lazyRouteComponent(() => import("./routes/settings/Locations"), "InventorySettings");
const LocationsSettings = lazyRouteComponent(() => import("./routes/settings/Locations"), "LocationsSettings");
const LocationDetail = lazyRouteComponent(() => import("./routes/settings/Locations"), "LocationDetail");
const DiscountList = lazyRouteComponent(() => import("./routes/discounts/DiscountList"), "DiscountList");
const DiscountEditor = lazyRouteComponent(() => import("./routes/discounts/DiscountEditor"), "DiscountEditor");
const TaxSettings = lazyRouteComponent(() => import("./routes/settings/Taxes"), "TaxSettings");
const CustomerAccountsSettings = lazyRouteComponent(() => import("./routes/settings/CustomerAccounts"), "CustomerAccountsSettings");
const CustomerList = lazyRouteComponent(() => import("./routes/customers/CustomerList"), "CustomerList");
const CustomerDetail = lazyRouteComponent(() => import("./routes/customers/CustomerDetail"), "CustomerDetail");
const SegmentList = lazyRouteComponent(() => import("./routes/customers/Segments"), "SegmentList");
const SegmentEditor = lazyRouteComponent(() => import("./routes/customers/Segments"), "SegmentEditor");
const PrivacyRequests = lazyRouteComponent(() => import("./routes/customers/Privacy"), "PrivacyRequests");

const VariantEditor = lazyRouteComponent(() => import("./routes/products/VariantEditor"), "VariantEditor");
const ShippingSettings = lazyRouteComponent(() => import("./routes/settings/Shipping"), "ShippingSettings");
const ShippingProfileEditor = lazyRouteComponent(() => import("./routes/settings/ShippingProfile"), "ShippingProfileEditor");
const LocalDeliveryEditor = lazyRouteComponent(() => import("./routes/settings/LocalDelivery"), "LocalDeliveryEditor");
const CheckoutSettingsPage = lazyRouteComponent(() => import("./routes/settings/CheckoutSettings"), "CheckoutSettingsPage");
const ThemesPage = lazyRouteComponent(() => import("./routes/online-store/Themes"), "ThemesPage");
const OrderList = lazyRouteComponent(() => import("./routes/orders/OrderList"), "OrderList");
const OrderDetail = lazyRouteComponent(() => import("./routes/orders/OrderDetail"), "OrderDetail");
const FulfillOrder = lazyRouteComponent(() => import("./routes/orders/Fulfill"), "FulfillOrder");
const RefundOrder = lazyRouteComponent(() => import("./routes/orders/Refund"), "RefundOrder");
const DraftOrderList = lazyRouteComponent(() => import("./routes/orders/DraftOrders"), "DraftOrderList");
const DraftOrderEditor = lazyRouteComponent(() => import("./routes/orders/DraftOrders"), "DraftOrderEditor");
const AbandonedCheckoutList = lazyRouteComponent(() => import("./routes/orders/AbandonedCheckouts"), "AbandonedCheckoutList");
const AbandonedCheckoutDetail = lazyRouteComponent(() => import("./routes/orders/AbandonedCheckouts"), "AbandonedCheckoutDetail");
const PaymentsSettings = lazyRouteComponent(() => import("./routes/settings/Payments"), "PaymentsSettings");
const SearchDiscoveryPage = lazyRouteComponent(() => import("./routes/online-store/SearchDiscovery"), "SearchDiscoveryPage");
const DomainsSettings = lazyRouteComponent(() => import("./routes/settings/Domains"), "DomainsSettings");
const PoliciesSettings = lazyRouteComponent(() => import("./routes/settings/Policies"), "PoliciesSettings");
const PageList = lazyRouteComponent(() => import("./routes/online-store/Pages"), "PageList");
const PageEditor = lazyRouteComponent(() => import("./routes/online-store/Pages"), "PageEditor");
const PreferencesPage = lazyRouteComponent(() => import("./routes/online-store/Preferences"), "PreferencesPage");
const ArticleList = lazyRouteComponent(() => import("./routes/content/BlogPosts"), "ArticleList");
const ArticleEditor = lazyRouteComponent(() => import("./routes/content/BlogPosts"), "ArticleEditor");
const CommentList = lazyRouteComponent(() => import("./routes/content/BlogPosts"), "CommentList");
const MenuList = lazyRouteComponent(() => import("./routes/content/Menus"), "MenuList");
const MenuEditor = lazyRouteComponent(() => import("./routes/content/Menus"), "MenuEditor");
const RedirectList = lazyRouteComponent(() => import("./routes/content/Redirects"), "RedirectList");
const FormSubmissions = lazyRouteComponent(() => import("./routes/content/FormSubmissions"), "FormSubmissions");
const root = createRootRoute({ component: Outlet });
const r = (path: string, component: Parameters<typeof createRoute>[0]["component"], parent: typeof root | typeof store | typeof settings = root) =>
  createRoute({ getParentRoute: () => parent, path, component });

const index = createRoute({ getParentRoute: () => root, path: "/", beforeLoad: () => { throw redirect({ to: "/stores" }); } });
const store = createRoute({ getParentRoute: () => root, path: "/store/$handle", component: StoreLayout });
const settings = createRoute({ getParentRoute: () => store, path: "/settings", component: SettingsLayout });

const tokenSearch = (s: Record<string, unknown>): { token?: string } => (typeof s.token === "string" ? { token: s.token } : {});
const accept = (path: string, kind: Parameters<typeof Accept>[0]["kind"]) =>
  createRoute({ getParentRoute: () => root, path, validateSearch: tokenSearch, component: () => <Accept kind={kind} /> });

const routeTree = root.addChildren([
  index,
  r("/stores", Chooser),
  createRoute({ getParentRoute: () => root, path: "/stores/new", component: CreateStore,
    validateSearch: (s: Record<string, unknown>): { org?: string } => (typeof s.org === "string" ? { org: s.org } : {}) }),
  r("/onboarding", Onboarding),
  r("/partners/$org", PartnerDashboard),
  accept("/invitations/accept", "invitation"),
  accept("/ownership-transfers/accept", "ownership"),
  accept("/transfers/accept", "transfer"),
  accept("/organizations/accept", "organization"),
  store.addChildren([
    r("/", Home, store),
    r("/products", ProductList, store),
    r("/products/$productId", ProductEditor, store),
    r("/products/$productId/variants/$variantId", VariantEditor, store),
    r("/collections", CollectionList, store),
    r("/collections/$collectionId", CollectionEditor, store),
    createRoute({ getParentRoute: () => store, path: "/content", beforeLoad: ({ params }) => { throw redirect({ to: "/store/$handle/content/metaobjects", params }); } }),
    r("/content/metaobjects", MetaobjectsIndex, store),
    r("/content/metaobjects/$type", MetaobjectEntries, store),
    r("/content/files", FilesSettings, store),
    r("/content/menus", MenuList, store),
    r("/content/menus/redirects", RedirectList, store),
    r("/content/menus/$menuId", MenuEditor, store),
    r("/content/blog-posts", ArticleList, store),
    r("/content/blog-posts/comments", CommentList, store),
    r("/content/blog-posts/$articleId", ArticleEditor, store),
    r("/content/forms", FormSubmissions, store),
    createRoute({ getParentRoute: () => store, path: "/settings/files", beforeLoad: ({ params }) => { throw redirect({ to: "/store/$handle/content/files", params }); } }),
    createRoute({ getParentRoute: () => store, path: "/customers/privacy", beforeLoad: ({ params }) => { throw redirect({ to: "/store/$handle/settings/customer-privacy", params }); } }),
    settings.addChildren([
      r("/", SettingsIndex, settings),
      r("/general", GeneralSettings, settings),
      r("/plan", PlanSettings, settings),
      r("/users", UsersSettings, settings),
      r("/payments", PaymentsSettings, settings),
      r("/checkout", CheckoutSettingsPage, settings),
      r("/customer-accounts", CustomerAccountsSettings, settings),
      r("/shipping", ShippingSettings, settings),
      r("/shipping/profiles/$profileId", ShippingProfileEditor, settings),
      r("/shipping/local-delivery/$locationId", LocalDeliveryEditor, settings),
      r("/taxes", TaxSettings, settings),
      r("/locations", LocationsSettings, settings),
      r("/locations/$locationId", LocationDetail, settings),
      r("/inventory", InventorySettings, settings),
      r("/domains", DomainsSettings, settings),
      r("/policies", PoliciesSettings, settings),
      r("/notifications", NotificationSettings, settings),
      r("/custom-data", CustomDataSettings, settings),
      r("/customer-privacy", PrivacyRequests, settings),
      r("/activity", ActivitySettings, settings),
      r("/store-status", StoreStatus, settings),
    ]),
    createRoute({ getParentRoute: () => store, path: "/inventory", component: InventoryPage,
      validateSearch: (s: Record<string, unknown>): { location?: string } => (typeof s.location === "string" ? { location: s.location } : {}) }),
    r("/inventory/counts", CountList, store),
    r("/inventory/counts/$countId", CountDetail, store),
    r("/transfers", TransferList, store),
    r("/transfers/$transferId", TransferDetail, store),
    r("/purchase-orders", PurchaseOrderList, store),
    r("/purchase-orders/$poId", PurchaseOrderDetail, store),
    r("/discounts", DiscountList, store),
    createRoute({ getParentRoute: () => store, path: "/discounts/$discountId", component: DiscountEditor,
      validateSearch: (s: Record<string, unknown>): { type?: "product" | "order" | "bxgy" | "shipping" } =>
        (typeof s.type === "string" && ["product", "order", "bxgy", "shipping"].includes(s.type) ? { type: s.type as "product" } : {}) }),
    createRoute({ getParentRoute: () => store, path: "/customers", component: CustomerList,
      validateSearch: (s: Record<string, unknown>): { segment?: string } => (typeof s.segment === "string" ? { segment: s.segment } : {}) }),
    r("/online-store/themes", ThemesPage, store),
    r("/online-store/pages", PageList, store),
    r("/online-store/pages/$pageId", PageEditor, store),
    r("/online-store/preferences", PreferencesPage, store),
    r("/online-store/search", SearchDiscoveryPage, store),
    r("/orders", OrderList, store),
    r("/orders/$orderId", OrderDetail, store),
    createRoute({ getParentRoute: () => store, path: "/orders/$orderId/fulfill", component: FulfillOrder,
      validateSearch: (s: Record<string, unknown>): { fo?: string } => (typeof s.fo === "string" ? { fo: s.fo } : {}) }),
    r("/orders/$orderId/refund", RefundOrder, store),
    r("/draft_orders", DraftOrderList, store),
    r("/draft_orders/$draftId", DraftOrderEditor, store),
    r("/orders/abandoned", AbandonedCheckoutList, store),
    r("/orders/abandoned/$checkoutId", AbandonedCheckoutDetail, store),
    r("/customers/segments", SegmentList, store),
    r("/customers/segments/$segmentId", SegmentEditor, store),
    r("/customers/$customerId", CustomerDetail, store),
    r("$", ComingSoon, store), // modules not built yet
  ]),
]);

export const router = createRouter({ routeTree, defaultPreload: "intent", scrollRestoration: true });

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router;
  }
}
