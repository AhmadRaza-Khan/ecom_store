import { useEffect, useMemo, useState, type ReactNode } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Ban, CircleCheck, Download, EllipsisVertical, Mail, MapPin, MessageSquare, Pencil, Phone, Plus, Send, ShieldAlert, ShoppingBag, Trash2,
} from "lucide-react";
import { api, isAuthPrompt, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import {
  addressBody, addressLines, emptyAddress, useAddressSchema, type Address, type Customer, type PrivacyRequest, type TimelineEntry,
} from "../../lib/customers";
import type { Definition, Metafield, Page as PageT } from "../../lib/catalog";
import {
  Badge, Banner, Button, Card, confirmDialog, cx, EmptyState, ErrorState, Field, fieldError, Input, Modal, Page, SaveBar, Select, Skeleton, Textarea, useToast,
} from "../../components/ui";
import { MenuButton } from "../../components/FilterPill";
import { TagsInput } from "../../components/TagsInput";
import { AddressForm } from "../../components/AddressForm";
import { draftOf, metaKey, MetafieldsCard, toValue, type MetaDrafts } from "../products/MetafieldsCard";
import { Avatar, SubscriptionBadge } from "./CustomerList";
import { MergeDialog } from "./Merge";
import { LoyaltyCard } from "./LoyaltyCard";
import { FulfillmentBadge, PaymentBadge } from "../orders/OrderList";
import type { OrderSummary } from "../../lib/orders";
import type { Key } from "../../locales/en";
import { languageName } from "../../lib/countries";
import { useFeature } from "../online-store/Features";

const back = (handle: string, label: string) => <Link to="/store/$handle/customers" params={{ handle }} className="text-sm text-stone-500 hover:text-stone-900">← {label}</Link>;

export function CustomerDetail() {
  const { customerId } = useParams({ strict: false }) as { customerId: string };
  return customerId === "new" ? <NewCustomer /> : <ExistingCustomer id={customerId} />;
}

// ---------- new ----------

function NewCustomer() {
  const { t } = useI18n();
  const { id, handle, summary } = useStore();
  const navigate = useNavigate();
  const qc = useQueryClient();
  const [f, setF] = useState({ first_name: "", last_name: "", email: "", phone: "", locale: "", note: "", tags: [] as string[], email_ok: false, sms_ok: false });
  const [withAddress, setWithAddress] = useState(false);
  const [addr, setAddr] = useState<Address>(() => emptyAddress(summary.data?.country ?? "QA"));
  const save = useMutation({
    mutationFn: () => api<Customer>(storePath(id!, "/customers"), {
      body: {
        first_name: f.first_name, last_name: f.last_name, email: f.email, phone: f.phone, locale: f.locale, note: f.note, tags: f.tags,
        email_marketing: f.email_ok ? { state: "subscribed" } : undefined, sms_marketing: f.sms_ok ? { state: "subscribed" } : undefined,
        addresses: withAddress ? [addressBody({ ...addr, first_name: addr.first_name || f.first_name, last_name: addr.last_name || f.last_name })] : undefined,
      },
    }),
    onSuccess: (c) => {
      qc.invalidateQueries({ queryKey: ["store", id, "customers"] });
      // The form is still "dirty" at this moment: don't ask about unsaved changes.
      navigate({ to: "/store/$handle/customers/$customerId", params: { handle, customerId: c.id }, replace: true, ignoreBlocker: true });
    },
  });
  const err = save.error;
  const addrErr = useMemo(() => {
    if (!err || !("errors" in err)) return err;
    // Address errors come back as addresses[0].field: strip the prefix for the form.
    const e = err as Error & { errors: { field: string; code: string; message: string }[] };
    return Object.assign(Object.create(Object.getPrototypeOf(e)), e, { errors: e.errors.map((x) => ({ ...x, field: x.field.replace(/^addresses\[0\]\./, "") })) });
  }, [err]);
  const dirty = !!(f.first_name || f.last_name || f.email || f.phone || f.note || f.tags.length);
  return (
    <Page sticky title={t("cust.new_title")} back={back(handle, t("cust.title"))} narrow>
      <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => navigate({ to: "/store/$handle/customers", params: { handle }, ignoreBlocker: true })} />
      {err && <Banner tone="critical">{err.message}</Banner>}
      <Card title={t("cust.overview")}>
        <div className="space-y-3">
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label={t("cust.first_name")} error={fieldError(err, "first_name")}><Input autoFocus value={f.first_name} onChange={(e) => setF({ ...f, first_name: e.target.value })} /></Field>
            <Field label={t("cust.last_name")} error={fieldError(err, "last_name")}><Input value={f.last_name} onChange={(e) => setF({ ...f, last_name: e.target.value })} /></Field>
          </div>
          <Field label={t("cust.language")}>
            <Select value={f.locale} onChange={(e) => setF({ ...f, locale: e.target.value })}>
              <option value="">{t("cust.language_store")}</option><StoreLanguageOptions />
            </Select>
          </Field>
          <Field label={t("cust.email")} error={fieldError(err, "email")}><Input type="email" dir="ltr" value={f.email} onChange={(e) => setF({ ...f, email: e.target.value })} /></Field>
          <Field label={t("cust.phone")} hint={t("cust.phone_hint")} error={fieldError(err, "phone")}><Input type="tel" dir="ltr" value={f.phone} onChange={(e) => setF({ ...f, phone: e.target.value })} /></Field>
          <label className="flex items-start gap-2 text-sm"><input type="checkbox" className="mt-0.5" checked={f.email_ok} onChange={(e) => setF({ ...f, email_ok: e.target.checked })} />{t("cust.consent_email")}</label>
          <label className="flex items-start gap-2 text-sm"><input type="checkbox" className="mt-0.5" checked={f.sms_ok} onChange={(e) => setF({ ...f, sms_ok: e.target.checked })} />{t("cust.consent_sms")}</label>
          <p className="text-xs text-stone-500">{t("cust.consent_note")}</p>
        </div>
      </Card>
      <Card title={t("cust.address")} actions={<label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={withAddress} onChange={(e) => setWithAddress(e.target.checked)} />{t("cust.add_address")}</label>}>
        {withAddress ? <AddressForm value={addr} onChange={setAddr} error={addrErr} /> : <p className="text-sm text-stone-500">{t("cust.address_optional")}</p>}
      </Card>
      <Card title={t("cust.tags")}><TagsInput value={f.tags} onChange={(tags) => setF({ ...f, tags })} /></Card>
      <Card title={t("cust.notes")}><Textarea rows={3} value={f.note} onChange={(e) => setF({ ...f, note: e.target.value })} placeholder={t("cust.notes_placeholder")} /></Card>
      <div className="flex justify-end"><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></div>
    </Page>
  );
}

