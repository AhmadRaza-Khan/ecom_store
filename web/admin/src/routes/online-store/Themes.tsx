import { useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Code2, ExternalLink, Eye, MoreHorizontal, Paintbrush, Palette, Store, Upload } from "lucide-react";
import { Link } from "@tanstack/react-router";
import { API_URL, ApiError, api, download, isAuthPrompt, storePath } from "../../lib/api";
import { accessToken } from "../../lib/auth";
import { HELP_URL } from "../../lib/help";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Banner, Button, Card, confirmDialog, cx, ErrorState, Field, Input, Modal, Page, Skeleton, useToast } from "../../components/ui";
import { MenuButton } from "../../components/FilterPill";
import type { Key } from "../../locales/en";
import { ScheduleModal, ThemeSchedulesCard } from "./ThemeSchedules";
import { ConnectGitHubModal, GitHubBadge, GitHubCard, useGitHub, useGitHubReturn } from "./ThemeGitHub";

type Theme = {
  id: string; name: string; role: "main" | "unpublished" | "development"; source: "library" | "upload" | "duplicate" | "github";
  library_key?: string; library_version?: string; latest_version?: string; update_available: boolean; version: number;
  created_at: string; updated_at: string;
};
type LibraryTheme = { key: string; name: string; version: string; description: string; author: string; default: boolean };

// Library themes with screenshots (public/theme-previews/<key>-<desktop|mobile>-<en|ar>.webp).
const previews = new Set(["sufra", "anbar", "dukkan"]);

// A theme's preview card: screenshots of the library theme it came from
// when there are some, else a stylised storefront.
export function ThemeArt({ name, live, small, themeKey }: { name: string; live?: boolean; small?: boolean; themeKey?: string }) {
  const { locale } = useI18n();
  if (themeKey && previews.has(themeKey)) {
    const lang = locale === "ar" ? "ar" : "en";
    return (
      <div className={cx("relative overflow-hidden rounded-lg ring-1 ring-stone-200", live ? "aspect-[16/10]" : "aspect-[16/11]")} aria-hidden>
        <img src={`/theme-previews/${themeKey}-desktop-${lang}.webp`} alt="" width={960} height={600} loading="lazy" className="size-full object-cover object-top" />
        {!small && <img src={`/theme-previews/${themeKey}-mobile-${lang}.webp`} alt="" width={390} height={844} loading="lazy"
          className="absolute bottom-2 end-2 w-[18%] rounded-md shadow-lg ring-1 ring-black/10" />}
      </div>
    );
  }
  return (
    <div className={cx("relative overflow-hidden rounded-lg ring-1 ring-stone-200", live ? "aspect-[16/10]" : "aspect-[16/11]")} style={{ background: "#FBF8F3" }} aria-hidden>
      <div className="flex h-[12%] items-center justify-between px-[6%]" style={{ background: "#1F1B16" }}>
        <span className="h-[30%] w-[22%] rounded-sm bg-[#FBF8F3]/70" />
        <span className="flex gap-[4%] w-[30%] justify-end"><span className="h-1.5 w-1.5 rounded-full bg-[#FBF8F3]/70" /><span className="h-1.5 w-1.5 rounded-full bg-[#FBF8F3]/70" /></span>
      </div>
      <div className="relative mx-[6%] mt-[5%] h-[40%] overflow-hidden rounded-md" style={{ background: "linear-gradient(135deg,#d9c3a5,#8a5a3b)" }}>
        <span className="absolute bottom-[14%] start-[6%] h-[14%] w-[44%] rounded-sm bg-white/80" />
        <span className="absolute bottom-[34%] start-[6%] h-[10%] w-[30%] rounded-sm bg-white/50" />
      </div>
      <div className="mx-[6%] mt-[4%] grid grid-cols-4 gap-[3%]">
        {[0, 1, 2, 3].map((i) => <span key={i} className="aspect-[3/4] rounded-[3px]" style={{ background: ["#EFE7DA", "#E5D7C3", "#D9C3A5", "#EFE7DA"][i] }} />)}
      </div>
      <span className="absolute bottom-2 end-3 font-serif text-xs text-stone-500">{name}</span>
    </div>
  );
}

