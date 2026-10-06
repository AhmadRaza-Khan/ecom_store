import { createRootRoute, createRoute, createRouter, Outlet, redirect } from "@tanstack/react-router";
import { Chooser } from "./routes/Chooser";
import { Onboarding } from "./routes/Onboarding";
import { CreateStore } from "./routes/CreateStore";
import { Home, ComingSoon } from "./routes/Home";
import { PartnerDashboard } from "./routes/Partner";
import { Accept } from "./routes/Accept";
import { StoreLayout } from "./components/Shell";
import { GeneralSettings, PlanSettings, SettingsHub, StoreStatus } from "./routes/settings/Settings";
import { UsersSettings } from "./routes/settings/Users";
import { NotificationSettings } from "./routes/settings/Notifications";
import { FilesSettings } from "./routes/settings/Files";
import { ActivitySettings } from "./routes/settings/Activity";
import { CustomDataSettings, MetaobjectEntries } from "./routes/settings/CustomData";
import { ProductList } from "./routes/products/ProductList";
import { ProductEditor } from "./routes/products/ProductEditor";
import { CollectionEditor, CollectionList } from "./routes/products/Collections";

const root = createRootRoute({ component: Outlet });
const r = (path: string, component: () => React.ReactNode, parent: typeof root | typeof store = root) =>
  createRoute({ getParentRoute: () => parent, path, component });

const index = createRoute({ getParentRoute: () => root, path: "/", beforeLoad: () => { throw redirect({ to: "/stores" }); } });
const store = createRoute({ getParentRoute: () => root, path: "/store/$handle", component: StoreLayout });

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
    r("/settings", SettingsHub, store),
    r("/settings/general", GeneralSettings, store),
    r("/settings/plan", PlanSettings, store),
    r("/settings/users", UsersSettings, store),
    r("/settings/notifications", NotificationSettings, store),
    r("/settings/files", FilesSettings, store),
    r("/settings/activity", ActivitySettings, store),
    r("/settings/store-status", StoreStatus, store),
    r("/settings/custom-data", CustomDataSettings, store),
    r("/products", ProductList, store),
    r("/products/$productId", ProductEditor, store),
    r("/collections", CollectionList, store),
    r("/collections/$collectionId", CollectionEditor, store),
    r("/content/metaobjects/$type", MetaobjectEntries, store),
    r("$", ComingSoon, store), // modules not built yet
  ]),
]);

export const router = createRouter({ routeTree, defaultPreload: "intent", scrollRestoration: true });

declare module "@tanstack/react-router" {
  interface Register {
    router: typeof router;
  }
}
