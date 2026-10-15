import { useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, newKey, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { useLocations, variantLabel, type DocLine } from "../../lib/inventory";
import { Badge, Banner, Button, Card, confirmDialog, EmptyState, ErrorState, Field, Input, Page, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { ItemPicker } from "./ItemPicker";
import type { Key } from "../../locales/en";

type Transfer = {
  id: string; name: string; origin_location_id: string; destination_location_id: string; origin_name?: string; destination_name?: string;
  status: string; expected_at: string | null; reference: string; notes: string; total_qty: number; received_qty: number;
  lines?: DocLine[]; created_at: string; version: number;
};

export const statusTone = (s: string) =>
  (["received", "applied"].includes(s) ? "success" : ["in_transit", "ordered", "open"].includes(s) ? "info" : s.startsWith("partially") ? "warning" : "neutral") as "success";

export function TransferList() {
  const { t, date } = useI18n();
  const { id, handle, can } = useStore();
  const navigate = useNavigate();
  const list = useQuery({ queryKey: ["store", id, "inventory-transfers"], enabled: !!id,
    queryFn: () => api<{ data: Transfer[] }>(storePath(id!, "/inventory-transfers?limit=100")) });
  const add = can("inventory.transfer") && <Link to="/store/$handle/transfers/$transferId" params={{ handle, transferId: "new" }}><Button variant="primary">{t("tr.add")}</Button></Link>;
  return (
    <Page title={t("tr.title")} actions={add}>
      <Card>
        {list.isPending ? <Skeleton /> : list.isError ? <ErrorState error={list.error} /> : list.data.data.length === 0 ? <EmptyState title={t("tr.title")} body={t("tr.empty")} action={add} /> : (
          <ul className="-m-5 divide-y divide-line">
            {list.data.data.map((tr) => (
              <li key={tr.id}>
                <button type="button" className="flex w-full flex-wrap items-center gap-3 px-4 py-3 text-start text-sm hover:bg-stone-50"
                  onClick={() => navigate({ to: "/store/$handle/transfers/$transferId", params: { handle, transferId: tr.id } })}>
                  <span className="font-medium" dir="ltr">{tr.name}</span>
                  <span className="flex-1 truncate text-stone-600">{tr.origin_name} → {tr.destination_name}</span>
                  <span className="text-stone-500">{t("tr.received_of", { received: tr.received_qty, total: tr.total_qty })}</span>
                  <Badge tone={statusTone(tr.status)}>{t(`tr.status.${tr.status}` as Key)}</Badge>
                  <span className="text-xs text-stone-500">{date(tr.created_at)}</span>
                </button>
              </li>
            ))}
          </ul>
        )}
      </Card>
    </Page>
  );
}

type Draft = { origin: string; destination: string; expected: string; reference: string; notes: string; lines: { item: string; label: string; sku: string; qty: number }[] };

export function TransferDetail() {
  const { t } = useI18n();
  const { id, handle, can } = useStore();
  const { transferId } = useParams({ strict: false }) as { transferId: string };
  const isNew = transferId === "new";
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const locations = useLocations(id);
  const active = (locations.data ?? []).filter((l) => l.is_active);
  const tr = useQuery({ queryKey: ["store", id, "inventory-transfer", transferId], enabled: !!id && !isNew,
    queryFn: () => api<Transfer>(storePath(id!, `/inventory-transfers/${transferId}`)) });
  const [draft, setDraft] = useState<Draft>({ origin: "", destination: "", expected: "", reference: "", notes: "", lines: [] });
  const [picking, setPicking] = useState(false);
  const [receive, setReceive] = useState<Record<string, { accepted: number; rejected: number }>>({});
  useEffect(() => {
    if (tr.data) setDraft({ origin: tr.data.origin_location_id, destination: tr.data.destination_location_id, expected: tr.data.expected_at?.slice(0, 10) ?? "",
      reference: tr.data.reference, notes: tr.data.notes, lines: (tr.data.lines ?? []).map((l) => ({ item: l.inventory_item_id, label: variantLabel(l.product_title, l.variant_title), sku: l.sku, qty: l.qty })) });
  }, [tr.data]);
  useEffect(() => { if (isNew && active.length >= 2 && !draft.origin) setDraft((d) => ({ ...d, origin: active[0].id, destination: active[1].id })); }, [active, isNew, draft.origin]);

  const refresh = (data?: Transfer) => {
    if (data) qc.setQueryData(["store", id, "inventory-transfer", transferId], data);
    qc.invalidateQueries({ queryKey: ["store", id, "inventory-transfers"] });
    qc.invalidateQueries({ queryKey: ["store", id, "inventory"] });
  };
  const save = useMutation({
    mutationFn: () => {
      const body = { origin_location_id: draft.origin, destination_location_id: draft.destination, expected_at: draft.expected ? `${draft.expected}T00:00:00Z` : null,
        reference: draft.reference, notes: draft.notes, lines: draft.lines.map((l) => ({ inventory_item_id: l.item, qty: l.qty })), version: tr.data?.version ?? 0 };
      return isNew ? api<Transfer>(storePath(id!, "/inventory-transfers"), { body }) : api<Transfer>(storePath(id!, `/inventory-transfers/${transferId}`), { method: "PUT", body });
    },
    onSuccess: (data) => {
      toast(t("common.saved"));
      refresh(data);
      if (isNew) navigate({ to: "/store/$handle/transfers/$transferId", params: { handle, transferId: data.id }, replace: true });
    },
  });
  const action = useMutation({
    mutationFn: ({ path, body, key }: { path: string; body?: unknown; key?: boolean }) =>
      api<Transfer>(storePath(id!, `/inventory-transfers/${transferId}${path}`), { method: "POST", body, headers: key ? { "Idempotency-Key": newKey() } : undefined }),
    onSuccess: (data) => { setReceive({}); refresh(data); },
    onError: (e) => toast(e.message, true),
  });

  if (!isNew && tr.isPending) return <Page title="…"><Card><Skeleton /></Card></Page>;
  if (!isNew && tr.isError) return <Page title={t("tr.title")}><ErrorState error={tr.error} /></Page>;
  const status = tr.data?.status ?? "draft";
  const editable = status === "draft" && can("inventory.transfer");
  const receivable = (status === "in_transit" || status === "partially_received") && can("inventory.transfer");
  const back = <Link to="/store/$handle/transfers" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200">←</Link>;

  return (
    <Page sticky title={isNew ? t("tr.add") : tr.data!.name} back={back} narrow actions={!isNew && <Badge tone={statusTone(status)}>{t(`tr.status.${status}` as Key)}</Badge>}>
      {(save.error) && <Banner tone="critical">{save.error.message}</Banner>}
      <Card>
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label={t("tr.origin")}><Select value={draft.origin} disabled={!editable} onChange={(e) => setDraft({ ...draft, origin: e.target.value })}>
            <option value="" disabled>—</option>{active.map((l) => <option key={l.id} value={l.id}>{l.name}</option>)}</Select></Field>
          <Field label={t("tr.destination")}><Select value={draft.destination} disabled={!editable} onChange={(e) => setDraft({ ...draft, destination: e.target.value })}>
            <option value="" disabled>—</option>{active.map((l) => <option key={l.id} value={l.id}>{l.name}</option>)}</Select></Field>
          <Field label={t("tr.expected")} optional><Input type="date" value={draft.expected} disabled={!editable} onChange={(e) => setDraft({ ...draft, expected: e.target.value })} /></Field>
          <Field label={t("tr.reference")} optional><Input dir="ltr" value={draft.reference} disabled={!editable} onChange={(e) => setDraft({ ...draft, reference: e.target.value })} /></Field>
        </div>
        <div className="mt-4"><Field label={t("tr.notes")} optional><Textarea rows={2} value={draft.notes} disabled={!editable} onChange={(e) => setDraft({ ...draft, notes: e.target.value })} /></Field></div>
      </Card>
      <Card title={t("tr.items")} actions={editable && <Button onClick={() => setPicking(true)}>{t("tr.add_items")}</Button>}>
        {draft.lines.length === 0 ? <p className="text-sm text-stone-500">{t("common.none")}</p> : (
          <div className="overflow-x-auto"><table className="data-table w-full text-sm">
            <tbody className="divide-y divide-line">
              {draft.lines.map((l, i) => {
                const line = tr.data?.lines?.find((x) => x.inventory_item_id === l.item);
                const remaining = line ? line.qty - line.received_qty - line.rejected_qty : l.qty;
                const r = line ? receive[line.id] ?? { accepted: 0, rejected: 0 } : null;
                return (
                  <tr key={l.item}>
                    <td className="py-2"><div>{l.label}</div>{l.sku && <div className="text-xs text-stone-500" dir="ltr">{l.sku}</div>}</td>
                    <td className="w-28 py-2 text-end">
                      {editable ? <Input type="number" min={1} className="w-24 text-end" value={l.qty} aria-label={t("inv.qty")}
                        onChange={(e) => setDraft({ ...draft, lines: draft.lines.map((x, j) => (j === i ? { ...x, qty: Math.max(1, Number(e.target.value)) } : x)) })} />
                        : <span>{line ? `${line.received_qty + line.rejected_qty}/${line.qty}` : l.qty}</span>}
                    </td>
                    {receivable && line && r && remaining > 0 && (
                      <td className="py-2 ps-3">
                        <div className="flex items-center gap-1 text-xs">
                          {t("tr.accept")}<Input type="number" min={0} max={remaining} className="w-16" value={r.accepted} onChange={(e) => setReceive({ ...receive, [line.id]: { ...r, accepted: Number(e.target.value) } })} />
                          {t("tr.reject")}<Input type="number" min={0} max={remaining} className="w-16" value={r.rejected} onChange={(e) => setReceive({ ...receive, [line.id]: { ...r, rejected: Number(e.target.value) } })} />
                          <button type="button" className="text-blue-700" onClick={() => setReceive({ ...receive, [line.id]: { accepted: remaining, rejected: 0 } })}>{t("tr.remaining")}: {remaining}</button>
                        </div>
                      </td>
                    )}
                    {editable && <td className="w-8 py-2 text-end"><button type="button" aria-label={t("common.remove")} onClick={() => setDraft({ ...draft, lines: draft.lines.filter((_, j) => j !== i) })}>✕</button></td>}
                  </tr>
                );
              })}
            </tbody>
          </table></div>
        )}
      </Card>
      <div className="flex flex-wrap justify-end gap-2">
        {editable && <Button variant={isNew ? "primary" : "secondary"} loading={save.isPending} disabled={!draft.origin || !draft.destination || draft.lines.length === 0} onClick={() => save.mutate()}>{t("common.save")}</Button>}
        {!isNew && status === "draft" && can("inventory.transfer") && <Button variant="primary" loading={action.isPending} onClick={() => action.mutate({ path: "/ship", key: true })}>{t("tr.ship")}</Button>}
        {receivable && <Button variant="primary" loading={action.isPending} disabled={!Object.values(receive).some((r) => r.accepted + r.rejected > 0)}
          onClick={() => action.mutate({ path: "/receive", key: true, body: { lines: Object.entries(receive).filter(([, r]) => r.accepted + r.rejected > 0).map(([line_id, r]) => ({ line_id, ...r })) } })}>{t("tr.receive")}</Button>}
        {!isNew && ["draft", "in_transit", "partially_received"].includes(status) && can("inventory.transfer") && (
          <Button variant="plain" className="text-red-700" onClick={async () => { if (await confirmDialog({ title: t("tr.cancel_confirm"), confirmLabel: t("tr.cancel"), tone: "critical" })) action.mutate({ path: "/cancel" }); }}>{t("tr.cancel")}</Button>
        )}
      </div>
      {picking && <ItemPicker locationId={draft.origin || undefined} exclude={new Set(draft.lines.map((l) => l.item))} onClose={() => setPicking(false)}
        onPick={(rows) => { setDraft({ ...draft, lines: [...draft.lines, ...rows.map((r) => ({ item: r.inventory_item_id, label: variantLabel(r.product_title, r.variant_title), sku: r.sku, qty: 1 }))] }); setPicking(false); }} />}
    </Page>
  );
}