async function uploadZip(storeId: string, file: File) {
  const res = await fetch(API_URL + storePath(storeId, "/themes/upload"), {
    method: "POST", body: file, headers: { "Content-Type": "application/zip", Authorization: `Bearer ${await accessToken()}` },
  });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new ApiError(res.status, body);
  return body as Theme;
}

// Storefront > Themes — the live theme on top, the theme library
// (installed, unpublished themes) below, and "Add theme".
export function ThemesPage() {
  const { t, relative } = useI18n();
  const { id, handle, can, summary } = useStore();
  // The theme editors open in a new tab (full-screen tools, outside the admin).
  const openEditor = (themeId: string, kind: "code" | "customize") =>
    window.open(`/editor/${encodeURIComponent(summary.data!.handle)}/themes/${themeId}/${kind}`, "_blank", "noopener");
  const qc = useQueryClient();
  const toast = useToast();
  const [modal, setModal] = useState<"" | "library" | { rename: Theme }>("");
  const [scheduling, setScheduling] = useState<Theme | null>(null);
  const [updating, setUpdating] = useState<Theme | null>(null);
  const [github, setGitHub] = useState<false | { theme?: Theme }>(false);
  const gh = useGitHub();
  useGitHubReturn();
  const [problems, setProblems] = useState<string[]>([]);
  const fileRef = useRef<HTMLInputElement>(null);
  const themes = useQuery({ queryKey: ["store", id, "themes"], enabled: !!id, queryFn: () => api<{ data: Theme[] }>(storePath(id!, "/themes")).then((r) => r.data) });
  const invalidate = () => qc.invalidateQueries({ queryKey: ["store", id, "themes"] });
  const fail = (e: Error) => {
    if (isAuthPrompt(e)) return;
    if (e instanceof ApiError && e.errors.length) setProblems(e.errors.map((x) => x.message ?? x.field));
    toast(e.message, true);
  };
  const act = useMutation({
    mutationFn: ({ path, method, body }: { path: string; method?: string; body?: unknown; done: string }) =>
      api(storePath(id!, path), { method: method ?? "POST", body: body ?? {} }),
    onSuccess: (_, v) => { toast(v.done); setProblems([]); invalidate(); },
    onError: fail,
  });
  const upload = useMutation({
    mutationFn: (f: File) => uploadZip(id!, f),
    onSuccess: (th) => { toast(t("themes.uploaded", { name: th.name })); setProblems([]); invalidate(); },
    onError: fail,
  });
  const preview = useMutation({
    mutationFn: (themeId: string) => api<{ url: string }>(storePath(id!, `/themes/${themeId}/preview`), { body: {} }),
    onSuccess: (p) => window.open(p.url, "_blank", "noopener"),
    onError: fail,
  });

  const publish = can("online_store.themes.publish");
  const live = themes.data?.find((th) => th.role === "main");
  const others = themes.data?.filter((th) => th.role !== "main") ?? [];
  const storefront = summary.data?.storefront_url;

  const menu = (th: Theme) => (
    <MenuButton label={<MoreHorizontal className="size-4" />}>
      {(close) => {
        const item = (label: string, run: () => void, critical = false) => (
          <button key={label} type="button" role="menuitem" className={cx("block w-full rounded-lg px-2 py-1.5 text-start text-sm hover:bg-stone-50", critical && "text-red-700")}
            onClick={() => { close(); run(); }}>{label}</button>
        );
        return (
          <>
            {item(t("themes.preview"), () => preview.mutate(th.id))}
            {publish && th.update_available && th.role !== "development" && item(t("tupd.menu", { version: th.latest_version ?? "" }), () => setUpdating(th))}
            {publish && th.role === "unpublished" && item(t("tsch.menu"), () => setScheduling(th))}
            {publish && item(t("themes.rename"), () => setModal({ rename: th }))}
            {publish && gh.available && !gh.byTheme.has(th.id) && th.role !== "development" && item(t("tgh.connect_menu"), () => setGitHub({ theme: th }))}
            {publish && item(t("themes.duplicate"), () => act.mutate({ path: `/themes/${th.id}/duplicate`, done: t("themes.duplicated") }))}
            {item(t("themes.download"), () => void download(storePath(id!, `/themes/${th.id}/download`), `${th.name}.zip`).catch(fail))}
            {item(can("online_store.themes.edit_code") ? t("themes.edit_code") : t("themes.view_code"), () => openEditor(th.id, "code"))}
            {publish && th.role !== "main" && item(t("themes.delete"), async () => {
              if (await confirmDialog({ title: t("themes.delete_title", { name: th.name }), body: t("themes.delete_body"), tone: "critical", confirmLabel: t("themes.delete") }))
                act.mutate({ path: `/themes/${th.id}`, method: "DELETE", done: t("themes.deleted") });
            }, true)}
          </>
        );
      }}
    </MenuButton>
  );

  const actions = publish && (
    <>
      <input ref={fileRef} type="file" accept=".zip,application/zip" className="hidden" onChange={(e) => { const f = e.target.files?.[0]; if (f) upload.mutate(f); e.target.value = ""; }} />
      <Button onClick={() => fileRef.current?.click()} loading={upload.isPending}><Upload className="size-4" />{t("themes.upload")}</Button>
      <Link to="/store/$handle/storefront/themes/store" params={{ handle }}><Button><Store className="size-4" />{t("tstore.title")}</Button></Link>
      <Button variant="primary" onClick={() => setModal("library")}><Palette className="size-4" />{t("themes.add")}</Button>
    </>
  );

  return (
    <Page title={t("themes.title")} actions={actions}>
      {problems.length > 0 && (
        <Banner tone="critical">
          <p className="font-medium">{t("themes.check_failed")}</p>
          <ul className="mt-1 list-disc ps-5 font-mono text-xs">{problems.slice(0, 8).map((p) => <li key={p}>{p}</li>)}</ul>
        </Banner>
      )}
      {themes.isPending ? <Card><Skeleton lines={6} /></Card> : themes.isError ? <ErrorState error={themes.error} retry={() => themes.refetch()} /> : (
        <>
          {live ? (
            <Card>
              <div className="grid gap-6 md:grid-cols-[minmax(0,20rem)_1fr] md:items-center">
                <ThemeArt name={live.name} live themeKey={live.library_key} />
                <div className="space-y-3">
                  <div className="flex flex-wrap items-center gap-2">
                    <Badge tone="success">{t("themes.current")}</Badge>
                    {live.update_available && (publish
                      ? <button type="button" onClick={() => setUpdating(live)} className="rounded-full focus-visible:outline focus-visible:outline-2"><Badge tone="info">{t("themes.update_available", { version: live.latest_version ?? "" })}</Badge></button>
                      : <Badge tone="info">{t("themes.update_available", { version: live.latest_version ?? "" })}</Badge>)}
                    {gh.byTheme.get(live.id) && <GitHubBadge conn={gh.byTheme.get(live.id)!} />}
                  </div>
                  <h2 className="text-xl font-semibold">{live.name}</h2>
                  <p className="text-sm text-stone-600">
                    {live.library_version ? t("themes.version", { version: live.library_version }) + " · " : ""}{t("themes.saved", { when: relative(live.updated_at) })}
                  </p>
                  {storefront && <a href={storefront} target="_blank" rel="noreferrer" dir="ltr" className="inline-block text-sm text-blue-700 hover:underline">{storefront.replace("https://", "")}</a>}
                  <div className="flex flex-wrap gap-2 pt-1">
                    {can("online_store.themes.customize") && <Button variant="primary" onClick={() => openEditor(live.id, "customize")}><Paintbrush className="size-4" />{t("themes.customize")}</Button>}
                    <Button onClick={() => preview.mutate(live.id)} loading={preview.isPending && preview.variables === live.id}><Eye className="size-4" />{t("themes.preview")}</Button>
                    {menu(live)}
                  </div>
                </div>
              </div>
            </Card>
          ) : (
            <Card><p className="text-sm text-stone-600">{t("themes.none_live")}</p></Card>
          )}

          {live && <ThemeErrors themeId={live.id} />}
          <ThemeSchedulesCard />

          <Card title={t("themes.library")}>
            <p className="-mt-2 mb-4 text-sm text-stone-600">{t("themes.library_hint")}</p>
            {others.length === 0 ? (
              <div className="rounded-lg border border-dashed border-stone-300 p-8 text-center text-sm text-stone-500">{t("themes.library_empty")}</div>
            ) : (
              <ul className="-mx-5 -mb-5 divide-y divide-stone-100 border-t border-stone-100">
                {others.map((th) => (
                  <li key={th.id} className="flex flex-wrap items-center gap-4 px-5 py-4">
                    <div className="w-28 shrink-0"><ThemeArt name="" small themeKey={th.library_key} /></div>
                    <div className="min-w-0 flex-1">
                      <p className="flex items-center gap-2 font-medium"><span className="truncate">{th.name}</span>{th.role === "development" && <Badge>{t("themes.development")}</Badge>}{th.update_available && th.role !== "development" && <Badge tone="info">{t("themes.update_available", { version: th.latest_version ?? "" })}</Badge>}{gh.byTheme.get(th.id) && <GitHubBadge conn={gh.byTheme.get(th.id)!} />}</p>
                      <p className="text-xs text-stone-500">{t(`themes.source.${th.source}` as Key)} · {t("themes.saved", { when: relative(th.updated_at) })}</p>
                    </div>
                    <div className="flex items-center gap-2">
                      {publish && th.role !== "development" && <Button onClick={async () => {
                        if (await confirmDialog({ title: t("themes.publish_title", { name: th.name }), body: t("themes.publish_body"), confirmLabel: t("themes.publish") }))
                          act.mutate({ path: `/themes/${th.id}/publish`, done: t("themes.published", { name: th.name }) });
                      }}>{t("themes.publish")}</Button>}
                      {can("online_store.themes.customize") && <Button variant="plain" onClick={() => openEditor(th.id, "customize")}>{t("themes.customize")}</Button>}
                      {menu(th)}
                    </div>
                  </li>
                ))}
              </ul>
            )}
          </Card>

          <GitHubCard themes={themes.data ?? []} onConnect={() => setGitHub({})} />
          <DeveloperCard />
        </>
      )}
      {github && <ConnectGitHubModal themes={(themes.data ?? []).filter((th) => th.role !== "development")} theme={github.theme} onClose={() => setGitHub(false)} />}
      {scheduling && <ScheduleModal theme={scheduling} onClose={() => setScheduling(null)} />}
      {updating && <UpdateModal theme={updating} onClose={() => setUpdating(null)} onDone={invalidate} />}
      {modal === "library" && <LibraryModal onClose={() => setModal("")} onAdded={() => { setModal(""); invalidate(); }} />}
      {typeof modal === "object" && <RenameModal theme={modal.rename} onClose={() => setModal("")} onSave={(name) =>
        act.mutate({ path: `/themes/${modal.rename.id}`, method: "PATCH", body: { name }, done: t("themes.renamed") }, { onSuccess: () => setModal("") })} />}
    </Page>
  );
}

