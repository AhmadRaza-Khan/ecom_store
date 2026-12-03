import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ExternalLink, GitBranch, GitPullRequest } from "lucide-react";
import { api, isAuthPrompt, storePath } from "../../lib/api";
import { HELP_URL } from "../../lib/help";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Banner, Button, Card, Choice, confirmDialog, Field, fieldError, Input, Modal, Select, Skeleton, useToast } from "../../components/ui";

// GitHub sync (specs-v2/47 §2): themes kept in step with a branch of a
// repository through the Sooquna GitHub App.

type Installation = { id: number; account: string; account_type: string; suspended: boolean };
type Status = { available: boolean; app?: string; installations: Installation[] };
type FailedFile = { path: string; message: string };
export type GitConnection = {
  id: string; theme_id: string; installation_id: number; repo: string; branch: string; path: string; url: string;
  status: "connected" | "error" | "disconnected"; last_error?: string; failed_files: FailedFile[];
  last_synced_at?: string; conflict_pr_url?: string;
};
type Repo = { full_name: string; private: boolean; default_branch: string };
type ThemeRef = { id: string; name: string };

export function useGitHub() {
  const { id } = useStore();
  const status = useQuery({ queryKey: ["store", id, "github"], enabled: !!id, queryFn: () => api<Status>(storePath(id!, "/github")) });
  const connections = useQuery({ queryKey: ["store", id, "github", "connections"], enabled: !!id && !!status.data?.available,
    queryFn: () => api<{ data: GitConnection[] }>(storePath(id!, "/github/connections")).then((r) => r.data),
    // Pushes arrive in the background: keep the status fresh while the page is open.
    refetchInterval: 30_000 });
  const byTheme = new Map((connections.data ?? []).map((c) => [c.theme_id, c]));
  return { available: !!status.data?.available, status, connections, byTheme };
}

// GitHub sends staff back to the Themes page with ?github=… after linking.
export function useGitHubReturn() {
  const { t } = useI18n();
  const toast = useToast();
  const qc = useQueryClient();
  const { id } = useStore();
  useEffect(() => {
    const q = new URLSearchParams(window.location.search);
    const r = q.get("github");
    if (!r) return;
    if (r === "linked") toast(t("tgh.return_linked"));
    else if (r === "none") toast(t("tgh.return_none"), true);
    else if (r === "error") toast(t("tgh.return_error"), true);
    else toast(t("tgh.return_cancelled"));
    q.delete("github");
    window.history.replaceState(null, "", window.location.pathname + (q.size ? `?${q}` : ""));
    qc.invalidateQueries({ queryKey: ["store", id, "github"] });
  }, [id, qc, t, toast]);
}

const syncedAt = (c: GitConnection, relative: (d: string) => string, t: ReturnType<typeof useI18n>["t"]) =>
  c.last_synced_at ? t("tgh.synced", { when: relative(c.last_synced_at) }) : "";

// The badge on a connected theme.
export function GitHubBadge({ conn }: { conn: GitConnection }) {
  const { t } = useI18n();
  const tone = conn.status === "connected" ? "neutral" : conn.status === "error" ? "critical" : "warning";
  return (
    <a href={conn.url} target="_blank" rel="noreferrer" title={conn.last_error || t("tgh.open_repo")} className="inline-flex">
      <Badge tone={tone}><GitBranch className="me-1 inline size-3" /><span dir="ltr">{conn.repo}@{conn.branch}</span></Badge>
    </a>
  );
}

