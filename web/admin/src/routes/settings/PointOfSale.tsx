// Settings › Point of sale (specs-v2/39): pair tills to a location, staff
// PINs for signing in on them, the receipt per location, shift reports
// (the Z-report) and offline sales that couldn't be recorded.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { meQuery, useStore, useStoreQuery } from "../../lib/store";
import { useLocations } from "../../lib/inventory";
import {
  Badge, Banner, Button, Card, confirmDialog, EmptyState, ErrorState, Field, fieldError, Input, Modal, Page, Select, SettingCheck, Skeleton, Textarea, useToast,
} from "../../components/ui";
import type { Key } from "../../locales/en";

type Device = {
  id: string; name: string; location_id: string; location_name: string; platform: string; app_version: string; last_seen_at: string | null;
  revoked_at: string | null; created_at: string; open_shift_id: string | null;
};
type Pairing = { code: string; expires_at: string; name: string };
type PIN = { user_id: string; updated_at: string; locked: boolean };
type Staff = { user_id: string; email: string; name: string; kind: string; status: string };
type Template = { location_id: string; header_text: string; footer_text: string; show_qr: boolean };
type Shift = {
  id: string; number: number; device_name: string; location_name: string; currency: string; opened_by: string; opened_at: string; closed_by: string;
  closed_at: string | null; orders: number; total: string; gross_sales: string; discounts: string; tax: string; tips: string; refunds: string;
  by_tender: Record<string, string>; opening_float: string; cash_sales: string; cash_refunds: string; cash_in: string; cash_out: string;
  expected_cash: string; counted_cash: string | null; variance: string | null; notes: string; unpaid: string;
};
type Failed = { id: string; device_name: string; idempotency_key: string; error: string; received_at: string };

export function PointOfSaleSettings() {
  const { t } = useI18n();
  const { can } = useStore();
  const manage = can("pos.manage");
  return (
    <Page title={t("pos.title")} description={t("pos.description")} narrow>
      {manage && <Devices />}
      <PINs manage={manage} />
      {manage && <Receipts />}
      {can("pos.view_shift_reports") && <Shifts />}
      {manage && <FailedSales />}
    </Page>
  );
}

function Devices() {
  const { t, relative } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const devices = useStoreQuery<{ data: Device[] }>(id, "/pos/devices");
  const [pairing, setPairing] = useState(false);
  const revoke = useMutation({
    mutationFn: (d: string) => api(storePath(id!, `/pos/devices/${d}/revoke`), { body: {} }),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["store", id] }),
  });
  const list = devices.data?.data ?? [];
  return (
    <Card title={t("pos.devices")} description={t("pos.devices_hint")} actions={<Button variant="primary" onClick={() => setPairing(true)}>{t("pos.pair")}</Button>}>
      {devices.isPending ? <Skeleton /> : devices.isError ? <ErrorState error={devices.error} retry={() => devices.refetch()} /> : list.length === 0 ? (
        <EmptyState title={t("pos.no_devices")} body={t("pos.no_devices_body")} />
      ) : (
        <ul className="-m-2 divide-y divide-line">
          {list.map((d) => (
            <li key={d.id} className="flex flex-wrap items-center justify-between gap-2 p-3">
              <div className="min-w-0">
                <div className="truncate font-medium">{d.name}</div>
                <div className="text-xs text-ink-muted">
                  {[d.location_name, d.platform, d.app_version && `v${d.app_version}`, d.last_seen_at && t("pos.seen", { when: relative(d.last_seen_at) })].filter(Boolean).join(" · ")}
                </div>
              </div>
              <div className="flex items-center gap-2">
                {d.revoked_at ? <Badge>{t("pos.revoked")}</Badge> : d.open_shift_id ? <Badge tone="success">{t("pos.shift_open")}</Badge> : null}
                {!d.revoked_at && <Button size="sm" variant="plain" onClick={async () => {
                  if (await confirmDialog({ title: t("pos.revoke_title", { name: d.name }), body: t("pos.revoke_body"), confirmLabel: t("pos.revoke"), tone: "critical" })) revoke.mutate(d.id);
                }}>{t("pos.revoke")}</Button>}
              </div>
            </li>
          ))}
        </ul>
      )}
      {pairing && <PairModal onClose={() => setPairing(false)} />}
    </Card>
  );
}

