import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { useLocations, type Location } from "../../lib/inventory";
import { Badge, Banner, Button, Card, confirmDialog, Field, fieldError, Input, Modal, Page, SaveBar, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { BackToSettings } from "./Settings";

const readyTimes = ["1h", "2h", "4h", "24h", "2d", "5d"];

export function LocationsSettings() {
  const { t } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const locations = useLocations(id);
  const [editing, setEditing] = useState<Location | "new" | null>(null);
  const manage = can("settings.general");
  const act = useMutation({
    mutationFn: ({ loc, path, method = "POST" }: { loc: Location; path: string; method?: string }) => api(storePath(id!, `/locations/${loc.id}${path}`), { method }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["store", id, "locations"] }),
    onError: (e) => toast(e.message, true),
  });
  return (
    <Page title={t("loc.title")} back={<BackToSettings />} narrow actions={manage && <Button variant="primary" onClick={() => setEditing("new")}>{t("loc.add")}</Button>}>
      <Card>
        {locations.isPending ? <Skeleton /> : (
          <ul className="-m-5 divide-y divide-stone-100">
            {locations.data?.map((l) => (
              <li key={l.id} className="flex flex-wrap items-center gap-3 px-4 py-3 text-sm">
                <button type="button" className="min-w-0 flex-1 text-start" onClick={() => manage && setEditing(l)}>
                  <div className="font-medium">{l.name}</div>
                  <div className="truncate text-xs text-stone-500">{[l.address.address1, l.address.city, l.address.country].filter(Boolean).join(", ")}</div>
                </button>
                {!l.is_active && <Badge>{t("loc.inactive")}</Badge>}
                {l.pickup_enabled && <Badge tone="info">{t("loc.pickup")}</Badge>}
                {manage && (l.is_active
                  ? <Button variant="plain" onClick={() => act.mutate({ loc: l, path: "/deactivate" })}>{t("loc.deactivate")}</Button>
                  : <>
                    <Button variant="plain" onClick={() => act.mutate({ loc: l, path: "/activate" })}>{t("loc.activate")}</Button>
                    <Button variant="plain" className="text-red-700" onClick={async () => { if (await confirmDialog({ title: t("loc.delete_confirm", { name: l.name }), confirmLabel: t("common.delete"), tone: "critical" })) act.mutate({ loc: l, path: "", method: "DELETE" }); }}>{t("common.delete")}</Button>
                  </>)}
              </li>
            ))}
          </ul>
        )}
      </Card>
      {editing && <LocationModal loc={editing === "new" ? null : editing} onClose={() => setEditing(null)} />}
    </Page>
  );
}

function LocationModal({ loc, onClose }: { loc: Location | null; onClose: () => void }) {
  const { t } = useI18n();
  const { id, summary } = useStore();
  const qc = useQueryClient();
  const [f, setF] = useState(() => loc ?? {
    name: "", address: { address1: "", address2: "", city: "", region: "", postal_code: "", country: summary.data?.country ?? "" }, phone: "",
    fulfils_online_orders: true, pickup_enabled: false, pickup_instructions: "", pickup_ready_time: "1h", version: 0,
  });
  const save = useMutation({
    mutationFn: () => loc ? api(storePath(id!, `/locations/${loc.id}`), { method: "PATCH", body: f }) : api(storePath(id!, "/locations"), { body: f }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["store", id, "locations"] }); onClose(); },
  });
  const addr = (k: keyof Location["address"]) => (e: { target: { value: string } }) => setF({ ...f, address: { ...f.address, [k]: e.target.value } });
  const err = save.error;
  return (
    <Modal open title={loc ? loc.name : t("loc.add")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={!f.name} loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></>}>
      {err && <Banner tone="critical">{err.message}</Banner>}
      <Field label={t("loc.name")} error={fieldError(err, "name")}><Input autoFocus value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} /></Field>
      <Field label={t("loc.address1")} optional><Input value={f.address.address1} onChange={addr("address1")} /></Field>
      <Field label={t("loc.address2")} optional><Input value={f.address.address2} onChange={addr("address2")} /></Field>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("loc.city")} optional><Input value={f.address.city} onChange={addr("city")} /></Field>
        <Field label={t("loc.region")} optional><Input value={f.address.region} onChange={addr("region")} /></Field>
        <Field label={t("loc.postal")} optional><Input dir="ltr" value={f.address.postal_code} onChange={addr("postal_code")} /></Field>
        <Field label={t("loc.country")} error={fieldError(err, "address.country")}><Input dir="ltr" maxLength={2} value={f.address.country} onChange={(e) => setF({ ...f, address: { ...f.address, country: e.target.value.toUpperCase() } })} /></Field>
      </div>
      <Field label={t("loc.phone")} optional><Input type="tel" dir="ltr" value={f.phone} onChange={(e) => setF({ ...f, phone: e.target.value })} /></Field>
      <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={f.fulfils_online_orders} onChange={(e) => setF({ ...f, fulfils_online_orders: e.target.checked })} />{t("loc.fulfils")}</label>
      <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={f.pickup_enabled} onChange={(e) => setF({ ...f, pickup_enabled: e.target.checked })} />{t("loc.pickup")}</label>
      {f.pickup_enabled && (
        <>
          <Field label={t("loc.pickup_ready")}><Select value={f.pickup_ready_time} onChange={(e) => setF({ ...f, pickup_ready_time: e.target.value })}>{readyTimes.map((r) => <option key={r}>{r}</option>)}</Select></Field>
          <Field label={t("loc.pickup_instructions")} optional><Textarea rows={2} value={f.pickup_instructions} onChange={(e) => setF({ ...f, pickup_instructions: e.target.value })} /></Field>
        </>
      )}
    </Modal>
  );
}