// ---------- existing ----------

function Stat({ label, value }: { label: string; value: ReactNode }) {
  return (
    <div className="min-w-0 px-4 py-3">
      <div className="text-xs text-stone-500">{label}</div>
      <div className="mt-0.5 truncate text-lg font-semibold tracking-tight tabular">{value}</div>
    </div>
  );
}

function ExistingCustomer({ id: customerId }: { id: string }) {
  const { t, money, num, date, relative } = useI18n();
  const waOn = !!useFeature("whatsapp_broadcasts").feature?.enabled;
  const { id, handle, can } = useStore();
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "customers", "one", customerId];
  const q = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<Customer>(storePath(id!, `/customers/${customerId}`)) });
  const c = q.data;
  const [modal, setModal] = useState<"" | "contact" | "addresses" | "consents" | "merge">("");
  const [mergeWith, setMergeWith] = useState("");

  // A merged customer's id answers with the customer it went into.
  useEffect(() => {
    if (c && c.id !== customerId) navigate({ to: "/store/$handle/customers/$customerId", params: { handle, customerId: c.id }, replace: true });
  }, [c, customerId, handle, navigate]);

  const refresh = () => {
    qc.invalidateQueries({ queryKey: ["store", id, "customers"] });
    qc.invalidateQueries({ queryKey: ["store", id, "customer-timeline", customerId] });
  };
  const patch = useMutation({
    mutationFn: (body: Record<string, unknown>) => api<Customer>(storePath(id!, `/customers/${customerId}`), { method: "PATCH", body }),
    onSuccess: (n) => { qc.setQueryData(key, n); refresh(); toast(t("common.saved")); },
    onError: (e) => !isAuthPrompt(e) && toast(e.message, true),
  });
  const action = useMutation({
    mutationFn: ({ path, method = "POST" }: { path: string; method?: string }) => api(storePath(id!, `/customers/${customerId}${path}`), { method }),
    onError: (e) => !isAuthPrompt(e) && toast(e.message, true),
  });

  if (q.isPending) return <Page title="…"><Card><Skeleton lines={6} /></Card></Page>;
  if (q.isError || !c) return <Page title={t("cust.title")} back={back(handle, t("cust.title"))}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  const edit = can("customers.edit") && !c.erased_at;

  const run = async (opts: { title: string; body?: string; label: string; tone?: "critical"; path: string; method?: string; done: string; after?: () => void }) => {
    if (!(await confirmDialog({ title: opts.title, body: opts.body, confirmLabel: opts.label, tone: opts.tone }))) return;
    action.mutate({ path: opts.path, method: opts.method }, { onSuccess: () => { toast(opts.done); refresh(); opts.after?.(); } });
  };

  const menu = (
    <MenuButton label={<><EllipsisVertical className="size-4" /><span className="hidden sm:inline">{t("cust.more")}</span></>}>
      {(close) => {
        const item = (icon: ReactNode, label: string, fn: () => void, danger = false) => (
          <button type="button" className={cx("flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-start text-sm hover:bg-stone-100", danger && "text-red-700")}
            onClick={() => { close(); fn(); }}>{icon}{label}</button>
        );
        return (
          <div className="w-60">
            {edit && c.email && c.state !== "enabled" && item(<Send className="size-4" />, t("cust.send_invite"), () => run({ title: t("cust.invite_title"), body: t("cust.invite_body", { email: c.email! }), label: t("cust.send_invite"), path: "/send-invite", done: t("cust.invite_sent") }))}
            {edit && c.email && c.state === "enabled" && item(<Send className="size-4" />, t("cust.send_invite"), () => run({ title: t("cust.invite_title"), body: t("cust.invite_body", { email: c.email! }), label: t("cust.send_invite"), path: "/send-invite", done: t("cust.invite_sent") }))}
            {edit && (c.state === "disabled"
              ? item(<CircleCheck className="size-4" />, t("cust.enable"), () => patch.mutate({ state: "enabled" }))
              : item(<Ban className="size-4" />, t("cust.disable"), async () => (await confirmDialog({ title: t("cust.disable_title"), body: t("cust.disable_body"), confirmLabel: t("cust.disable"), tone: "critical" })) && patch.mutate({ state: "disabled" })))}
            {can("customers.export") && !c.erased_at && item(<Download className="size-4" />, t("cust.data_export"), () => run({ title: t("cust.data_export_title"), body: t("cust.data_export_body"), label: t("cust.data_export"), path: "/data-export", done: t("cust.data_export_started") }))}
            {can("customers.delete") && !c.erased_at && item(<ShieldAlert className="size-4" />, t("cust.erase"), () => run({ title: t("cust.erase_title", { name: c.display_name }), body: t("cust.erase_body"), label: t("cust.erase"), tone: "critical", path: "/erase", done: t("cust.erased") }), true)}
            {can("customers.delete") && c.orders_count === 0 && item(<Trash2 className="size-4" />, t("cust.delete"), () => run({ title: t("cust.delete_title", { name: c.display_name }), body: t("cust.delete_body"), label: t("common.delete"), tone: "critical", path: "", method: "DELETE", done: t("cust.deleted"), after: () => navigate({ to: "/store/$handle/customers", params: { handle } }) }), true)}
          </div>
        );
      }}
    </MenuButton>
  );

  const title = (
    <span className="flex flex-wrap items-center gap-3">
      <Avatar c={c} size="lg" />
      <span className="min-w-0">
        <span className="block truncate">{c.display_name || t("cust.no_name")}</span>
        <span className="mt-0.5 flex flex-wrap items-center gap-1.5 text-sm font-normal">
          {c.state !== "enabled" && <Badge tone={c.state === "disabled" ? "critical" : "info"}>{t(`cust.state.${c.state}` as Key)}</Badge>}
          <SubscriptionBadge c={c} />
          <span className="text-stone-500">{t("cust.since", { when: relative(c.created_at) })}</span>
        </span>
      </span>
    </span>
  );

  return (
    <Page sticky title={title} back={back(handle, t("cust.title"))} actions={menu}>
      {c.erased_at && <Banner tone="warning">{t("cust.erased_banner", { date: date(c.erased_at) })}</Banner>}
      {c.pii_masked && <Banner tone="info">{t("cust.pii_masked")}</Banner>}
      <div className="grid gap-5 lg:grid-cols-3">
        <div className="space-y-5 lg:col-span-2">
          <div className="surface grid grid-cols-2 divide-stone-200 sm:grid-cols-4 sm:divide-x rtl:sm:divide-x-reverse">
            <Stat label={t("cust.stat.spent")} value={money(Number(c.amount_spent), c.currency)} />
            <Stat label={t("cust.stat.orders")} value={num(c.orders_count)} />
            <Stat label={t("cust.stat.aov")} value={money(Number(c.average_order_value), c.currency)} />
            <Stat label={t("cust.stat.last_order")} value={c.last_order_at ? relative(c.last_order_at) : "—"} />
          </div>
          <CustomerOrders customerId={customerId} />
          <Timeline customerId={customerId} canComment={edit} />
        </div>

        <div className="space-y-5">
          <Card title={t("cust.contact")} actions={edit && !c.pii_masked && <Button variant="plain" aria-label={t("common.edit")} onClick={() => setModal("contact")}><Pencil className="size-4" /></Button>}>
            <dl className="space-y-2 text-sm">
              <div className="flex items-center gap-2"><Mail className="size-4 shrink-0 text-stone-400" /><span className="truncate" dir="ltr">{c.email ?? <span className="text-stone-400">{t("cust.no_email")}</span>}</span></div>
              <div className="flex items-center gap-2"><Phone className="size-4 shrink-0 text-stone-400" /><span dir="ltr">{c.phone ?? <span className="text-stone-400">{t("cust.no_phone")}</span>}</span></div>
              {c.locale && <div className="text-stone-500">{t("cust.language")}: {languageName(c.locale)}</div>}
            </dl>
          </Card>

          <AddressCard c={c} edit={edit && !c.pii_masked} onManage={() => setModal("addresses")} />

          <Card title={t("cust.marketing")} actions={<Button variant="plain" onClick={() => setModal("consents")}>{t("cust.history")}</Button>}>
            <div className="space-y-3 text-sm">
              {(["email", "sms", ...(waOn || c.whatsapp_marketing.state !== "not_subscribed" ? ["whatsapp"] as const : [])] as const).map((ch) => {
                const cs = ch === "email" ? c.email_marketing : ch === "sms" ? c.sms_marketing : c.whatsapp_marketing;
                const on = cs.state === "subscribed";
                return (
                  <div key={ch} className="flex items-center justify-between gap-2">
                    <div>
                      <div className="font-medium">{t(`cust.channel.${ch}` as Key)}</div>
                      <div className="text-xs text-stone-500">{t(`cust.sub.${cs.state}` as Key)}{cs.updated_at && ` · ${relative(cs.updated_at)}`}</div>
                    </div>
                    {edit && (
                      <Button onClick={async () => {
                        if (!on && !(await confirmDialog({ title: t("cust.consent_confirm_title"), body: t("cust.consent_confirm_body"), confirmLabel: t("cust.subscribe") }))) return;
                        patch.mutate({ [`${ch}_marketing`]: { state: on ? "unsubscribed" : "subscribed" } });
                      }}>{on ? t("cust.unsubscribe") : t("cust.subscribe")}</Button>
                    )}
                  </div>
                );
              })}
            </div>
          </Card>

          <LoyaltyCard customerId={c.id} />
          <Card title={t("cust.tags")}>
            {edit ? <TagsInput value={c.tags} onChange={(tags) => patch.mutate({ tags })} /> : <div className="flex flex-wrap gap-1">{c.tags.map((x) => <Badge key={x}>{x}</Badge>)}</div>}
          </Card>
          <NoteCard c={c} edit={edit} save={(note) => patch.mutate({ note })} saving={patch.isPending} />
          <TaxCard c={c} edit={edit} save={(b) => patch.mutate(b)} />
          <CustomerMetafields customerId={c.id} edit={edit} />
          {!c.erased_at && <Duplicates c={c} onMerge={(other) => { setMergeWith(other); setModal("merge"); }} />}
          <PrivacyCard customerId={c.id} />
        </div>
      </div>

      {modal === "contact" && <ContactModal c={c} onClose={() => setModal("")} onSaved={(n) => { qc.setQueryData(key, n); refresh(); setModal(""); }} />}
      {modal === "addresses" && <AddressesModal c={c} onClose={() => { setModal(""); refresh(); }} />}
      {modal === "consents" && <ConsentsModal customerId={c.id} onClose={() => setModal("")} />}
      {modal === "merge" && <MergeDialog targetId={c.id} sourceId={mergeWith} onClose={() => setModal("")} onMerged={(n) => { setModal(""); refresh(); navigate({ to: "/store/$handle/customers/$customerId", params: { handle, customerId: n.id } }); }} />}
    </Page>
  );
}