function PairModal({ onClose }: { onClose: () => void }) {
  const { t, date } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const locations = useLocations(id);
  const active = (locations.data ?? []).filter((l) => l.is_active);
  const [loc, setLoc] = useState("");
  const [name, setName] = useState("");
  const create = useMutation({
    mutationFn: () => api<Pairing>(storePath(id!, "/pos/pairing-codes"), { body: { location_id: loc || active[0]?.id, name } }),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["store", id] }),
  });
  return (
    <Modal open title={t("pos.pair")} onClose={onClose}
      footer={create.data ? <Button variant="primary" onClick={onClose}>{t("pos.done")}</Button> : (
        <><Button onClick={onClose}>{t("common.cancel")}</Button>
          <Button variant="primary" loading={create.isPending} disabled={!name.trim() || active.length === 0} onClick={() => create.mutate()}>{t("pos.make_code")}</Button></>
      )}>
      {create.data ? (
        <div className="space-y-3 text-center">
          <p className="text-sm text-ink-muted">{t("pos.code_hint")}</p>
          <p className="font-mono text-3xl font-semibold tracking-widest" dir="ltr">{create.data.code}</p>
          <p className="text-xs text-ink-muted">{t("pos.code_expires", { when: date(create.data.expires_at, { timeStyle: "short" }) })}</p>
        </div>
      ) : (
        <div className="space-y-4">
          {create.isError && !fieldError(create.error, "name") && <ErrorState error={create.error} />}
          <Field label={t("pos.device_name")} error={fieldError(create.error, "name")}>
            <Input value={name} onChange={(e) => setName(e.target.value)} placeholder={t("pos.device_name_ph")} />
          </Field>
          <Field label={t("pos.location")}>
            <Select value={loc || active[0]?.id || ""} onChange={(e) => setLoc(e.target.value)}>
              {active.map((l) => <option key={l.id} value={l.id}>{l.name}</option>)}
            </Select>
          </Field>
        </div>
      )}
    </Modal>
  );
}

function PINs({ manage }: { manage: boolean }) {
  const { t, relative } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const me = useQuery(meQuery);
  const pins = useStoreQuery<{ data: PIN[] }>(id, "/pos/pins", { enabled: manage });
  const staff = useStoreQuery<{ data: Staff[] }>(id, "/staff", { enabled: manage });
  const [editing, setEditing] = useState<{ user: string; name: string } | null>(null);
  const remove = useMutation({
    mutationFn: (u: string) => api(storePath(id!, `/pos/pins/${u}`), { method: "DELETE" }),
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["store", id] }); toast(t("pos.pin_removed")); },
  });
  const byUser = new Map((pins.data?.data ?? []).map((p) => [p.user_id, p]));
  const people = manage ? (staff.data?.data ?? []).filter((s) => s.status === "active") : [];
  return (
    <Card title={t("pos.pins")} description={t("pos.pins_hint")}
      actions={me.data && <Button onClick={() => setEditing({ user: me.data!.id, name: t("pos.you") })}>{t("pos.set_my_pin")}</Button>}>
      {manage ? (pins.isPending || staff.isPending ? <Skeleton /> : (
        <ul className="-m-2 divide-y divide-line">
          {people.map((s) => {
            const p = byUser.get(s.user_id);
            return (
              <li key={s.user_id} className="flex flex-wrap items-center justify-between gap-2 p-3">
                <div className="min-w-0">
                  <div className="truncate text-sm font-medium">{s.name || s.email}</div>
                  <div className="text-xs text-ink-muted">{p ? t("pos.pin_set", { when: relative(p.updated_at) }) : t("pos.no_pin")}</div>
                </div>
                <div className="flex items-center gap-2">
                  {p?.locked && <Badge tone="warning">{t("pos.locked")}</Badge>}
                  <Button size="sm" onClick={() => setEditing({ user: s.user_id, name: s.name || s.email })}>{p ? t("pos.change_pin") : t("pos.set_pin")}</Button>
                  {p && <Button size="sm" variant="plain" onClick={() => remove.mutate(s.user_id)}>{t("common.remove")}</Button>}
                </div>
              </li>
            );
          })}
        </ul>
      )) : <p className="text-sm text-ink-muted">{t("pos.pins_self")}</p>}
      {editing && <PINModal user={editing.user} name={editing.name} onClose={() => setEditing(null)} />}
    </Card>
  );
}

