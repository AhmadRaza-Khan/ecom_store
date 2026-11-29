import { useEffect, useMemo, useRef, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Check } from "lucide-react";
import { api, isAuthPrompt, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore, useStoreQuery } from "../../lib/store";
import en, { type Key } from "../../locales/en";
import { Badge, Banner, Button, Card, Choice, confirmDialog, cx, EmptyState, Field, Input, Modal, Page, Select, Skeleton, useToast } from "../../components/ui";
import { BackToSettings } from "./Settings";

type Staff = { user_id: string; email: string; name: string; kind: string; status: string; role_key?: string; permissions: string[]; mfa_enabled: boolean; expires_at?: string; managed_by_org?: string };
type Invitation = { id: string; email: string; role_key?: string; expires_at: string };
type Role = { id?: string; key?: string; name: string; system: boolean };
type Request = { id: string; partner_name: string; permissions: string[]; message: string; status: string; created_at: string };

export function UsersSettings() {
  const { t, date } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const staff = useStoreQuery<{ data: Staff[] }>(id, "/staff");
  const invites = useStoreQuery<{ data: Invitation[] }>(id, "/staff/invitations");
  const requests = useStoreQuery<{ requests: Request[] }>(id, "/collaborator-requests");
  const manage = can("staff.manage");
  const refresh = () => qc.invalidateQueries({ queryKey: ["store", id] });
  const act = useMutation({
    mutationFn: ({ path, method = "POST" }: { path: string; method?: string }) => api(storePath(id!, path), { method }),
    onSuccess: () => { refresh(); toast(t("common.saved")); },
    onError: (e) => !isAuthPrompt(e) && toast(e.message, true),
  });
  const [inviting, setInviting] = useState(false);
  const [approving, setApproving] = useState<{ req: Request; resume?: Resume } | null>(null);

  const members = staff.data?.data ?? [];
  const pendingInvites = invites.data?.data ?? [];
  const owner = members.find((m) => m.kind === "owner");
  const people = members.filter((m) => m.kind === "staff");
  const collaborators = members.filter((m) => m.kind === "collaborator");
  const pendingReq = (requests.data?.requests ?? []).filter((r) => r.status === "pending");

  // Back from the identity check: reopen the approval where it stopped.
  const resumed = useRef(false);
  useEffect(() => {
    if (resumed.current || !requests.data) return;
    resumed.current = true;
    const r = readResume();
    const req = r && pendingReq.find((x) => x.id === r.id);
    if (req) setApproving({ req, resume: r });
    else writeResume(null);
  }, [requests.data, pendingReq]);

  const row = (m: Staff) => (
    <li key={m.user_id} className="flex flex-wrap items-center gap-3 py-3">
      <div className="flex size-9 items-center justify-center rounded-full bg-stone-200 text-sm font-semibold">{(m.name || m.email).slice(0, 1).toUpperCase()}</div>
      <div className="min-w-0 flex-1">
        <div className="truncate text-sm font-medium">{m.name || m.email}</div>
        <div className="truncate text-xs text-stone-500" dir="ltr">{m.email}</div>
      </div>
      {m.role_key && <Badge>{m.role_key}</Badge>}
      <Badge tone={m.mfa_enabled ? "success" : "warning"}>{t(m.mfa_enabled ? "users.mfa" : "users.no_mfa")}</Badge>
      {m.managed_by_org && <Badge tone="info">{t("users.org_managed")}</Badge>}
      {manage && m.kind !== "owner" && !m.managed_by_org && (
        <Button variant="plain" onClick={async () => {
          if (await confirmDialog({ title: t("users.remove_title", { name: m.name || m.email }), body: t("users.remove_body"), confirmLabel: t("common.remove"), tone: "critical" })) {
            act.mutate({ path: `/staff/${m.user_id}`, method: "DELETE" });
          }
        }}>
          {t("common.remove")}
        </Button>
      )}
    </li>
  );

  return (
    <Page title={t("settings.users")} back={<BackToSettings />} narrow actions={manage && <Button variant="primary" onClick={() => setInviting(true)}>{t("users.invite")}</Button>}>
      {staff.isPending ? <Card><Skeleton /></Card> : staff.isError ? <Banner tone="critical">{staff.error.message}</Banner> : (
        <>
          {owner && <Card title={t("users.owner")}><ul>{row(owner)}</ul></Card>}
          {pendingReq.length > 0 && (
            <Card title={t("users.requests")}>
              <ul className="divide-y divide-stone-100">
                {pendingReq.map((r) => (
                  <li key={r.id} className="space-y-2 py-3">
                    <div className="text-sm font-medium">{t("users.request_from", { partner: r.partner_name })}</div>
                    {r.message && <p className="text-sm text-stone-600">“{r.message}”</p>}
                    <div className="flex flex-wrap gap-1">{(r.permissions ?? []).map((p) => <Badge key={p}>{p}</Badge>)}</div>
                    {manage && (
                      <div className="flex gap-2">
                        <Button variant="primary" onClick={() => setApproving({ req: r })}>{t("users.approve")}</Button>
                        <Button onClick={async () => {
                          if (await confirmDialog({ title: t("collab.decline_title", { partner: r.partner_name }), body: t("collab.decline_body"), confirmLabel: t("users.decline"), tone: "critical" })) {
                            act.mutate({ path: `/collaborator-requests/${r.id}/decline` });
                          }
                        }}>{t("users.decline")}</Button>
                      </div>
                    )}
                  </li>
                ))}
              </ul>
            </Card>
          )}
          <Card title={`${t("users.staff")} (${people.length})`}>
            {people.length === 0 ? <EmptyState title={t("common.none")} /> : <ul className="divide-y divide-stone-100">{people.map(row)}</ul>}
          </Card>
          {pendingInvites.length > 0 && (
            <Card title={t("users.pending")}>
              <ul className="divide-y divide-stone-100">
                {pendingInvites.map((i) => (
                  <li key={i.id} className="flex items-center gap-3 py-3 text-sm">
                    <span className="flex-1 truncate" dir="ltr">{i.email}</span>
                    <span className="text-xs text-stone-500">{t("users.expires", { date: date(i.expires_at) })}</span>
                    {manage && <Button variant="plain" onClick={() => act.mutate({ path: `/staff/invitations/${i.id}`, method: "DELETE" })}>{t("users.revoke")}</Button>}
                  </li>
                ))}
              </ul>
            </Card>
          )}
          {collaborators.length > 0 && <Card title={t("users.collaborators")}><ul className="divide-y divide-stone-100">{collaborators.map(row)}</ul></Card>}
          <SupportAccessCard />
        </>
      )}
      {approving && <ApproveWizard req={approving.req} resume={approving.resume} onClose={() => { writeResume(null); setApproving(null); }} />}
      {inviting && <InviteModal onClose={() => setInviting(false)} onDone={() => { setInviting(false); refresh(); }} />}
    </Page>
  );
}

