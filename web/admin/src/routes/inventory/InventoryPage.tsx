import { useEffect, useRef, useState } from "react";
import { Layers, Warehouse } from "lucide-react";
import { SelectMenu } from "../../components/SelectMenu";
import { Link, useSearch } from "@tanstack/react-router";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, download, newKey, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { uploadFile } from "../../lib/upload";
import { jobDone, useJob } from "../../lib/jobs";
import { unavailable, useLocations, variantLabel, type InvRow } from "../../lib/inventory";
import { Badge, Banner, Button, Card, cx, EmptyState, ErrorState, Input, Modal, Page, SaveBar, Select, Skeleton, Spinner, useToast } from "../../components/ui";
import { useDebounced } from "../products/ProductList";
import type { Key } from "../../locales/en";

type Entry = { id: string; location_name: string; state: string; delta: number; quantity_after: number; reason: string; reference_type: string;
  actor: string; note: string; created_at: string };

export function InventoryPage() {
  const { t, num } = useI18n();
  const { id, handle, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const locations = useLocations(id);
  const active = (locations.data ?? []).filter((l) => l.is_active);
  const search0 = useSearch({ strict: false }) as { location?: string };
  const [loc, setLoc] = useState<string>(search0.location ?? "");
  useEffect(() => { if (!loc && active.length === 1) setLoc(active[0].id); }, [active, loc]);
  const [search, setSearch] = useState("");
  const q = useDebounced(search);
  const [filter, setFilter] = useState<"" | "low" | "out">("");
  const [edits, setEdits] = useState<Record<string, number>>({});
  const [detail, setDetail] = useState<InvRow | null>(null);
  const [importing, setImporting] = useState(false);
  useEffect(() => setEdits({}), [loc]);

  const params = () => {
    const p = new URLSearchParams({ limit: "100", q });
    if (loc) p.set("location_id", loc);
    if (filter === "low") p.set("low_stock", "true");
    if (filter === "out") p.set("out_of_stock", "true");
    return p;
  };
  const list = useInfiniteQuery({
    queryKey: ["store", id, "inventory", loc, q, filter], enabled: !!id, initialPageParam: "",
    queryFn: ({ pageParam }) => {
      const p = params();
      if (pageParam) p.set("after", pageParam);
      return api<{ data: InvRow[]; page_info: { has_next_page: boolean; end_cursor?: string } }>(storePath(id!, `/inventory?${p}`));
    },
    getNextPageParam: (last) => (last.page_info.has_next_page ? last.page_info.end_cursor : undefined),
  });
  const rows = list.data?.pages.flatMap((p) => p.data) ?? [];
  const editable = !!loc && can("inventory.adjust");
  const dirty = Object.keys(edits).length > 0;

  const save = useMutation({
    mutationFn: () => api(storePath(id!, "/inventory/adjust"), {
      headers: { "Idempotency-Key": newKey() },
      body: { changes: Object.entries(edits).map(([item, set]) => ({ inventory_item_id: item, location_id: loc, state: "available", set, reason: "correction" })) },
    }),
    onSuccess: () => { setEdits({}); toast(t("inv.saved")); qc.invalidateQueries({ queryKey: ["store", id, "inventory"] }); },
    onError: (e) => toast(e.message, true),
  });

  if (list.isSuccess && rows.length === 0 && !q && !filter) {
    return <Page title={t("inv.title")}><Card><EmptyState title={t("inv.empty_title")} body={t("inv.empty_body")}
      action={<Link to="/store/$handle/products/$productId" params={{ handle, productId: "new" }}><Button variant="primary">{t("products.add")}</Button></Link>} /></Card></Page>;
  }

  return (
    <Page title={t("inv.title")} actions={<>
      <Link to="/store/$handle/inventory/counts" params={{ handle }}><Button>{t("inv.counts")}</Button></Link>
      {can("inventory.adjust") && <Button onClick={() => setImporting(true)}>{t("inv.import")}</Button>}
      <Button onClick={() => download(storePath(id!, `/inventory/export${loc ? `?location_id=${loc}` : ""}`), "inventory.csv").catch((e) => toast(e.message, true))}>{t("inv.export")}</Button>
    </>}>
      <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setEdits({})} />
      <Card className="overflow-hidden">
        <div className="-m-5">
          <div className="space-y-2.5 border-b border-line p-3">
            <div className="flex flex-wrap gap-2">
              <SelectMenu className="w-full sm:w-64" label={t("count.location")} value={loc} onChange={setLoc} icon={Warehouse}
                options={[
                  ...(active.length > 1 ? [{ value: "", label: t("inv.all_locations"), icon: Layers,
                    hint: t("loc.stock_summary", { items: active.reduce((n, l) => n + l.stocked_items, 0), units: active.reduce((n, l) => n + l.on_hand, 0) }) }] : []),
                  ...active.map((l) => ({ value: l.id, label: l.name,
                    hint: [l.address?.city, t("loc.stock_summary", { items: l.stocked_items, units: l.on_hand })].filter(Boolean).join(" · "),
                    badge: l.pickup_enabled ? <Badge>{t("loc.pickup_badge")}</Badge> : undefined })),
                ]} />
              <Input type="search" className="min-w-48 flex-1" placeholder={t("inv.search")} value={search} onChange={(e) => setSearch(e.target.value)} />
            </div>
            <div className="flex gap-2">
              {(["low", "out"] as const).map((f) => (
                <button key={f} type="button" onClick={() => setFilter(filter === f ? "" : f)}
                  aria-pressed={filter === f}
                  className={cx("inline-flex h-8 items-center gap-1 rounded-full border px-3.5 text-sm transition-colors",
                    filter === f ? "border-brand/30 bg-brand-tint font-medium text-brand" : "border-line-strong bg-white text-ink-muted hover:bg-subtle hover:text-ink")}>
                  {filter !== f && <span aria-hidden className="text-ink-subtle">+</span>}
                  {t(f === "low" ? "inv.filter.low" : "inv.filter.out")}{filter === f && <span aria-hidden className="ms-0.5">×</span>}
                </button>
              ))}
            </div>
            {!loc && active.length > 1 && <p className="text-xs text-ink-muted">{t("inv.edit_needs_location")}</p>}
          </div>
          {list.isPending ? <div className="p-4"><Skeleton lines={6} /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} /></div> : rows.length === 0 ? (
            <p className="p-6 text-center text-sm text-stone-500">{t("products.none_match")}</p>
          ) : (
            <div className="overflow-x-auto">
              <table className="data-table w-full text-sm">
                <thead className="bg-stone-50 text-xs text-stone-500">
                  <tr>
                    <th className="px-3 py-2 text-start font-medium">{t("inv.col.product")}</th>
                    <th className="hidden px-3 py-2 text-start font-medium md:table-cell">{t("inv.col.sku")}</th>
                    <th className="hidden px-3 py-2 text-end font-medium sm:table-cell">{t("inv.col.unavailable")}</th>
                    <th className="hidden px-3 py-2 text-end font-medium sm:table-cell">{t("inv.col.committed")}</th>
                    <th className="px-3 py-2 text-end font-medium">{t("inv.col.available")}</th>
                    <th className="px-3 py-2 text-end font-medium">{t("inv.col.on_hand")}</th>
                    <th className="hidden px-3 py-2 text-end font-medium md:table-cell">{t("inv.col.incoming")}</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-line">
                  {rows.map((r) => {
                    const edited = edits[r.inventory_item_id];
                    const low = r.tracked && r.available <= r.low_stock_threshold;
                    return (
                      <tr key={r.inventory_item_id} className={cx(edited !== undefined && "bg-amber-50/50")}>
                        <td className="px-3 py-2">
                          <button type="button" className="flex items-center gap-3 text-start" onClick={() => setDetail(r)}>
                            <div className="size-9 shrink-0 overflow-hidden rounded-md bg-stone-100 ring-1 ring-stone-200">{r.image && <img src={r.image} alt="" className="size-full object-cover" loading="lazy" />}</div>
                            <div className="min-w-0">
                              <div className="truncate font-medium hover:underline">{r.product_title}</div>
                              {r.variant_title !== "Default Title" && <div className="truncate text-xs text-stone-500">{r.variant_title}</div>}
                            </div>
                          </button>
                        </td>
                        <td className="hidden px-3 py-2 text-stone-600 md:table-cell" dir="ltr">{r.sku}</td>
                        {!r.tracked ? <td colSpan={5} className="px-3 py-2 text-end text-stone-500">{t("inv.untracked")}</td> : (
                          <>
                            <td className="hidden px-3 py-2 text-end text-stone-600 sm:table-cell">{num(unavailable(r))}</td>
                            <td className="hidden px-3 py-2 text-end text-stone-600 sm:table-cell">{num(r.committed)}</td>
                            <td className="px-3 py-2 text-end">
                              {editable ? (
                                <Input type="number" min={0} dir="ltr" className={cx("ms-auto w-24 text-end", low && "border-amber-400")} aria-label={`${t("inv.col.available")} ${r.product_title}`}
                                  value={edited ?? r.available} onChange={(e) => {
                                    const v = e.target.value === "" ? 0 : Math.max(0, Math.trunc(Number(e.target.value)));
                                    const next = { ...edits };
                                    if (v === r.available) delete next[r.inventory_item_id]; else next[r.inventory_item_id] = v;
                                    setEdits(next);
                                  }} />
                              ) : <span className={cx(low && "font-semibold text-amber-700", r.available <= 0 && "text-red-700")}>{num(r.available)}</span>}
                            </td>
                            <td className="px-3 py-2 text-end">{num(r.on_hand + (edited !== undefined ? edited - r.available : 0))}</td>
                            <td className="hidden px-3 py-2 text-end text-stone-600 md:table-cell">{num(r.incoming)}</td>
                          </>
                        )}
                      </tr>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}
          {list.hasNextPage && <div className="border-t border-stone-200 p-3 text-center"><Button onClick={() => list.fetchNextPage()} loading={list.isFetchingNextPage}>{t("products.load_more")}</Button></div>}
        </div>
      </Card>
      {detail && <ItemDetail row={detail} locationId={loc} onClose={() => setDetail(null)} />}
      {importing && <QuantityImport onClose={() => { setImporting(false); qc.invalidateQueries({ queryKey: ["store", id, "inventory"] }); }} />}
    </Page>
  );
}

function ItemDetail({ row, locationId, onClose }: { row: InvRow; locationId: string; onClose: () => void }) {
  const { t, num, date } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const history = useQuery({
    queryKey: ["store", id, "inventory", "history", row.inventory_item_id, locationId], enabled: !!id,
    queryFn: () => api<{ data: Entry[] }>(storePath(id!, `/inventory/items/${row.inventory_item_id}/history?limit=100${locationId ? `&location_id=${locationId}` : ""}`)),
  });
  const [move, setMove] = useState({ from: "available", to: "damaged", qty: 1 });
  const doMove = useMutation({
    mutationFn: () => api(storePath(id!, "/inventory/move"), { headers: { "Idempotency-Key": newKey() },
      body: { inventory_item_id: row.inventory_item_id, location_id: locationId, from_state: move.from, to_state: move.to, qty: move.qty } }),
    onSuccess: () => { toast(t("inv.saved")); qc.invalidateQueries({ queryKey: ["store", id, "inventory"] }); onClose(); },
    onError: (e) => toast(e.message, true),
  });
  const states = ["available", "damaged", "safety_stock", "quality_control"];
  return (
    <Modal open title={variantLabel(row.product_title, row.variant_title)} onClose={onClose}>
      <div>
        <h3 className="mb-2 text-sm font-semibold">{t("inv.breakdown")}</h3>
        <dl className="grid grid-cols-2 gap-x-6 gap-y-1 text-sm sm:grid-cols-3">
          {(["available", "committed", "reserved", "incoming", "damaged", "safety_stock", "quality_control"] as const).map((s) => (
            <div key={s} className="flex justify-between gap-2"><dt className="text-stone-600">{t(`state.${s}` as Key)}</dt><dd className="font-medium">{num(row[s])}</dd></div>
          ))}
        </dl>
      </div>
      {locationId && can("inventory.adjust") && row.tracked && (
        <div className="space-y-2 rounded-lg bg-stone-50 p-3">
          <h3 className="text-sm font-semibold">{t("inv.move")}</h3>
          <div className="flex flex-wrap items-center gap-2 text-sm">
            <Input type="number" min={1} className="w-20" value={move.qty} onChange={(e) => setMove({ ...move, qty: Math.max(1, Number(e.target.value)) })} aria-label={t("inv.qty")} />
            {t("inv.from")}<Select className="w-auto" value={move.from} onChange={(e) => setMove({ ...move, from: e.target.value })}>{states.map((s) => <option key={s} value={s}>{t(`state.${s}` as Key)}</option>)}</Select>
            {t("inv.to")}<Select className="w-auto" value={move.to} onChange={(e) => setMove({ ...move, to: e.target.value })}>{states.map((s) => <option key={s} value={s}>{t(`state.${s}` as Key)}</option>)}</Select>
            <Button disabled={move.from === move.to} loading={doMove.isPending} onClick={() => doMove.mutate()}>{t("inv.move")}</Button>
          </div>
        </div>
      )}
      <div>
        <h3 className="mb-2 text-sm font-semibold">{t("inv.history")}</h3>
        {history.isPending ? <Skeleton /> : history.data?.data.length === 0 ? <p className="text-sm text-stone-500">{t("inv.history_empty")}</p> : (
          <ul className="divide-y divide-line text-sm">
            {history.data?.data.map((h) => (
              <li key={h.id} className="flex items-start justify-between gap-3 py-2">
                <div>
                  <div><span className={h.delta > 0 ? "text-emerald-700" : "text-red-700"} dir="ltr">{h.delta > 0 ? "+" : ""}{h.delta}</span> {t(`state.${h.state}` as Key)} → {num(h.quantity_after)}</div>
                  <div className="text-xs text-stone-500">{t(`reason.${h.reason}` as Key)} · {h.actor}{h.location_name && ` · ${h.location_name}`}{h.note && ` · ${h.note}`}</div>
                </div>
                <span className="whitespace-nowrap text-xs text-stone-500">{date(h.created_at, { dateStyle: "medium", timeStyle: "short" })}</span>
              </li>
            ))}
          </ul>
        )}
      </div>
    </Modal>
  );
}

function QuantityImport({ onClose }: { onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const input = useRef<HTMLInputElement>(null);
  const [mode, setMode] = useState<"set" | "adjust">("set");
  const [jobId, setJobId] = useState<string | null>(null);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const job = useJob(id, jobId);
  const result = job.data?.result as { updated: number; failed: number; errors: { row: number; sku: string; message: string }[] } | undefined;
  const start = async (file?: File) => {
    if (!file) return;
    setBusy(true);
    setError("");
    try {
      const asset = await uploadFile(id!, file, "import");
      const r = await api<{ job_id: string }>(storePath(id!, "/inventory/imports"), { body: { asset_id: asset.id, mode } });
      setJobId(r.job_id);
    } catch (e) {
      setError((e as Error).message);
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal open title={t("inv.import_title")} onClose={onClose} footer={<Button onClick={onClose}>{jobDone(job.data) ? t("product.done") : t("common.cancel")}</Button>}>
      {!jobId ? (
        <>
          <p className="text-sm text-stone-600">{t("inv.import_hint")}</p>
          <fieldset className="space-y-1 text-sm">
            <label className="flex items-center gap-2"><input type="radio" checked={mode === "set"} onChange={() => setMode("set")} />{t("inv.import_set")}</label>
            <label className="flex items-center gap-2"><input type="radio" checked={mode === "adjust"} onChange={() => setMode("adjust")} />{t("inv.import_adjust")}</label>
          </fieldset>
          <input ref={input} type="file" accept=".csv,text/csv" hidden onChange={(e) => start(e.target.files?.[0])} />
          <Button variant="primary" loading={busy} onClick={() => input.current?.click()}>{t("import.choose")}</Button>
          {error && <Banner tone="critical">{error}</Banner>}
        </>
      ) : !jobDone(job.data) ? <div className="flex items-center gap-2 text-sm"><Spinner className="size-4" />{t("import.running", { done: job.data?.progress ?? 0, total: "…" })}</div>
        : job.data?.status === "failed" ? <Banner tone="critical">{t("job.failed", { error: job.data.error ?? "" })}</Banner>
        : result && (
          <div className="space-y-2">
            <Banner tone={result.failed ? "warning" : "success"}>{t("inv.import_done", { updated: result.updated, failed: result.failed })}</Banner>
            <ul className="max-h-48 space-y-1 overflow-auto text-sm">
              {result.errors.map((e, i) => <li key={i}><span className="text-stone-500" dir="ltr">#{e.row} {e.sku}</span> — {e.message}</li>)}
            </ul>
          </div>
        )}
      {job.data?.status === "running" && <Badge>{job.data.progress}</Badge>}
    </Modal>
  );
}