function PINModal({ user, name, onClose }: { user: string; name: string; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [pin, setPin] = useState("");
  const save = useMutation({
    mutationFn: () => api(storePath(id!, `/pos/pins/${user}`), { method: "PUT", body: { pin } }),
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["store", id] }); toast(t("pos.pin_saved")); onClose(); },
  });
  return (
    <Modal open title={t("pos.pin_for", { name })} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} disabled={!/^\d{4,6}$/.test(pin)} onClick={() => save.mutate()}>{t("common.save")}</Button></>}>
      <Field label={t("pos.pin")} hint={t("pos.pin_rules")} error={fieldError(save.error, "pin")}>
        <Input type="password" inputMode="numeric" autoComplete="new-password" maxLength={6} dir="ltr" value={pin}
          onChange={(e) => setPin(e.target.value.replace(/\D/g, ""))} />
      </Field>
    </Modal>
  );
}

function Receipts() {
  const { t } = useI18n();
  const { id } = useStore();
  const locations = useLocations(id);
  const active = (locations.data ?? []).filter((l) => l.is_active);
  const [loc, setLoc] = useState("");
  const current = loc || active[0]?.id || "";
  return (
    <Card title={t("pos.receipts")} description={t("pos.receipts_hint")}>
      {locations.isPending ? <Skeleton /> : active.length === 0 ? <p className="text-sm text-ink-muted">{t("common.none")}</p> : (
        <div className="space-y-4">
          {active.length > 1 && (
            <Field label={t("pos.location")}>
              <Select value={current} onChange={(e) => setLoc(e.target.value)}>{active.map((l) => <option key={l.id} value={l.id}>{l.name}</option>)}</Select>
            </Field>
          )}
          {current && <ReceiptForm key={current} location={current} />}
        </div>
      )}
    </Card>
  );
}

function ReceiptForm({ location }: { location: string }) {
  const { t } = useI18n();
  const { id } = useStore();
  const toast = useToast();
  const tpl = useStoreQuery<Template>(id, `/pos/receipt-templates/${location}`);
  const [form, setForm] = useState<Template | null>(null);
  const f = form ?? tpl.data;
  const save = useMutation({
    mutationFn: () => api(storePath(id!, `/pos/receipt-templates/${location}`), { method: "PUT", body: f }),
    onSuccess: () => toast(t("common.saved")),
  });
  if (!f) return <Skeleton />;
  return (
    <div className="space-y-4">
      <Field label={t("pos.receipt_header")} hint={t("pos.receipt_header_hint")}>
        <Textarea rows={2} value={f.header_text} onChange={(e) => setForm({ ...f, header_text: e.target.value })} />
      </Field>
      <Field label={t("pos.receipt_footer")} hint={t("pos.receipt_footer_hint")}>
        <Textarea rows={2} value={f.footer_text} onChange={(e) => setForm({ ...f, footer_text: e.target.value })} />
      </Field>
      <SettingCheck label={t("pos.receipt_qr")} description={t("pos.receipt_qr_hint")} checked={f.show_qr} onChange={(v) => setForm({ ...f, show_qr: v })} />
      <div className="flex justify-end"><Button variant="primary" loading={save.isPending} disabled={!form} onClick={() => save.mutate()}>{t("common.save")}</Button></div>
    </div>
  );
}

const tenderKeys = ["cash", "card_present", "gift_card", "other"];

function Shifts() {
  const { t, money, date } = useI18n();
  const { id } = useStore();
  const shifts = useStoreQuery<{ data: Shift[] }>(id, "/pos/shifts?limit=30");
  const [open, setOpen] = useState<Shift | null>(null);
  const list = shifts.data?.data ?? [];
  return (
    <Card title={t("pos.shifts")} description={t("pos.shifts_hint")}>
      {shifts.isPending ? <Skeleton /> : shifts.isError ? <ErrorState error={shifts.error} /> : list.length === 0 ? <p className="text-sm text-ink-muted">{t("pos.no_shifts")}</p> : (
        <ul className="-m-2 divide-y divide-line">
          {list.map((s) => (
            <li key={s.id}>
              <button type="button" onClick={() => setOpen(s)} className="flex w-full flex-wrap items-center justify-between gap-2 p-3 text-start hover:bg-muted">
                <div className="min-w-0">
                  <div className="text-sm font-medium">{t("pos.shift_n", { n: s.number })} · {s.device_name}</div>
                  <div className="text-xs text-ink-muted">{s.location_name} · {date(s.opened_at, { dateStyle: "medium", timeStyle: "short" })} · {s.opened_by}</div>
                </div>
                <div className="flex items-center gap-2 text-sm">
                  <span className="tabular-nums">{money(Number(s.total), s.currency)}</span>
                  {!s.closed_at ? <Badge tone="success">{t("pos.shift_open")}</Badge>
                    : s.variance && Number(s.variance) !== 0 ? <Badge tone="warning">{money(Number(s.variance), s.currency)}</Badge> : <Badge>{t("pos.balanced")}</Badge>}
                </div>
              </button>
            </li>
          ))}
        </ul>
      )}
      {open && <ZReport s={open} onClose={() => setOpen(null)} />}
    </Card>
  );
}