// ---------- cards ----------

function AddressCard({ c, edit, onManage }: { c: Customer; edit: boolean; onManage: () => void }) {
  const { t, locale } = useI18n();
  const { id } = useStore();
  const a = c.default_address;
  const schema = useAddressSchema(id, a?.country_code ?? "");
  return (
    <Card title={t("cust.default_address")} actions={edit && <Button variant="plain" onClick={onManage}>{(c.addresses?.length ?? 0) > 0 ? t("cust.manage") : t("cust.add_address")}</Button>}>
      {a ? (
        <div className="flex gap-2 text-sm">
          <MapPin className="mt-0.5 size-4 shrink-0 text-stone-400" />
          <div className="space-y-0.5">{addressLines(a, schema.data, locale).map((l, i) => <div key={i}>{l}</div>)}
            {(c.addresses?.length ?? 0) > 1 && <div className="pt-1 text-xs text-stone-500">{t("cust.more_addresses", { n: (c.addresses?.length ?? 1) - 1 })}</div>}
          </div>
        </div>
      ) : <p className="text-sm text-stone-500">{t("cust.no_address")}</p>}
    </Card>
  );
}

function NoteCard({ c, edit, save, saving }: { c: Customer; edit: boolean; save: (n: string) => void; saving: boolean }) {
  const { t } = useI18n();
  const [note, setNote] = useState(c.note);
  useEffect(() => setNote(c.note), [c.note]);
  return (
    <Card title={t("cust.notes")}>
      {edit ? (
        <div className="space-y-2">
          <Textarea rows={3} value={note} onChange={(e) => setNote(e.target.value)} placeholder={t("cust.notes_placeholder")} />
          {note !== c.note && <div className="flex justify-end gap-2"><Button onClick={() => setNote(c.note)}>{t("common.discard")}</Button><Button variant="primary" loading={saving} onClick={() => save(note)}>{t("common.save")}</Button></div>}
        </div>
      ) : <p className="whitespace-pre-wrap text-sm text-stone-600">{c.note || "—"}</p>}
    </Card>
  );
}

