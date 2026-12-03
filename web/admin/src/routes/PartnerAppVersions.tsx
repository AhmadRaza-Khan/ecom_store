// Partner dashboard › Connected apps › Versions (specs-v2/43): upload a
// version (the bundle zip `sooquna app deploy` makes), see its automated
// checks, and release it to the stores that installed the app.
import { useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { API_URL, ApiError, api, isAuthPrompt } from "../lib/api";
import { accessToken } from "../lib/auth";
import { useI18n } from "../lib/i18n";
import type { AppCheck, AppVersion, FunctionRun, PartnerApp } from "../lib/apps";
import { Badge, Banner, Button, confirmDialog, Field, Modal, Skeleton, Switch, Textarea, useToast } from "../components/ui";
import type { Key } from "../locales/en";

const checkTone = { pass: "success", warn: "warning", fail: "critical" } as const;

async function uploadVersion(org: string, app: string, file: File, message: string, release: boolean) {
  const q = new URLSearchParams({ message, release: String(release) });
  const res = await fetch(`${API_URL}/admin/v1/partners/${org}/apps/${app}/versions?${q}`, {
    method: "POST", body: file, headers: { "Content-Type": "application/zip", Authorization: `Bearer ${await accessToken()}` },
  });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new ApiError(res.status, body);
  return body as AppVersion;
}

export function AppVersions({ org, app, onClose }: { org: string; app: PartnerApp; onClose: () => void }) {
  const { t, date } = useI18n();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["partner", org, "apps", app.id, "versions"];
  const q = useQuery({ queryKey: key, queryFn: () => api<{ data: AppVersion[] }>(`/admin/v1/partners/${org}/apps/${app.id}/versions`).then((r) => r.data) });
  const fileRef = useRef<HTMLInputElement>(null);
  const [file, setFile] = useState<File | null>(null);
  const [message, setMessage] = useState("");
  const [releaseNow, setReleaseNow] = useState(false);
  const [open, setOpen] = useState<string | null>(null);
  const upload = useMutation({
    mutationFn: () => uploadVersion(org, app.id, file!, message, releaseNow),
    onSuccess: (v) => { toast(t(v.status === "released" ? "papps.v.released" : "papps.v.uploaded", { version: v.version })); setFile(null); setMessage(""); void qc.invalidateQueries({ queryKey: key }); },
  });
  const release = useMutation({
    mutationFn: (v: AppVersion) => api<AppVersion>(`/admin/v1/partners/${org}/apps/${app.id}/versions/${v.id}/release`, { body: {} }),
    onSuccess: (v) => { toast(t("papps.v.released", { version: v.version })); void qc.invalidateQueries({ queryKey: key }); },
    onError: (e) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const failed = upload.error instanceof ApiError ? upload.error.errors.filter((e) => e.field?.startsWith("checks.") || e.field === "version") : [];
  return (
    <Modal open variant="sheet" title={t("papps.v.title", { name: app.name })} onClose={onClose}>
      <div className="space-y-5">
        <section className="space-y-3 rounded-lg border border-line p-4">
          <p className="text-sm font-medium text-ink">{t("papps.v.upload")}</p>
          <p className="text-[13px] text-ink-muted">{t("papps.v.upload_hint")}</p>
          <div className="flex flex-wrap items-center gap-2">
            <Button size="sm" onClick={() => fileRef.current?.click()}>{file ? file.name : t("papps.v.choose")}</Button>
            <input ref={fileRef} type="file" accept=".zip,application/zip" className="hidden" onChange={(e) => setFile(e.target.files?.[0] ?? null)} />
          </div>
          <Field label={t("papps.v.message")}><Textarea rows={2} maxLength={2000} value={message} onChange={(e) => setMessage(e.target.value)} /></Field>
          <div className="flex items-center justify-between gap-2 text-sm">
            <span className="text-ink">{t("papps.v.release_now")}</span>
            <Switch label={t("papps.v.release_now")} checked={releaseNow} onChange={setReleaseNow} />
          </div>
          {upload.error && !isAuthPrompt(upload.error) && (
            <Banner tone="critical">
              <p>{upload.error.message}</p>
              {failed.length > 0 && <ul className="mt-1 list-disc ps-5">{failed.map((f) => <li key={f.field}><code>{f.field}</code>: {f.message}</li>)}</ul>}
            </Banner>
          )}
          <div className="flex justify-end"><Button variant="primary" size="sm" disabled={!file} loading={upload.isPending} onClick={() => upload.mutate()}>{t("papps.v.submit")}</Button></div>
        </section>

        {q.isPending ? <Skeleton lines={5} /> : !q.data?.length ? <p className="text-sm text-ink-muted">{t("papps.v.none")}</p> : (
          <ul className="divide-y divide-line rounded-lg border border-line">
            {q.data.map((v) => (
              <li key={v.id} className="space-y-2 p-3">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="flex flex-wrap items-center gap-2 text-sm font-medium text-ink">
                    v{v.version}
                    {v.current ? <Badge tone="success">{t("papps.v.current")}</Badge> : v.status === "released" ? <Badge>{t("papps.v.status.released")}</Badge> : <Badge tone="info">{t("papps.v.status.draft")}</Badge>}
                    {v.checks.some((c) => c.status === "warn") && <Badge tone="warning">{t("papps.v.warnings")}</Badge>}
                  </span>
                  <span className="flex gap-2">
                    <Button size="sm" variant="plain" onClick={() => setOpen(open === v.id ? null : v.id)}>{t(open === v.id ? "papps.v.hide" : "papps.v.details")}</Button>
                    {v.status === "draft" && (!app.current_version || newer(v.version, app.current_version)) && (
                      <Button size="sm" loading={release.isPending && release.variables?.id === v.id} onClick={async () => {
                        if (await confirmDialog({ title: t("papps.v.release_title", { version: v.version }), body: t("papps.v.release_body"), confirmLabel: t("papps.v.release") })) release.mutate(v);
                      }}>{t("papps.v.release")}</Button>
                    )}
                  </span>
                </div>
                <p className="text-xs text-ink-muted">
                  {t("papps.v.meta", { date: date(v.created_at), files: v.file_count, kb: Math.ceil(v.size_bytes / 1024), stores: v.stores, pending: v.pending })}
                </p>
                {v.message && <p className="whitespace-pre-line text-[13px] text-ink">{v.message}</p>}
                {open === v.id && (
                  <div className="space-y-3 pt-1">
                    <ul className="space-y-1">{v.checks.map((c) => <CheckRow key={c.key} c={c} />)}</ul>
                    {v.extensions.length > 0 && (
                      <div>
                        <p className="mb-1 text-xs font-medium text-ink-muted">{t("papps.v.extensions")}</p>
                        <ul className="flex flex-wrap gap-1.5">
                          {v.extensions.map((e) => <li key={e.kind + e.handle}><Badge>{t(`papps.v.ext.${e.kind}` as Key)}: {e.name}</Badge></li>)}
                        </ul>
                      </div>
                    )}
                    <p className="text-xs text-ink-muted">{t("papps.v.scopes")}: <span dir="ltr">{v.manifest.scopes.join(", ") || "—"}</span></p>
                  </div>
                )}
              </li>
            ))}
          </ul>
        )}
        <FunctionRuns org={org} app={app.id} />
      </div>
    </Modal>
  );
}

const outcomeTone = { error: "critical", timeout: "critical", invalid_answer: "critical", slow: "warning" } as const;

// FunctionRuns lists the app's function runs that failed or ran slow in
// stores (kept 30 days, without the input: it holds buyers' data).
function FunctionRuns({ org, app }: { org: string; app: string }) {
  const { t, date } = useI18n();
  const q = useQuery({
    queryKey: ["partner", org, "apps", app, "function-runs"],
    queryFn: () => api<{ data: FunctionRun[] }>(`/admin/v1/partners/${org}/apps/${app}/function-runs`).then((r) => r.data),
  });
  if (!q.data?.length) return null;
  return (
    <section className="space-y-2">
      <p className="text-sm font-medium text-ink">{t("papps.v.runs")}</p>
      <p className="text-[13px] text-ink-muted">{t("papps.v.runs_hint")}</p>
      <ul className="divide-y divide-line rounded-lg border border-line">
        {q.data.map((r) => (
          <li key={r.id} className="space-y-1 p-3 text-[13px]">
            <div className="flex flex-wrap items-center gap-2">
              <Badge tone={outcomeTone[r.outcome]}>{t(`papps.v.outcome.${r.outcome}` as Key)}</Badge>
              <span className="font-medium text-ink" dir="ltr">{r.handle}</span>
              <span className="text-ink-subtle" dir="ltr">{r.target} · v{r.version} · {r.store} · {(r.duration_us / 1000).toFixed(1)} ms</span>
              <span className="ms-auto text-xs text-ink-subtle">{date(r.created_at)}</span>
            </div>
            {r.detail && <p className="text-ink-muted" dir="ltr">{r.detail}</p>}
            {r.logs && <pre className="max-h-32 overflow-auto rounded bg-muted p-2 text-xs" dir="ltr">{r.logs}</pre>}
          </li>
        ))}
      </ul>
    </section>
  );
}

function CheckRow({ c }: { c: AppCheck }) {
  const { t } = useI18n();
  return (
    <li className="flex items-start gap-2 text-[13px]">
      <Badge tone={checkTone[c.status]}>{t(`papps.v.check.${c.status}` as Key)}</Badge>
      <span><span className="font-medium text-ink">{c.key}</span>{c.detail && <span className="text-ink-muted"> · {c.detail}</span>}</span>
    </li>
  );
}

function newer(a: string, b: string) {
  const pa = a.split(".").map(Number), pb = b.split(".").map(Number);
  for (let i = 0; i < 3; i++) if ((pa[i] ?? 0) !== (pb[i] ?? 0)) return (pa[i] ?? 0) > (pb[i] ?? 0);
  return false;
}