function ZReport({ s, onClose }: { s: Shift; onClose: () => void }) {
  const { t, money, date } = useI18n();
  const m = (v: string | null) => (v == null ? "—" : money(Number(v), s.currency));
  const rows: [Key, string][] = [
    ["pos.z.orders", String(s.orders)], ["pos.z.gross", m(s.gross_sales)], ["pos.z.discounts", m(s.discounts)], ["pos.z.tax", m(s.tax)],
    ["pos.z.tips", m(s.tips)], ["pos.z.total", m(s.total)], ["pos.z.unpaid", m(s.unpaid)], ["pos.z.refunds", m(s.refunds)],
  ];
  const cash: [Key, string][] = [
    ["pos.z.float", m(s.opening_float)], ["pos.z.cash_sales", m(s.cash_sales)], ["pos.z.cash_in", m(s.cash_in)], ["pos.z.cash_out", m(s.cash_out)],
    ["pos.z.cash_refunds", m(s.cash_refunds)], ["pos.z.expected", m(s.expected_cash)], ["pos.z.counted", m(s.counted_cash)], ["pos.z.variance", m(s.variance)],
  ];
  return (
    <Modal open title={`${t("pos.shift_n", { n: s.number })} · ${s.device_name}`} onClose={onClose} footer={<Button onClick={() => window.print()}>{t("pos.print")}</Button>}>
      <div className="space-y-4 text-sm">
        <p className="text-ink-muted">
          {s.location_name} · {date(s.opened_at, { dateStyle: "medium", timeStyle: "short" })} ({s.opened_by})
          {s.closed_at && ` → ${date(s.closed_at, { timeStyle: "short" })} (${s.closed_by})`}
        </p>
        <Table rows={rows} />
        <div>
          <h3 className="mb-1 font-medium">{t("pos.z.by_tender")}</h3>
          <Table rows={tenderKeys.filter((k) => s.by_tender[k]).map((k) => [`pos.tender.${k}` as Key, m(s.by_tender[k])])} />
        </div>
        <div>
          <h3 className="mb-1 font-medium">{t("pos.z.cash")}</h3>
          <Table rows={cash} />
        </div>
        {s.notes && <Banner tone="info">{s.notes}</Banner>}
      </div>
    </Modal>
  );
}

function Table({ rows }: { rows: [Key, string][] }) {
  const { t } = useI18n();
  return (
    <dl className="divide-y divide-line rounded-lg border border-line">
      {rows.map(([k, v]) => (
        <div key={k} className="flex justify-between px-3 py-1.5"><dt className="text-ink-muted">{t(k)}</dt><dd className="tabular-nums">{v}</dd></div>
      ))}
    </dl>
  );
}

function FailedSales() {
  const { t, relative } = useI18n();
  const { id } = useStore();
  const failed = useStoreQuery<{ data: Failed[] }>(id, "/pos/offline-sales");
  const list = failed.data?.data ?? [];
  if (list.length === 0) return null;
  return (
    <Card title={t("pos.failed")} description={t("pos.failed_hint")}>
      <ul className="-m-2 divide-y divide-line">
        {list.map((f) => (
          <li key={f.id} className="p-3 text-sm">
            <div className="font-medium">{f.device_name} · {relative(f.received_at)}</div>
            <div className="text-xs text-red-700">{f.error}</div>
            <div className="font-mono text-xs text-ink-muted" dir="ltr">{f.idempotency_key}</div>
          </li>
        ))}
      </ul>
    </Card>
  );
}