function TaxCard({ c, edit, save }: { c: Customer; edit: boolean; save: (b: Record<string, unknown>) => void }) {
  const { t } = useI18n();
  return (
    <Card title={t("cust.tax")}>
      <div className="space-y-2 text-sm">
        <label className="flex items-center gap-2"><input type="checkbox" disabled={!edit} checked={c.tax_exempt} onChange={(e) => save({ tax_exempt: e.target.checked })} />{t("cust.tax_exempt")}</label>
        {c.tax_exempt && (edit
          ? <TagsInput value={c.tax_exemptions} onChange={(v) => save({ tax_exemptions: v })} placeholder={t("cust.exemption_codes")} />
          : <div className="flex flex-wrap gap-1">{c.tax_exemptions.map((x) => <Badge key={x}>{x}</Badge>)}</div>)}
      </div>
    </Card>
  );
}

function CustomerMetafields({ customerId, edit }: { customerId: string; edit: boolean }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const defs = useQuery({
    queryKey: ["store", id, "metafield-definitions", "customer"], enabled: !!id,
    queryFn: () => api<{ data: Definition[] }>(storePath(id!, "/metafield-definitions?owner_type=customer")),
  });
  const values = useQuery({
    queryKey: ["store", id, "metafields", "customer", customerId], enabled: !!id && (defs.data?.data.length ?? 0) > 0,
    queryFn: () => api<{ data: Metafield[] }>(storePath(id!, `/metafields?owner_type=customer&owner_id=${customerId}`)),
  });
  const [base, setBase] = useState<MetaDrafts>({});
  const [drafts, setDrafts] = useState<MetaDrafts>({});
  useEffect(() => {
    if (!defs.data || !values.data) return;
    const byKey = new Map(values.data.data.map((m) => [`${m.namespace}.${m.key}`, m]));
    const d: MetaDrafts = {};
    for (const def of defs.data.data) d[metaKey(def)] = draftOf(def.type, byKey.get(metaKey(def))?.value);
    setBase(d);
    setDrafts(d);
  }, [defs.data, values.data]);
  const save = useMutation({
    mutationFn: () => {
      const changed = (defs.data?.data ?? []).filter((d) => drafts[metaKey(d)] !== base[metaKey(d)]);
      return api(storePath(id!, "/metafields"), {
        method: "PUT",
        body: { owner_type: "customer", owner_id: customerId, metafields: changed.map((d) => ({ namespace: d.namespace, key: d.key, value: toValue(d.type, drafts[metaKey(d)] ?? "") })) },
      });
    },
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["store", id, "metafields", "customer", customerId] }); toast(t("common.saved")); },
    onError: (e) => toast(e.message, true),
  });
  if (!defs.data?.data.length) return null;
  const dirty = JSON.stringify(base) !== JSON.stringify(drafts);
  return (
    <div className="space-y-2">
      <fieldset disabled={!edit}><MetafieldsCard definitions={defs.data.data} drafts={drafts} onChange={setDrafts} /></fieldset>
      {dirty && <div className="flex justify-end gap-2"><Button onClick={() => setDrafts(base)}>{t("common.discard")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></div>}
    </div>
  );
}