// Linked GitHub accounts, and every connected theme's sync status.
export function GitHubCard({ themes, onConnect }: { themes: ThemeRef[]; onConnect: () => void }) {
  const { t, relative, locale } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const { available, status, connections } = useGitHub();
  const publish = can("online_store.themes.publish");
  const refresh = () => qc.invalidateQueries({ queryKey: ["store", id, "github"] });
  const fail = (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); };
  const sync = useMutation({
    mutationFn: (themeId: string) => api(storePath(id!, `/themes/${themeId}/github/sync`), { body: {} }),
    onSuccess: () => { toast(t("tgh.sync_queued")); setTimeout(refresh, 4000); },
    onError: fail,
  });
  const disconnect = useMutation({
    mutationFn: (themeId: string) => api(storePath(id!, `/themes/${themeId}/github`), { method: "DELETE" }),
    onSuccess: () => { toast(t("tgh.disconnected")); refresh(); },
    onError: fail,
  });
  const unlink = useMutation({
    mutationFn: (inst: number) => api(storePath(id!, `/github/installations/${inst}`), { method: "DELETE" }),
    onSuccess: () => { toast(t("tgh.unlinked")); refresh(); },
    onError: fail,
  });
  if (!available || status.isPending) return null;
  const name = (themeId: string) => themes.find((th) => th.id === themeId)?.name ?? "";
  const list = connections.data ?? [];
  const insts = status.data?.installations ?? [];
  return (
    <Card title={t("tgh.title")} actions={publish && <Button onClick={onConnect}><GitBranch className="size-4" />{t("tgh.connect")}</Button>}>
      <p className="-mt-2 mb-4 text-sm text-stone-600">
        {t("tgh.hint")}{" "}
        <a className="inline-flex items-center gap-1 font-medium text-brand hover:underline" href={`${HELP_URL}${locale === "ar" ? "/ar" : ""}/docs/themes/github`} target="_blank" rel="noreferrer">
          {t("tgh.docs")}<ExternalLink className="size-3.5" /></a>
      </p>
      {list.length > 0 && (
        <ul className="mb-4 divide-y divide-stone-100 rounded-lg border border-stone-200">
          {list.map((c) => (
            <li key={c.id} className="space-y-2 px-3 py-3 text-sm">
              <div className="flex flex-wrap items-center gap-2">
                <span className="font-medium text-stone-900">{name(c.theme_id)}</span>
                <GitHubBadge conn={c} />
                {c.path && <span className="font-mono text-xs text-stone-500" dir="ltr">/{c.path}</span>}
                <span className="text-xs text-stone-500">{syncedAt(c, relative, t)}</span>
                <span className="ms-auto flex gap-1">
                  {can("online_store.themes.edit_code") && c.status !== "disconnected" &&
                    <Button variant="plain" loading={sync.isPending && sync.variables === c.theme_id} onClick={() => sync.mutate(c.theme_id)}>{t("tgh.sync_now")}</Button>}
                  {publish && <Button variant="plain" onClick={async () => {
                    if (await confirmDialog({ title: t("tgh.disconnect_title", { name: name(c.theme_id) }), body: t("tgh.disconnect_body"), confirmLabel: t("tgh.disconnect"), tone: "critical" }))
                      disconnect.mutate(c.theme_id);
                  }}>{t("tgh.disconnect")}</Button>}
                </span>
              </div>
              {c.status !== "connected" && c.last_error && <Banner tone={c.status === "error" ? "critical" : "warning"}>{c.last_error}</Banner>}
              {c.failed_files.length > 0 && (
                <ul className="space-y-1 rounded-lg bg-red-50 px-3 py-2">
                  {c.failed_files.slice(0, 10).map((f) => (
                    <li key={f.path} className="font-mono text-xs text-red-800"><span dir="ltr">{f.path}</span>: {f.message}</li>
                  ))}
                </ul>
              )}
              {c.conflict_pr_url && (
                <a href={c.conflict_pr_url} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 text-xs font-medium text-brand hover:underline">
                  <GitPullRequest className="size-3.5" />{t("tgh.conflict_pr")}</a>
              )}
            </li>
          ))}
        </ul>
      )}
      <div className="text-sm">
        <p className="mb-1 font-medium text-stone-900">{t("tgh.accounts")}</p>
        {insts.length === 0 ? <p className="text-stone-600">{t("tgh.no_accounts")}</p> : (
          <ul className="divide-y divide-stone-100 rounded-lg border border-stone-200">
            {insts.map((i) => (
              <li key={i.id} className="flex items-center gap-3 px-3 py-2">
                <span className="min-w-0 flex-1 truncate" dir="ltr">{i.account}</span>
                {i.suspended && <Badge tone="warning">{t("tgh.suspended")}</Badge>}
                {publish && <Button variant="plain" onClick={async () => {
                  if (await confirmDialog({ title: t("tgh.unlink_title", { name: i.account }), body: t("tgh.unlink_body"), confirmLabel: t("tgh.unlink"), tone: "critical" }))
                    unlink.mutate(i.id);
                }}>{t("tgh.unlink")}</Button>}
              </li>
            ))}
          </ul>
        )}
      </div>
    </Card>
  );
}

