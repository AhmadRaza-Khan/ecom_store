import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Check, ChevronRight, Copy, MapPin, Package, Plus, Store, Truck } from "lucide-react";
import { api, isAuthPrompt, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { useLocations, type Location, type LocationAddress } from "../../lib/inventory";
import { addressLines, emptyAddress, useAddressSchema, type Address } from "../../lib/customers";
import { AddressForm } from "../../components/AddressForm";
import {
  Badge, Banner, Button, Card, confirmDialog, EmptyState, Field, fieldError, Input, Page, SaveBar, Select, Skeleton, Textarea, useToast,
} from "../../components/ui";
import { BackToSettings } from "./Settings";

const readyTimes = ["1h", "2h", "4h", "24h", "2d", "5d"];

// The address form works on the customer Address shape; locations store the
// same fields without names.
const toForm = (a: LocationAddress | undefined, country: string): Address => ({
  ...emptyAddress(a?.country_code || country), ...a, extra: a?.extra ?? {},
});
const fromForm = (a: Address): LocationAddress => ({
  address1: a.address1, address2: a.address2, city: a.city, province_code: a.province_code, zip: a.zip, country_code: a.country_code, extra: a.extra,
});

function LocationAddressLines({ a }: { a: LocationAddress }) {
  const { locale } = useI18n();
  const { id } = useStore();
  const schema = useAddressSchema(id, a.country_code);
  const lines = addressLines(toForm(a, a.country_code), schema.data, locale);
  return <>{lines.slice(0, 3).join(", ") || "—"}</>;
}

export function LocationsSettings() {
  const { t, num } = useI18n();
  const { id, handle, can } = useStore();
  const navigate = useNavigate();
  const locations = useLocations(id);
  const manage = can("settings.general");
  const open = (locationId: string) => navigate({ to: "/store/$handle/settings/warehouses/$locationId", params: { handle, locationId } });
  return (
    <Page title={t("loc.title")} back={<BackToSettings />} narrow
      actions={manage && <Button variant="primary" onClick={() => open("new")}><Plus className="size-4" />{t("loc.add")}</Button>}>
      <p className="text-sm text-stone-600">{t("loc.intro")}</p>
      <Card>
        {locations.isPending ? <Skeleton /> : !locations.data?.length ? <EmptyState icon={<MapPin className="size-5" />} title={t("loc.empty")} /> : (
          <ul className="-m-5 divide-y divide-stone-100">
            {locations.data.map((l) => (
              <li key={l.id}>
                <button type="button" onClick={() => open(l.id)} className="flex w-full items-center gap-3 px-5 py-3.5 text-start hover:bg-stone-50">
                  <div className="flex size-9 shrink-0 items-center justify-center rounded-lg border border-stone-200 bg-white text-stone-600"><MapPin className="size-4" /></div>
                  <div className="min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2 text-sm font-medium">
                      {l.name}
                      {!l.is_active && <Badge>{t("loc.inactive")}</Badge>}
                      {l.pickup_enabled && <Badge tone="info">{t("loc.pickup_badge")}</Badge>}
                    </div>
                    <div className="truncate text-xs text-stone-500"><LocationAddressLines a={l.address} /></div>
                  </div>
                  <div className="hidden text-end text-xs text-stone-500 sm:block">
                    <div>{t("loc.stock_summary", { items: num(l.stocked_items), units: num(l.on_hand) })}</div>
                    {l.fulfils_online_orders && l.is_active && <div>{t("loc.fulfils_short")}</div>}
                  </div>
                  <ChevronRight className="size-4 shrink-0 text-stone-400 rtl:-scale-x-100" />
                </button>
              </li>
            ))}
          </ul>
        )}
      </Card>
    </Page>
  );
}

type Form = { name: string; address: Address; phone: string; fulfils_online_orders: boolean; pickup_enabled: boolean; pickup_instructions: string; pickup_ready_time: string };

const formOf = (l: Location | undefined, country: string): Form => ({
  name: l?.name ?? "", address: toForm(l?.address, country), phone: l?.phone ?? "", fulfils_online_orders: l?.fulfils_online_orders ?? true,
  pickup_enabled: l?.pickup_enabled ?? false, pickup_instructions: l?.pickup_instructions ?? "", pickup_ready_time: l?.pickup_ready_time ?? "1h",
});

function CopyID({ value }: { value: string }) {
  const { t } = useI18n();
  const [done, setDone] = useState(false);
  return (
    <div className="flex items-center gap-2">
      <code className="min-w-0 flex-1 truncate rounded-md bg-stone-100 px-2 py-1.5 font-mono text-xs" dir="ltr">{value}</code>
      <Button aria-label={t("loc.copy_id")} onClick={() => { void navigator.clipboard?.writeText(value); setDone(true); setTimeout(() => setDone(false), 1500); }}>
        {done ? <Check className="size-4" /> : <Copy className="size-4" />}
      </Button>
    </div>
  );
}

export function LocationDetail() {
  const { t, num } = useI18n();
  const { id, handle, can, summary } = useStore();
  const { locationId } = useParams({ strict: false }) as { locationId: string };
  const isNew = locationId === "new";
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const manage = can("settings.general");
  const country = summary.data?.country ?? "QA";
  const q = useQuery({
    queryKey: ["store", id, "locations", locationId], enabled: !!id && !isNew,
    queryFn: () => api<Location>(storePath(id!, `/locations/${locationId}`)),
  });
  const base = useMemo(() => formOf(q.data, country), [q.data, country]);
  const [f, setF] = useState<Form>(base);
  useEffect(() => setF(base), [base]);
  const dirty = JSON.stringify(f) !== JSON.stringify(base) && (!isNew || f.name !== "");
  const back = () => navigate({ to: "/store/$handle/settings/warehouses", params: { handle }, ignoreBlocker: true });
  const refresh = () => qc.invalidateQueries({ queryKey: ["store", id, "locations"] });

  const save = useMutation({
    mutationFn: () => {
      const body = { ...f, address: fromForm(f.address), version: q.data?.version ?? 0 };
      return isNew ? api<Location>(storePath(id!, "/locations"), { body }) : api<Location>(storePath(id!, `/locations/${locationId}`), { method: "PATCH", body });
    },
    onSuccess: (l) => {
      refresh();
      toast(t("common.saved"));
      if (isNew) navigate({ to: "/store/$handle/settings/warehouses/$locationId", params: { handle, locationId: l.id }, replace: true, ignoreBlocker: true });
    },
  });
  const act = useMutation({
    mutationFn: ({ path, method = "POST" }: { path: string; method?: string }) => api(storePath(id!, `/locations/${locationId}${path}`), { method }),
    onError: (e) => !isAuthPrompt(e) && toast(e.message, true),
  });
  if (!isNew && q.isPending) return <Page title="…"><Card><Skeleton lines={5} /></Card></Page>;
  const l = q.data;
  const err = save.error;
  const backLink = <Link to="/store/$handle/settings/warehouses" params={{ handle }} className="text-sm text-stone-500 hover:text-stone-900">← {t("loc.title")}</Link>;

  return (
    <Page title={isNew ? t("loc.add") : <span className="flex flex-wrap items-center gap-2">{l?.name}{l && !l.is_active && <Badge>{t("loc.inactive")}</Badge>}</span>} back={backLink}>
      {manage && <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => (isNew ? back() : setF(base))} />}
      {err && !fieldError(err, "name") && !(err as { errors?: unknown[] }).errors?.length && <Banner tone="critical">{err.message}</Banner>}
      <div className="grid gap-5 lg:grid-cols-3">
        <div className="space-y-5 lg:col-span-2">
          <Card title={t("loc.details")}>
            <fieldset disabled={!manage} className="space-y-3">
              <Field label={t("loc.name")} hint={t("loc.name_hint")} error={fieldError(err, "name")}>
                <Input autoFocus={isNew} value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} />
              </Field>
              <AddressForm value={f.address} onChange={(address) => setF({ ...f, address })} error={err} names={false} company={false} phone={false} errorPrefix="address." />
              <Field label={t("loc.phone")} optional error={fieldError(err, "phone")}>
                <Input type="tel" dir="ltr" value={f.phone} onChange={(e) => setF({ ...f, phone: e.target.value })} />
              </Field>
            </fieldset>
          </Card>
          <Card title={<span className="flex items-center gap-2"><Truck className="size-4" />{t("loc.fulfillment")}</span>}>
            <label className="flex items-start gap-3 text-sm">
              <input type="checkbox" className="mt-0.5 accent-stone-900" disabled={!manage} checked={f.fulfils_online_orders} onChange={(e) => setF({ ...f, fulfils_online_orders: e.target.checked })} />
              <span><span className="block font-medium">{t("loc.fulfils")}</span><span className="block text-stone-500">{t("loc.fulfils_hint")}</span></span>
            </label>
          </Card>
          <Card title={<span className="flex items-center gap-2"><Store className="size-4" />{t("loc.pickup_title")}</span>}>
            <fieldset disabled={!manage} className="space-y-3 text-sm">
              <label className="flex items-start gap-3">
                <input type="checkbox" className="mt-0.5 accent-stone-900" checked={f.pickup_enabled} onChange={(e) => setF({ ...f, pickup_enabled: e.target.checked })} />
                <span><span className="block font-medium">{t("loc.pickup")}</span><span className="block text-stone-500">{t("loc.pickup_hint")}</span></span>
              </label>
              {f.pickup_enabled && (
                <div className="space-y-3 ps-7">
                  <div className="max-w-48"><Field label={t("loc.pickup_ready")}>
                    <Select value={f.pickup_ready_time} onChange={(e) => setF({ ...f, pickup_ready_time: e.target.value })}>
                      {readyTimes.map((r) => <option key={r} value={r}>{t(`loc.ready.${r}` as "loc.ready.1h")}</option>)}
                    </Select>
                  </Field></div>
                  <Field label={t("loc.pickup_instructions")} optional hint={t("loc.pickup_instructions_hint")}>
                    <Textarea rows={2} value={f.pickup_instructions} onChange={(e) => setF({ ...f, pickup_instructions: e.target.value })} />
                  </Field>
                </div>
              )}
            </fieldset>
          </Card>
        </div>

        <div className="space-y-5">
          {l && (
            <Card title={t("loc.id")}>
              <CopyID value={l.id} />
              <p className="mt-2 text-xs text-stone-500">{t("loc.id_hint")}</p>
            </Card>
          )}
          {l && (
            <Card title={<span className="flex items-center gap-2"><Package className="size-4" />{t("loc.inventory")}</span>}>
              <dl className="grid grid-cols-2 gap-3 text-sm">
                <div><dt className="text-xs text-stone-500">{t("loc.stocked_items")}</dt><dd className="text-lg font-semibold tabular">{num(l.stocked_items)}</dd></div>
                <div><dt className="text-xs text-stone-500">{t("inv.col.on_hand")}</dt><dd className="text-lg font-semibold tabular">{num(l.on_hand)}</dd></div>
              </dl>
              <Link to="/store/$handle/inventory" params={{ handle }} search={{ location: l.id }} className="mt-3 inline-block text-sm text-blue-600 hover:underline">{t("loc.view_inventory")}</Link>
            </Card>
          )}
          {l && manage && (
            <Card title={t("loc.status")}>
              <div className="space-y-3 text-sm">
                <p className="text-stone-600">{l.is_active ? t("loc.active_hint") : t("loc.inactive_hint")}</p>
                {l.is_active ? (
                  <Button onClick={async () => (await confirmDialog({ title: t("loc.deactivate_title", { name: l.name }), body: t("loc.deactivate_body"), confirmLabel: t("loc.deactivate"), tone: "critical" }))
                    && act.mutate({ path: "/deactivate" }, { onSuccess: () => { refresh(); toast(t("loc.deactivated")); } })}>{t("loc.deactivate")}</Button>
                ) : (
                  <div className="flex flex-wrap gap-2">
                    <Button onClick={() => act.mutate({ path: "/activate" }, { onSuccess: () => { refresh(); toast(t("loc.activated")); } })}>{t("loc.activate")}</Button>
                    <Button variant="critical" disabled={l.on_hand > 0} onClick={async () => (await confirmDialog({ title: t("loc.delete_confirm", { name: l.name }), body: t("loc.delete_body"), confirmLabel: t("common.delete"), tone: "critical" }))
                      && act.mutate({ path: "", method: "DELETE" }, { onSuccess: () => { refresh(); back(); } })}>{t("common.delete")}</Button>
                  </div>
                )}
                {!l.is_active && l.on_hand > 0 && <p className="text-xs text-stone-500">{t("loc.delete_has_stock")}</p>}
              </div>
            </Card>
          )}
        </div>
      </div>
    </Page>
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