type Dup = Customer & { reasons: string[] };

function Duplicates({ c, onMerge }: { c: Customer; onMerge: (id: string) => void }) {
  const { t } = useI18n();
  const { id, handle, can } = useStore();
  const dups = useQuery({
    queryKey: ["store", id, "customers", "duplicates", c.id], enabled: !!id && !c.pii_masked,
    queryFn: () => api<{ data: Dup[] }>(storePath(id!, `/customers/${c.id}/duplicates`)).then((r) => r.data),
  });
  if (!dups.data?.length) return null;
  return (
    <Card title={t("cust.duplicates")}>
      <p className="mb-3 text-sm text-stone-600">{t("cust.duplicates_hint")}</p>
      <ul className="space-y-2">
        {dups.data.map((d) => (
          <li key={d.id} className="flex items-center gap-2 rounded-lg border border-stone-200 p-2 text-sm">
            <div className="min-w-0 flex-1">
              <Link to="/store/$handle/customers/$customerId" params={{ handle, customerId: d.id }} className="block truncate font-medium hover:underline">{d.display_name}</Link>
              <div className="truncate text-xs text-stone-500">{d.reasons.map((r) => t(`cust.dup.${r}` as Key)).join(" · ")}</div>
            </div>
            {can("customers.delete") && <Button onClick={() => onMerge(d.id)}>{t("merge.action")}</Button>}
          </li>
        ))}
      </ul>
    </Card>
  );
}

function PrivacyCard({ customerId }: { customerId: string }) {
  const { t, relative } = useI18n();
  const { id, can } = useStore();
  const reqs = useQuery({
    queryKey: ["store", id, "privacy", customerId], enabled: !!id,
    queryFn: () => api<{ data: PrivacyRequest[] }>(storePath(id!, `/privacy-requests?customer_id=${customerId}`)).then((r) => r.data),
    refetchInterval: (q) => (q.state.data?.some((r) => r.status === "processing") ? 3000 : false),
  });
  if (!reqs.data?.length) return null;
  const download = async (r: PrivacyRequest) => {
    const { url } = await api<{ url: string }>(storePath(id!, `/privacy-requests/${r.id}/download`));
    location.assign(url);
  };
  return (
    <Card title={t("privacy.title")}>
      <ul className="space-y-2 text-sm">
        {reqs.data.map((r) => (
          <li key={r.id} className="flex items-center gap-2">
            <div className="min-w-0 flex-1">
              <div className="font-medium">{t(`privacy.kind.${r.kind}` as Key)}</div>
              <div className="text-xs text-stone-500">{t(`privacy.status.${r.status}` as Key)} · {relative(r.requested_at)}</div>
            </div>
            {r.has_file && can("customers.export") && <Button variant="plain" onClick={() => download(r)}><Download className="size-4" /></Button>}
          </li>
        ))}
      </ul>
    </Card>
  );
}

