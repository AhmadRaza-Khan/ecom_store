import { useState } from "react";
import { Link, useNavigate } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Box, MapPin, Package as PackageIcon, Store, Truck } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Package, Pickup, ProfileSummary } from "../../lib/shipping";
import { readyTimes } from "../../lib/shipping";
import { Badge, Banner, Button, Card, confirmDialog, ErrorState, Field, fieldError, Input, Modal, Page, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { BackToSettings } from "./Settings";
import { TestRatesModal } from "./ShippingTest";
import { CouriersCard } from "./Couriers";
import type { Key } from "../../locales/en";

export function ShippingSettings() {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const navigate = useNavigate();
  const [modal, setModal] = useState<null | "profile" | "test" | { pickup: Pickup } | { pkg: Package | null }>(null);
  const profiles = useQuery({ queryKey: ["store", id, "shipping", "profiles"], enabled: !!id,
    queryFn: () => api<{ data: ProfileSummary[] }>(storePath(id!, "/shipping/profiles")).then((r) => r.data) });
  const delivery = useQuery({ queryKey: ["store", id, "shipping", "local-delivery"], enabled: !!id,
    queryFn: () => api<{ data: { location: { id: string; name: string; address: string[]; is_active: boolean }; enabled: boolean; areas_count: number }[] }>(storePath(id!, "/shipping/local-delivery")).then((r) => r.data) });
  const pickup = useQuery({ queryKey: ["store", id, "shipping", "pickup"], enabled: !!id,
    queryFn: () => api<{ data: Pickup[] }>(storePath(id!, "/shipping/pickup")).then((r) => r.data) });
  const packages = useQuery({ queryKey: ["store", id, "shipping", "packages"], enabled: !!id,
    queryFn: () => api<{ data: Package[] }>(storePath(id!, "/shipping/packages")).then((r) => r.data) });

  if (profiles.isError) return <Page title={t("ship.title")} back={<BackToSettings />}><ErrorState error={profiles.error} retry={() => profiles.refetch()} /></Page>;
  const general = profiles.data?.find((p) => p.is_default);
  const custom = profiles.data?.filter((p) => !p.is_default) ?? [];
  const noRates = profiles.data && profiles.data.every((p) => p.rates_count === 0)
    && !delivery.data?.some((d) => d.enabled) && !pickup.data?.some((p) => p.enabled);

  const profileRow = (p: ProfileSummary) => (
    <Link key={p.id} to="/store/$handle/settings/shipping/profiles/$profileId" params={{ handle, profileId: p.id }}
      className="flex items-start gap-3 rounded-lg p-3 hover:bg-stone-50">
      <div className="min-w-0 flex-1">
        <div className="font-medium">{p.is_default ? t("ship.general") : p.name}</div>
        <div className="text-sm text-stone-600">
          {p.is_default ? t("ship.general_products", { n: p.products_count }) : t("ship.products_count", { n: p.products_count })}
        </div>
        <div className="mt-1 text-xs text-stone-500">
          {p.zones.length === 0 ? t("ship.no_zones") : t("ship.zones_summary", { zones: p.zones.join(" · "), n: p.rates_count })}
        </div>
      </div>
      {p.rates_count === 0 && <Badge tone="warning">{t("ship.no_rates")}</Badge>}
    </Link>
  );

  return (
    <Page title={t("ship.title")} back={<BackToSettings />} narrow actions={<Button onClick={() => setModal("test")}>{t("ship.test")}</Button>}>
      {noRates && <Banner tone="warning">{t("ship.nothing_set")}</Banner>}

      <Card title={t("ship.shipping")} actions={<Button variant="plain" onClick={() => setModal("profile")}>{t("ship.create_profile")}</Button>}>
        <p className="-mt-2 mb-3 text-sm text-stone-600">{t("ship.shipping_hint")}</p>
        {profiles.isPending ? <Skeleton /> : (
          <div className="space-y-4">
            {general && <div className="-mx-3">{profileRow(general)}</div>}
            {custom.length > 0 && (
              <div>
                <div className="mb-1 text-xs font-medium uppercase tracking-wide text-stone-500">{t("ship.custom_rates")}</div>
                <div className="-mx-3 divide-y divide-stone-100">{custom.map(profileRow)}</div>
              </div>
            )}
          </div>
        )}
      </Card>

      <Card title={<span className="flex items-center gap-2"><Truck className="size-4" />{t("ship.local_delivery")}</span>}>
        <p className="-mt-2 mb-3 text-sm text-stone-600">{t("ship.local_delivery_hint")}</p>
        {delivery.isPending ? <Skeleton /> : (
          <ul className="-mx-5 divide-y divide-stone-100 border-t border-stone-100">
            {delivery.data?.map((d) => (
              <li key={d.location.id}>
                <button type="button" className="flex w-full items-center gap-3 px-5 py-3 text-start hover:bg-stone-50"
                  onClick={() => navigate({ to: "/store/$handle/settings/shipping/local-delivery/$locationId", params: { handle, locationId: d.location.id } })}>
                  <MapPin className="size-4 shrink-0 text-stone-500" />
                  <div className="min-w-0 flex-1">
                    <div className="text-sm font-medium">{d.location.name}</div>
                    <div className="truncate text-xs text-stone-500">{(d.location.address ?? []).slice(0, 3).join(", ")}</div>
                  </div>
                  <Badge tone={d.enabled ? "success" : "neutral"}>{d.enabled ? t("ship.offers_delivery") : t("ship.no_delivery")}</Badge>
                </button>
              </li>
            ))}
          </ul>
        )}
      </Card>

      <Card title={<span className="flex items-center gap-2"><Store className="size-4" />{t("ship.pickup")}</span>}>
        <p className="-mt-2 mb-3 text-sm text-stone-600">{t("ship.pickup_hint")}</p>
        {pickup.isPending ? <Skeleton /> : (
          <ul className="-mx-5 divide-y divide-stone-100 border-t border-stone-100">
            {pickup.data?.map((p) => (
              <li key={p.location.id}>
                <button type="button" className="flex w-full items-center gap-3 px-5 py-3 text-start hover:bg-stone-50" onClick={() => setModal({ pickup: p })}>
                  <MapPin className="size-4 shrink-0 text-stone-500" />
                  <div className="min-w-0 flex-1">
                    <div className="text-sm font-medium">{p.location.name}</div>
                    <div className="truncate text-xs text-stone-500">{p.enabled ? t(`ship.ready.${p.ready_time}` as Key) : (p.location.address ?? []).slice(0, 3).join(", ")}</div>
                  </div>
                  <Badge tone={p.enabled ? "success" : "neutral"}>{p.enabled ? t("ship.offers_pickup") : t("ship.no_pickup")}</Badge>
                </button>
              </li>
            ))}
          </ul>
        )}
      </Card>

      <Card title={<span className="flex items-center gap-2"><PackageIcon className="size-4" />{t("ship.packages")}</span>}
        actions={<Button variant="plain" onClick={() => setModal({ pkg: null })}>{t("ship.add_package")}</Button>}>
        <p className="-mt-2 mb-3 text-sm text-stone-600">{t("ship.packages_hint")}</p>
        {packages.isPending ? <Skeleton /> : packages.data?.length === 0 ? <p className="text-sm text-stone-500">{t("ship.no_packages")}</p> : (
          <ul className="-mx-5 divide-y divide-stone-100 border-t border-stone-100">
            {packages.data?.map((p) => (
              <li key={p.id}>
                <button type="button" className="flex w-full items-center gap-3 px-5 py-3 text-start hover:bg-stone-50" onClick={() => setModal({ pkg: p })}>
                  <Box className="size-4 shrink-0 text-stone-500" />
                  <div className="min-w-0 flex-1">
                    <div className="text-sm font-medium">{p.name}</div>
                    <div className="text-xs text-stone-500" dir="ltr">{p.length} × {p.width}{p.type === "box" ? ` × ${p.height}` : ""} {p.unit}{Number(p.weight) > 0 ? `, ${p.weight} kg` : ""}</div>
                  </div>
                  {p.is_default && <Badge tone="info">{t("ship.default")}</Badge>}
                </button>
              </li>
            ))}
          </ul>
        )}
      </Card>

      <CouriersCard />

      {modal === "profile" && <CreateProfileModal onClose={() => setModal(null)} />}
      {modal === "test" && <TestRatesModal onClose={() => setModal(null)} />}
      {modal && typeof modal === "object" && "pickup" in modal && <PickupModal p={modal.pickup} onClose={() => setModal(null)} />}
      {modal && typeof modal === "object" && "pkg" in modal && <PackageModal pkg={modal.pkg} onClose={() => setModal(null)} />}
    </Page>
  );
}

function CreateProfileModal({ onClose }: { onClose: () => void }) {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const navigate = useNavigate();
  const qc = useQueryClient();
  const [name, setName] = useState("");
  const create = useMutation({
    mutationFn: () => api<{ id: string }>(storePath(id!, "/shipping/profiles"), { body: { name } }),
    onSuccess: (p) => {
      qc.invalidateQueries({ queryKey: ["store", id, "shipping", "profiles"] });
      navigate({ to: "/store/$handle/settings/shipping/profiles/$profileId", params: { handle, profileId: p.id } });
    },
  });
  return (
    <Modal open size="sm" title={t("ship.create_profile")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={!name.trim()} loading={create.isPending} onClick={() => create.mutate()}>{t("ship.create")}</Button></>}>
      <p className="text-sm text-stone-600">{t("ship.create_profile_hint")}</p>
      <Field label={t("ship.profile_name")} hint={t("ship.profile_name_hint")} error={fieldError(create.error, "name")}>
        <Input autoFocus value={name} placeholder={t("ship.profile_name_placeholder")} onChange={(e) => setName(e.target.value)} />
      </Field>
    </Modal>
  );
}

function PickupModal({ p, onClose }: { p: Pickup; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [f, setF] = useState({ enabled: p.enabled, ready_time: p.ready_time || "1h", instructions: p.instructions });
  const save = useMutation({
    mutationFn: () => api(storePath(id!, `/shipping/pickup/${p.location.id}`), { method: "PUT", body: f }),
    onSuccess: () => { toast(t("common.saved")); qc.invalidateQueries({ queryKey: ["store", id, "shipping"] }); qc.invalidateQueries({ queryKey: ["store", id, "locations"] }); onClose(); },
  });
  return (
    <Modal open variant="sheet" title={p.location.name} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></>}>
      {save.error && !(save.error instanceof ApiError && save.error.errors.length) && <Banner tone="critical">{save.error.message}</Banner>}
      {!p.location.is_active && <Banner tone="warning">{t("ship.location_inactive")}</Banner>}
      <label className="flex items-start gap-3 text-sm">
        <input type="checkbox" className="mt-0.5" checked={f.enabled} onChange={(e) => setF({ ...f, enabled: e.target.checked })} />
        <span><span className="font-medium">{t("ship.pickup_enable")}</span><span className="block text-stone-600">{t("ship.pickup_enable_hint")}</span></span>
      </label>
      {f.enabled && (
        <>
          <Field label={t("ship.ready_time")} hint={t("ship.ready_time_hint")}>
            <Select value={f.ready_time} onChange={(e) => setF({ ...f, ready_time: e.target.value })}>
              {readyTimes.map((r) => <option key={r} value={r}>{t(`ship.ready.${r}` as Key)}</option>)}
            </Select>
          </Field>
          <Field label={t("ship.pickup_instructions")} hint={t("ship.pickup_instructions_hint")} error={fieldError(save.error, "instructions")}>
            <Textarea rows={3} value={f.instructions} onChange={(e) => setF({ ...f, instructions: e.target.value })} />
          </Field>
        </>
      )}
    </Modal>
  );
}

function PackageModal({ pkg, onClose }: { pkg: Package | null; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const [f, setF] = useState({ name: pkg?.name ?? "", type: pkg?.type ?? "box", length: String(pkg?.length ?? ""), width: String(pkg?.width ?? ""),
    height: String(pkg?.height ?? ""), unit: pkg?.unit ?? "cm", weight: pkg?.weight ?? "", is_default: pkg?.is_default ?? false });
  const refresh = () => { qc.invalidateQueries({ queryKey: ["store", id, "shipping", "packages"] }); onClose(); };
  const save = useMutation({
    mutationFn: () => {
      const body = { ...f, length: Number(f.length), width: Number(f.width), height: f.type === "box" ? Number(f.height) : 0 };
      return pkg ? api(storePath(id!, `/shipping/packages/${pkg.id}`), { method: "PUT", body }) : api(storePath(id!, "/shipping/packages"), { body });
    },
    onSuccess: refresh,
  });
  const del = useMutation({ mutationFn: () => api(storePath(id!, `/shipping/packages/${pkg!.id}`), { method: "DELETE" }), onSuccess: refresh });
  const err = save.error;
  return (
    <Modal open variant="sheet" title={pkg ? t("ship.edit_package") : t("ship.add_package")} onClose={onClose}
      footer={<>
        {pkg && <Button variant="critical" className="me-auto" loading={del.isPending} onClick={async () => {
          if (await confirmDialog({ title: t("ship.delete_package", { name: pkg.name }), confirmLabel: t("common.delete"), tone: "critical" })) del.mutate();
        }}>{t("common.delete")}</Button>}
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>
      </>}>
      <div className="grid grid-cols-3 gap-2">
        {(["box", "envelope", "soft_package"] as const).map((k) => (
          <button key={k} type="button" aria-pressed={f.type === k} onClick={() => setF({ ...f, type: k })}
            className={`rounded-lg border p-3 text-sm ${f.type === k ? "border-stone-900 ring-2 ring-brand" : "border-stone-300 hover:bg-stone-50"}`}>
            {t(`ship.pkg.${k}` as Key)}
          </button>
        ))}
      </div>
      <div className="grid gap-3 sm:grid-cols-4">
        <Field label={t("ship.pkg.length")} error={fieldError(err, "length")}><Input inputMode="decimal" dir="ltr" value={f.length} onChange={(e) => setF({ ...f, length: e.target.value })} /></Field>
        <Field label={t("ship.pkg.width")}><Input inputMode="decimal" dir="ltr" value={f.width} onChange={(e) => setF({ ...f, width: e.target.value })} /></Field>
        {f.type === "box" && <Field label={t("ship.pkg.height")} error={fieldError(err, "height")}><Input inputMode="decimal" dir="ltr" value={f.height} onChange={(e) => setF({ ...f, height: e.target.value })} /></Field>}
        <Field label={t("ship.pkg.unit")}><Select value={f.unit} onChange={(e) => setF({ ...f, unit: e.target.value as "cm" })}><option value="cm">cm</option><option value="in">in</option></Select></Field>
      </div>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("ship.pkg.weight")} optional hint={t("ship.pkg.weight_hint")} error={fieldError(err, "weight")}>
          <Input inputMode="decimal" dir="ltr" value={f.weight} onChange={(e) => setF({ ...f, weight: e.target.value })} />
        </Field>
        <Field label={t("ship.pkg.name")} error={fieldError(err, "name")}><Input value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} /></Field>
      </div>
      <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={f.is_default} onChange={(e) => setF({ ...f, is_default: e.target.checked })} />{t("ship.pkg.default")}</label>
    </Modal>
  );
}
