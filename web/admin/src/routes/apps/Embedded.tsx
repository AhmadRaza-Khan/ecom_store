// An app's page inside the admin (specs-v2/43). The app is framed with a
// session token in its URL, and talks to the admin through App Bridge
// (/app-bridge.js): postMessage with type sooquna:<action>, answered only
// for messages from the app's own origin and frame.
//
//   sooquna:session_token {id}          → {type, id, token, expires_at}
//   sooquna:navigate {path} | {admin}   → the app's path, or an admin page
//   sooquna:toast {message, error?}
//   sooquna:resize {height}
import { useEffect, useMemo, useRef, useState } from "react";
import { Link, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import { ArrowLeft, ExternalLink, PackageOpen } from "lucide-react";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { appPageURL, sessionToken, usePartnerApps } from "../../lib/partnerapps";
import { Banner, Button, Card, EmptyState, ErrorState, Page, Skeleton, useToast } from "../../components/ui";

export function EmbeddedAppPage() {
  const { t } = useI18n();
  const { handle, id } = useStore();
  const { appId } = useParams({ strict: false }) as { appId: string };
  const { path = "/" } = useSearch({ strict: false }) as { path?: string };
  const navigate = useNavigate();
  const toast = useToast();
  const q = usePartnerApps();
  const app = q.data?.find((a) => a.id === appId);
  const frame = useRef<HTMLIFrameElement>(null);
  const [src, setSrc] = useState<string>();
  const [failed, setFailed] = useState<Error>();
  const [height, setHeight] = useState<number>();
  const origin = useMemo(() => { try { return app ? new URL(app.app_url).origin : ""; } catch { return ""; } }, [app]);

  // The first token travels in the URL; later ones through App Bridge.
  useEffect(() => {
    if (!app || !id || !app.embedded || app.disabled) return;
    let live = true;
    sessionToken(id, app.id).then((r) => { if (live) setSrc(appPageURL(app, path, { handle, id }, r.token)); }, (e) => live && setFailed(e as Error));
    return () => { live = false; };
    // A new path reloads the frame (the app navigated through App Bridge or a link).
  }, [app?.id, app?.embedded, app?.disabled, id, path]); // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    if (!app || !id || !origin) return;
    const onMessage = (e: MessageEvent) => {
      if (e.origin !== origin || e.source !== frame.current?.contentWindow) return;
      const m = e.data as { type?: string; id?: string; path?: string; admin?: string; message?: string; error?: boolean; height?: number };
      const reply = (data: object) => (e.source as Window).postMessage(data, origin);
      switch (m?.type) {
        case "sooquna:session_token":
          sessionToken(id, app.id).then((r) => reply({ type: "sooquna:session_token", id: m.id, token: r.token, expires_at: r.expires_at }),
            () => reply({ type: "sooquna:session_token", id: m.id, error: "unavailable" }));
          break;
        case "sooquna:navigate":
          if (typeof m.admin === "string" && m.admin.startsWith("/") && !m.admin.startsWith("//")) {
            void navigate({ to: `/store/$handle${m.admin}` as never, params: { handle } as never });
          } else if (typeof m.path === "string" && m.path.startsWith("/") && !m.path.startsWith("//")) {
            // Only the address bar: the app has already moved itself.
            void navigate({ to: "/store/$handle/apps/x/$appId", params: { handle, appId: app.id }, search: { path: m.path } as never, replace: true });
          }
          break;
        case "sooquna:toast":
          if (typeof m.message === "string") toast(m.message.slice(0, 200), !!m.error);
          break;
        case "sooquna:resize":
          if (typeof m.height === "number" && m.height > 0) setHeight(Math.min(Math.round(m.height), 20000));
          break;
      }
    };
    window.addEventListener("message", onMessage);
    return () => window.removeEventListener("message", onMessage);
  }, [app, id, origin, handle, navigate, toast]);

  const back = <Link to="/store/$handle/apps" params={{ handle }}><Button variant="plain" size="sm" aria-label={t("astore.title")}><ArrowLeft className="size-4 rtl:-scale-x-100" /></Button></Link>;
  if (q.isError) return <Page title={t("astore.title")}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!q.data) return <Page title={t("astore.title")}><Card><Skeleton lines={8} /></Card></Page>;
  if (!app) return <Page title={t("astore.title")} back={back}><Card><EmptyState icon={<PackageOpen />} title={t("papp.not_installed")} body={t("papp.not_installed_body")} /></Card></Page>;
  const open = app.app_url && (
    <a href={app.app_url} target="_blank" rel="noopener noreferrer"><Button><ExternalLink className="size-4" />{t("papp.open_new_tab")}</Button></a>
  );
  return (
    <Page title={app.name} description={t("papp.by", { developer: app.developer || "—" })} back={back} actions={open}>
      {app.disabled && <Banner tone="critical"><strong>{t("papp.disabled")}</strong> {t("papp.disabled_body")}</Banner>}
      {!app.embedded && !app.disabled && <Banner tone="info"><strong>{t("papp.not_embedded")}</strong> {t("papp.not_embedded_body")}</Banner>}
      {failed && <ErrorState error={failed} />}
      {app.embedded && !app.disabled && !failed && (
        src ? (
          <iframe ref={frame} src={src} title={app.name} className="w-full rounded-xl border border-line bg-surface"
            style={{ height: height ? `${height}px` : "calc(100dvh - 180px)", minHeight: 400 }}
            sandbox="allow-scripts allow-forms allow-same-origin allow-popups allow-popups-to-escape-sandbox allow-downloads allow-modals"
            allow="clipboard-write" referrerPolicy="strict-origin" />
        ) : <Card><Skeleton lines={10} /></Card>
      )}
    </Page>
  );
}
