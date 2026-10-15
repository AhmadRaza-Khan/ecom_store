import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, download, newKey, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { currencies } from "../../lib/countries";
import { useLocations, variantLabel, type DocLine } from "../../lib/inventory";
import { Badge, Banner, Button, Card, confirmDialog, EmptyState, ErrorState, Field, Input, Modal, Page, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { ItemPicker } from "./ItemPicker";
import { statusTone } from "./Transfers";
import type { Key } from "../../locales/en";

type PO = {
  id: string; name: string; supplier_id: string | null; supplier_name?: string; destination_location_id: string; destination_name?: string;
  status: string; currency: string; payment_terms: string; expected_at: string | null; shipping_cost: string; reference: string; notes: string;
  total_qty: number; received_qty: number; subtotal?: string; total?: string; lines?: DocLine[]; created_at: string; version: number;
};
type Supplier = { id: string; name: string; currency: string; contact: { name: string; email: string; phone: string } };

export function PurchaseOrderList() {
  const { t, date } = useI18n();
  const { id, handle } = useStore();
  const navigate = useNavigate();
  const list = useQuery({ queryKey: ["store", id, "purchase-orders"], enabled: !!id, queryFn: () => api<{ data: PO[] }>(storePath(id!, "/purchase-orders?limit=100")) });
  const add = <Link to="/store/$handle/purchase-orders/$poId" params={{ handle, poId: "new" }}><Button variant="primary">{t("po.add")}</Button></Link>;
  return (
    <Page title={t("po.title")} actions={add}>
      <Card>
        {list.isPending ? <Skeleton /> : list.isError ? <ErrorState error={list.error} /> : list.data.data.length === 0 ? <EmptyState title={t("po.title")} body={t("po.empty")} action={add} /> : (
          <ul className="-m-5 divide-y divide-line">
            {list.data.data.map((po) => (
              <li key={po.id}>
                <button type="button" className="flex w-full flex-wrap items-center gap-3 px-4 py-3 text-start text-sm hover:bg-stone-50"
                  onClick={() => navigate({ to: "/store/$handle/purchase-orders/$poId", params: { handle, poId: po.id } })}>
                  <span className="font-medium" dir="ltr">{po.name}</span>
                  <span className="flex-1 truncate text-stone-600">{po.supplier_name ?? t("po.no_supplier")} → {po.destination_name}</span>
                  <span className="text-stone-500">{t("tr.received_of", { received: po.received_qty, total: po.total_qty })}</span>
                  <Badge tone={statusTone(po.status)}>{t(`po.status.${po.status}` as Key)}</Badge>
                  <span className="text-xs text-stone-500">{date(po.created_at)}</span>
                </button>
              </li>
            ))}
          </ul>
        )}
      </Card>
    </Page>
  );
}

type Line = { item: string; label: string; sku: string; qty: number; cost: string };
type Draft = { supplier: string; destination: string; currency: string; terms: string; expected: string; shipping: string; reference: string; notes: string; lines: Line[] };

export function PurchaseOrderDetail() {
  const { t, money } = useI18n();
  const { id, handle, summary } = useStore();
  const { poId } = useParams({ strict: false }) as { poId: string };
  const isNew = poId === "new";
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const locations = useLocations(id);
  const active = (locations.data ?? []).filter((l) => l.is_active);
  const suppliers = useQuery({ queryKey: ["store", id, "suppliers"], enabled: !!id, queryFn: () => api<{ data: Supplier[] }>(storePath(id!, "/suppliers")) });
  const po = useQuery({ queryKey: ["store", id, "purchase-order", poId], enabled: !!id && !isNew, queryFn: () => api<PO>(storePath(id!, `/purchase-orders/${poId}`)) });
  const storeCurrency = summary.data?.currency ?? "QAR";
  const [draft, setDraft] = useState<Draft>({ supplier: "", destination: "", currency: storeCurrency, terms: "", expected: "", shipping: "", reference: "", notes: "", lines: [] });
  const [picking, setPicking] = useState(false);
  const [newSupplier, setNewSupplier] = useState(false);
  const [receive, setReceive] = useState<Record<string, number>>({});
  const [updateCost, setUpdateCost] = useState(true);
  useEffect(() => {
    if (po.data) setDraft({ supplier: po.data.supplier_id ?? "", destination: po.data.destination_location_id, currency: po.data.currency, terms: po.data.payment_terms,
      expected: po.data.expected_at?.slice(0, 10) ?? "", shipping: po.data.shipping_cost, reference: po.data.reference, notes: po.data.notes,
      lines: (po.data.lines ?? []).map((l) => ({ item: l.inventory_item_id, label: variantLabel(l.product_title, l.variant_title), sku: l.sku, qty: l.qty, cost: l.cost ?? "" })) });
  }, [po.data]);
  useEffect(() => { if (isNew && active.length && !draft.destination) setDraft((d) => ({ ...d, destination: active[0].id })); }, [active, isNew, draft.destination]);

  const totals = useMemo(() => {
    const sub = draft.lines.reduce((s, l) => s + l.qty * (Number(l.cost) || 0), 0);
    return { sub, total: sub + (Number(draft.shipping) || 0) };
  }, [draft]);
  const refresh = (data?: PO) => {
    if (data) qc.setQueryData(["store", id, "purchase-order", poId], data);
    qc.invalidateQueries({ queryKey: ["store", id, "purchase-orders"] });
    qc.invalidateQueries({ queryKey: ["store", id, "inventory"] });
  };
  const save = useMutation({
    mutationFn: () => {
      const body = { supplier_id: draft.supplier || null, destination_location_id: draft.destination, currency: draft.currency, payment_terms: draft.terms,
        expected_at: draft.expected ? `${draft.expected}T00:00:00Z` : null, shipping_cost: draft.shipping, reference: draft.reference, notes: draft.notes,
        lines: draft.lines.map((l) => ({ inventory_item_id: l.item, qty: l.qty, cost: l.cost })), version: po.data?.version ?? 0 };
      return isNew ? api<PO>(storePath(id!, "/purchase-orders"), { body }) : api<PO>(storePath(id!, `/purchase-orders/${poId}`), { method: "PUT", body });
    },
    onSuccess: (data) => {
      toast(t("common.saved"));
      refresh(data);
      if (isNew) navigate({ to: "/store/$handle/purchase-orders/$poId", params: { handle, poId: data.id }, replace: true });
    },
  });
  const action = useMutation({
    mutationFn: ({ path, body, key }: { path: string; body?: unknown; key?: boolean }) =>
      api<PO>(storePath(id!, `/purchase-orders/${poId}${path}`), { method: "POST", body, headers: key ? { "Idempotency-Key": newKey() } : undefined }),
    onSuccess: (data) => { setReceive({}); refresh(data); },
    onError: (e) => toast(e.message, true),
  });

  if (!isNew && po.isPending) return <Page title="…"><Card><Skeleton /></Card></Page>;
  if (!isNew && po.isError) return <Page title={t("po.title")}><ErrorState error={po.error} /></Page>;
  const status = po.data?.status ?? "draft";
  const editable = status === "draft";
  const receivable = status === "ordered" || status === "partially_received";
  const back = <Link to="/store/$handle/purchase-orders" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200">←</Link>;

  return (
    <Page sticky title={isNew ? t("po.add") : po.data!.name} back={back}
      actions={!isNew && <>
        <Badge tone={statusTone(status)}>{t(`po.status.${status}` as Key)}</Badge>
        <Button variant="plain" onClick={() => download(storePath(id!, `/purchase-orders/${poId}/pdf`), "purchase-order.pdf").catch((e) => toast(e.message, true))}>{t("po.pdf")}</Button>
      </>}>
      {save.error && <Banner tone="critical">{save.error.message}</Banner>}
      <div className="grid gap-4 lg:grid-cols-3">
        <div className="space-y-4 lg:col-span-2">
          <Card>
            <div className="grid gap-4 sm:grid-cols-2">
              <Field label={t("po.supplier")}>
                <div className="flex gap-2">
                  <Select value={draft.supplier} disabled={!editable} onChange={(e) => {
                    const s = suppliers.data?.data.find((x) => x.id === e.target.value);
                    setDraft({ ...draft, supplier: e.target.value, currency: s?.currency ?? draft.currency });
                  }}>
                    <option value="">{t("po.no_supplier")}</option>
                    {suppliers.data?.data.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
                  </Select>
                  {editable && <Button onClick={() => setNewSupplier(true)} aria-label={t("po.new_supplier")}>+</Button>}
                </div>
              </Field>
              <Field label={t("po.destination")}><Select value={draft.destination} disabled={!editable} onChange={(e) => setDraft({ ...draft, destination: e.target.value })}>
                {active.map((l) => <option key={l.id} value={l.id}>{l.name}</option>)}</Select></Field>
              <Field label={t("po.terms")} optional><Input value={draft.terms} disabled={!editable} placeholder="Net 30" onChange={(e) => setDraft({ ...draft, terms: e.target.value })} /></Field>
              <Field label={t("po.currency")}><Select value={draft.currency} disabled={!editable} onChange={(e) => setDraft({ ...draft, currency: e.target.value })}>
                {currencies.map((c) => <option key={c}>{c}</option>)}</Select></Field>
            </div>
          </Card>
          <Card title={t("tr.items")} actions={editable && <Button onClick={() => setPicking(true)}>{t("tr.add_items")}</Button>}>
            {draft.lines.length === 0 ? <p className="text-sm text-stone-500">{t("common.none")}</p> : (
              <div className="-mx-4 overflow-x-auto">
                <table className="data-table w-full text-sm">
                  <thead className="bg-stone-50 text-xs text-stone-500"><tr>
                    <th className="px-4 py-2 text-start font-medium">{t("inv.col.product")}</th>
                    <th className="px-2 py-2 text-end font-medium">{t("inv.qty")}</th>
                    <th className="px-2 py-2 text-end font-medium">{t("po.cost")} ({draft.currency})</th>
                    <th className="px-4 py-2 text-end font-medium">{t("po.total")}</th>
                    {receivable && <th className="px-2 py-2 text-end font-medium">{t("po.receive")}</th>}
                  </tr></thead>
                  <tbody className="divide-y divide-line">
                    {draft.lines.map((l, i) => {
                      const line = po.data?.lines?.find((x) => x.inventory_item_id === l.item);
                      const remaining = line ? line.qty - line.received_qty - line.rejected_qty : 0;
                      const set = (patch: Partial<Line>) => setDraft({ ...draft, lines: draft.lines.map((x, j) => (j === i ? { ...x, ...patch } : x)) });
                      return (
                        <tr key={l.item}>
                          <td className="px-4 py-2"><div>{l.label}</div>{l.sku && <div className="text-xs text-stone-500" dir="ltr">{l.sku}</div>}</td>
                          <td className="px-2 py-2 text-end">{editable ? <Input type="number" min={1} className="ms-auto w-20 text-end" value={l.qty} onChange={(e) => set({ qty: Math.max(1, Number(e.target.value)) })} />
                            : <span>{line ? `${line.received_qty}/${line.qty}` : l.qty}</span>}</td>
                          <td className="px-2 py-2 text-end">{editable ? <Input inputMode="decimal" dir="ltr" className="ms-auto w-24 text-end" value={l.cost} onChange={(e) => set({ cost: e.target.value })} /> : l.cost}</td>
                          <td className="px-4 py-2 text-end">{money(l.qty * (Number(l.cost) || 0), draft.currency)}</td>
                          {receivable && <td className="px-2 py-2 text-end">{line && remaining > 0 && (
                            <Input type="number" min={0} max={remaining} className="ms-auto w-20 text-end" aria-label={t("po.receive")} placeholder={String(remaining)}
                              value={receive[line.id] ?? ""} onChange={(e) => setReceive({ ...receive, [line.id]: Math.min(remaining, Math.max(0, Number(e.target.value))) })} />
                          )}</td>}
                          {editable && <td className="pe-4"><button type="button" aria-label={t("common.remove")} onClick={() => setDraft({ ...draft, lines: draft.lines.filter((_, j) => j !== i) })}>✕</button></td>}
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </Card>
          <div className="flex flex-wrap justify-end gap-2">
            {editable && <Button variant={isNew ? "primary" : "secondary"} loading={save.isPending} disabled={!draft.destination || draft.lines.length === 0} onClick={() => save.mutate()}>{t("common.save")}</Button>}
            {!isNew && status === "draft" && <Button variant="primary" loading={action.isPending} onClick={() => action.mutate({ path: "/order", key: true })}>{t("po.mark_ordered")}</Button>}
            {receivable && (
              <>
                {draft.currency === storeCurrency && <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={updateCost} onChange={(e) => setUpdateCost(e.target.checked)} />{t("po.update_cost")}</label>}
                <Button variant="primary" loading={action.isPending} disabled={!Object.values(receive).some((n) => n > 0)}
                  onClick={() => action.mutate({ path: "/receive", key: true, body: { update_cost: updateCost && draft.currency === storeCurrency,
                    lines: Object.entries(receive).filter(([, n]) => n > 0).map(([line_id, accepted]) => ({ line_id, accepted })) } })}>{t("po.receive")}</Button>
              </>
            )}
            {!isNew && ["draft", "ordered", "partially_received"].includes(status) && (
              <Button variant="plain" className="text-red-700" onClick={async () => { if (await confirmDialog({ title: t("po.close_confirm"), confirmLabel: t("po.close"), tone: "critical" })) action.mutate({ path: "/close" }); }}>{t("po.close")}</Button>
            )}
          </div>
        </div>
        <div className="space-y-4">
          <Card>
            <div className="space-y-3">
              <Field label={t("po.expected")} optional><Input type="date" value={draft.expected} disabled={!editable} onChange={(e) => setDraft({ ...draft, expected: e.target.value })} /></Field>
              <Field label={t("po.reference")} optional><Input dir="ltr" value={draft.reference} disabled={!editable} onChange={(e) => setDraft({ ...draft, reference: e.target.value })} /></Field>
              <Field label={`${t("po.shipping")} (${draft.currency})`} optional><Input inputMode="decimal" dir="ltr" value={draft.shipping} disabled={!editable} onChange={(e) => setDraft({ ...draft, shipping: e.target.value })} /></Field>
              <Field label={t("po.notes")} optional><Textarea rows={3} value={draft.notes} disabled={!editable} onChange={(e) => setDraft({ ...draft, notes: e.target.value })} /></Field>
            </div>
          </Card>
          <Card>
            <dl className="space-y-1 text-sm">
              <div className="flex justify-between"><dt>{t("po.subtotal")}</dt><dd>{money(totals.sub, draft.currency)}</dd></div>
              <div className="flex justify-between"><dt>{t("po.shipping")}</dt><dd>{money(Number(draft.shipping) || 0, draft.currency)}</dd></div>
              <div className="flex justify-between font-semibold"><dt>{t("po.total")}</dt><dd>{money(totals.total, draft.currency)}</dd></div>
            </dl>
          </Card>
        </div>
      </div>
      {picking && <ItemPicker exclude={new Set(draft.lines.map((l) => l.item))} onClose={() => setPicking(false)}
        onPick={(rows) => { setDraft({ ...draft, lines: [...draft.lines, ...rows.map((r) => ({ item: r.inventory_item_id, label: variantLabel(r.product_title, r.variant_title), sku: r.sku, qty: 1, cost: "" }))] }); setPicking(false); }} />}
      {newSupplier && <SupplierModal onClose={() => setNewSupplier(false)} onSaved={(s) => { setDraft({ ...draft, supplier: s.id, currency: s.currency }); setNewSupplier(false); }} />}
    </Page>
  );
}

function SupplierModal({ onClose, onSaved }: { onClose: () => void; onSaved: (s: Supplier) => void }) {
  const { t } = useI18n();
  const { id, summary } = useStore();
  const qc = useQueryClient();
  const [f, setF] = useState({ name: "", contact: { name: "", email: "", phone: "" }, currency: summary.data?.currency ?? "QAR" });
  const save = useMutation({
    mutationFn: () => api<Supplier>(storePath(id!, "/suppliers"), { body: f }),
    onSuccess: (s) => { qc.invalidateQueries({ queryKey: ["store", id, "suppliers"] }); onSaved(s); },
  });
  return (
    <Modal open variant="sheet" title={t("po.new_supplier")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={!f.name} loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></>}>
      {save.error && <Banner tone="critical">{save.error.message}</Banner>}
      <Field label={t("po.supplier_name")}><Input autoFocus value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} /></Field>
      <Field label={t("po.contact_name")} optional><Input value={f.contact.name} onChange={(e) => setF({ ...f, contact: { ...f.contact, name: e.target.value } })} /></Field>
      <Field label={t("po.email")} optional><Input type="email" dir="ltr" value={f.contact.email} onChange={(e) => setF({ ...f, contact: { ...f.contact, email: e.target.value } })} /></Field>
      <Field label={t("po.phone")} optional><Input type="tel" dir="ltr" value={f.contact.phone} onChange={(e) => setF({ ...f, contact: { ...f.contact, phone: e.target.value } })} /></Field>
      <Field label={t("po.currency")}><Select value={f.currency} onChange={(e) => setF({ ...f, currency: e.target.value })}>{currencies.map((c) => <option key={c}>{c}</option>)}</Select></Field>
    </Modal>
  );
}