type InvSettings = { reserve_at: string; reservation_minutes: number; low_stock_threshold: number; low_stock_digest: boolean; version: number };

export function InventorySettings() {
  const { t } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const q = useQuery({ queryKey: ["store", id, "inventory-settings"], enabled: !!id, queryFn: () => api<InvSettings>(storePath(id!, "/inventory/settings")) });
  const [f, setF] = useState<InvSettings | null>(null);
  useEffect(() => { if (q.data) setF(q.data); }, [q.data]);
  const save = useMutation({
    mutationFn: () => api<InvSettings>(storePath(id!, "/inventory/settings"), { method: "PATCH", body: f }),
    onSuccess: (s) => { qc.setQueryData(["store", id, "inventory-settings"], s); toast(t("common.saved")); },
    onError: (e) => toast(e.message, true),
  });
  if (!f) return <Page title={t("settings.inventory")} back={<BackToSettings />} narrow><Card><Skeleton /></Card></Page>;
  const disabled = !can("settings.general");
  return (
    <Page title={t("settings.inventory")} back={<BackToSettings />} narrow>
      {!disabled && <SaveBar dirty={JSON.stringify(f) !== JSON.stringify(q.data)} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setF(q.data!)} />}
      <Card title={t("invset.reserve_at")}>
        <fieldset className="space-y-2 text-sm">
          <label className="flex items-center gap-2"><input type="radio" disabled={disabled} checked={f.reserve_at === "checkout"} onChange={() => setF({ ...f, reserve_at: "checkout" })} />{t("invset.reserve_checkout")}</label>
          <label className="flex items-center gap-2"><input type="radio" disabled={disabled} checked={f.reserve_at === "order"} onChange={() => setF({ ...f, reserve_at: "order" })} />{t("invset.reserve_order")}</label>
        </fieldset>
        {f.reserve_at === "checkout" && (
          <div className="mt-3 max-w-40"><Field label={t("invset.reservation_minutes")}><Input type="number" min={1} max={1440} disabled={disabled} value={f.reservation_minutes}
            onChange={(e) => setF({ ...f, reservation_minutes: Number(e.target.value) })} /></Field></div>
        )}
      </Card>
      <Card title={t("inv.filter.low")}>
        <div className="max-w-40"><Field label={t("invset.threshold")}><Input type="number" min={0} disabled={disabled} value={f.low_stock_threshold}
          onChange={(e) => setF({ ...f, low_stock_threshold: Number(e.target.value) })} /></Field></div>
        <label className="mt-3 flex items-center gap-2 text-sm"><input type="checkbox" disabled={disabled} checked={f.low_stock_digest} onChange={(e) => setF({ ...f, low_stock_digest: e.target.checked })} />{t("invset.digest")}</label>
      </Card>
    </Page>
  );
}