function InviteModal({ onClose, onDone }: { onClose: () => void; onDone: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const roles = useStoreQuery<{ data: Role[] }>(id, "/roles");
  const [email, setEmail] = useState("");
  const [role, setRole] = useState("");
  const invite = useMutation({
    mutationFn: () => {
      const r = roles.data?.data.find((x) => (x.key ?? x.id) === role);
      return api(storePath(id!, "/staff/invitations"), { body: { email, ...(r?.system ? { role_key: r.key } : { role_id: r?.id }) } });
    },
    onSuccess: onDone,
  });
  const options = (roles.data?.data ?? []).filter((r) => r.key !== "owner");
  return (
    <Modal open variant="sheet" title={t("users.invite_title")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={invite.isPending} disabled={!email || !role} onClick={() => invite.mutate()}>{t("users.invite")}</Button></>}>
      {invite.error && <Banner tone="critical">{invite.error.message}</Banner>}
      <Field label={t("users.email")}><Input type="email" dir="ltr" autoFocus value={email} onChange={(e) => setEmail(e.target.value)} /></Field>
      <Field label={t("users.role")}>
        <Select value={role} onChange={(e) => setRole(e.target.value)}>
          <option value="" disabled>—</option>
          {options.map((r) => <option key={r.key ?? r.id} value={r.key ?? r.id}>{r.name}</option>)}
        </Select>
      </Field>
    </Modal>
  );
}

// ---------- collaborator approval ----------

// The approval survives the step-up sign-in round trip (same tab).
type Resume = { id: string; duration: string; date: string };
const RESUME_KEY = "sooquna.resume.collab-approve";
function readResume(): Resume | null {
  try {
    const raw = sessionStorage.getItem(RESUME_KEY);
    return raw ? (JSON.parse(raw) as Resume) : null;
  } catch {
    return null;
  }
}
function writeResume(r: Resume | null) {
  try {
    if (r) sessionStorage.setItem(RESUME_KEY, JSON.stringify(r));
    else sessionStorage.removeItem(RESUME_KEY);
  } catch {
    /* storage unavailable: the user just clicks Approve again */
  }
}

const humanize = (s: string) => {
  const w = s.replace(/[._]/g, " ").trim();
  return w.charAt(0).toUpperCase() + w.slice(1);
};

// groupPermissions turns ["orders.view", "orders.edit", "products.view"] into
// [["orders", ["View", "Edit"]], ["products", ["View"]]].
function groupPermissions(perms: string[]) {
  const groups = new Map<string, string[]>();
  for (const p of perms) {
    const [g, ...rest] = p.split(".");
    groups.set(g, [...(groups.get(g) ?? []), humanize(rest.join(" ") || g)]);
  }
  return [...groups];
}

const durations = ["never", "7", "30", "90", "custom"] as const;

function ApproveWizard({ req, resume, onClose }: { req: Request; resume?: Resume; onClose: () => void }) {
  const { t, date } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const steps: Key[] = ["collab.step_review", "collab.step_access", "collab.step_confirm"];
  const [step, setStep] = useState(resume ? 2 : 0);
  const [duration, setDuration] = useState<string>(resume?.duration ?? "never");
  const [day, setDay] = useState(resume?.date ?? "");
  const perms = req.permissions ?? [];
  const groups = useMemo(() => groupPermissions(perms), [perms]);
  const groupLabel = (g: string) => (`nav.${g}` in en ? t(`nav.${g}` as Key) : humanize(g));

  const today = new Date().toISOString().slice(0, 10);
  const expiresAt = useMemo(() => {
    if (duration === "never") return null;
    if (duration === "custom") return day ? new Date(`${day}T23:59:59`) : null;
    return new Date(Date.now() + Number(duration) * 86_400_000);
  }, [duration, day]);
  const accessValid = duration !== "custom" || (!!day && day > today);

  const approve = useMutation({
    mutationFn: () => {
      writeResume({ id: req.id, duration, date: day });
      return api(storePath(id!, `/collaborator-requests/${req.id}/approve`), { body: expiresAt ? { expires_at: expiresAt.toISOString() } : {} });
    },
    onSuccess: () => {
      writeResume(null);
      qc.invalidateQueries({ queryKey: ["store", id] });
      toast(t("collab.granted", { partner: req.partner_name }));
      onClose();
    },
  });
  const err = approve.error && !isAuthPrompt(approve.error) ? approve.error : null;
  const last = step === steps.length - 1;

  return (
    <Modal open title={t("collab.title")} onClose={onClose}
      footer={<>
        {step > 0 ? <Button className="me-auto" onClick={() => setStep(step - 1)} disabled={approve.isPending}>{t("common.back")}</Button> : <Button className="me-auto" onClick={onClose}>{t("common.cancel")}</Button>}
        {last
          ? <Button variant="primary" autoFocus loading={approve.isPending} onClick={() => approve.mutate()}>{t("collab.grant")}</Button>
          : <Button variant="primary" disabled={step === 1 && !accessValid} onClick={() => setStep(step + 1)}>{t("common.continue")}</Button>}
      </>}>
      <ol className="flex items-center gap-2 text-xs" aria-label={t("collab.title")}>
        {steps.map((s, i) => (
          <li key={s} className="flex flex-1 items-center gap-2" aria-current={i === step ? "step" : undefined}>
            <span className={cx("flex size-5 shrink-0 items-center justify-center rounded-full border text-[11px] font-semibold",
              i < step ? "border-brand bg-brand text-white" : i === step ? "border-brand text-brand" : "border-stone-300 text-stone-400")}>
              {i < step ? <Check className="size-3" strokeWidth={3} /> : i + 1}
            </span>
            <span className={cx("truncate", i === step ? "font-medium text-stone-900" : "text-stone-500")}>{t(s)}</span>
            {i < steps.length - 1 && <span className="h-px flex-1 bg-stone-200" aria-hidden />}
          </li>
        ))}
      </ol>

      {step === 0 && (
        <div className="space-y-4">
          <div className="flex items-center gap-3">
            <div className="flex size-10 shrink-0 items-center justify-center rounded-full bg-stone-100 text-sm font-semibold" aria-hidden>{req.partner_name.slice(0, 1).toUpperCase()}</div>
            <div className="min-w-0">
              <p className="text-sm text-stone-900">{t("collab.intro", { partner: req.partner_name })}</p>
              <p className="text-xs text-stone-500">{date(req.created_at)}</p>
            </div>
          </div>
          {req.message && (
            <figure className="rounded-lg border border-stone-200 bg-stone-50 px-3 py-2.5">
              <figcaption className="mb-1 text-xs text-stone-500">{t("collab.message")}</figcaption>
              <blockquote className="text-sm text-stone-800">{req.message}</blockquote>
            </figure>
          )}
          <div>
            <h3 className="mb-2 text-sm font-medium">{t("collab.permissions", { n: perms.length })}</h3>
            {groups.length === 0 ? <p className="text-sm text-stone-500">{t("collab.no_permissions")}</p> : (
              <div className="divide-y divide-stone-200 rounded-lg border border-stone-200">
                {groups.map(([g, acts]) => (
                  <div key={g} className="flex flex-col gap-1.5 px-3 py-2.5 text-sm sm:flex-row sm:items-center sm:gap-3">
                    <div className="font-medium sm:w-36 sm:shrink-0">{groupLabel(g)}</div>
                    <div className="flex flex-wrap gap-1">{acts.map((a) => <Badge key={a}>{a}</Badge>)}</div>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>
      )}

      {step === 1 && (
        <fieldset className="space-y-2">
          <legend className="mb-2 text-sm font-medium">{t("collab.duration")}</legend>
          {durations.map((d) => (
            <label key={d} className={cx("flex cursor-pointer items-center gap-3 rounded-lg border px-3 py-2.5 text-sm transition-colors",
              duration === d ? "border-brand bg-brand-tint" : "border-stone-200 hover:border-stone-300")}>
              <input type="radio" name="duration" className="accent-brand" checked={duration === d} onChange={() => setDuration(d)} />
              {d === "never" ? t("collab.never") : d === "custom" ? t("collab.custom") : t("collab.days", { n: d })}
            </label>
          ))}
          {duration === "custom" && (
            <div className="max-w-48 pt-1"><Field label={t("collab.date")}><Input type="date" dir="ltr" min={today} value={day} onChange={(e) => setDay(e.target.value)} /></Field></div>
          )}
        </fieldset>
      )}

      {step === 2 && (
        <div className="space-y-3">
          {resume && !approve.isError && <Banner tone="success">{t("collab.resumed")}</Banner>}
          {err && <Banner tone="critical">{err.message}</Banner>}
          <div className="space-y-1 rounded-lg border border-stone-200 p-4 text-sm">
            <p className="font-medium text-stone-900">{t("collab.summary", { partner: req.partner_name, n: perms.length })}</p>
            <p className="text-stone-600">{expiresAt ? t("collab.summary_until", { date: date(expiresAt) }) : t("collab.summary_forever")}</p>
          </div>
          <p className="text-xs text-stone-500">{t("collab.security_note")}</p>
        </div>
      )}
    </Modal>
  );
}

type SupportAccess = { setting: "default" | "allowed" | "denied"; allowed: boolean };

// SupportAccessCard: whether Sooquna support may open a session in the
// store (owner's choice; on by default during the trial).
function SupportAccessCard() {
  const { t } = useI18n();
  const { id, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "/support-access"];
  const q = useStoreQuery<SupportAccess>(id, "/support-access");
  const owner = !!summary.data?.me.owner && !summary.data?.me.support;
  const save = useMutation({
    mutationFn: (setting: SupportAccess["setting"]) => api<SupportAccess>(storePath(id!, "/support-access"), { method: "PUT", body: { setting } }),
    onSuccess: (v) => { qc.setQueryData(key, v); toast(t("common.saved")); },
    onError: (e) => !isAuthPrompt(e) && toast(e.message, true),
  });
  const v = q.data;
  return (
    <Card title={t("support.title")} description={t("support.description")}
      actions={v && <Badge tone={v.allowed ? "success" : "neutral"}>{t(v.allowed ? "support.allowed_now" : "support.denied_now")}</Badge>}>
      {!v ? <Skeleton /> : (
        <div className="space-y-3" role="radiogroup" aria-label={t("support.title")}>
          {(["default", "allowed", "denied"] as const).map((o) => (
            <Choice key={o} name="support_access" checked={v.setting === o} disabled={!owner || save.isPending}
              label={t(`support.setting.${o}`)} description={t(`support.setting.${o}_hint`)} onChange={() => save.mutate(o)} />
          ))}
          {!owner && <p className="text-xs text-ink-muted">{t("support.owner_only")}</p>}
        </div>
      )}
    </Card>
  );
}
