// Apps from developers in this store (specs-v2/43): what each adds (admin
// pages, theme blocks and embeds), embed switches, an update waiting for
// approval, and session tokens for their embedded pages.
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, storePath } from "./api";
import { useStore } from "./store";

export type EmbedSetting = { type: string; id?: string; label?: string; default?: unknown; options?: { value: string; label: string }[]; min?: number; max?: number; step?: number; info?: string };

export type AppEmbed = {
  handle: string; name: string; target: "head" | "body"; enabled: boolean; settings: Record<string, unknown>; schema: EmbedSetting[];
};

// AppFunction is an app's function at a checkout target (specs-v2/43 §4).
export type AppFunction = {
  handle: string; name: string; description: string; target: string; enabled: boolean; priority: number;
  settings: Record<string, unknown>; schema: EmbedSetting[]; on_error: "skip" | "block";
};

// AppExtension is an app's checkout UI extension or pixel (specs-v2/43 §5).
export type AppExtension = {
  handle: string; name: string; description: string; target?: string; network_access?: boolean; purposes?: ("analytics" | "marketing")[];
  enabled: boolean; settings: Record<string, unknown>; schema: EmbedSetting[];
};

export type PartnerApp = {
  id: string; name: string; handle: string; developer: string; client_id: string; app_url: string; embedded: boolean; version: string;
  scopes: string[]; installed_at: string; disabled: boolean;
  links: { label: string; path: string }[];
  blocks: { handle: string; name: string; type: string }[];
  embeds: AppEmbed[];
  functions: AppFunction[];
  checkout_extensions: AppExtension[];
  pixels: AppExtension[];
  update?: { version: string; message: string; scopes: string[]; new_scopes: string[] };
};

export const partnerAppsQuery = (id: string | undefined) => ({
  queryKey: ["store", id, "installed-apps"], enabled: !!id, staleTime: 60_000,
  queryFn: () => api<{ data: PartnerApp[] }>(storePath(id!, "/installed-apps")).then((r) => r.data),
});

export function usePartnerApps() {
  const { id } = useStore();
  return useQuery(partnerAppsQuery(id));
}

export function useSetEmbed(app: string) {
  const { id } = useStore();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ handle, enabled, settings }: { handle: string; enabled: boolean; settings: Record<string, unknown> }) =>
      api<AppEmbed>(storePath(id!, `/installed-apps/${app}/embeds/${handle}`), { method: "PUT", body: { enabled, settings } }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["store", id, "installed-apps"] }),
  });
}

export function useSetFunction(app: string) {
  const { id } = useStore();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ handle, ...body }: { handle: string; enabled: boolean; settings: Record<string, unknown>; priority: number }) =>
      api<AppFunction>(storePath(id!, `/installed-apps/${app}/functions/${handle}`), { method: "PUT", body }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["store", id, "installed-apps"] }),
  });
}

export function useSetExtension(app: string, kind: "checkout-extensions" | "pixels") {
  const { id } = useStore();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ handle, ...body }: { handle: string; enabled: boolean; settings: Record<string, unknown> }) =>
      api<AppExtension>(storePath(id!, `/installed-apps/${app}/${kind}/${handle}`), { method: "PUT", body }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["store", id, "installed-apps"] }),
  });
}

export function useUninstallPartnerApp() {
  const { id } = useStore();
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (app: string) => api(storePath(id!, `/apps/${app}`), { method: "DELETE" }),
    onSuccess: () => {
      for (const k of ["installed-apps", "apps"]) void qc.invalidateQueries({ queryKey: ["store", id, k] });
    },
  });
}

export function sessionToken(storeID: string, app: string) {
  return api<{ token: string; expires_at: string }>(storePath(storeID, `/installed-apps/${app}/session-token`), { method: "POST" });
}

// appPageURL is an app page inside the admin's frame: the app's URL plus the
// path, with the store and a session token in the query.
export function appPageURL(app: PartnerApp, path: string, store: { handle: string; id: string }, token: string) {
  const base = new URL(app.app_url);
  const u = new URL(path && path !== "/" ? path.replace(/^\/+/, "") : "", base.href.endsWith("/") ? base.href : base.href + "/");
  if (!path || path === "/") u.pathname = base.pathname;
  u.searchParams.set("shop", store.handle);
  u.searchParams.set("store_id", store.id);
  u.searchParams.set("embedded", "1");
  u.searchParams.set("id_token", token);
  return u.toString();
}