// ---------- timeline ----------

function verbText(e: TimelineEntry, t: (k: Key, v?: Record<string, string | number>) => string): string {
  const m = /^marketing\.(email|sms|whatsapp)\.(\w+)$/.exec(e.verb);
  if (m) return t("tl.marketing", { channel: t(`cust.channel.${m[1]}` as Key), state: t(`cust.sub.${m[2]}` as Key) });
  const k = `tl.${e.verb}` as Key;
  const s = t(k, { name: String(e.data.source_name ?? "") });
  return s === k ? e.verb : s;
}

function Timeline({ customerId, canComment }: { customerId: string; canComment: boolean }) {
  const { t, relative, date } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "customer-timeline", customerId];
  const list = useInfiniteQuery({
    queryKey: key, enabled: !!id, initialPageParam: "",
    queryFn: ({ pageParam }) => api<PageT<TimelineEntry>>(storePath(id!, `/customers/${customerId}/timeline${pageParam ? `?after=${pageParam}` : ""}`)),
    getNextPageParam: (last) => (last.page_info.has_next_page ? last.page_info.end_cursor : undefined),
  });
  const [body, setBody] = useState("");
  const [editing, setEditing] = useState<{ id: string; body: string } | null>(null);
  const post = useMutation({
    mutationFn: () => api(storePath(id!, `/customers/${customerId}/comments`), { body: { body } }),
    onSuccess: () => { setBody(""); qc.invalidateQueries({ queryKey: key }); },
    onError: (e) => toast(e.message, true),
  });
  const update = useMutation({
    mutationFn: (e: { id: string; body: string }) => api(storePath(id!, `/customers/${customerId}/comments/${e.id}`), { method: "PATCH", body: { body: e.body } }),
    onSuccess: () => { setEditing(null); qc.invalidateQueries({ queryKey: key }); },
    onError: (e) => toast(e.message, true),
  });
  const remove = useMutation({
    mutationFn: (cid: string) => api(storePath(id!, `/customers/${customerId}/comments/${cid}`), { method: "DELETE" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: key }),
    onError: (e) => toast(e.message, true),
  });
  const rows = list.data?.pages.flatMap((p) => p.data) ?? [];
  const days = new Map<string, TimelineEntry[]>();
  for (const e of rows) {
    const d = date(e.created_at);
    days.set(d, [...(days.get(d) ?? []), e]);
  }
  return (
    <section>
      <h2 className="mb-3 text-base font-semibold">{t("cust.timeline")}</h2>
      {canComment && (
        <div className="surface mb-4 p-3">
          <Textarea rows={2} value={body} onChange={(e) => setBody(e.target.value)} placeholder={t("cust.comment_placeholder")} className="border-0 px-0 shadow-none focus:ring-0" />
          <div className="mt-2 flex items-center justify-between border-t border-stone-100 pt-2">
            <span className="text-xs text-stone-500">{t("cust.comment_hint")}</span>
            <Button variant="primary" disabled={!body.trim()} loading={post.isPending} onClick={() => post.mutate()}>{t("cust.post")}</Button>
          </div>
        </div>
      )}
      {list.isPending ? <Skeleton lines={4} /> : (
        <ol className="space-y-5">
          {[...days].map(([day, entries]) => (
            <li key={day}>
              <div className="mb-2 text-xs font-medium text-stone-500">{day}</div>
              <ol className="relative space-y-3 border-s border-stone-200 ps-5">
                {entries.map((e) => (
                  <li key={e.id} className="relative">
                    <span className={cx("absolute -start-[25px] top-1.5 size-2.5 rounded-full ring-4 ring-stone-50", e.kind === "comment" ? "bg-blue-600" : "bg-stone-300")} />
                    {e.kind === "comment" ? (
                      <div className="surface p-3 text-sm">
                        <div className="mb-1 flex items-center gap-2 text-xs text-stone-500">
                          <MessageSquare className="size-3.5" /><span className="font-medium text-stone-700">{e.author.name || t("cust.staff")}</span>
                          <span>{relative(e.created_at)}{e.edited_at && ` · ${t("cust.edited")}`}</span>
                          <div className="flex-1" />
                          {e.editable && editing?.id !== e.id && (
                            <>
                              <button type="button" className="hover:text-stone-900" onClick={() => setEditing({ id: e.id, body: e.message })}>{t("common.edit")}</button>
                              <button type="button" className="hover:text-red-700" onClick={async () => (await confirmDialog({ title: t("cust.delete_comment"), confirmLabel: t("common.delete"), tone: "critical" })) && remove.mutate(e.id)}>{t("common.delete")}</button>
                            </>
                          )}
                        </div>
                        {editing?.id === e.id ? (
                          <div className="space-y-2">
                            <Textarea rows={2} value={editing.body} onChange={(ev) => setEditing({ id: e.id, body: ev.target.value })} />
                            <div className="flex justify-end gap-2"><Button onClick={() => setEditing(null)}>{t("common.cancel")}</Button><Button variant="primary" loading={update.isPending} onClick={() => update.mutate(editing)}>{t("common.save")}</Button></div>
                          </div>
                        ) : <p className="whitespace-pre-wrap">{e.message}</p>}
                      </div>
                    ) : (
                      <div className="flex items-baseline justify-between gap-3 text-sm">
                        <span className="text-stone-700">{verbText(e, t)}{e.author.type === "user" && e.author.name && <span className="text-stone-500"> · {e.author.name}</span>}</span>
                        <span className="shrink-0 text-xs text-stone-400">{new Date(e.created_at).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" })}</span>
                      </div>
                    )}
                  </li>
                ))}
              </ol>
            </li>
          ))}
        </ol>
      )}
      {list.hasNextPage && <div className="mt-3"><Button variant="plain" onClick={() => list.fetchNextPage()} loading={list.isFetchingNextPage}>{t("products.load_more")}</Button></div>}
    </section>
  );
}

