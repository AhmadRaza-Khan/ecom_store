import { useState } from "react";
import { useNavigate } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Check, Copy, ExternalLink, Globe, MoreHorizontal } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Banner, Button, Card, confirmDialog, cx, ErrorState, Field, fieldError, Input, Modal, Page, Skeleton, useToast } from "../../components/ui";
import { MenuButton } from "../../components/FilterPill";
import { BackToSettings } from "./Settings";
import type { Key } from "../../locales/en";

type Status = "connected" | "pending" | "ssl_pending" | "misconfigured" | "proxied" | "disconnected" | "redirect_only";
type Domain = {
  id: string; hostname: string; kind: "platform" | "custom" | "purchased"; is_primary: boolean; redirect_to_primary: boolean;
  needs_txt: boolean; verified_at: string | null; status: Status; last_error: string; reserved_until?: string; version: number;
};
type DNSRecord = { type: string; name: string; host: string; value: string; current: string; ok: boolean };
type Instructions = { hostname: string; apex: boolean; records: DNSRecord[]; status: Status; problem?: string };

const tone: Record<Status, "success" | "warning" | "critical" | "info" | "neutral"> = {
  connected: "success", pending: "info", ssl_pending: "info", misconfigured: "warning", proxied: "warning", disconnected: "critical", redirect_only: "neutral",
};

// Settings > Domains.
export function DomainsSettings() {
  const { t, date } = useI18n();
  const { id, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [connecting, setConnecting] = useState(false);
  const [dnsFor, setDnsFor] = useState<Domain | null>(null);
  const [renaming, setRenaming] = useState(false);
  const key = ["store", id, "domains"];
  const list = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<{ data: Domain[]; storefront_domain: string }>(storePath(id!, "/domains")) });
  const refresh = () => { qc.invalidateQueries({ queryKey: key }); qc.invalidateQueries({ queryKey: ["store", id, "summary"] }); };
  const update = useMutation({
    mutationFn: ({ d, patch }: { d: Domain; patch: Record<string, unknown> }) =>
      api<Domain>(storePath(id!, `/domains/${d.id}`), { method: "PATCH", body: { version: d.version, ...patch } }),
    onSuccess: (d, v) => { refresh(); if (v.patch.is_primary) toast(t("domains.primary_set", { host: d.hostname })); },
    onError: (e) => toast(e.message, true),
  });
  const remove = useMutation({
    mutationFn: (d: Domain) => api(storePath(id!, `/domains/${d.id}`), { method: "DELETE" }),
    onSuccess: () => { refresh(); toast(t("domains.removed")); },
    onError: (e) => toast(e.message, true),
  });
  const domains = list.data?.data ?? [];
  const primary = domains.find((d) => d.is_primary);
  const port = (() => { try { return new URL(summary.data?.storefront_url ?? "").port; } catch { return ""; } })();
  const open = (h: string) => `https://${h}${port ? `:${port}` : ""}`;
  return (
    <Page title={t("domains.title")} back={<BackToSettings />} narrow actions={<Button variant="primary" onClick={() => setConnecting(true)}>{t("domains.connect")}</Button>}>
      <p className="-mt-2 text-sm text-stone-600">{t("domains.hint")}</p>
      <Card>
        <div className="-m-5">
          {list.isPending ? <div className="p-4"><Skeleton /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} /></div> : (
            <ul className="divide-y divide-stone-100">
              {domains.map((d) => (
                <li key={d.id} className="flex items-center gap-3 px-4 py-3 text-sm">
                  <Globe className="size-4 shrink-0 text-stone-500" aria-hidden />
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <a href={open(d.hostname)} target="_blank" rel="noreferrer" className="truncate font-medium hover:underline" dir="ltr">{d.hostname}</a>
                      {d.is_primary && <Badge tone="info">{t("domains.primary")}</Badge>}
                      <Badge tone={tone[d.status]}>{d.status === "redirect_only" && d.reserved_until
                        ? t("domains.status.redirect_only", { date: date(d.reserved_until) }) : t(`domains.status.${d.status}` as Key)}</Badge>
                    </div>
                    <div className="text-xs text-stone-500">
                      {d.kind === "platform" ? t("domains.platform") : t("domains.custom")}
                      {!d.is_primary && primary && d.status !== "redirect_only" && ` · ${d.redirect_to_primary ? t("domains.redirects", { host: primary.hostname }) : t("domains.no_redirect")}`}
                    </div>
                    {d.last_error && d.status !== "connected" && <div className="mt-0.5 text-xs text-amber-700">{d.last_error}</div>}
                  </div>
                  {d.kind !== "platform" && d.status !== "connected" && d.status !== "disconnected" && (
                    <Button onClick={() => setDnsFor(d)}>{t("domains.dns")}</Button>
                  )}
                  <MenuButton label={<MoreHorizontal className="size-4" aria-label={t("common.edit")} />}>
                    {(close) => (
                      <div className="flex flex-col text-sm">
                        <a href={open(d.hostname)} target="_blank" rel="noreferrer" className="flex items-center justify-between rounded-md px-2 py-1.5 hover:bg-stone-100" onClick={close}>
                          {t("pages.view")}<ExternalLink className="size-3.5" /></a>
                        {!d.is_primary && (d.status === "connected" || (d.kind === "platform" && d.status !== "redirect_only")) && (
                          <button type="button" className="rounded-md px-2 py-1.5 text-start hover:bg-stone-100" onClick={async () => {
                            close();
                            if (await confirmDialog({ title: t("domains.make_primary_title", { host: d.hostname }), body: t("domains.make_primary_body", { host: d.hostname }), confirmLabel: t("domains.make_primary") })) {
                              update.mutate({ d, patch: { is_primary: true } });
                            }
                          }}>{t("domains.make_primary")}</button>
                        )}
                        {!d.is_primary && d.kind !== "platform" && (
                          <button type="button" className="rounded-md px-2 py-1.5 text-start hover:bg-stone-100" onClick={() => { close(); update.mutate({ d, patch: { redirect_to_primary: !d.redirect_to_primary } }); }}>
                            {d.redirect_to_primary ? t("domains.redirect_off") : t("domains.redirect_on")}</button>
                        )}
                        {d.kind === "platform" && d.status !== "redirect_only" && (
                          <button type="button" className="rounded-md px-2 py-1.5 text-start hover:bg-stone-100" onClick={() => { close(); setRenaming(true); }}>{t("domains.change_address")}</button>
                        )}
                        {d.kind !== "platform" && d.status !== "connected" && (
                          <button type="button" className="rounded-md px-2 py-1.5 text-start hover:bg-stone-100" onClick={() => { close(); setDnsFor(d); }}>{t("domains.dns")}</button>
                        )}
                        {!d.is_primary && (d.kind !== "platform" || d.status === "redirect_only") && (
                          <button type="button" className="rounded-md px-2 py-1.5 text-start text-red-700 hover:bg-red-50" onClick={async () => {
                            close();
                            if (await confirmDialog({ title: t("domains.remove_title", { host: d.hostname }), body: t("domains.remove_body"), confirmLabel: t("domains.remove"), tone: "critical" })) remove.mutate(d);
                          }}>{t("domains.remove")}</button>
                        )}
                      </div>
                    )}
                  </MenuButton>
                </li>
              ))}
            </ul>
          )}
        </div>
      </Card>
      {connecting && <ConnectModal onClose={() => { setConnecting(false); refresh(); }} />}
      {dnsFor && <DNSModal domains={[dnsFor]} onClose={() => { setDnsFor(null); refresh(); }} />}
      {renaming && <RenameModal suffix={list.data?.storefront_domain ?? ""} onClose={() => setRenaming(false)} />}
    </Page>
  );
}

