import { useEffect, useMemo, useState, type ReactNode } from "react";
import { Link, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Copy, Download, EllipsisVertical, Shuffle, Trash2 } from "lucide-react";
import { api, download, isAuthPrompt, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { isoToZoned, newDiscount, zonedToISO, type Discount, type DiscountType, type Items, type Ref } from "../../lib/discounts";
import { countries as countryList, countryName } from "../../lib/customers";
import {
  Badge, Banner, Button, Card, confirmDialog, cx, ErrorState, Field, fieldError, Input, Modal, Page, SaveBar, Select, Skeleton, useToast,
} from "../../components/ui";
import { MenuButton } from "../../components/FilterPill";
import { ResourcePicker, type PickKind } from "./Pickers";
import { statusTone } from "./DiscountList";
import { summarize } from "./summary";
import type { Key } from "../../locales/en";

const randomCode = () => Array.from(crypto.getRandomValues(new Uint8Array(10)), (b) => "ABCDEFGHJKMNPQRSTUVWXYZ23456789"[b % 31]).join("");

function Radio({ checked, onChange, label, children, disabled }: { checked: boolean; onChange: () => void; label: ReactNode; children?: ReactNode; disabled?: boolean }) {
  return (
    <div>
      <label className="flex cursor-pointer items-center gap-2 text-sm"><input type="radio" className="accent-stone-900" disabled={disabled} checked={checked} onChange={onChange} />{label}</label>
      {checked && children && <div className="mt-2 ps-6">{children}</div>}
    </div>
  );
}

function Check({ checked, onChange, label, children, disabled }: { checked: boolean; onChange: (v: boolean) => void; label: ReactNode; children?: ReactNode; disabled?: boolean }) {
  return (
    <div>
      <label className="flex cursor-pointer items-center gap-2 text-sm"><input type="checkbox" className="accent-stone-900" disabled={disabled} checked={checked} onChange={(e) => onChange(e.target.checked)} />{label}</label>
      {checked && children && <div className="mt-2 ps-6">{children}</div>}
    </div>
  );
}

function Suffixed({ value, onChange, suffix, prefix, disabled, error }: { value: string; onChange: (v: string) => void; suffix?: string; prefix?: string; disabled?: boolean; error?: string }) {
  return (
    <div className="max-w-56">
      <div className={cx("field flex items-center gap-1 p-0 pe-3", error && "border-red-600")} dir="ltr">
        {prefix && <span className="ps-3 text-sm text-stone-500">{prefix}</span>}
        <input className="min-w-0 flex-1 bg-transparent px-3 py-1.5 text-sm outline-none" inputMode="decimal" disabled={disabled} value={value} onChange={(e) => onChange(e.target.value)} />
        {suffix && <span className="text-sm text-stone-500">{suffix}</span>}
      </div>
      {error && <p className="mt-1 text-xs text-red-700">{error}</p>}
    </div>
  );
}

// ItemsPicker: "Specific collections / Specific products" + Browse.
function ItemsPicker({ value, onChange, disabled, allowAll }: { value: Items; onChange: (v: Items) => void; disabled?: boolean; allowAll?: boolean }) {
  const { t } = useI18n();
  const mode = value.all ? "all" : value.collection_ids.length > 0 || (value.product_ids.length === 0 && value.collections) ? "collection" : "product";
  const [kind, setKind] = useState<"all" | "collection" | "product">(mode);
  const refs = (k: PickKind): Ref[] => k === "collection"
    ? value.collection_ids.map((id) => value.collections?.find((c) => c.id === id) ?? { id, title: "" })
    : value.product_ids.map((id) => value.products?.find((p) => p.id === id) ?? { id, title: "" });
  return (
    <div className="space-y-2">
      <Select className="w-auto" disabled={disabled} value={kind} onChange={(e) => {
        const k = e.target.value as typeof kind;
        setKind(k);
        onChange({ ...value, all: k === "all", product_ids: [], variant_ids: [], collection_ids: [], products: [], collections: [] });
      }}>
        {allowAll && <option value="all">{t("disc.items.all")}</option>}
        <option value="collection">{t("disc.items.collections")}</option>
        <option value="product">{t("disc.items.products")}</option>
      </Select>
      {kind !== "all" && <ResourcePicker kind={kind} disabled={disabled} value={refs(kind)} onChange={(v) => onChange(kind === "collection"
        ? { ...value, all: false, collection_ids: v.map((r) => r.id), collections: v, product_ids: [], products: [] }
        : { ...value, all: false, product_ids: v.map((r) => r.id), products: v, collection_ids: [], collections: [] })} />}
    </div>
  );
}

export function DiscountEditor() {
  const { t, money, date, num, locale } = useI18n();
  const { id, handle, can, summary } = useStore();
  const { discountId } = useParams({ strict: false }) as { discountId: string };
  const search = useSearch({ strict: false }) as { type?: DiscountType };
  const isNew = discountId === "new";
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const edit = can("discounts.manage");
  const currency = summary.data?.currency ?? "QAR";
  const tz = summary.data?.timezone || "UTC";
  const q = useQuery({
    queryKey: ["store", id, "discounts", discountId], enabled: !!id && !isNew,
    queryFn: () => api<Discount>(storePath(id!, `/discounts/${discountId}`)),
  });
  const base = useMemo(() => q.data ?? newDiscount(search.type ?? "order", currency), [q.data, search.type, currency]);
  const [f, setF] = useState<Discount>(base);
  useEffect(() => setF(base), [base]);
  const [codesOpen, setCodesOpen] = useState(false);
  const dirty = JSON.stringify(f) !== JSON.stringify(base) && (!isNew || !!(f.code || f.title || f.value));
  const set = <K extends keyof Discount>(k: K, v: Discount[K]) => setF({ ...f, [k]: v });
  const refresh = () => qc.invalidateQueries({ queryKey: ["store", id, "discounts"] });

  const save = useMutation({
    mutationFn: () => {
      const body: Record<string, unknown> = { ...f };
      for (const k of ["id", "status", "usage_count", "codes_count", "currency", "created_at", "updated_at"]) delete body[k];
      if (f.type !== "bxgy") delete body.bxgy;
      return isNew ? api<Discount>(storePath(id!, "/discounts"), { body }) : api<Discount>(storePath(id!, `/discounts/${discountId}`), { method: "PUT", body });
    },
    onSuccess: (d) => {
      refresh();
      toast(t("common.saved"));
      if (isNew) navigate({ to: "/store/$handle/discounts/$discountId", params: { handle, discountId: d.id }, replace: true, ignoreBlocker: true });
      else qc.setQueryData(["store", id, "discounts", discountId], d);
    },
  });
  const action = useMutation({
    mutationFn: ({ path, method = "POST" }: { path: string; method?: string }) => api<Discount>(storePath(id!, `/discounts/${discountId}${path}`), { method }),
    onError: (e) => !isAuthPrompt(e) && toast(e.message, true),
  });
  const err = save.error;
  if (!isNew && q.isPending) return <Page title="…"><Card><Skeleton lines={6} /></Card></Page>;
  if (!isNew && q.isError) return <Page title={t("disc.title")}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;

  const start = isoToZoned(f.starts_at, tz);
  const end = f.ends_at ? isoToZoned(f.ends_at, tz) : null;
  const backLink = <Link to="/store/$handle/discounts" params={{ handle }} className="text-sm text-stone-500 hover:text-stone-900">← {t("disc.title")}</Link>;
  const title = isNew ? t(`disc.type.${f.type}` as Key) : (
    <span className="flex flex-wrap items-center gap-2">{f.method === "code" ? f.code || f.title : f.title}<Badge tone={statusTone(f.status)}>{t(`disc.status.${f.status}` as Key)}</Badge></span>
  );
  const menu = !isNew && edit && (
    <MenuButton label={<><EllipsisVertical className="size-4" /><span className="hidden sm:inline">{t("cust.more")}</span></>}>
      {(close) => (
        <div className="w-52">
          {[
            { label: t("disc.duplicate"), run: () => action.mutate({ path: "/duplicate" }, { onSuccess: (d) => { refresh(); navigate({ to: "/store/$handle/discounts/$discountId", params: { handle, discountId: d.id } }); } }) },
            f.status === "expired"
              ? { label: t("disc.activate"), run: () => action.mutate({ path: "/activate" }, { onSuccess: (d) => { refresh(); qc.setQueryData(["store", id, "discounts", discountId], d); toast(t("disc.activated")); } }) }
              : { label: t("disc.deactivate"), run: () => action.mutate({ path: "/deactivate" }, { onSuccess: (d) => { refresh(); qc.setQueryData(["store", id, "discounts", discountId], d); toast(t("disc.deactivated")); } }) },
          ].map((it) => <button key={it.label} type="button" className="block w-full rounded-md px-2 py-1.5 text-start text-sm hover:bg-stone-100" onClick={() => { close(); it.run(); }}>{it.label}</button>)}
        </div>
      )}
    </MenuButton>
  );
  const disabled = !edit;
  const classLabel = (k: "product" | "order" | "shipping") => t(`disc.combine.${k}` as Key);
  const combinable = (["product", "order", "shipping"] as const);

  return (
    <Page title={title} back={backLink} actions={menu}>
      {edit && <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => (isNew ? navigate({ to: "/store/$handle/discounts", params: { handle }, ignoreBlocker: true }) : setF(base))} />}
      {err && !(err as { errors?: unknown[] }).errors?.length && <Banner tone="critical">{err.message}</Banner>}
      <div className="grid gap-5 lg:grid-cols-3">
        <div className="space-y-5 lg:col-span-2">
          {/* Method + code / title */}
          <Card title={t(`disc.type.${f.type}` as Key)}>
            <div className="space-y-4">
              {isNew && (
                <div>
                  <div className="mb-1.5 text-sm font-medium">{t("disc.method")}</div>
                  <div className="inline-flex rounded-lg border border-stone-200 p-0.5">
                    {(["code", "automatic"] as const).map((m) => (
                      <button key={m} type="button" onClick={() => set("method", m)}
                        className={cx("rounded-md px-3 py-1.5 text-sm", f.method === m ? "bg-stone-900 text-white" : "text-stone-600 hover:text-stone-900")}>{t(`disc.method_long.${m}` as Key)}</button>
                    ))}
                  </div>
                </div>
              )}
              {f.method === "code" ? (
                f.codes_count > 1 ? (
                  <div className="flex items-center justify-between rounded-lg border border-stone-200 px-3 py-2.5 text-sm">
                    <span>{t("disc.n_codes", { n: num(f.codes_count) })}</span><Button onClick={() => setCodesOpen(true)}>{t("disc.manage_codes")}</Button>
                  </div>
                ) : (
                  <Field label={t("disc.code")} hint={t("disc.code_hint")} error={fieldError(err, "code")}>
                    <div className="flex gap-2">
                      <Input dir="ltr" autoFocus={isNew} disabled={disabled} className="flex-1 uppercase" value={f.code ?? ""} onChange={(e) => setF({ ...f, code: e.target.value.replace(/\s/g, "") })} />
                      {edit && <Button onClick={() => setF({ ...f, code: randomCode() })}><Shuffle className="size-4" />{t("disc.generate")}</Button>}
                    </div>
                  </Field>
                )
              ) : (
                <Field label={t("disc.title_field")} hint={t("disc.title_hint")} error={fieldError(err, "title")}>
                  <Input autoFocus={isNew} disabled={disabled} value={f.title} onChange={(e) => set("title", e.target.value)} />
                </Field>
              )}
              {!isNew && f.method === "code" && f.codes_count === 1 && edit && (
                <button type="button" className="text-sm text-blue-600 hover:underline" onClick={() => setCodesOpen(true)}>{t("disc.add_more_codes")}</button>
              )}
            </div>
          </Card>

          {/* Value */}
          {(f.type === "product" || f.type === "order") && (
            <Card title={t("disc.value")}>
              <div className="space-y-4">
                <div className="flex flex-wrap items-start gap-2">
                  <Select className="w-auto" disabled={disabled} value={f.value_type} onChange={(e) => set("value_type", e.target.value as Discount["value_type"])}>
                    <option value="percentage">{t("disc.percentage")}</option><option value="fixed_amount">{t("disc.fixed")}</option>
                  </Select>
                  <Suffixed value={f.value} onChange={(v) => set("value", v)} disabled={disabled} error={fieldError(err, "value")}
                    suffix={f.value_type === "percentage" ? "%" : undefined} prefix={f.value_type === "fixed_amount" ? currency : undefined} />
                </div>
                {f.type === "product" && (
                  <Field label={t("disc.applies_to")} error={fieldError(err, "applies_to")}>
                    <ItemsPicker value={f.applies_to} disabled={disabled} onChange={(v) => set("applies_to", v)} />
                  </Field>
                )}
                {f.type === "product" && f.value_type === "fixed_amount" && (
                  <Check checked={f.applies_to.once_per_order} disabled={disabled} onChange={(v) => set("applies_to", { ...f.applies_to, once_per_order: v })} label={t("disc.once_per_order")} />
                )}
                <Check checked={f.applies_to.exclude_sale_items} disabled={disabled} onChange={(v) => set("applies_to", { ...f.applies_to, exclude_sale_items: v })} label={t("disc.exclude_sale")} />
              </div>
            </Card>
          )}

          {/* Buy X get Y */}
          {f.type === "bxgy" && f.bxgy && (
            <>
              <Card title={t("disc.buys")}>
                <div className="space-y-3">
                  <Radio checked={f.bxgy.buy.type === "quantity"} disabled={disabled} onChange={() => set("bxgy", { ...f.bxgy!, buy: { ...f.bxgy!.buy, type: "quantity" } })} label={t("disc.buy_quantity")} />
                  <Radio checked={f.bxgy.buy.type === "amount"} disabled={disabled} onChange={() => set("bxgy", { ...f.bxgy!, buy: { ...f.bxgy!.buy, type: "amount" } })} label={t("disc.buy_amount")} />
                  <div className="grid gap-3 sm:grid-cols-[10rem_1fr]">
                    {f.bxgy.buy.type === "quantity"
                      ? <Field label={t("disc.quantity")} error={fieldError(err, "bxgy.buy.quantity")}><Input type="number" min={1} disabled={disabled} value={f.bxgy.buy.quantity} onChange={(e) => set("bxgy", { ...f.bxgy!, buy: { ...f.bxgy!.buy, quantity: Number(e.target.value) } })} /></Field>
                      : <Field label={t("disc.amount")} error={fieldError(err, "bxgy.buy.amount")}><Suffixed prefix={currency} disabled={disabled} value={f.bxgy.buy.amount} onChange={(v) => set("bxgy", { ...f.bxgy!, buy: { ...f.bxgy!.buy, amount: v } })} /></Field>}
                    <Field label={t("disc.any_items_from")} error={fieldError(err, "bxgy.buy.items")}>
                      <ItemsPicker value={f.bxgy.buy.items} disabled={disabled} onChange={(v) => set("bxgy", { ...f.bxgy!, buy: { ...f.bxgy!.buy, items: v } })} />
                    </Field>
                  </div>
                </div>
              </Card>
              <Card title={t("disc.gets")}>
                <div className="space-y-3">
                  <p className="text-sm text-stone-600">{t("disc.gets_hint")}</p>
                  <div className="grid gap-3 sm:grid-cols-[10rem_1fr]">
                    <Field label={t("disc.quantity")} error={fieldError(err, "bxgy.get.quantity")}><Input type="number" min={1} disabled={disabled} value={f.bxgy.get.quantity} onChange={(e) => set("bxgy", { ...f.bxgy!, get: { ...f.bxgy!.get, quantity: Number(e.target.value) } })} /></Field>
                    <Field label={t("disc.any_items_from")} error={fieldError(err, "bxgy.get.items")}>
                      <ItemsPicker value={f.bxgy.get.items} disabled={disabled} onChange={(v) => set("bxgy", { ...f.bxgy!, get: { ...f.bxgy!.get, items: v } })} />
                    </Field>
                  </div>
                  <div className="text-sm font-medium">{t("disc.at_value")}</div>
                  <Radio checked={f.bxgy.get.value_type === "percentage"} disabled={disabled} onChange={() => set("bxgy", { ...f.bxgy!, get: { ...f.bxgy!.get, value_type: "percentage" } })} label={t("disc.percentage")}>
                    <Suffixed suffix="%" disabled={disabled} value={f.bxgy.get.value} error={fieldError(err, "bxgy.get.value")} onChange={(v) => set("bxgy", { ...f.bxgy!, get: { ...f.bxgy!.get, value: v } })} />
                  </Radio>
                  <Radio checked={f.bxgy.get.value_type === "free"} disabled={disabled} onChange={() => set("bxgy", { ...f.bxgy!, get: { ...f.bxgy!.get, value_type: "free" } })} label={t("disc.free")} />
                  <Check checked={f.bxgy.max_uses_per_order > 0} disabled={disabled} onChange={(v) => set("bxgy", { ...f.bxgy!, max_uses_per_order: v ? 1 : 0 })} label={t("disc.max_uses_per_order")}>
                    <Input type="number" min={1} className="max-w-32" disabled={disabled} value={f.bxgy.max_uses_per_order} onChange={(e) => set("bxgy", { ...f.bxgy!, max_uses_per_order: Math.max(1, Number(e.target.value)) })} />
                  </Check>
                </div>
              </Card>
            </>
          )}

          {/* Free shipping */}
          {f.type === "shipping" && (
            <Card title={t("disc.countries")}>
              <div className="space-y-3">
                <Radio checked={f.shipping.countries.length === 0} disabled={disabled} onChange={() => set("shipping", { ...f.shipping, countries: [] })} label={t("disc.all_countries")} />
                <Radio checked={f.shipping.countries.length > 0} disabled={disabled} onChange={() => set("shipping", { ...f.shipping, countries: [summary.data?.country ?? "QA"] })} label={t("disc.selected_countries")}>
                  <div className="flex flex-wrap gap-2">
                    {countryList.map((c) => (
                      <label key={c} className={cx("flex cursor-pointer items-center gap-1.5 rounded-full border px-3 py-1 text-sm", f.shipping.countries.includes(c) ? "border-stone-900 bg-stone-50" : "border-stone-200")}>
                        <input type="checkbox" className="accent-stone-900" disabled={disabled} checked={f.shipping.countries.includes(c)}
                          onChange={(e) => set("shipping", { ...f.shipping, countries: e.target.checked ? [...f.shipping.countries, c] : f.shipping.countries.filter((x) => x !== c) })} />
                        {countryName(c, locale)}
                      </label>
                    ))}
                  </div>
                </Radio>
                <div className="border-t border-stone-100 pt-3">
                  <Check checked={f.shipping.max_rate !== null} disabled={disabled} onChange={(v) => set("shipping", { ...f.shipping, max_rate: v ? "" : null })} label={t("disc.exclude_rates")}>
                    <Suffixed prefix={currency} disabled={disabled} value={f.shipping.max_rate ?? ""} error={fieldError(err, "shipping.max_rate")} onChange={(v) => set("shipping", { ...f.shipping, max_rate: v })} />
                  </Check>
                </div>
              </div>
            </Card>
          )}

          {/* Minimum requirements */}
          {f.type !== "bxgy" && (
            <Card title={t("disc.minimum")}>
              <div className="space-y-3">
                <Radio checked={f.min_requirement.type === "none"} disabled={disabled} onChange={() => set("min_requirement", { type: "none" })} label={t("disc.min.none")} />
                <Radio checked={f.min_requirement.type === "amount"} disabled={disabled} onChange={() => set("min_requirement", { type: "amount", amount: "" })} label={t("disc.min.amount")}>
                  <Suffixed prefix={currency} disabled={disabled} value={f.min_requirement.amount ?? ""} error={fieldError(err, "min_requirement.amount")} onChange={(v) => set("min_requirement", { type: "amount", amount: v })} />
                  {f.type === "product" && <p className="mt-1 text-xs text-stone-500">{t("disc.min.applies_selected")}</p>}
                </Radio>
                <Radio checked={f.min_requirement.type === "quantity"} disabled={disabled} onChange={() => set("min_requirement", { type: "quantity", quantity: 1 })} label={t("disc.min.quantity")}>
                  <Input type="number" min={1} className="max-w-32" disabled={disabled} value={f.min_requirement.quantity ?? 1} onChange={(e) => set("min_requirement", { type: "quantity", quantity: Number(e.target.value) })} />
                </Radio>
              </div>
            </Card>
          )}

          {/* Customer eligibility */}
          <Card title={t("disc.eligibility")}>
            <div className="space-y-3">
              {(() => {
                const e = f.customer_eligibility;
                const mode = e.all ? "all" : e.segment_ids.length || (!e.customer_ids.length && e.segments) ? "segments" : "customers";
                const setMode = (m: string) => set("customer_eligibility", m === "all" ? { all: true, segment_ids: [], customer_ids: [] }
                  : m === "segments" ? { all: false, segment_ids: [], customer_ids: [], segments: [] } : { all: false, segment_ids: [], customer_ids: [], customers: [] });
                const segs = e.segment_ids.map((sid) => e.segments?.find((x) => x.id === sid) ?? { id: sid, title: "" });
                const custs = e.customer_ids.map((cid) => e.customers?.find((x) => x.id === cid) ?? { id: cid, title: "" });
                return (
                  <>
                    <Radio checked={mode === "all"} disabled={disabled} onChange={() => setMode("all")} label={t("disc.elig.all")} />
                    <Radio checked={mode === "segments"} disabled={disabled} onChange={() => setMode("segments")} label={t("disc.elig.segments")}>
                      <ResourcePicker kind="segment" disabled={disabled} value={segs} onChange={(v) => set("customer_eligibility", { all: false, segment_ids: v.map((x) => x.id), segments: v, customer_ids: [] })} />
                    </Radio>
                    <Radio checked={mode === "customers"} disabled={disabled} onChange={() => setMode("customers")} label={t("disc.elig.customers")}>
                      <ResourcePicker kind="customer" disabled={disabled} value={custs} onChange={(v) => set("customer_eligibility", { all: false, customer_ids: v.map((x) => x.id), customers: v, segment_ids: [] })} />
                    </Radio>
                    {fieldError(err, "customer_eligibility") && <p className="text-xs text-red-700">{fieldError(err, "customer_eligibility")}</p>}
                  </>
                );
              })()}
            </div>
          </Card>

          {/* Limits */}
          <Card title={t("disc.limits")}>
            <div className="space-y-3">
              <Check checked={f.usage_limit !== null} disabled={disabled} onChange={(v) => set("usage_limit", v ? 1 : null)} label={t("disc.limit_total")}>
                <Input type="number" min={1} className="max-w-32" disabled={disabled} value={f.usage_limit ?? 1} onChange={(e) => set("usage_limit", Math.max(1, Number(e.target.value)))} />
                {fieldError(err, "usage_limit") && <p className="mt-1 text-xs text-red-700">{fieldError(err, "usage_limit")}</p>}
              </Check>
              <Check checked={f.once_per_customer} disabled={disabled} onChange={(v) => set("once_per_customer", v)} label={t("disc.limit_once")} />
            </div>
          </Card>

          {/* Combinations */}
          <Card title={t("disc.combinations")}>
            <div className="space-y-3">
              <p className="text-sm text-stone-600">{t("disc.combinations_hint")}</p>
              {combinable.map((k) => (
                <Check key={k} checked={f.combines_with[k]} disabled={disabled} onChange={(v) => set("combines_with", { ...f.combines_with, [k]: v })} label={classLabel(k)} />
              ))}
            </div>
          </Card>

          {/* Active dates */}
          <Card title={t("disc.dates")}>
            <div className="space-y-3">
              <div className="grid gap-3 sm:grid-cols-2">
                <Field label={t("disc.start_date")}><Input type="date" dir="ltr" disabled={disabled} value={start.date} onChange={(e) => e.target.value && set("starts_at", zonedToISO(e.target.value, start.time, tz))} /></Field>
                <Field label={t("disc.start_time", { tz })}><Input type="time" dir="ltr" disabled={disabled} value={start.time} onChange={(e) => set("starts_at", zonedToISO(start.date, e.target.value, tz))} /></Field>
              </div>
              <Check checked={f.ends_at !== null} disabled={disabled} onChange={(v) => {
                const d = new Date(f.starts_at);
                d.setDate(d.getDate() + 7);
                set("ends_at", v ? d.toISOString() : null);
              }} label={t("disc.set_end")}>
                {end && (
                  <div className="grid gap-3 sm:grid-cols-2">
                    <Field label={t("disc.end_date")} error={fieldError(err, "ends_at")}><Input type="date" dir="ltr" disabled={disabled} value={end.date} onChange={(e) => e.target.value && set("ends_at", zonedToISO(e.target.value, end.time, tz))} /></Field>
                    <Field label={t("disc.end_time", { tz })}><Input type="time" dir="ltr" disabled={disabled} value={end.time} onChange={(e) => set("ends_at", zonedToISO(end.date, e.target.value, tz))} /></Field>
                  </div>
                )}
              </Check>
            </div>
          </Card>

          {!isNew && edit && (
            <div className="flex justify-start">
              <Button variant="critical" onClick={async () => (await confirmDialog({ title: t("disc.delete_title"), body: t("disc.delete_body"), confirmLabel: t("common.delete"), tone: "critical" }))
                && action.mutate({ path: "", method: "DELETE" }, { onSuccess: () => { refresh(); navigate({ to: "/store/$handle/discounts", params: { handle }, ignoreBlocker: true }); } })}>
                <Trash2 className="size-4" />{t("disc.delete")}</Button>
            </div>
          )}
        </div>

        {/* Summary sidebar */}
        <div className="space-y-5">
          <Card title={t("disc.summary")} className="lg:sticky lg:top-20">
            <div className="space-y-3 text-sm">
              <div className="font-medium">{f.method === "code" ? f.code || t("disc.no_code") : f.title || t("disc.no_title")}</div>
              <div className="text-xs text-stone-500">{t(`disc.method_long.${f.method}` as Key)} · {t(`disc.type.${f.type}` as Key)}</div>
              <ul className="list-disc space-y-1 ps-4 text-stone-700">
                {summarize(f, t, money, (x) => date(x)).map((line) => <li key={line}>{line}</li>)}
              </ul>
              {!isNew && (
                <div className="border-t border-stone-100 pt-3">
                  <div className="text-xs text-stone-500">{t("disc.performance")}</div>
                  <div className="font-medium">{t("disc.used", { n: num(f.usage_count) })}</div>
                </div>
              )}
            </div>
          </Card>
        </div>
      </div>
      {codesOpen && <CodesModal discountId={discountId} onClose={() => { setCodesOpen(false); refresh(); q.refetch(); }} />}
    </Page>
  );
}