// ---------- modals ----------

function ContactModal({ c, onClose, onSaved }: { c: Customer; onClose: () => void; onSaved: (c: Customer) => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const [f, setF] = useState({ first_name: c.first_name, last_name: c.last_name, email: c.email ?? "", phone: c.phone ?? "", locale: c.locale });
  const save = useMutation({
    mutationFn: () => api<Customer>(storePath(id!, `/customers/${c.id}`), { method: "PATCH", body: { ...f, version: c.version } }),
    onSuccess: onSaved,
  });
  const err = save.error;
  return (
    <Modal open variant="sheet" title={t("cust.edit_contact")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></>}>
      {err && !fieldError(err, "email") && !fieldError(err, "phone") && <Banner tone="critical">{err.message}</Banner>}
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("cust.first_name")}><Input autoFocus value={f.first_name} onChange={(e) => setF({ ...f, first_name: e.target.value })} /></Field>
        <Field label={t("cust.last_name")}><Input value={f.last_name} onChange={(e) => setF({ ...f, last_name: e.target.value })} /></Field>
      </div>
      <Field label={t("cust.email")} error={fieldError(err, "email")}><Input type="email" dir="ltr" value={f.email} onChange={(e) => setF({ ...f, email: e.target.value })} /></Field>
      <Field label={t("cust.phone")} hint={t("cust.phone_hint")} error={fieldError(err, "phone")}><Input type="tel" dir="ltr" value={f.phone} onChange={(e) => setF({ ...f, phone: e.target.value })} /></Field>
      <Field label={t("cust.language")}>
        <Select value={f.locale} onChange={(e) => setF({ ...f, locale: e.target.value })}>
          <option value="">{t("cust.language_store")}</option><StoreLanguageOptions />
        </Select>
      </Field>
    </Modal>
  );
}

function AddressesModal({ c, onClose }: { c: Customer; onClose: () => void }) {
  const { t, locale } = useI18n();
  const { id, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [editing, setEditing] = useState<Address | null>(c.addresses?.length ? null : emptyAddress(summary.data?.country ?? "QA"));
  const addrs = useQuery({
    queryKey: ["store", id, "customers", "one", c.id], enabled: !!id, initialData: c,
    queryFn: () => api<Customer>(storePath(id!, `/customers/${c.id}`)),
  });
  const refresh = () => qc.invalidateQueries({ queryKey: ["store", id, "customers", "one", c.id] });
  const save = useMutation({
    mutationFn: (a: Address) => a.id
      ? api(storePath(id!, `/customers/${c.id}/addresses/${a.id}`), { method: "PATCH", body: addressBody(a) })
      : api(storePath(id!, `/customers/${c.id}/addresses`), { body: addressBody(a) }),
    onSuccess: () => { setEditing(null); refresh(); },
  });
  const act = useMutation({
    mutationFn: ({ a, path, method = "POST" }: { a: Address; path: string; method?: string }) => api(storePath(id!, `/customers/${c.id}/addresses/${a.id}${path}`), { method }),
    onSuccess: refresh,
    onError: (e) => toast(e.message, true),
  });
  const list = addrs.data?.addresses ?? [];
  return (
    <Modal open variant="sheet" title={editing ? (editing.id ? t("cust.edit_address") : t("cust.add_address")) : t("cust.addresses")} onClose={onClose}
      footer={editing ? <><Button onClick={() => (list.length ? setEditing(null) : onClose())}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate(editing)}>{t("common.save")}</Button></>
        : <Button onClick={onClose}>{t("product.done")}</Button>}>
      {editing ? (
        <>
          {save.error && !(("errors" in save.error) && (save.error as { errors: unknown[] }).errors.length) && <Banner tone="critical">{save.error.message}</Banner>}
          <AddressForm value={editing} onChange={setEditing} error={save.error} />
          {!editing.is_default && list.length > 0 && <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={!!(editing as Address & { default?: boolean }).default}
            onChange={(e) => setEditing({ ...editing, default: e.target.checked } as Address)} />{t("cust.make_default")}</label>}
        </>
      ) : (
        <div className="space-y-2">
          {list.map((a) => <AddressRow key={a.id} a={a} locale={locale}
            onEdit={() => setEditing(a)}
            onDefault={() => act.mutate({ a, path: "/default" })}
            onDelete={async () => (await confirmDialog({ title: t("cust.delete_address"), confirmLabel: t("common.delete"), tone: "critical" })) && act.mutate({ a, path: "", method: "DELETE" })} />)}
          <Button onClick={() => setEditing(emptyAddress(summary.data?.country ?? "QA"))}><Plus className="size-4" />{t("cust.add_address")}</Button>
        </div>
      )}
    </Modal>
  );
}