type CLIDevice = { id: string; name: string; current: boolean; created_at: string; last_used_at: string };

// Building a theme on your computer: the sooquna CLI, and the computers
// you're signed in to it on (sign one out to end its access).
function DeveloperCard() {
  const { t, relative, locale } = useI18n();
  const qc = useQueryClient();
  const toast = useToast();
  const devices = useQuery({ queryKey: ["me", "cli-devices"], queryFn: () => api<{ data: CLIDevice[] }>("/me/cli-devices").then((r) => r.data) });
  const signOut = useMutation({
    mutationFn: (d: CLIDevice) => api(`/me/cli-devices/${d.id}`, { method: "DELETE" }),
    onSuccess: () => { toast(t("themes.cli_signed_out")); qc.invalidateQueries({ queryKey: ["me", "cli-devices"] }); },
    onError: (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  return (
    <Card>
      <div className="flex items-start gap-3">
        <Code2 className="mt-0.5 size-5 shrink-0 text-stone-500" />
        <div className="min-w-0 flex-1 text-sm text-stone-600">
          <p className="font-medium text-stone-900">{t("themes.dev_title")}</p>
          <p>{t("themes.dev_body")}</p>
          <pre dir="ltr" className="mt-3 overflow-x-auto rounded-lg bg-stone-900 px-3 py-2 font-mono text-xs text-stone-100">{"sooquna login\nsooquna theme init my-theme\ncd my-theme && sooquna theme dev --store <your-store>"}</pre>
          <a className="mt-2 inline-flex items-center gap-1 font-medium text-brand hover:underline" href={`${HELP_URL}${locale === "ar" ? "/ar" : ""}/docs/themes/cli`} target="_blank" rel="noreferrer">
            {t("themes.cli_docs")}<ExternalLink className="size-3.5" /></a>
          {!!devices.data?.length && (
            <div className="mt-4">
              <p className="mb-1 font-medium text-stone-900">{t("themes.cli_devices")}</p>
              <ul className="divide-y divide-stone-100 rounded-lg border border-stone-200">
                {devices.data.map((d) => (
                  <li key={d.id} className="flex items-center gap-3 px-3 py-2">
                    <div className="min-w-0 flex-1">
                      <p className="truncate text-stone-900">{d.name}</p>
                      <p className="text-xs text-stone-500">{t("themes.cli_last_used", { when: relative(d.last_used_at) })}</p>
                    </div>
                    <Button variant="plain" disabled={signOut.isPending} onClick={async () => {
                      if (await confirmDialog({ title: t("themes.cli_sign_out_title", { name: d.name }), body: t("themes.cli_sign_out_body"), confirmLabel: t("themes.cli_sign_out"), tone: "critical" }))
                        signOut.mutate(d);
                    }}>{t("themes.cli_sign_out")}</Button>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
      </div>
    </Card>
  );
}

type RenderError = { path: string; message: string; url: string; at: string };

// Liquid errors the live storefront hit (sections render empty for shoppers;
// the merchant or developer sees why here).
function ThemeErrors({ themeId }: { themeId: string }) {
  const { t, relative } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const errors = useQuery({ queryKey: ["store", id, "themes", themeId, "errors"], enabled: !!id,
    queryFn: () => api<{ data: RenderError[] }>(storePath(id!, `/themes/${themeId}/errors`)).then((r) => r.data) });
  const clear = useMutation({
    mutationFn: () => api(storePath(id!, `/themes/${themeId}/errors`), { method: "DELETE" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["store", id, "themes", themeId, "errors"] }),
  });
  if (!errors.data?.length) return null;
  return (
    <Card title={t("themes.errors_title", { n: errors.data.length })}
      actions={can("online_store.themes.edit_code") && <Button variant="plain" loading={clear.isPending} onClick={() => clear.mutate()}>{t("themes.errors_clear")}</Button>}>
      <p className="-mt-2 mb-3 text-sm text-stone-600">{t("themes.errors_hint")}</p>
      <ul className="-mx-5 -mb-5 divide-y divide-stone-100 border-t border-stone-100">
        {errors.data.slice(0, 20).map((e) => (
          <li key={e.path + e.message} className="px-5 py-3 text-sm">
            <div className="flex flex-wrap items-baseline justify-between gap-2">
              <code className="font-mono text-xs font-medium text-red-700">{e.path}</code>
              <span className="text-xs text-stone-500">{relative(e.at)} · <span dir="ltr">{e.url}</span></span>
            </div>
            <p className="mt-1 break-words font-mono text-xs text-stone-700">{e.message}</p>
          </li>
        ))}
      </ul>
    </Card>
  );
}

function LibraryModal({ onClose, onAdded }: { onClose: () => void; onAdded: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const toast = useToast();
  const lib = useQuery({ queryKey: ["store", id, "themes", "library"], enabled: !!id,
    queryFn: () => api<{ data: LibraryTheme[] }>(storePath(id!, "/themes/library")).then((r) => r.data) });
  const add = useMutation({
    mutationFn: (key: string) => api<Theme>(storePath(id!, "/themes"), { body: { library_key: key } }),
    onSuccess: (th) => { toast(t("themes.added", { name: th.name })); onAdded(); },
    onError: (e) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  return (
    <Modal open title={t("themes.add_title")} onClose={onClose}>
      {lib.isPending ? <Skeleton lines={3} /> : (
        <ul className="grid gap-4 sm:grid-cols-2">
          {lib.data?.map((l) => (
            <li key={l.key} className="space-y-2">
              <ThemeArt name={l.name} themeKey={l.key} />
              <div className="flex items-center justify-between gap-2">
                <div><p className="font-medium">{l.name} <span className="text-xs text-stone-500">v{l.version}</span></p><p className="text-xs text-stone-500">{l.author}</p></div>
                <Button onClick={() => add.mutate(l.key)} loading={add.isPending && add.variables === l.key}>{t("themes.add_short")}</Button>
              </div>
              <p className="text-sm text-stone-600">{l.description}</p>
            </li>
          ))}
        </ul>
      )}
    </Modal>
  );
}

function RenameModal({ theme, onClose, onSave }: { theme: Theme; onClose: () => void; onSave: (name: string) => void }) {
  const { t } = useI18n();
  const [name, setName] = useState(theme.name);
  return (
    <Modal open title={t("themes.rename")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={!name.trim()} onClick={() => onSave(name)}>{t("common.save")}</Button></>}>
      <Field label={t("themes.name")}><Input autoFocus maxLength={100} value={name} onChange={(e) => setName(e.target.value)} /></Field>
    </Modal>
  );
}

type UpdateInfo = { from: string; to: string; versions: { version: string; changelog: string; created_at: string }[] };
type UpdateResult = { theme: Theme; conflicts: { path: string; reason: "code_replaced" | "kept_yours" }[] };

// Updating a theme makes an updated copy (unpublished) that keeps the
// merchant's customizations; the current theme stays as it is.
function UpdateModal({ theme, onClose, onDone }: { theme: Theme; onClose: () => void; onDone: () => void }) {
  const { t, date } = useI18n();
  const { id } = useStore();
  const toast = useToast();
  const info = useQuery({ queryKey: ["store", id, "themes", theme.id, "update"], enabled: !!id,
    queryFn: () => api<UpdateInfo>(storePath(id!, `/themes/${theme.id}/update`)) });
  const run = useMutation({
    mutationFn: () => api<UpdateResult>(storePath(id!, `/themes/${theme.id}/update`), { body: {} }),
    onSuccess: (r) => { toast(t("tupd.done", { name: r.theme.name })); onDone(); },
    onError: (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const res = run.data;
  return (
    <Modal open title={t("tupd.title", { name: theme.name })} onClose={onClose}
      footer={res ? <Button variant="primary" onClick={onClose}>{t("tupd.close")}</Button> : <>
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={run.isPending} disabled={!info.data} onClick={() => run.mutate()}>{t("tupd.run")}</Button></>}>
      {info.isPending ? <Skeleton lines={4} /> : info.isError ? <ErrorState error={info.error} /> : res ? (
        <div className="space-y-3 text-sm">
          <p>{t("tupd.result", { name: res.theme.name })}</p>
          {res.conflicts.length > 0 && (
            <>
              <p className="text-stone-600">{t("tupd.conflicts")}</p>
              <ul className="space-y-1">
                {res.conflicts.map((c) => (
                  <li key={c.path} className="flex flex-wrap items-baseline gap-2"><code dir="ltr" className="font-mono text-xs">{c.path}</code>
                    <span className="text-xs text-stone-500">{t(`tupd.reason.${c.reason}` as Key)}</span></li>
                ))}
              </ul>
            </>
          )}
        </div>
      ) : (
        <div className="space-y-4 text-sm">
          <p className="text-stone-600">{t("tupd.body", { from: info.data.from, to: info.data.to })}</p>
          <ul className="max-h-72 space-y-3 overflow-y-auto">
            {info.data.versions.map((v) => (
              <li key={v.version}>
                <p className="font-medium">{v.version} <span className="text-xs font-normal text-stone-500">{date(v.created_at)}</span></p>
                {v.changelog && <p className="whitespace-pre-line text-stone-600">{v.changelog}</p>}
              </li>
            ))}
          </ul>
        </div>
      )}
    </Modal>
  );
}