function ConnectModal({ onClose }: { onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const [host, setHost] = useState("");
  const connect = useMutation({ mutationFn: () => api<{ data: Domain[] }>(storePath(id!, "/domains"), { body: { hostname: host } }) });
  if (connect.data) return <DNSModal domains={connect.data.data} onClose={onClose} />;
  return (
    <Modal open variant="sheet" title={t("connect.title")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={!host.trim()} loading={connect.isPending} onClick={() => connect.mutate()}>{t("connect.next")}</Button></>}>
      <Field label={t("connect.domain")} hint={t("connect.domain_hint")} error={fieldError(connect.error, "hostname") ?? (connect.error && !(connect.error instanceof ApiError && connect.error.errors.length) ? connect.error.message : undefined)}>
        <Input dir="ltr" autoFocus placeholder="example.com" value={host} onChange={(e) => setHost(e.target.value)}
          onKeyDown={(e) => { if (e.key === "Enter" && host.trim()) connect.mutate(); }} />
      </Field>
    </Modal>
  );
}

// DNSModal: the records to add, what DNS shows now, and "Verify now". The
// list refreshes when the worker's checks change a domain (event stream).
function DNSModal({ domains, onClose }: { domains: Domain[]; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const toast = useToast();
  const qc = useQueryClient();
  const ins = useQuery({
    queryKey: ["store", id, "domains", "dns", domains.map((d) => d.id).join(",")], enabled: !!id, refetchInterval: 30_000,
    queryFn: () => Promise.all(domains.map((d) => api<Instructions>(storePath(id!, `/domains/${d.id}/dns-instructions`)))),
  });
  const verify = useMutation({
    mutationFn: () => Promise.all(domains.map((d) => api(storePath(id!, `/domains/${d.id}/verify`), { method: "POST" }))),
    onSettled: () => { qc.invalidateQueries({ queryKey: ["store", id, "domains"] }); },
    onError: (e) => toast(e.message, true),
  });
  const copy = (v: string) => { void navigator.clipboard?.writeText(v); toast(t("connect.copied")); };
  const all = ins.data ?? [];
  const records = all.flatMap((i) => i.records.map((r) => ({ ...r, domain: i.hostname })));
  const anyTXT = records.some((r) => r.type === "TXT");
  const problems = [...new Set(all.map((i) => i.problem).filter(Boolean))];
  const done = all.length > 0 && all.every((i) => i.status === "connected" || i.status === "ssl_pending");
  return (
    <Modal open title={t("connect.records_title")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("connect.done")}</Button>{!done && <Button variant="primary" loading={verify.isPending} onClick={() => verify.mutate()}>{t("connect.verify")}</Button>}</>}>
      <p className="text-sm text-stone-600">{t("connect.records_hint")}</p>
      {done && <Banner tone="success">{all.map((i) => i.hostname).join(", ")} · {t("domains.status.ssl_pending")}</Banner>}
      {!done && problems.map((p) => <Banner key={p} tone="warning">{p}</Banner>)}
      {anyTXT && <Banner tone="info">{t("connect.txt_note")}</Banner>}
      {ins.isPending ? <Skeleton lines={3} /> : (
        <div className="-mx-1 overflow-x-auto">
          <table className="w-full text-sm" dir="ltr">
            <thead className="text-xs text-stone-500">
              <tr><th className="px-1 py-1 text-start font-medium">{t("connect.type")}</th><th className="px-1 py-1 text-start font-medium">{t("connect.name")}</th>
                <th className="px-1 py-1 text-start font-medium">{t("connect.value")}</th><th className="px-1 py-1 text-start font-medium">{t("connect.current")}</th><th /></tr>
            </thead>
            <tbody className="divide-y divide-stone-100">
              {records.map((r, i) => (
                <tr key={i} className="align-top">
                  <td className="px-1 py-2 font-mono text-xs">{r.type}</td>
                  <td className="px-1 py-2"><button type="button" className="flex items-center gap-1 font-mono text-xs hover:underline" title={r.host} onClick={() => copy(r.name)}>{r.name}<Copy className="size-3 text-stone-400" /></button></td>
                  <td className="max-w-[12rem] px-1 py-2"><button type="button" className="flex items-center gap-1 break-all text-start font-mono text-xs hover:underline" onClick={() => copy(r.value)}>{r.value}<Copy className="size-3 shrink-0 text-stone-400" /></button></td>
                  <td className={cx("max-w-[10rem] break-all px-1 py-2 font-mono text-xs", r.ok ? "text-emerald-700" : "text-stone-500")}>{r.type === "TXT" ? (r.ok ? "✓" : "—") : r.current || t("connect.nothing")}</td>
                  <td className="px-1 py-2">{r.ok && <Check className="size-4 text-emerald-600" aria-label="ok" />}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <p className="text-xs text-stone-500">{t("connect.cloudflare")}</p>
      {!done && <p className="text-xs text-stone-500">{t("connect.checking")}</p>}
    </Modal>
  );
}

function RenameModal({ suffix, onClose }: { suffix: string; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const toast = useToast();
  const navigate = useNavigate();
  const [handle, setHandle] = useState("");
  const rename = useMutation({
    mutationFn: () => api<Domain>(storePath(id!, "/domains/handle"), { body: { handle } }),
    onSuccess: (d) => {
      toast(t("domains.changed", { host: d.hostname }));
      const newHandle = d.hostname.slice(0, d.hostname.length - suffix.length - 1);
      // The admin URL carries the handle: move to the new one.
      navigate({ to: "/store/$handle/settings/domains", params: { handle: newHandle }, replace: true });
      onClose();
    },
  });
  const err = rename.error;
  return (
    <Modal open title={t("domains.change_title")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={!handle.trim()} loading={rename.isPending} onClick={() => rename.mutate()}>{t("common.save")}</Button></>}>
      <p className="text-sm text-stone-600">{t("domains.change_hint")}</p>
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      <Field label={t("domains.new_address")} error={fieldError(err, "handle")}>
        <div className="flex items-center gap-1" dir="ltr">
          <Input autoFocus value={handle} onChange={(e) => setHandle(e.target.value.toLowerCase().replace(/[^a-z0-9-]/g, ""))} />
          <span className="shrink-0 text-sm text-stone-500">.{suffix}</span>
        </div>
      </Field>
    </Modal>
  );
}
