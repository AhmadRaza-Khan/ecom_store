import { useEffect, useRef, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { useLocations, variantLabel } from "../../lib/inventory";
import { Badge, Banner, Button, Card, confirmDialog, cx, EmptyState, ErrorState, Field, Input, Modal, Page, Select, Skeleton, useToast } from "../../components/ui";
import { statusTone } from "./Transfers";
import type { Key } from "../../locales/en";

type CountLine = { inventory_item_id: string; product_title: string; variant_title: string; sku: string; barcode: string;
  expected: number; counted: number | null; variance: number | null };
type Count = { id: string; label: string; name: string; location_id: string; location_name?: string; status: string;
  lines_count: number; counted_count: number; created_at: string; lines?: CountLine[] };

export function CountList() {
  const { t, date } = useI18n();
  const { id, handle, can } = useStore();
  const navigate = useNavigate();
  const [creating, setCreating] = useState(false);
  const list = useQuery({ queryKey: ["store", id, "stock-counts"], enabled: !!id, queryFn: () => api<{ data: Count[] }>(storePath(id!, "/stock-counts?limit=100")) });
  const add = can("inventory.adjust") && <Button variant="primary" onClick={() => setCreating(true)}>{t("count.add")}</Button>;
  return (
    <Page title={t("count.title")} back={<Link to="/store/$handle/inventory" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200">←</Link>} actions={add}>
      <Card>
        {list.isPending ? <Skeleton /> : list.isError ? <ErrorState error={list.error} /> : list.data.data.length === 0 ? <EmptyState title={t("count.title")} body={t("count.empty")} action={add} /> : (
          <ul className="-m-5 divide-y divide-line">
            {list.data.data.map((c) => (
              <li key={c.id}>
                <button type="button" className="flex w-full flex-wrap items-center gap-3 px-4 py-3 text-start text-sm hover:bg-stone-50"
                  onClick={() => navigate({ to: "/store/$handle/inventory/counts/$countId", params: { handle, countId: c.id } })}>
                  <span className="font-medium" dir="ltr">{c.label}</span>
                  <span className="flex-1 truncate text-stone-600">{c.name || c.location_name}{c.name && ` · ${c.location_name}`}</span>
                  <span className="text-stone-500">{t("count.progress", { counted: c.counted_count, total: c.lines_count })}</span>
                  <Badge tone={statusTone(c.status)}>{t(`count.status.${c.status}` as Key)}</Badge>
                  <span className="text-xs text-stone-500">{date(c.created_at)}</span>
                </button>
              </li>
            ))}
          </ul>
        )}
      </Card>
      {creating && <CreateCount onClose={() => setCreating(false)} />}
    </Page>
  );
}

function CreateCount({ onClose }: { onClose: () => void }) {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const navigate = useNavigate();
  const locations = useLocations(id);
  const active = (locations.data ?? []).filter((l) => l.is_active);
  const [loc, setLoc] = useState("");
  const [name, setName] = useState("");
  useEffect(() => { if (!loc && active.length) setLoc(active[0].id); }, [active, loc]);
  const create = useMutation({
    mutationFn: () => api<Count>(storePath(id!, "/stock-counts"), { body: { location_id: loc, name } }),
    onSuccess: (c) => navigate({ to: "/store/$handle/inventory/counts/$countId", params: { handle, countId: c.id } }),
  });
  return (
    <Modal open variant="sheet" title={t("count.add")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={!loc} loading={create.isPending} onClick={() => create.mutate()}>{t("count.add")}</Button></>}>
      {create.error && <Banner tone="critical">{create.error.message}</Banner>}
      <Field label={t("count.location")}><Select value={loc} onChange={(e) => setLoc(e.target.value)}>{active.map((l) => <option key={l.id} value={l.id}>{l.name}</option>)}</Select></Field>
      <Field label={t("count.name")} optional><Input value={name} onChange={(e) => setName(e.target.value)} placeholder="Monthly count" /></Field>
    </Modal>
  );
}

// BarcodeDetector exists in Chromium on Android/ChromeOS/macOS; elsewhere use a scanner.
type Detector = { detect: (src: CanvasImageSource) => Promise<{ rawValue: string }[]> };
declare global {
  interface Window { BarcodeDetector?: new (o?: { formats?: string[] }) => Detector }
}

export function CountDetail() {
  const { t, num } = useI18n();
  const { id, handle, can } = useStore();
  const { countId } = useParams({ strict: false }) as { countId: string };
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "stock-count", countId];
  const count = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<Count>(storePath(id!, `/stock-counts/${countId}`)) });
  const [code, setCode] = useState("");
  const [last, setLast] = useState<{ text: string; ok: boolean } | null>(null);
  const [filter, setFilter] = useState<"" | "uncounted" | "variance">("");
  const [camera, setCamera] = useState(false);
  const scanInput = useRef<HTMLInputElement>(null);
  const open = count.data?.status === "open" && can("inventory.adjust");

  const scan = useMutation({
    mutationFn: (c: string) => api<CountLine>(storePath(id!, `/stock-counts/${countId}/scan`), { body: { code: c } }),
    onSuccess: (l) => {
      setLast({ text: t("count.scanned", { title: variantLabel(l.product_title, l.variant_title), counted: l.counted ?? 0 }), ok: true });
      qc.invalidateQueries({ queryKey: key });
    },
    onError: (e) => setLast({ text: e.message, ok: false }),
    onSettled: () => { setCode(""); scanInput.current?.focus(); },
  });
  const record = useMutation({
    mutationFn: (entries: { inventory_item_id: string; counted: number | null }[]) => api<Count>(storePath(id!, `/stock-counts/${countId}/counts`), { body: { entries } }),
    onSuccess: (c) => qc.setQueryData(key, c),
    onError: (e) => toast(e.message, true),
  });
  const action = useMutation({
    mutationFn: (path: string) => api<Count>(storePath(id!, `/stock-counts/${countId}${path}`), { method: "POST" }),
    onSuccess: (c) => { qc.setQueryData(key, c); qc.invalidateQueries({ queryKey: ["store", id, "inventory"] }); qc.invalidateQueries({ queryKey: ["store", id, "stock-counts"] }); },
    onError: (e) => toast(e.message, true),
  });

  if (count.isPending) return <Page title="…"><Card><Skeleton /></Card></Page>;
  if (count.isError) return <Page title={t("count.title")}><ErrorState error={count.error} /></Page>;
  const c = count.data;
  const lines = (c.lines ?? []).filter((l) => filter === "" || (filter === "uncounted" ? l.counted === null : (l.variance ?? 0) !== 0));
  return (
    <Page sticky title={`${c.label}${c.name ? ` · ${c.name}` : ""}`} back={<Link to="/store/$handle/inventory/counts" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200">←</Link>}
      actions={<Badge tone={statusTone(c.status)}>{t(`count.status.${c.status}` as Key)}</Badge>}>
      <p className="text-sm text-stone-600">{c.location_name} · {t("count.progress", { counted: c.counted_count, total: c.lines_count })}</p>
      {open && (
        <Card>
          <form className="flex flex-wrap gap-2" onSubmit={(e) => { e.preventDefault(); if (code.trim()) scan.mutate(code.trim()); }}>
            <Input ref={scanInput} autoFocus dir="ltr" className="min-w-48 flex-1" value={code} onChange={(e) => setCode(e.target.value)} placeholder={t("count.scan")} aria-label={t("count.scan")} />
            <Button type="submit" loading={scan.isPending}>{t("common.continue")}</Button>
            <Button type="button" onClick={() => setCamera(!camera)}>{camera ? t("count.camera_stop") : t("count.camera")}</Button>
          </form>
          <p className="mt-1 text-xs text-stone-500">{t("count.scan_hint")}</p>
          {last && <p className={cx("mt-2 text-sm", last.ok ? "text-emerald-700" : "text-red-700")}>{last.text}</p>}
          {camera && <CameraScanner onCode={(v) => scan.mutate(v)} />}
        </Card>
      )}
      <Card>
        <div className="-m-5">
          <div className="flex gap-2 border-b border-stone-200 p-3">
            {(["", "uncounted", "variance"] as const).map((f) => (
              <button key={f} type="button" onClick={() => setFilter(f)} className={cx("rounded-full px-3 py-1 text-sm", filter === f ? "bg-stone-800 text-white" : "bg-stone-100 hover:bg-stone-200")}>
                {f === "" ? t("products.tab.all") : f === "uncounted" ? t("count.counted") + " —" : t("count.variance")}
              </button>
            ))}
          </div>
          <div className="overflow-x-auto">
            <table className="data-table w-full text-sm">
              <thead className="bg-stone-50 text-xs text-stone-500"><tr>
                <th className="px-4 py-2 text-start font-medium">{t("inv.col.product")}</th>
                <th className="px-2 py-2 text-end font-medium">{t("count.expected")}</th>
                <th className="px-2 py-2 text-end font-medium">{t("count.counted")}</th>
                <th className="px-4 py-2 text-end font-medium">{t("count.variance")}</th>
              </tr></thead>
              <tbody className="divide-y divide-line">
                {lines.map((l) => (
                  <tr key={l.inventory_item_id}>
                    <td className="px-4 py-2"><div>{variantLabel(l.product_title, l.variant_title)}</div><div className="text-xs text-stone-500" dir="ltr">{l.sku || l.barcode}</div></td>
                    <td className="px-2 py-2 text-end">{num(l.expected)}</td>
                    <td className="px-2 py-2 text-end">
                      {open ? <Input type="number" min={0} dir="ltr" className="ms-auto w-20 text-end" defaultValue={l.counted ?? ""} key={`${l.inventory_item_id}-${l.counted}`}
                        aria-label={`${t("count.counted")} ${l.product_title}`}
                        onBlur={(e) => {
                          const v = e.target.value === "" ? null : Math.max(0, Math.trunc(Number(e.target.value)));
                          if (v !== l.counted) record.mutate([{ inventory_item_id: l.inventory_item_id, counted: v }]);
                        }} /> : (l.counted ?? "—")}
                    </td>
                    <td className={cx("px-4 py-2 text-end font-medium", (l.variance ?? 0) < 0 && "text-red-700", (l.variance ?? 0) > 0 && "text-emerald-700")} dir="ltr">
                      {l.variance === null ? "—" : `${l.variance > 0 ? "+" : ""}${l.variance}`}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      </Card>
      {open && (
        <div className="flex justify-end gap-2">
          <Button variant="plain" className="text-red-700" onClick={() => action.mutate("/cancel")}>{t("count.cancel")}</Button>
          <Button variant="primary" disabled={c.counted_count === 0} loading={action.isPending} onClick={async () => { if (await confirmDialog({ title: t("count.apply_confirm"), confirmLabel: t("count.apply") })) action.mutate("/apply"); }}>{t("count.apply")}</Button>
        </div>
      )}
    </Page>
  );
}

function CameraScanner({ onCode }: { onCode: (code: string) => void }) {
  const { t } = useI18n();
  const video = useRef<HTMLVideoElement>(null);
  const [error, setError] = useState("");
  const lastCode = useRef<{ v: string; at: number }>({ v: "", at: 0 });
  useEffect(() => {
    if (!window.BarcodeDetector) {
      setError(t("count.camera_unsupported"));
      return;
    }
    const detector = new window.BarcodeDetector({ formats: ["ean_13", "ean_8", "upc_a", "upc_e", "code_128", "code_39", "qr_code"] });
    let stream: MediaStream | null = null;
    let timer: ReturnType<typeof setInterval> | undefined;
    navigator.mediaDevices.getUserMedia({ video: { facingMode: "environment" } }).then((s) => {
      stream = s;
      if (!video.current) return;
      video.current.srcObject = s;
      void video.current.play();
      timer = setInterval(async () => {
        if (!video.current || video.current.readyState < 2) return;
        const found = await detector.detect(video.current).catch(() => []);
        const v = found[0]?.rawValue;
        // Ignore the same code held in view (one scan per 1.5 s).
        if (v && (v !== lastCode.current.v || Date.now() - lastCode.current.at > 1500)) {
          lastCode.current = { v, at: Date.now() };
          onCode(v);
        }
      }, 300);
    }).catch((e: Error) => setError(e.message));
    return () => { clearInterval(timer); stream?.getTracks().forEach((tr) => tr.stop()); };
  }, [onCode, t]);
  return error ? <Banner tone="warning">{error}</Banner> : <video ref={video} muted playsInline className="mt-3 aspect-video w-full max-w-md rounded-lg bg-black" />;
}
