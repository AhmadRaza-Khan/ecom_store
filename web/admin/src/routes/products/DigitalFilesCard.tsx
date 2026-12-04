// A product's Digital downloads card (specs 13 §5): files buyers download
// from their order page once the order is paid, each with a download limit
// and an expiry. Uploaded as private files; saved on their own.
import { useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { FileDown, Trash2, Upload } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { uploadFile } from "../../lib/upload";
import { Banner, Button, Card, confirmDialog, Field, fieldError, Input, Skeleton, useToast } from "../../components/ui";

type DigitalFile = {
  id: string; product_id: string; asset_id: string; name: string; filename: string; content_type: string; size_bytes: number;
  max_downloads: number; expires_days: number; position: number; created_at: string;
};

const kb = (n: number) => (n >= 1 << 20 ? `${(n / (1 << 20)).toFixed(1)} MB` : `${Math.max(1, Math.round(n / 1024))} KB`);

export function DigitalFilesCard({ productId }: { productId: string }) {
  const { t } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "product", productId, "files"];
  const q = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<{ data: DigitalFile[] }>(storePath(id!, `/products/${productId}/files`)).then((r) => r.data) });
  const input = useRef<HTMLInputElement>(null);
  const [progress, setProgress] = useState<number | null>(null);
  const add = useMutation({
    mutationFn: async (file: File) => {
      const asset = await uploadFile(id!, file, "digital", setProgress);
      return api<DigitalFile>(storePath(id!, `/products/${productId}/files`), { body: { asset_id: asset.id, name: file.name.replace(/\.[^.]+$/, "") } });
    },
    onSuccess: () => { toast(t("dl.added")); void qc.invalidateQueries({ queryKey: key }); },
    onError: (e: Error) => toast(e.message, true),
    onSettled: () => setProgress(null),
  });
  const edit = can("products.edit");
  return (
    <Card title={t("dl.title")} description={t("dl.hint")}
      actions={edit && (
        <>
          <Button size="sm" loading={add.isPending} onClick={() => input.current?.click()}>
            <Upload className="size-4" />{progress !== null ? `${Math.round(progress * 100)}%` : t("dl.add")}
          </Button>
          <input ref={input} type="file" className="hidden" onChange={(e) => { const f = e.target.files?.[0]; if (f) add.mutate(f); e.target.value = ""; }} />
        </>
      )}>
      {q.isError ? <Banner tone="critical">{(q.error as Error).message}</Banner> : !q.data ? <Skeleton lines={2} /> : q.data.length === 0 ? (
        <p className="text-sm text-ink-muted">{t("dl.none")}</p>
      ) : (
        <ul className="-my-3 divide-y divide-line">
          {q.data.map((f) => <FileRow key={f.id} f={f} productId={productId} edit={edit} onChanged={() => qc.invalidateQueries({ queryKey: key })} />)}
        </ul>
      )}
    </Card>
  );
}

function FileRow({ f, productId, edit, onChanged }: { f: DigitalFile; productId: string; edit: boolean; onChanged: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const toast = useToast();
  const [form, setForm] = useState({ name: f.name, max_downloads: String(f.max_downloads), expires_days: String(f.expires_days) });
  const dirty = form.name !== f.name || form.max_downloads !== String(f.max_downloads) || form.expires_days !== String(f.expires_days);
  const save = useMutation({
    mutationFn: () => api<DigitalFile>(storePath(id!, `/products/${productId}/files/${f.id}`), { method: "PATCH", body: {
      name: form.name, max_downloads: Number(form.max_downloads) || 0, expires_days: Number(form.expires_days) || 0 } }),
    onSuccess: () => { toast(t("common.saved")); onChanged(); },
  });
  const remove = useMutation({
    mutationFn: () => api(storePath(id!, `/products/${productId}/files/${f.id}`), { method: "DELETE" }),
    onSuccess: () => { toast(t("dl.removed")); onChanged(); },
    onError: (e: Error) => toast(e.message, true),
  });
  const err = save.error;
  return (
    <li className="space-y-3 py-3">
      <div className="flex items-center gap-3">
        <span className="flex size-9 shrink-0 items-center justify-center rounded-lg bg-muted text-ink-muted"><FileDown className="size-[18px]" /></span>
        <div className="min-w-0 flex-1">
          <p className="truncate text-sm font-medium text-ink" dir="auto">{f.name}</p>
          <p className="truncate text-xs text-ink-muted" dir="ltr">{f.filename} · {kb(f.size_bytes)}</p>
        </div>
        {edit && <Button variant="plain" aria-label={t("common.delete")} loading={remove.isPending} onClick={async () => {
          if (await confirmDialog({ title: t("dl.remove_title", { name: f.name }), body: t("dl.remove_body"), tone: "critical", confirmLabel: t("common.delete") })) remove.mutate();
        }}><Trash2 className="size-4" /></Button>}
      </div>
      {edit && (
        <div className="grid gap-3 sm:grid-cols-[1fr_9rem_9rem_auto] sm:items-end">
          {err && !(err instanceof ApiError && err.errors.length) && <div className="sm:col-span-4"><Banner tone="critical">{err.message}</Banner></div>}
          <Field label={t("dl.name")} error={fieldError(err, "name")}><Input value={form.name} maxLength={200} onChange={(e) => setForm({ ...form, name: e.target.value })} /></Field>
          <Field label={t("dl.max_downloads")} hint={t("dl.zero_no_limit")} error={fieldError(err, "max_downloads")}>
            <Input type="number" min={0} max={1000} dir="ltr" value={form.max_downloads} onChange={(e) => setForm({ ...form, max_downloads: e.target.value })} />
          </Field>
          <Field label={t("dl.expires_days")} hint={t("dl.zero_never")} error={fieldError(err, "expires_days")}>
            <Input type="number" min={0} max={3650} dir="ltr" value={form.expires_days} onChange={(e) => setForm({ ...form, expires_days: e.target.value })} />
          </Field>
          <Button disabled={!dirty} loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>
        </div>
      )}
    </li>
  );
}