type Code = { id: string; code: string; usage_count: number; created_at: string };

function CodesModal({ discountId, onClose }: { discountId: string; onClose: () => void }) {
  const { t, num } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [search, setSearch] = useState("");
  const [tab, setTab] = useState<"list" | "add" | "generate">("list");
  const [typed, setTyped] = useState("");
  const [gen, setGen] = useState({ count: 100, prefix: "", length: 8 });
  const key = ["store", id, "discounts", discountId, "codes", search];
  const list = useQuery({
    queryKey: key, enabled: !!id,
    queryFn: () => api<{ data: Code[]; total: number }>(storePath(id!, `/discounts/${discountId}/codes?q=${encodeURIComponent(search)}`)),
  });
  const invalidate = () => qc.invalidateQueries({ queryKey: ["store", id, "discounts", discountId, "codes"] });
  const add = useMutation({
    mutationFn: () => api<{ added: number }>(storePath(id!, `/discounts/${discountId}/codes`), { body: { codes: typed.split(/[\s,]+/).filter(Boolean) } }),
    onSuccess: (r) => { toast(t("disc.codes_added", { n: r.added })); setTyped(""); setTab("list"); invalidate(); },
  });
  const generate = useMutation({
    mutationFn: () => api<{ added: number }>(storePath(id!, `/discounts/${discountId}/codes/generate`), { body: gen }),
    onSuccess: (r) => { toast(t("disc.codes_added", { n: num(r.added) })); setTab("list"); invalidate(); },
  });
  const remove = useMutation({
    mutationFn: (c: Code) => api(storePath(id!, `/discounts/${discountId}/codes/${c.id}`), { method: "DELETE" }),
    onSuccess: invalidate,
    onError: (e) => toast(e.message, true),
  });
  const edit = can("discounts.manage");
  const err = add.error ?? generate.error;
  return (
    <Modal open title={t("disc.codes")} onClose={onClose}
      footer={tab === "list" ? <Button onClick={onClose}>{t("product.done")}</Button>
        : <><Button onClick={() => setTab("list")}>{t("common.back")}</Button>
          <Button variant="primary" loading={add.isPending || generate.isPending} onClick={() => (tab === "add" ? add.mutate() : generate.mutate())}>{tab === "add" ? t("disc.add_codes") : t("disc.generate_codes")}</Button></>}>
      {err && <Banner tone="critical">{err.message}</Banner>}
      {tab === "list" && (
        <>
          <div className="flex flex-wrap gap-2">
            <Input type="search" className="min-w-40 flex-1" placeholder={t("disc.search_codes")} value={search} onChange={(e) => setSearch(e.target.value)} />
            {edit && <Button onClick={() => setTab("add")}>{t("disc.add_codes")}</Button>}
            {edit && <Button onClick={() => setTab("generate")}><Shuffle className="size-4" />{t("disc.generate_codes")}</Button>}
            <Button aria-label={t("disc.export_codes")} onClick={() => download(storePath(id!, `/discounts/${discountId}/codes/export`), "discount-codes.csv").catch((e) => toast(e.message, true))}><Download className="size-4" /></Button>
          </div>
          <p className="text-xs text-stone-500">{t("disc.n_codes", { n: num(list.data?.total ?? 0) })}</p>
          {list.isPending ? <Skeleton /> : (
            <ul className="-mx-5 max-h-80 divide-y divide-stone-100 overflow-auto border-y border-stone-100">
              {list.data?.data.map((c) => (
                <li key={c.id} className="flex items-center gap-3 px-5 py-2 text-sm">
                  <code className="flex-1 font-mono" dir="ltr">{c.code}</code>
                  <span className="text-xs text-stone-500">{t("disc.used", { n: num(c.usage_count) })}</span>
                  <Button variant="plain" aria-label={t("disc.copy")} onClick={() => { void navigator.clipboard?.writeText(c.code); toast(t("disc.copied")); }}><Copy className="size-4" /></Button>
                  {edit && (list.data?.total ?? 0) > 1 && <Button variant="plain" aria-label={t("common.delete")} onClick={() => remove.mutate(c)}><Trash2 className="size-4" /></Button>}
                </li>
              ))}
            </ul>
          )}
        </>
      )}
      {tab === "add" && (
        <Field label={t("disc.add_codes")} hint={t("disc.add_codes_hint")} error={fieldError(err, "codes")}>
          <textarea className="field font-mono" dir="ltr" rows={6} value={typed} onChange={(e) => setTyped(e.target.value)} />
        </Field>
      )}
      {tab === "generate" && (
        <div className="space-y-3">
          <p className="text-sm text-stone-600">{t("disc.generate_hint")}</p>
          <div className="grid gap-3 sm:grid-cols-3">
            <Field label={t("disc.gen_count")} error={fieldError(err, "count")}><Input type="number" min={1} max={100000} value={gen.count} onChange={(e) => setGen({ ...gen, count: Number(e.target.value) })} /></Field>
            <Field label={t("disc.gen_prefix")} optional error={fieldError(err, "prefix")}><Input dir="ltr" className="uppercase" value={gen.prefix} onChange={(e) => setGen({ ...gen, prefix: e.target.value })} placeholder="EID-" /></Field>
            <Field label={t("disc.gen_length")} error={fieldError(err, "length")}><Input type="number" min={6} max={16} value={gen.length} onChange={(e) => setGen({ ...gen, length: Number(e.target.value) })} /></Field>
          </div>
          <p className="font-mono text-xs text-stone-500" dir="ltr">{t("disc.gen_example")}: {(gen.prefix || "").toUpperCase()}{"K4M9TX2PQR7H".slice(0, gen.length)}</p>
        </div>
      )}
    </Modal>
  );
}

