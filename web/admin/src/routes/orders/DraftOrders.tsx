import { useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { FileText, Link2, Package, Send, Pencil, Plus, Search, Trash2, X } from "lucide-react";
import { api, isAuthPrompt, newKey, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { addressBody, addressLines, emptyAddress, useAddressSchema, type Address, type Customer } from "../../lib/customers";
import type { DiscountInput, DraftLineInput, DraftOrder, DraftSummary, Order } from "../../lib/orders";
import { Badge, Banner, Button, Card, confirmDialog, cx, EmptyState, ErrorState, Field, fieldError, Input, Modal, Page, SegmentedViews, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { MenuButton } from "../../components/FilterPill";
import { TagsInput } from "../../components/TagsInput";
import { AddressForm } from "../../components/AddressForm";
import { ItemPicker } from "../inventory/ItemPicker";
import { useDebounced } from "../products/ProductList";
import type { Key } from "../../locales/en";

const statuses = ["", "open", "invoice_sent", "completed"] as const;

// Orders > Manual orders — orders taken by phone or WhatsApp.
export function DraftOrderList() {
  const { t, money, date } = useI18n();
  const { id, handle, can } = useStore();
  const navigate = useNavigate();
  const [status, setStatus] = useState("");
  const [text, setText] = useState("");
  const q = useDebounced(text);
  const list = useQuery({
    queryKey: ["store", id, "drafts", status, q], enabled: !!id,
    queryFn: () => api<{ data: DraftSummary[]; total: number }>(storePath(id!, `/draft-orders?limit=100&status=${status}&q=${encodeURIComponent(q)}`)),
  });
  const create = can("orders.create") && <Link to="/store/$handle/orders/manual/$draftId" params={{ handle, draftId: "new" }}><Button variant="primary">{t("draft.create")}</Button></Link>;
  if (list.isSuccess && list.data.total === 0 && !status && !q) {
    return <Page title={t("draft.title")} actions={create}><Card><EmptyState icon={<FileText className="size-5" />} title={t("draft.empty_title")} body={t("draft.empty_body")} action={create} /></Card></Page>;
  }
  return (
    <Page title={t("draft.title")} actions={create}>
      <Card className="overflow-hidden">
        <div className="-m-5">
          <div className="border-b border-line p-4">
            <SegmentedViews label={t("nav.drafts")} value={status} onChange={setStatus}
              items={statuses.map((s) => ({ value: s, label: t(`draft.tab.${s || "all"}` as Key) }))} />
          </div>
          <div className="border-b border-stone-200 p-3"><Input type="search" placeholder={t("draft.search")} value={text} onChange={(e) => setText(e.target.value)} /></div>
          {list.isPending ? <div className="p-4"><Skeleton lines={5} /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} /></div> : list.data.data.length === 0 ? (
            <p className="p-8 text-center text-sm text-stone-500">{t("draft.none")}</p>
          ) : (
            <div className="overflow-x-auto"><table className="data-table w-full text-sm">
              <thead className="hidden bg-stone-50 text-xs text-stone-500 md:table-header-group">
                <tr>
                  <th className="px-4 py-2 text-start font-medium">{t("draft.col.draft")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("draft.col.date")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("draft.col.customer")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("draft.col.status")}</th>
                  <th className="px-4 py-2 text-end font-medium">{t("draft.col.total")}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-line">
                {list.data.data.map((d) => (
                  <tr key={d.id} className="cursor-pointer hover:bg-stone-50" onClick={() => navigate({ to: "/store/$handle/orders/manual/$draftId", params: { handle, draftId: d.id } })}>
                    <td className="px-4 py-2.5 font-semibold" dir="ltr">{d.name}</td>
                    <td className="px-3 py-2.5 text-stone-600">{date(d.updated_at, { dateStyle: "medium", timeStyle: "short" })}</td>
                    <td className="max-w-48 truncate px-3 py-2.5">{d.customer?.name || d.email || <span className="text-stone-400">—</span>}</td>
                    <td className="px-3 py-2.5">{d.status === "completed" ? <Badge>{t("draft.completed")} · <span dir="ltr">{d.order_name}</span></Badge> : d.status === "invoice_sent" ? <Badge tone="warning">{t("draft.invoice_sent")}</Badge> : <Badge tone="info">{t("draft.open")}</Badge>}</td>
                    <td className="px-4 py-2.5 text-end">{money(Number(d.total), d.currency)}</td>
                  </tr>
                ))}
              </tbody>
            </table></div>
          )}
        </div>
      </Card>
    </Page>
  );
}

type Form = {
  version: number; customer_id: string | null; email: string; phone: string; lines: DraftLineInput[]; discount: DiscountInput | null;
  shipping: { title: string; price: string } | null; shipping_address: Address | null; billing_address: Address | null;
  tax_exempt: boolean; note: string; tags: string[];
};

const blank: Form = { version: 0, customer_id: null, email: "", phone: "", lines: [], discount: null, shipping: null, shipping_address: null,
  billing_address: null, tax_exempt: false, note: "", tags: [] };

function body(f: Form) {
  return { ...f, shipping_address: f.shipping_address && addressBody(f.shipping_address), billing_address: f.billing_address && addressBody(f.billing_address) };
}

function formOf(d: DraftOrder): Form {
  return {
    version: d.version, customer_id: d.customer?.id ?? null, email: d.email, phone: d.phone, discount: d.discount, shipping: d.shipping,
    shipping_address: d.shipping_address, billing_address: d.billing_address, tax_exempt: d.tax_exempt, note: d.note, tags: d.tags,
    lines: d.lines.map((l) => l.custom
      ? { quantity: l.quantity, custom: { title: l.title, price: l.price, taxable: l.taxable, requires_shipping: l.requires_shipping }, ...(l.discount ? { discount: l.discount } : {}) }
      : { variant_id: l.variant_id!, quantity: l.quantity, ...(l.discount ? { discount: l.discount } : {}) }),
  };
}

export function DraftOrderEditor() {
  const { t, money } = useI18n();
  const { id, handle, can, summary } = useStore();
  const { draftId } = useParams({ strict: false }) as { draftId: string };
  const isNew = draftId === "new";
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const saved = useQuery({ queryKey: ["store", id, "drafts", "one", draftId], enabled: !!id && !isNew,
    queryFn: () => api<DraftOrder>(storePath(id!, `/draft-orders/${draftId}`)) });
  const [f, setF] = useState<Form | null>(isNew ? blank : null);
  const [base, setBase] = useState<string>(JSON.stringify(blank));
  useEffect(() => {
    if (saved.data) { const v = formOf(saved.data); setF(v); setBase(JSON.stringify(v)); }
  }, [saved.data]);
  const [modal, setModal] = useState<"" | "products" | "custom" | "discount" | "shipping" | "address" | { line: number }>("");
  const dirty = !!f && JSON.stringify(f) !== base;
  const calcInput = useDebounced(f ? JSON.stringify(body(f)) : "", 250);
  const calc = useQuery({
    queryKey: ["store", id, "drafts", "calc", calcInput], enabled: !!id && !!calcInput, retry: false, placeholderData: (p) => p,
    queryFn: () => api<DraftOrder>(storePath(id!, "/draft-orders/calculate"), { body: JSON.parse(calcInput) }),
  });
  const save = useMutation({
    mutationFn: (v: Form) => isNew
      ? api<DraftOrder>(storePath(id!, "/draft-orders"), { body: body(v), headers: { "Idempotency-Key": newKey() } })
      : api<DraftOrder>(storePath(id!, `/draft-orders/${draftId}`), { method: "PUT", body: body(v) }),
    onSuccess: (d) => {
      qc.setQueryData(["store", id, "drafts", "one", d.id], d);
      qc.invalidateQueries({ queryKey: ["store", id, "drafts"] });
      const v = formOf(d); setF(v); setBase(JSON.stringify(v));
      if (isNew) navigate({ to: "/store/$handle/orders/manual/$draftId", params: { handle, draftId: d.id }, replace: true });
    },
    onError: (e) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const complete = useMutation({
    mutationFn: async (pending: boolean) => {
      let did = draftId;
      if (isNew || dirty) did = (await save.mutateAsync(f!)).id;
      return api<Order>(storePath(id!, `/draft-orders/${did}/complete`), { body: { payment_pending: pending }, headers: { "Idempotency-Key": newKey() } });
    },
    onSuccess: (o) => {
      qc.invalidateQueries({ queryKey: ["store", id, "drafts"] });
      qc.invalidateQueries({ queryKey: ["store", id, "orders"] });
      toast(t("draft.order_created", { name: o.name }));
      navigate({ to: "/store/$handle/orders/$orderId", params: { handle, orderId: o.id } });
    },
    onError: (e) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  // The payment link (saved first: the buyer pays what's saved).
  const savedId = async () => (isNew || dirty ? (await save.mutateAsync(f!)).id : draftId);
  const copyLink = useMutation({
    mutationFn: async () => api<DraftOrder>(storePath(id!, `/draft-orders/${await savedId()}/payment-link`), { method: "POST" }),
    onSuccess: async (d) => {
      qc.setQueryData(["store", id, "drafts", "one", d.id], d);
      try { await navigator.clipboard.writeText(d.invoice_url ?? ""); toast(t("draft.link_copied")); } catch { toast(d.invoice_url ?? ""); }
    },
    onError: (e) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const [invoiceOpen, setInvoiceOpen] = useState(false);
  const sendInvoice = useMutation({
    mutationFn: async (message: string) => api<DraftOrder>(storePath(id!, `/draft-orders/${await savedId()}/send-invoice`), { body: { message } }),
    onSuccess: (d) => {
      qc.setQueryData(["store", id, "drafts", "one", d.id], d);
      qc.invalidateQueries({ queryKey: ["store", id, "drafts"] });
      setInvoiceOpen(false);
      toast(t("draft.invoice_sent_toast"));
    },
    onError: (e) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const remove = useMutation({
    mutationFn: () => api(storePath(id!, `/draft-orders/${draftId}`), { method: "DELETE" }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["store", id, "drafts"] }); navigate({ to: "/store/$handle/orders/manual", params: { handle } }); },
    onError: (e) => toast(e.message, true),
  });

  const back = <Link to="/store/$handle/orders/manual" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200" aria-label={t("draft.title")}>←</Link>;
  if (saved.isError) return <Page title={t("draft.title")} back={back}><ErrorState error={saved.error} /></Page>;
  if (!f) return <Page title="…" back={back}><Card><Skeleton lines={6} /></Card></Page>;
  const done = saved.data?.status === "completed";
  const edit = can("orders.create") && !done;
  const v = calc.data;
  const cur = v?.currency ?? summary.data?.currency ?? "QAR";
  const m = (n: string | number) => money(Number(n), cur);
  const set = (p: Partial<Form>) => setF({ ...f, ...p });
  const setLine = (i: number, p: Partial<DraftLineInput>) => set({ lines: f.lines.map((l, j) => (j === i ? { ...l, ...p } : l)) });
  const title = isNew ? t("draft.new") : <span dir="ltr">{saved.data?.name}</span>;
  return (
    <Page sticky back={back} title={title} actions={!isNew && edit && (
      <Button variant="plain" aria-label={t("common.delete")} onClick={async () => {
        if (await confirmDialog({ title: t("draft.delete_title"), body: t("draft.delete_body"), tone: "critical", confirmLabel: t("common.delete") })) remove.mutate();
      }}><Trash2 className="size-4" /></Button>
    )}>
      {done && saved.data?.order_id && (
        <Banner tone="success" action={<Link to="/store/$handle/orders/$orderId" params={{ handle, orderId: saved.data.order_id }}><Button>{t("draft.view_order")}</Button></Link>}>
          {t("draft.completed_banner", { name: saved.data.order_name })}
        </Banner>
      )}
      {!done && saved.data?.invoice_sent_at && (
        <div className="mb-5"><Banner tone="info">{t("draft.invoice_sent_banner", { date: new Date(saved.data.invoice_sent_at).toLocaleString() })}</Banner></div>
      )}
      <div className="grid gap-5 lg:grid-cols-3">
        <div className="space-y-5 lg:col-span-2">
          <Card title={t("draft.products")} actions={edit && <Button variant="plain" onClick={() => setModal("custom")}><Plus className="size-4" />{t("draft.custom_item")}</Button>}>
            {edit && (
              <button type="button" onClick={() => setModal("products")} className="mb-3 flex w-full items-center gap-2 rounded-lg border border-stone-300 bg-white px-3 py-2 text-start text-sm text-stone-500 hover:bg-stone-50">
                <Search className="size-4" />{t("draft.search_products")}
              </button>
            )}
            {f.lines.length === 0 ? <p className="py-6 text-center text-sm text-stone-500">{t("draft.no_items")}</p> : (
              <ul className="-mx-5 divide-y divide-line border-t border-stone-100">
                {f.lines.map((l, i) => {
                  const pl = v?.lines[i];
                  return (
                    <li key={i} className="flex flex-wrap items-center gap-3 px-5 py-3 text-sm">
                      <div className="size-11 shrink-0 overflow-hidden rounded-md bg-stone-100 ring-1 ring-stone-200">
                        {pl?.image ? <img src={pl.image} alt="" className="size-full object-cover" /> : <Package className="m-3 size-5 text-stone-400" />}</div>
                      <div className="min-w-0 flex-1">
                        <div className={cx("truncate font-medium", pl?.missing && "text-red-700")}>{pl?.title ?? l.custom?.title ?? "…"}</div>
                        <div className="truncate text-xs text-stone-500">{[pl?.variant_title, pl?.sku && `SKU: ${pl.sku}`, l.custom && t("draft.custom")].filter(Boolean).join(" · ")}</div>
                        {pl?.available != null && pl.available < l.quantity && <div className="text-xs text-amber-700">{t("draft.low_stock", { n: pl.available })}</div>}
                        {edit ? (
                          <button type="button" className="text-xs text-blue-700 hover:underline" onClick={() => setModal({ line: i })}>
                            {pl && Number(pl.discount_amount) > 0 ? <>{m(pl.price)} · −{m(Number(pl.discount_amount) / l.quantity)}{l.discount?.title && ` (${l.discount.title})`}</> : m(pl?.price ?? l.custom?.price ?? 0)}
                          </button>
                        ) : <div className="text-xs text-stone-500">{m(pl?.price ?? 0)}</div>}
                      </div>
                      <Input type="number" min={1} className="w-20 text-end" aria-label={t("ord.qty")} value={l.quantity} disabled={!edit}
                        onChange={(e) => setLine(i, { quantity: Math.max(1, Number(e.target.value) || 1) })} />
                      <div className="w-24 text-end font-medium">{pl ? m(pl.total) : "…"}</div>
                      {edit && <Button variant="plain" aria-label={t("common.remove")} onClick={() => set({ lines: f.lines.filter((_, j) => j !== i) })}><X className="size-4" /></Button>}
                    </li>
                  );
                })}
              </ul>
            )}
          </Card>

          <Card title={t("draft.payment")}>
            {calc.isError && <div className="mb-3"><ErrorState error={calc.error} /></div>}
            <dl className="space-y-2 text-sm">
              <div className="flex justify-between"><dt>{t("ord.subtotal")}</dt><dd>{m(v?.subtotal ?? 0)}</dd></div>
              <div className="flex justify-between gap-3">
                <dt>{edit ? <button type="button" className="text-blue-700 hover:underline" onClick={() => setModal("discount")}>{f.discount ? t("draft.edit_discount") : t("draft.add_discount")}</button> : t("ord.discount")}</dt>
                <dd className="truncate text-stone-500">{f.discount?.title}</dd>
                <dd>{v && Number(v.order_discount) > 0 ? `−${m(v.order_discount)}` : "—"}</dd>
              </div>
              <div className="flex justify-between gap-3">
                <dt>{edit ? <button type="button" className="text-blue-700 hover:underline" onClick={() => setModal("shipping")}>{f.shipping ? t("draft.edit_shipping") : t("draft.add_shipping")}</button> : t("ord.shipping")}</dt>
                <dd className="truncate text-stone-500">{f.shipping?.title}</dd>
                <dd>{f.shipping ? m(v?.shipping_total ?? 0) : "—"}</dd>
              </div>
              <div className="flex justify-between gap-3">
                <dt>{v?.taxes_included ? t("ord.taxes_included") : t("ord.taxes")}</dt>
                <dd className="truncate text-stone-500">{f.tax_exempt ? t("draft.tax_exempt_short") : v?.tax_lines.map((l) => `${l.title} ${l.rate_percent}%`).join(", ")}</dd>
                <dd>{m(v?.tax ?? 0)}</dd>
              </div>
              <div className="flex justify-between border-t border-stone-200 pt-2 font-semibold"><dt>{t("ord.total")}</dt><dd>{m(v?.total ?? 0)}</dd></div>
            </dl>
            {edit && <label className="mt-3 flex items-center gap-2 text-sm"><input type="checkbox" checked={f.tax_exempt} onChange={(e) => set({ tax_exempt: e.target.checked })} />{t("draft.tax_exempt")}</label>}
            {edit && (
              <div className="-mx-5 -mb-5 mt-4 flex flex-wrap justify-end gap-2 border-t border-stone-100 px-5 py-3">
                <Button disabled={!dirty && !isNew} loading={save.isPending && !complete.isPending && !copyLink.isPending && !sendInvoice.isPending} onClick={() => save.mutate(f, { onSuccess: () => toast(t("draft.saved")) })}>{t("draft.save")}</Button>
                <Button disabled={f.lines.length === 0} loading={copyLink.isPending} onClick={() => copyLink.mutate()}><Link2 className="size-4" />{t("draft.copy_link")}</Button>
                <Button disabled={f.lines.length === 0} onClick={() => setInvoiceOpen(true)}><Send className="size-4" />{t("draft.send_invoice")}</Button>
                <MenuButton label={<span className="font-medium">{t("draft.collect_payment")} ▾</span>}>
                  {(close) => (
                    <>
                      {[["draft.mark_paid", false], ["draft.mark_pending", true]].map(([k, pending]) => (
                        <button key={k as string} type="button" role="menuitem" disabled={f.lines.length === 0} className="block w-full rounded-lg px-2 py-1.5 text-start text-sm hover:bg-stone-50 disabled:opacity-50"
                          onClick={async () => {
                            close();
                            if (await confirmDialog({ title: t(k as Key), body: t(pending ? "draft.mark_pending_body" : "draft.mark_paid_body", { amount: m(v?.total ?? 0) }), confirmLabel: t("draft.create_order") }))
                              complete.mutate(pending as boolean);
                          }}>{t(k as Key)}</button>
                      ))}
                    </>
                  )}
                </MenuButton>
              </div>
            )}
          </Card>
        </div>

        <div className="space-y-5">
          <CustomerPicker f={f} set={set} edit={edit} />
          <Card title={t("ord.shipping_address")} actions={edit && <Button variant="plain" aria-label={t("common.edit")} onClick={() => setModal("address")}><Pencil className="size-4" /></Button>}>
            <AddressView a={f.shipping_address} />
          </Card>
          <Card title={t("ord.notes")}>
            <Textarea rows={3} value={f.note} disabled={!edit} onChange={(e) => set({ note: e.target.value })} placeholder={t("draft.note_placeholder")} />
          </Card>
          <Card title={t("ord.tags")}>
            <TagsInput value={f.tags} onChange={(tags) => edit && set({ tags })} placeholder={t("ord.tags_placeholder")} />
          </Card>
        </div>
      </div>

      {modal === "products" && (
        <ItemPicker includeUntracked exclude={new Set()} onClose={() => setModal("")}
          onPick={(rows) => { set({ lines: [...f.lines, ...rows.map((r) => ({ variant_id: r.variant_id, quantity: 1 }))] }); setModal(""); }} />
      )}
      {modal === "custom" && <CustomItemModal onClose={() => setModal("")} onAdd={(l) => { set({ lines: [...f.lines, l] }); setModal(""); }} error={save.error} />}
      {modal === "discount" && <DiscountModal value={f.discount} currency={cur} onClose={() => setModal("")} onSave={(d) => { set({ discount: d }); setModal(""); }} />}
      {typeof modal === "object" && (
        <DiscountModal line value={f.lines[modal.line]?.discount ?? null} currency={cur} onClose={() => setModal("")}
          onSave={(d) => { setLine(modal.line, { discount: d ?? undefined }); setModal(""); }} />
      )}
      {modal === "shipping" && <ShippingModal value={f.shipping} onClose={() => setModal("")} onSave={(s) => { set({ shipping: s }); setModal(""); }} />}
      {modal === "address" && (
        <AddressModal value={f.shipping_address ?? emptyAddress(summary.data?.country ?? "QA")} onClose={() => setModal("")}
          onSave={(a) => { set({ shipping_address: a }); setModal(""); }} />
      )}
      {invoiceOpen && (
        <SendInvoiceModal to={[f.email, f.phone].filter(Boolean).join(" · ")} total={m(v?.total ?? 0)} busy={sendInvoice.isPending}
          onClose={() => setInvoiceOpen(false)} onSend={(msg) => sendInvoice.mutate(msg)} />
      )}
      {(save.error || complete.error) && !isAuthPrompt(save.error ?? complete.error) && fieldError(save.error ?? complete.error, "lines") && (
        <div className="mt-4"><Banner tone="critical">{fieldError(save.error ?? complete.error, "lines")}</Banner></div>
      )}
    </Page>
  );
}

function AddressView({ a }: { a: Address | null }) {
  const { t, locale } = useI18n();
  const { id } = useStore();
  const schema = useAddressSchema(id, a?.country_code ?? "");
  if (!a) return <p className="text-sm text-stone-500">{t("ord.no_address")}</p>;
  return <p className="text-sm text-stone-700">{addressLines(a, schema.data, locale).map((l, i) => <span key={i} className="block">{l}</span>)}</p>;
}

function CustomerPicker({ f, set, edit }: { f: Form; set: (p: Partial<Form>) => void; edit: boolean }) {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const [text, setText] = useState("");
  const q = useDebounced(text);
  const results = useQuery({ queryKey: ["store", id, "customers", "pick", q], enabled: !!id && q.length > 1,
    queryFn: () => api<{ data: Customer[] }>(storePath(id!, `/customers?limit=8&q=${encodeURIComponent(q)}`)).then((r) => r.data) });
  const current = useQuery({ queryKey: ["store", id, "customers", "one", f.customer_id], enabled: !!id && !!f.customer_id,
    queryFn: () => api<Customer>(storePath(id!, `/customers/${f.customer_id}`)) });
  const pick = (c: Customer) => {
    setText("");
    set({ customer_id: c.id, email: c.email ?? "", phone: c.phone ?? "", tax_exempt: c.tax_exempt, shipping_address: f.shipping_address ?? c.default_address });
  };
  return (
    <Card title={t("ord.customer")} actions={edit && f.customer_id && <Button variant="plain" aria-label={t("common.remove")} onClick={() => set({ customer_id: null })}><X className="size-4" /></Button>}>
      {f.customer_id ? (
        <div className="text-sm">
          <Link to="/store/$handle/customers/$customerId" params={{ handle, customerId: f.customer_id }} className="font-medium text-blue-700 hover:underline">
            {current.data?.display_name ?? "…"}</Link>
          {current.data && <div className="text-stone-500">{t("ord.customer_orders", { n: current.data.orders_count })}</div>}
        </div>
      ) : edit ? (
        <div className="relative">
          <Input type="search" placeholder={t("draft.search_customers")} value={text} onChange={(e) => setText(e.target.value)} />
          {q.length > 1 && results.data && (
            <ul className="absolute inset-x-0 z-20 mt-1 max-h-64 overflow-auto rounded-xl bg-white p-1 shadow-lg ring-1 ring-stone-200">
              {results.data.length === 0 && <li className="px-2 py-1.5 text-sm text-stone-500">{t("draft.no_customers")}</li>}
              {results.data.map((c) => (
                <li key={c.id}><button type="button" className="block w-full rounded-lg px-2 py-1.5 text-start text-sm hover:bg-stone-50" onClick={() => pick(c)}>
                  <div className="font-medium">{c.display_name}</div><div className="text-xs text-stone-500" dir="ltr">{c.email || c.phone}</div></button></li>
              ))}
            </ul>
          )}
        </div>
      ) : <p className="text-sm text-stone-500">{t("ord.no_customer")}</p>}
      <div className="mt-4 space-y-3">
        <Field label={t("ord.email")} optional><Input type="email" dir="ltr" disabled={!edit} value={f.email} onChange={(e) => set({ email: e.target.value })} /></Field>
        <Field label={t("ord.phone")} optional><Input type="tel" dir="ltr" disabled={!edit} value={f.phone} onChange={(e) => set({ phone: e.target.value })} /></Field>
      </div>
    </Card>
  );
}

function CustomItemModal({ onClose, onAdd, error }: { onClose: () => void; onAdd: (l: DraftLineInput) => void; error: unknown }) {
  const { t } = useI18n();
  const [v, setV] = useState({ title: "", price: "", quantity: 1, taxable: true, requires_shipping: true });
  return (
    <Modal open variant="sheet" title={t("draft.custom_item")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" disabled={!v.title.trim() || !v.price} onClick={() => onAdd({ quantity: v.quantity, custom: { title: v.title, price: v.price, taxable: v.taxable, requires_shipping: v.requires_shipping } })}>{t("draft.add")}</Button></>}>
      <div className="space-y-3 text-sm">
        <Field label={t("draft.item_name")} error={fieldError(error, "lines")}><Input autoFocus value={v.title} onChange={(e) => setV({ ...v, title: e.target.value })} /></Field>
        <div className="grid grid-cols-2 gap-3">
          <Field label={t("draft.price")}><Input inputMode="decimal" dir="ltr" value={v.price} onChange={(e) => setV({ ...v, price: e.target.value })} /></Field>
          <Field label={t("ord.qty")}><Input type="number" min={1} value={v.quantity} onChange={(e) => setV({ ...v, quantity: Math.max(1, Number(e.target.value) || 1) })} /></Field>
        </div>
        <label className="flex items-center gap-2"><input type="checkbox" checked={v.taxable} onChange={(e) => setV({ ...v, taxable: e.target.checked })} />{t("draft.taxable")}</label>
        <label className="flex items-center gap-2"><input type="checkbox" checked={v.requires_shipping} onChange={(e) => setV({ ...v, requires_shipping: e.target.checked })} />{t("draft.physical")}</label>
      </div>
    </Modal>
  );
}

function DiscountModal({ value, currency, line, onClose, onSave }: { value: DiscountInput | null; currency: string; line?: boolean; onClose: () => void; onSave: (d: DiscountInput | null) => void }) {
  const { t } = useI18n();
  const [d, setD] = useState<DiscountInput>(value ?? { type: "percentage", value: "", title: "" });
  return (
    <Modal open title={line ? t("draft.line_discount") : t("draft.add_discount")} onClose={onClose}
      footer={<>{value && <Button variant="critical" onClick={() => onSave(null)}>{t("draft.remove_discount")}</Button>}<div className="flex-1" />
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" disabled={!d.value} onClick={() => onSave(d)}>{t("draft.apply")}</Button></>}>
      <div className="space-y-3">
        <div className="grid grid-cols-2 gap-3">
          <Field label={t("draft.discount_type")}>
            <Select value={d.type} onChange={(e) => setD({ ...d, type: e.target.value as DiscountInput["type"] })}>
              <option value="percentage">{t("draft.percentage")}</option>
              <option value="fixed_amount">{line ? t("draft.amount_per_item", { currency }) : t("draft.amount", { currency })}</option>
            </Select>
          </Field>
          <Field label={t("draft.value")}><Input inputMode="decimal" dir="ltr" autoFocus value={d.value} onChange={(e) => setD({ ...d, value: e.target.value })} /></Field>
        </div>
        <Field label={t("draft.reason")} hint={t("draft.reason_hint")} optional><Input value={d.title} onChange={(e) => setD({ ...d, title: e.target.value })} /></Field>
      </div>
    </Modal>
  );
}

function ShippingModal({ value, onClose, onSave }: { value: { title: string; price: string } | null; onClose: () => void; onSave: (s: { title: string; price: string } | null) => void }) {
  const { t } = useI18n();
  const [s, setS] = useState(value ?? { title: "", price: "" });
  return (
    <Modal open variant="sheet" title={t("draft.shipping")} onClose={onClose}
      footer={<>{value && <Button variant="critical" onClick={() => onSave(null)}>{t("draft.remove_shipping")}</Button>}<div className="flex-1" />
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" disabled={!s.title.trim() || s.price === ""} onClick={() => onSave(s)}>{t("draft.apply")}</Button></>}>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("draft.rate_name")}><Input autoFocus value={s.title} placeholder={t("draft.rate_placeholder")} onChange={(e) => setS({ ...s, title: e.target.value })} /></Field>
        <Field label={t("draft.price")}><Input inputMode="decimal" dir="ltr" value={s.price} placeholder="0.00" onChange={(e) => setS({ ...s, price: e.target.value })} /></Field>
      </div>
    </Modal>
  );
}

function AddressModal({ value, onClose, onSave }: { value: Address; onClose: () => void; onSave: (a: Address) => void }) {
  const { t } = useI18n();
  const [a, setA] = useState(value);
  return (
    <Modal open variant="sheet" title={t("ord.shipping_address")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" onClick={() => onSave(a)}>{t("draft.apply")}</Button></>}>
      <AddressForm value={a} onChange={setA} />
    </Modal>
  );
}

// "Send invoice": the payment link by email (and WhatsApp when connected).
function SendInvoiceModal({ to, total, busy, onClose, onSend }: { to: string; total: string; busy: boolean; onClose: () => void; onSend: (message: string) => void }) {
  const { t } = useI18n();
  const [msg, setMsg] = useState("");
  return (
    <Modal open title={t("draft.send_invoice")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={busy} disabled={!to} onClick={() => onSend(msg)}>{t("draft.send")}</Button></>}>
      <div className="space-y-4 text-sm">
        {to ? <p>{t("draft.invoice_to", { to })}</p> : <Banner tone="warning">{t("draft.invoice_no_contact")}</Banner>}
        <p className="text-stone-600">{t("draft.invoice_help", { total })}</p>
        <Field label={t("draft.invoice_message")}>
          <Textarea rows={4} maxLength={1000} value={msg} onChange={(e) => setMsg(e.target.value)} placeholder={t("draft.invoice_message_placeholder")} />
        </Field>
      </div>
    </Modal>
  );
}
