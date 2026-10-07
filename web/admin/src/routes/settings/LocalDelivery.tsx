import { lazy, Suspense, useEffect, useState } from "react";
import { Link, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Pencil, Plus, Trash2, X } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { localDeliveryBody, type Area, type DayAvailability, type LocalDelivery, type SlotDef } from "../../lib/shipping";
import { Badge, Banner, Button, Card, cx, ErrorState, Field, fieldError, Input, Page, SaveBar, Skeleton, Textarea, useToast } from "../../components/ui";
import type { MapMode } from "../../components/DeliveryMap";
import type { Key } from "../../locales/en";

const DeliveryMap = lazy(() => import("../../components/DeliveryMap"));

const dayKeys = ["ship.day.0", "ship.day.1", "ship.day.2", "ship.day.3", "ship.day.4", "ship.day.5", "ship.day.6"] as const;

// LocalDeliveryEditor is Shopify's "Local delivery" page for one location:
// on/off, the map pin, delivery areas (distance, drawn area or zone/postal
// codes) with price, minimum and free-over, and the delivery calendar.
export function LocalDeliveryEditor() {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const { locationId } = useParams({ strict: false }) as { locationId: string };
  const qc = useQueryClient();
  const toast = useToast();
  const q = useQuery({ queryKey: ["store", id, "shipping", "local-delivery", locationId], enabled: !!id,
    queryFn: () => api<LocalDelivery>(storePath(id!, `/shipping/local-delivery/${locationId}`)) });
  const [d, setD] = useState<LocalDelivery | null>(null);
  useEffect(() => { if (q.data) setD(q.data); }, [q.data]);
  const [active, setActive] = useState<number | null>(null);
  const [mode, setMode] = useState<MapMode>("view");
  const slots = useQuery({ queryKey: ["store", id, "shipping", "slots", locationId, q.data?.version], enabled: !!id && !!q.data?.enabled,
    queryFn: () => api<{ data: DayAvailability[] }>(storePath(id!, `/shipping/local-delivery/${locationId}/slots`)).then((r) => r.data) });

  const dirty = !!d && !!q.data && JSON.stringify(localDeliveryBody(d)) !== JSON.stringify(localDeliveryBody(q.data));
  const save = useMutation({
    mutationFn: () => api<LocalDelivery>(storePath(id!, `/shipping/local-delivery/${locationId}`), { method: "PUT", body: localDeliveryBody(d!) }),
    onSuccess: (nd) => {
      qc.setQueryData(["store", id, "shipping", "local-delivery", locationId], nd);
      qc.invalidateQueries({ queryKey: ["store", id, "shipping", "local-delivery"], exact: true });
      qc.invalidateQueries({ queryKey: ["store", id, "locations"] });
      setD(nd);
      setMode("view");
      toast(t("common.saved"));
    },
    onError: (e) => { if (!(e instanceof ApiError && e.errors.length)) toast(e.message, true); },
  });

  const backLink = <Link to="/store/$handle/settings/shipping" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200" aria-label={t("ship.title")}>←</Link>;
  if (q.isError) return <Page title={t("ship.local_delivery")} back={backLink}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!d) return <Page title="…" back={backLink} narrow><Card><Skeleton lines={6} /></Card></Page>;

  const err = save.error;
  const pin = d.location.latitude != null && d.location.longitude != null ? { lat: d.location.latitude, lng: d.location.longitude } : null;
  const setArea = (i: number, patch: Partial<Area>) => setD({ ...d, areas: d.areas.map((a, j) => (j === i ? { ...a, ...patch } : a)) });
  const addArea = (kind: Area["kind"]) => {
    const n = d.areas.length;
    setD({ ...d, areas: [...d.areas, { name: t(`ship.area.default_${kind}` as Key, { n: n + 1 }), kind, radius_km: kind === "radius" ? "5" : null, polygon: [],
      codes: [], price: "", min_order: "", free_over: null }] });
    setActive(n);
    setMode(kind === "polygon" ? "draw" : "view");
  };
  const sch = d.schedule;
  const setSch = (patch: Partial<typeof sch>) => setD({ ...d, schedule: { ...sch, ...patch } });
  const setSlot = (i: number, patch: Partial<SlotDef>) => setSch({ slots: sch.slots.map((s, j) => (j === i ? { ...s, ...patch } : s)) });
  const firstError = err instanceof ApiError && err.errors.length > 0 ? err.errors[0].message : undefined;

  return (
    <Page title={t("ship.local_delivery_for", { name: d.location.name })} back={backLink} narrow>
      <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => { setD(q.data!); setMode("view"); }} />
      {firstError && <Banner tone="critical">{firstError}</Banner>}
      {!d.location.is_active && <Banner tone="warning">{t("ship.location_inactive")}</Banner>}

      <Card>
        <label className="flex items-start gap-3 text-sm">
          <input type="checkbox" className="mt-0.5" checked={d.enabled} onChange={(e) => setD({ ...d, enabled: e.target.checked })} />
          <span><span className="font-medium">{t("ship.delivery_enable")}</span><span className="block text-stone-600">{t("ship.delivery_enable_hint")}</span></span>
        </label>
      </Card>

      <Card title={t("ship.delivery_area")} actions={
        <Button variant={mode === "pin" ? "primary" : "secondary"} onClick={() => setMode(mode === "pin" ? "view" : "pin")}>{mode === "pin" ? t("product.done") : pin ? t("ship.move_pin") : t("ship.set_pin")}</Button>
      }>
        <p className="-mt-2 mb-3 text-sm text-stone-600">{(d.location.address ?? []).slice(0, 3).join(", ")}</p>
        {!pin && <Banner tone="info">{t("ship.pin_hint")}</Banner>}
        {mode === "pin" && <p className="mb-2 text-xs text-blue-700">{t("ship.pin_mode")}</p>}
        {mode === "draw" && active !== null && <p className="mb-2 text-xs text-blue-700">{t("ship.draw_mode", { name: d.areas[active]?.name ?? "" })}</p>}
        <Suspense fallback={<div className="h-80 rounded-lg bg-stone-100" />}>
          <DeliveryMap pin={pin} areas={d.areas} active={active} mode={mode}
            onPin={(lat, lng) => setD({ ...d, location: { ...d.location, latitude: lat, longitude: lng } })}
            onPoint={(lng, lat) => active !== null && setArea(active, { polygon: [...d.areas[active].polygon, [lng, lat]] })} />
        </Suspense>
        {fieldError(err, "location.latitude") && <p className="mt-1 text-sm text-red-700">{fieldError(err, "location.latitude")}</p>}

        <div className="mt-4 space-y-3">
          {d.areas.length === 0 && <p className="text-sm text-stone-500">{t("ship.no_areas")}</p>}
          {d.areas.map((a, i) => (
            <div key={a.id ?? i} className={cx("rounded-lg border bg-white p-3", active === i ? "border-blue-500 ring-1 ring-blue-500" : "border-stone-200")}
              onFocus={() => setActive(i)} onClick={() => setActive(i)}>
              <div className="flex items-center gap-2">
                <Input className="flex-1 font-medium" value={a.name} aria-label={t("ship.area.name")} onChange={(e) => setArea(i, { name: e.target.value })} />
                <Badge>{t(`ship.area.${a.kind}` as Key)}</Badge>
                <button type="button" aria-label={t("common.remove")} className="rounded p-1 text-stone-500 hover:bg-stone-100 hover:text-red-700"
                  onClick={(e) => { e.stopPropagation(); setD({ ...d, areas: d.areas.filter((_, j) => j !== i) }); setActive(null); setMode("view"); }}><Trash2 className="size-4" /></button>
              </div>
              <div className="mt-3 grid gap-3 sm:grid-cols-4">
                {a.kind === "radius" && (
                  <Field label={t("ship.area.radius")} error={fieldError(err, `areas[${i}].radius_km`)}>
                    <Input inputMode="decimal" dir="ltr" value={a.radius_km ?? ""} onChange={(e) => setArea(i, { radius_km: e.target.value })} />
                  </Field>
                )}
                <Field label={`${t("ship.area.price")} (${d.currency})`} error={fieldError(err, `areas[${i}].price`)}>
                  <Input inputMode="decimal" dir="ltr" placeholder="0.00" value={a.price} onChange={(e) => setArea(i, { price: e.target.value })} />
                </Field>
                <Field label={`${t("ship.area.min_order")} (${d.currency})`} error={fieldError(err, `areas[${i}].min_order`)}>
                  <Input inputMode="decimal" dir="ltr" placeholder="0.00" value={a.min_order} onChange={(e) => setArea(i, { min_order: e.target.value })} />
                </Field>
                <Field label={`${t("ship.area.free_over")} (${d.currency})`} optional error={fieldError(err, `areas[${i}].free_over`)}>
                  <Input inputMode="decimal" dir="ltr" value={a.free_over ?? ""} onChange={(e) => setArea(i, { free_over: e.target.value || null })} />
                </Field>
              </div>
              {a.kind === "codes" && (
                <Field label={t("ship.area.codes")} hint={t("ship.area.codes_hint")} error={fieldError(err, `areas[${i}].codes`)}>
                  <Textarea rows={2} dir="ltr" value={a.codes.join(", ")} onChange={(e) => setArea(i, { codes: e.target.value.split(/[,\s]+/).filter(Boolean) })} />
                </Field>
              )}
              {a.kind === "polygon" && (
                <div className="mt-2 flex flex-wrap items-center gap-2 text-sm">
                  <span className="text-stone-600">{t("ship.area.points", { n: a.polygon.length })}</span>
                  <Button variant={mode === "draw" && active === i ? "primary" : "secondary"} onClick={(e) => { e.stopPropagation(); setActive(i); setMode(mode === "draw" && active === i ? "view" : "draw"); }}>
                    <Pencil className="size-4" />{mode === "draw" && active === i ? t("product.done") : t("ship.area.draw")}
                  </Button>
                  {a.polygon.length > 0 && <Button variant="plain" onClick={() => setArea(i, { polygon: a.polygon.slice(0, -1) })}>{t("ship.area.undo")}</Button>}
                  {a.polygon.length > 0 && <Button variant="plain" onClick={() => setArea(i, { polygon: [] })}>{t("ship.area.clear")}</Button>}
                  {fieldError(err, `areas[${i}].polygon`) && <span className="text-red-700">{fieldError(err, `areas[${i}].polygon`)}</span>}
                </div>
              )}
            </div>
          ))}
          <div className="flex flex-wrap gap-2">
            <Button onClick={() => addArea("radius")}><Plus className="size-4" />{t("ship.area.add_radius")}</Button>
            <Button onClick={() => addArea("polygon")}><Plus className="size-4" />{t("ship.area.add_polygon")}</Button>
            <Button onClick={() => addArea("codes")}><Plus className="size-4" />{t("ship.area.add_codes")}</Button>
          </div>
          <p className="text-xs text-stone-500">{t("ship.area.order_hint")}</p>
        </div>
      </Card>

      <Card title={t("ship.delivery_info")}>
        <Field label={t("ship.checkout_instructions")} hint={t("ship.checkout_instructions_hint")} error={fieldError(err, "instructions")}>
          <Textarea rows={3} value={d.instructions} onChange={(e) => setD({ ...d, instructions: e.target.value })} />
        </Field>
      </Card>

      <Card title={t("ship.schedule")}>
        <p className="-mt-2 mb-3 text-sm text-stone-600">{t("ship.schedule_hint")}</p>
        <div className="space-y-2">
          {sch.slots.map((s, i) => (
            <div key={i} className="rounded-lg border border-stone-200 bg-white p-3">
              <div className="flex flex-wrap items-end gap-3">
                <Field label={t("ship.slot.start")}><Input type="time" dir="ltr" value={s.start} onChange={(e) => setSlot(i, { start: e.target.value })} /></Field>
                <Field label={t("ship.slot.end")}><Input type="time" dir="ltr" value={s.end} onChange={(e) => setSlot(i, { end: e.target.value })} /></Field>
                <Field label={t("ship.slot.capacity")} hint={t("ship.slot.capacity_hint")}><Input type="number" min={1} dir="ltr" className="w-28" value={s.capacity} onChange={(e) => setSlot(i, { capacity: Math.max(1, Math.trunc(Number(e.target.value) || 1)) })} /></Field>
                <button type="button" aria-label={t("common.remove")} className="mb-2 ms-auto rounded p-1 text-stone-500 hover:bg-stone-100 hover:text-red-700"
                  onClick={() => setSch({ slots: sch.slots.filter((_, j) => j !== i) })}><X className="size-4" /></button>
              </div>
              <div className="mt-2 flex flex-wrap gap-1">
                {dayKeys.map((k, day) => (
                  <button key={k} type="button" aria-pressed={s.days.includes(day)}
                    className={cx("rounded-full border px-2.5 py-1 text-xs", s.days.includes(day) ? "border-stone-900 bg-stone-900 text-white" : "border-stone-300 bg-white text-stone-700 hover:bg-stone-50")}
                    onClick={() => setSlot(i, { days: s.days.includes(day) ? s.days.filter((x) => x !== day) : [...s.days, day].sort() })}>{t(k)}</button>
                ))}
              </div>
              {fieldError(err, `schedule.slots[${i}]`) && <p className="mt-1 text-sm text-red-700">{fieldError(err, `schedule.slots[${i}]`)}</p>}
            </div>
          ))}
          <Button onClick={() => setSch({ slots: [...sch.slots, { days: [0, 1, 2, 3, 4], start: "10:00", end: "14:00", capacity: 10 }] })}><Plus className="size-4" />{t("ship.slot.add")}</Button>
          {sch.slots.length === 0 && <p className="text-xs text-stone-500">{t("ship.slot.none")}</p>}
        </div>
        {sch.slots.length > 0 && (
          <div className="mt-4 grid gap-3 sm:grid-cols-3">
            <Field label={t("ship.cutoff")} optional hint={t("ship.cutoff_hint")} error={fieldError(err, "schedule.same_day_cutoff")}>
              <Input type="time" dir="ltr" value={sch.same_day_cutoff} onChange={(e) => setSch({ same_day_cutoff: e.target.value })} />
            </Field>
            <Field label={t("ship.lead_days")} hint={t("ship.lead_days_hint")} error={fieldError(err, "schedule.lead_days")}>
              <Input type="number" min={0} max={30} dir="ltr" value={sch.lead_days} onChange={(e) => setSch({ lead_days: Math.max(0, Math.trunc(Number(e.target.value) || 0)) })} />
            </Field>
            <Field label={t("ship.days_ahead")} hint={t("ship.days_ahead_hint")} error={fieldError(err, "schedule.days_ahead")}>
              <Input type="number" min={1} max={60} dir="ltr" value={sch.days_ahead} onChange={(e) => setSch({ days_ahead: Math.max(1, Math.trunc(Number(e.target.value) || 1)) })} />
            </Field>
          </div>
        )}
        {sch.slots.length > 0 && <BlackoutDates value={sch.blackout_dates} onChange={(blackout_dates) => setSch({ blackout_dates })} />}
        {slots.data && slots.data.length > 0 && !dirty && (
          <div className="mt-4 space-y-1">
            <div className="text-sm font-medium">{t("ship.upcoming")}</div>
            <div className="flex flex-wrap gap-2">
              {slots.data.slice(0, 7).map((day) => (
                <div key={day.date} className="rounded-lg border border-stone-200 bg-white px-2.5 py-1.5 text-xs">
                  <div className="font-medium" dir="ltr">{day.date}</div>
                  {day.slots.map((s) => (
                    <div key={s.key} className={cx(!s.available && "text-stone-400 line-through")} dir="ltr">{s.start}–{s.end} · {s.remaining}/{s.capacity}</div>
                  ))}
                </div>
              ))}
            </div>
          </div>
        )}
      </Card>
    </Page>
  );
}

function BlackoutDates({ value, onChange }: { value: string[]; onChange: (v: string[]) => void }) {
  const { t } = useI18n();
  const [day, setDay] = useState("");
  return (
    <div className="mt-4 space-y-2">
      <Field label={t("ship.blackout")} hint={t("ship.blackout_hint")}>
        <div className="flex gap-2">
          <Input type="date" dir="ltr" value={day} onChange={(e) => setDay(e.target.value)} />
          <Button disabled={!day || value.includes(day)} onClick={() => { onChange([...value, day].sort()); setDay(""); }}>{t("common.add")}</Button>
        </div>
      </Field>
      {value.length > 0 && (
        <div className="flex flex-wrap gap-1">
          {value.map((d) => (
            <span key={d} className="inline-flex items-center gap-1 rounded-full bg-stone-100 px-2 py-0.5 text-xs" dir="ltr">
              {d}<button type="button" aria-label={t("common.remove")} onClick={() => onChange(value.filter((x) => x !== d))}>×</button>
            </span>
          ))}
        </div>
      )}
    </div>
  );
}