// Connect: import a branch's theme, or put an existing theme in an empty
// branch or folder. Linking a GitHub account first if there's none.
export function ConnectGitHubModal({ themes, theme, onClose }: { themes: ThemeRef[]; theme?: ThemeRef; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const { status, byTheme } = useGitHub();
  const insts = (status.data?.installations ?? []).filter((i) => !i.suspended);
  const [inst, setInst] = useState<number>(0);
  const [repo, setRepo] = useState("");
  const [branch, setBranch] = useState("");
  const [folder, setFolder] = useState("");
  const [mode, setMode] = useState<"import" | "export">(theme ? "export" : "import");
  const [themeId, setThemeId] = useState(theme?.id ?? "");
  const installation = inst || insts[0]?.id || 0;
  const repos = useQuery({ queryKey: ["store", id, "github", installation, "repos"], enabled: !!installation,
    queryFn: () => api<{ data: Repo[] }>(storePath(id!, `/github/installations/${installation}/repositories`)).then((r) => r.data) });
  const branches = useQuery({ queryKey: ["store", id, "github", installation, "branches", repo], enabled: !!installation && !!repo,
    queryFn: () => api<{ data: string[] }>(storePath(id!, `/github/installations/${installation}/branches?repo=${encodeURIComponent(repo)}`)).then((r) => r.data) });
  const link = useMutation({
    mutationFn: (m: "install" | "authorize") => api<{ url: string }>(storePath(id!, "/github/link"), { body: { mode: m } }),
    onSuccess: (r) => { window.location.href = r.url; },
    onError: (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const connect = useMutation({
    mutationFn: () => api<GitConnection>(storePath(id!, "/github/connections"), { body: {
      installation_id: installation, repo, branch, path: folder.trim(), theme_id: mode === "export" ? themeId : null } }),
    onSuccess: () => {
      toast(mode === "import" ? t("tgh.imported") : t("tgh.exported"));
      qc.invalidateQueries({ queryKey: ["store", id, "themes"] });
      qc.invalidateQueries({ queryKey: ["store", id, "github"] });
      onClose();
    },
    onError: (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const pickRepo = (name: string) => {
    setRepo(name);
    setBranch(repos.data?.find((r) => r.full_name === name)?.default_branch ?? "");
  };
  const free = themes.filter((th) => !byTheme.has(th.id));
  const ready = !!installation && !!repo && !!branch && (mode === "import" || !!themeId);

  const linkButtons = (
    <div className="flex flex-wrap gap-2">
      <Button variant={insts.length ? "plain" : "primary"} loading={link.isPending && link.variables === "install"} onClick={() => link.mutate("install")}>{t("tgh.install")}</Button>
      <Button variant="plain" loading={link.isPending && link.variables === "authorize"} onClick={() => link.mutate("authorize")}>{t("tgh.authorize")}</Button>
    </div>
  );

  return (
    <Modal open title={theme ? t("tgh.connect_theme", { name: theme.name }) : t("tgh.connect")} onClose={onClose}
      footer={insts.length > 0 && <>
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" disabled={!ready} loading={connect.isPending} onClick={() => connect.mutate()}>{mode === "import" ? t("tgh.import") : t("tgh.push")}</Button>
      </>}>
      {status.isPending ? <Skeleton lines={3} /> : insts.length === 0 ? (
        <div className="space-y-3 text-sm text-stone-600">
          <p>{t("tgh.link_body")}</p>
          {linkButtons}
        </div>
      ) : (
        <div className="space-y-4">
          <Field label={t("tgh.account")}>
            <Select value={installation} onChange={(e) => { setInst(Number(e.target.value)); setRepo(""); setBranch(""); }}>
              {insts.map((i) => <option key={i.id} value={i.id}>{i.account}</option>)}
            </Select>
          </Field>
          <Field label={t("tgh.repo")} hint={t("tgh.repo_hint")}>
            <Select value={repo} disabled={repos.isPending} onChange={(e) => pickRepo(e.target.value)}>
              <option value="">{repos.isPending ? t("common.loading") : t("tgh.choose_repo")}</option>
              {repos.data?.map((r) => <option key={r.full_name} value={r.full_name}>{r.full_name}</option>)}
            </Select>
          </Field>
          <Field label={t("tgh.branch")}>
            <Select value={branch} disabled={!repo || branches.isPending} onChange={(e) => setBranch(e.target.value)}>
              <option value="">{t("tgh.choose_branch")}</option>
              {branches.data?.map((b) => <option key={b} value={b}>{b}</option>)}
            </Select>
          </Field>
          <Field label={t("tgh.folder")} hint={t("tgh.folder_hint")} optional error={fieldError(connect.error, "path")}>
            <Input dir="ltr" placeholder="themes/my-theme" value={folder} onChange={(e) => setFolder(e.target.value)} />
          </Field>
          {!theme && (
            <div className="space-y-2">
              <Choice name="tgh-mode" checked={mode === "import"} onChange={() => setMode("import")} label={t("tgh.mode_import")} description={t("tgh.mode_import_hint")} />
              <Choice name="tgh-mode" checked={mode === "export"} onChange={() => setMode("export")} label={t("tgh.mode_export")} description={t("tgh.mode_export_hint")} />
            </div>
          )}
          {mode === "export" && !theme && (
            <Field label={t("tgh.theme")}>
              <Select value={themeId} onChange={(e) => setThemeId(e.target.value)}>
                <option value="">{t("tgh.choose_theme")}</option>
                {free.map((th) => <option key={th.id} value={th.id}>{th.name}</option>)}
              </Select>
            </Field>
          )}
          <p className="text-xs text-stone-500">{t("tgh.missing_repo")}</p>
          {linkButtons}
        </div>
      )}
    </Modal>
  );
}