function AddressRow({ a, locale, onEdit, onDefault, onDelete }: { a: Address; locale: string; onEdit: () => void; onDefault: () => void; onDelete: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const schema = useAddressSchema(id, a.country_code);
  return (
    <div className="flex gap-3 rounded-lg border border-stone-200 p-3 text-sm">
      <div className="min-w-0 flex-1 space-y-0.5">
        {a.is_default && <Badge tone="info">{t("cust.default")}</Badge>}
        {addressLines(a, schema.data, locale).map((l, i) => <div key={i}>{l}</div>)}
      </div>
      <div className="flex shrink-0 flex-col items-end gap-1">
        <Button variant="plain" onClick={onEdit}>{t("common.edit")}</Button>
        {!a.is_default && <Button variant="plain" onClick={onDefault}>{t("cust.make_default")}</Button>}
        <Button variant="plain" className="text-red-700" onClick={onDelete}>{t("common.delete")}</Button>
      </div>
    </div>
  );
}

type ConsentRecord = { id: string; channel: string; state: string; opt_in_level: string; source: string; actor: string; ip?: string; created_at: string };

function ConsentsModal({ customerId, onClose }: { customerId: string; onClose: () => void }) {
  const { t, date } = useI18n();
  const { id } = useStore();
  const q = useQuery({
    queryKey: ["store", id, "customers", "consents", customerId], enabled: !!id,
    queryFn: () => api<{ data: ConsentRecord[] }>(storePath(id!, `/customers/${customerId}/consents`)).then((r) => r.data),
  });
  return (
    <Modal open title={t("cust.consent_history")} onClose={onClose} footer={<Button onClick={onClose}>{t("product.done")}</Button>}>
      {q.isPending ? <Skeleton /> : !q.data?.length ? <p className="text-sm text-stone-500">{t("cust.no_consents")}</p> : (
        <table className="w-full text-sm">
          <thead className="text-xs text-stone-500"><tr><th className="py-1 text-start font-medium">{t("cust.when")}</th><th className="py-1 text-start font-medium">{t("cust.change")}</th><th className="py-1 text-start font-medium">{t("cust.source")}</th></tr></thead>
          <tbody className="divide-y divide-stone-100">
            {q.data.map((r) => (
              <tr key={r.id}>
                <td className="py-2 pe-3 text-stone-500">{date(r.created_at, { dateStyle: "medium", timeStyle: "short" })}</td>
                <td className="py-2 pe-3">{t(`cust.channel.${r.channel}` as Key)}: {t(`cust.sub.${r.state}` as Key)}</td>
                <td className="py-2 text-stone-600">{t(`cust.src.${r.source}` as Key)}{r.actor && ` · ${r.actor}`}{r.ip && <span className="block text-xs text-stone-400" dir="ltr">{r.ip}</span>}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </Modal>
  );
}


// The customer's latest orders (the latest is shown expanded; we list
// the last five with badges and link to the filtered index).
function CustomerOrders({ customerId }: { customerId: string }) {
  const { t, money, date } = useI18n();
  const { id, handle, can } = useStore();
  const navigate = useNavigate();
  const q = useQuery({ queryKey: ["store", id, "orders", "list", "customer", customerId], enabled: !!id && can("orders.view"),
    queryFn: () => api<PageT<OrderSummary>>(storePath(id!, `/orders?limit=5&customer_id=${customerId}`)).then((r) => r.data) });
  if (!can("orders.view")) return null;
  return (
    <Card title={t("cust.orders")}>
      {q.isPending ? <Skeleton lines={3} /> : !q.data?.length ? (
        <EmptyState icon={<ShoppingBag className="size-5" />} title={t("cust.no_orders")} body={t("cust.no_orders_body")} />
      ) : (
        <ul className="-mx-5 -mb-5 divide-y divide-stone-100 border-t border-stone-100">
          {q.data.map((o) => (
            <li key={o.id}>
              <button type="button" className="flex w-full flex-wrap items-center gap-x-3 gap-y-1 px-5 py-3 text-start text-sm hover:bg-stone-50"
                onClick={() => navigate({ to: "/store/$handle/orders/$orderId", params: { handle, orderId: o.id } })}>
                <span className="font-semibold" dir="ltr">{o.name}</span>
                <span className="text-stone-500">{date(o.processed_at)}</span>
                <PaymentBadge s={o.financial_status} /><FulfillmentBadge s={o.fulfillment_status} />
                <span className="ms-auto font-medium">{money(Number(o.total), o.currency)}</span>
              </button>
            </li>
          ))}
        </ul>
      )}
    </Card>
  );
}

// The store's languages, each named in itself.
function StoreLanguageOptions() {
  const { summary } = useStore();
  return <>{(summary.data?.enabled_locales ?? ["en"]).map((l) => <option key={l} value={l}>{languageName(l)}</option>)}</>;
}
