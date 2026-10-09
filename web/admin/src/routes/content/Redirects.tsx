import { useRef, useState } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowRight } from "lucide-react";
import { API_URL, ApiError, api, download, storePath } from "../../lib/api";
import { accessToken } from "../../lib/auth";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Redirect } from "../../lib/content";
import { Badge, Banner, Button, Card, confirmDialog, EmptyState, ErrorState, Field, fieldError, Input, Modal, Page, Skeleton, useToast } from "../../components/ui";
import { useDebounced } from "../products/ProductList";
import { useSelection } from "./shared";

type ImportResult = { created: number; errors: { row: number; message: string }[] };

async function importCSV(storeId: string, file: File): Promise<ImportResult> {
  const res = await fetch(API_URL + storePath(storeId, "/redirects/import"), {
    method: "POST", body: file, headers: { "Content-Type": "text/csv", Authorization: `Bearer ${await accessToken()}` },
  });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new ApiError(res.status, body);
  return body as ImportResult;
}

const sample = "Redirect from,Redirect to\n/old-page,/pages/about\n/summer-sale,/collections/summer\n";

// Shopify: Content > Menus > URL redirects.
export function RedirectList() {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [search, setSearch] = useState("");
  const [editing, setEditing] = useState<Partial<Redirect> | null>(null);
  const [importing, setImporting] = useState(false);
  const q = useDebounced(search);
  const sel = useSelection();
  const list = useQuery({ queryKey: ["store", id, "redirects", q], enabled: !!id,
    queryFn: () => api<{ data: Redirect[]; total: number }>(storePath(id!, `/redirects?limit=250&q=${encodeURIComponent(q)}`)) });
  const remove = useMutation({
    mutationFn: (ids: string[]) => api(storePath(id!, "/redirects/delete"), { body: { ids } }),
    onSuccess: () => { sel.clear(); qc.invalidateQueries({ queryKey: ["store", id, "redirects"] }); },
    onError: (e) => toast(e.message, true),
  });
  const rows = list.data?.data ?? [];
  const back = <Link to="/store/$handle/storefront/menus" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200">←</Link>;
  const actions = <>
    <Button onClick={() => download(storePath(id!, "/redirects/export"), "redirects.csv").catch((e) => toast(e.message, true))}>{t("redirects.export")}</Button>
    <Button onClick={() => setImporting(true)}>{t("redirects.import")}</Button>
    <Button variant="primary" onClick={() => setEditing({ path: "", target: "", kind: 301, force: false })}>{t("redirects.add")}</Button>
  </>;
  const modals = <>
    {editing && <RedirectModal value={editing} onClose={() => setEditing(null)} />}
    {importing && <ImportModal onClose={() => setImporting(false)} />}
  </>;
  if (list.isSuccess && rows.length === 0 && !q) {
    return <Page title={t("redirects.title")} back={back} actions={actions}><Card><EmptyState title={t("redirects.empty_title")} body={t("redirects.empty_body")} /></Card>{modals}</Page>;
  }
  const allOn = rows.length > 0 && rows.every((r) => sel.has(r.id));
  return (
    <Page title={t("redirects.title")} back={back} actions={actions}>
      <Card>
        <div className="-m-5">
          <div className="border-b border-stone-200 p-3"><Input type="search" placeholder={t("common.search")} value={search} onChange={(e) => setSearch(e.target.value)} /></div>
          {sel.sel.size > 0 && (
            <div className="flex items-center gap-2 border-b border-stone-200 bg-stone-50 px-4 py-2 text-sm">
              <span className="font-medium">{t("pages.selected", { count: sel.sel.size })}</span>
              <Button variant="critical" loading={remove.isPending} onClick={async () => {
                if (await confirmDialog({ title: t("redirects.delete_confirm", { count: sel.sel.size }), confirmLabel: t("common.delete"), tone: "critical" })) remove.mutate([...sel.sel]);
              }}>{t("common.delete")}</Button>
            </div>
          )}
          {list.isPending ? <div className="p-4"><Skeleton /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} /></div> : (
            <table className="w-full text-sm">
              <thead className="border-b border-stone-200 text-xs text-stone-500">
                <tr>
                  <th className="w-10 px-4 py-2"><input type="checkbox" aria-label={t("common.select_all")} checked={allOn} onChange={(e) => sel.setAll(rows.map((r) => r.id), e.target.checked)} /></th>
                  <th className="py-2 text-start font-medium">{t("redirects.from")}</th>
                  <th className="w-6" />
                  <th className="px-4 py-2 text-start font-medium">{t("redirects.to")}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-stone-100">
                {rows.map((r) => (
                  <tr key={r.id} className="cursor-pointer hover:bg-stone-50" onClick={() => setEditing(r)}>
                    <td className="px-4 py-3" onClick={(e) => e.stopPropagation()}><input type="checkbox" aria-label={r.path} checked={sel.has(r.id)} onChange={() => sel.toggle(r.id)} /></td>
                    <td className="max-w-0 py-3"><div className="truncate font-mono text-[13px]" dir="ltr">{r.path}</div></td>
                    <td><ArrowRight className="size-3.5 text-stone-400 rtl:-scale-x-100" /></td>
                    <td className="max-w-0 px-4 py-3">
                      <div className="flex items-center gap-2"><span className="truncate font-mono text-[13px]" dir="ltr">{r.target}</span>
                        {r.automatic && <Badge>{t("redirects.auto")}</Badge>}{r.kind === 302 && <Badge>302</Badge>}</div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      </Card>
      {modals}
    </Page>
  );
}

function RedirectModal({ value, onClose }: { value: Partial<Redirect>; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [r, setR] = useState(value);
  const save = useMutation({
    mutationFn: () => {
      const body = { path: r.path ?? "", target: r.target ?? "", kind: r.kind ?? 301, force: !!r.force };
      return r.id ? api(storePath(id!, `/redirects/${r.id}`), { method: "PUT", body }) : api(storePath(id!, "/redirects"), { body });
    },
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["store", id, "redirects"] }); toast(t("common.saved")); onClose(); },
    onError: (e) => { if (!(e instanceof ApiError && e.errors.length)) toast(e.message, true); },
  });
  const err = save.error;
  return (
    <Modal open title={r.id ? t("redirects.title") : t("redirects.add")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></>}>
      <Field label={t("redirects.from")} hint={t("redirects.from_hint")} error={fieldError(err, "path")}>
        <Input dir="ltr" autoFocus value={r.path ?? ""} onChange={(e) => setR({ ...r, path: e.target.value })} />
      </Field>
      <Field label={t("redirects.to")} hint={t("redirects.to_hint")} error={fieldError(err, "target")}>
        <Input dir="ltr" value={r.target ?? ""} onChange={(e) => setR({ ...r, target: e.target.value })} />
      </Field>
      <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={!!r.force} onChange={(e) => setR({ ...r, force: e.target.checked })} />{t("redirects.force")}</label>
      <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={r.kind === 302} onChange={(e) => setR({ ...r, kind: e.target.checked ? 302 : 301 })} />{t("redirects.temporary")}</label>
    </Modal>
  );
}

function ImportModal({ onClose }: { onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const input = useRef<HTMLInputElement>(null);
  const [file, setFile] = useState<File | null>(null);
  const run = useMutation({
    mutationFn: () => importCSV(id!, file!),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["store", id, "redirects"] }),
  });
  const res = run.data;
  return (
    <Modal open title={t("redirects.import_title")} onClose={onClose}
      footer={res ? <Button variant="primary" onClick={onClose}>{t("common.continue")}</Button>
        : <><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={!file} loading={run.isPending} onClick={() => run.mutate()}>{t("redirects.import")}</Button></>}>
      {res ? (
        <div className="space-y-3 text-sm">
          <Banner tone={res.errors.length ? "warning" : "success"}>{t("redirects.import_done", { count: res.created })}</Banner>
          {res.errors.length > 0 && (<>
            <p>{t("redirects.import_errors")}</p>
            <ul className="max-h-48 space-y-1 overflow-y-auto">
              {res.errors.map((e) => <li key={e.row}><span className="font-medium">{t("redirects.row", { row: e.row })}</span>: {e.message}</li>)}
            </ul>
          </>)}
        </div>
      ) : (
        <div className="space-y-3 text-sm">
          {run.error && <ErrorState error={run.error} />}
          <p className="text-stone-600">{t("redirects.import_hint")}</p>
          <input ref={input} type="file" accept=".csv,text/csv" hidden onChange={(e) => setFile(e.target.files?.[0] ?? null)} />
          <div className="flex items-center gap-3">
            <Button onClick={() => input.current?.click()}>{t("redirects.choose_file")}</Button>
            <span className="truncate text-stone-600">{file?.name}</span>
          </div>
          <a className="text-blue-700 hover:underline" href={`data:text/csv;charset=utf-8,${encodeURIComponent(sample)}`} download="redirects-sample.csv">{t("redirects.sample")}</a>
        </div>
      )}
    </Modal>
  );
}
