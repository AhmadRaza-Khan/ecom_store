import { useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore, useStoreQuery } from "../../lib/store";
import { Badge, Banner, Button, Card, EmptyState, Field, Input, Modal, Page, Select, Skeleton, useToast } from "../../components/ui";
import { BackToSettings } from "./Settings";

type Staff = { user_id: string; email: string; name: string; kind: string; status: string; role_key?: string; permissions: string[]; mfa_enabled: boolean; expires_at?: string };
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
    onError: (e) => toast(e.message, true),
  });
  const [inviting, setInviting] = useState(false);

  const members = staff.data?.data ?? [];
  const pendingInvites = invites.data?.data ?? [];
  const owner = members.find((m) => m.kind === "owner");
  const people = members.filter((m) => m.kind === "staff");
  const collaborators = members.filter((m) => m.kind === "collaborator");
  const pendingReq = (requests.data?.requests ?? []).filter((r) => r.status === "pending");

  const row = (m: Staff) => (
    <li key={m.user_id} className="flex flex-wrap items-center gap-3 py-3">
      <div className="flex size-9 items-center justify-center rounded-full bg-stone-200 text-sm font-semibold">{(m.name || m.email).slice(0, 1).toUpperCase()}</div>
      <div className="min-w-0 flex-1">
        <div className="truncate text-sm font-medium">{m.name || m.email}</div>
        <div className="truncate text-xs text-stone-500" dir="ltr">{m.email}</div>
      </div>
      {m.role_key && <Badge>{m.role_key}</Badge>}
      <Badge tone={m.mfa_enabled ? "success" : "warning"}>{t(m.mfa_enabled ? "users.mfa" : "users.no_mfa")}</Badge>
      {manage && m.kind !== "owner" && (
        <Button variant="plain" onClick={() => confirm(t("users.remove_confirm", { name: m.name || m.email })) && act.mutate({ path: `/staff/${m.user_id}`, method: "DELETE" })}>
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
                        <Button variant="primary" onClick={() => act.mutate({ path: `/collaborator-requests/${r.id}/approve` })}>{t("users.approve")}</Button>
                        <Button onClick={() => act.mutate({ path: `/collaborator-requests/${r.id}/decline` })}>{t("users.decline")}</Button>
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
        </>
      )}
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
    <Modal open title={t("users.invite_title")} onClose={onClose}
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
