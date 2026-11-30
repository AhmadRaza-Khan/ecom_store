// AI image tools on a product photo (specs-v2/54): remove the background,
// put the product on a clean background, or enlarge a small photo. The
// result is a new file; the person adds it to the product or replaces the
// original with it.
import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Eraser, ImagePlus, Maximize2 } from "lucide-react";
import { aiApi, useAIStatus, type ImageEdit } from "../../lib/ai";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { thumbOf, type Asset } from "../../lib/upload";
import { Banner, Button, Modal, Spinner, cx } from "../../components/ui";
import type { Key } from "../../locales/en";

const presets = ["white", "light", "dark", "soft", "color"] as const;
const swatch: Record<string, string> = { white: "bg-white", light: "bg-stone-100", dark: "bg-stone-900", soft: "bg-gradient-to-b from-white to-stone-200" };

export function useImageTools() {
  const { id, can } = useStore();
  const st = useAIStatus(id);
  return st?.enabled && can("products.edit") ? st.image_tools : null;
}

export function ImageToolsModal({ productId, mediaId, assetId, preview, onClose }: {
  productId: string; mediaId: string; assetId: string; preview?: string; onClose: () => void;
}) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const tools = useImageTools();
  const [op, setOp] = useState<ImageEdit["operation"]>(tools?.remove_background ? "remove_background" : "enlarge");
  const [preset, setPreset] = useState<(typeof presets)[number]>("white");
  const [color, setColor] = useState("#8a1538");
  const [editId, setEditId] = useState("");
  const start = useMutation({
    mutationFn: () => aiApi(id!).editImage({ asset_id: assetId, operation: op, preset: op === "replace_background" ? (preset === "color" ? `color:${color}` : preset) : "" }),
    onSuccess: (e) => setEditId(e.id),
  });
  const edit = useQuery({ queryKey: ["store", id, "image-edit", editId], enabled: !!editId,
    queryFn: () => aiApi(id!).imageEdit(editId),
    refetchInterval: (q) => (q.state.data && (q.state.data.status === "done" || q.state.data.status === "failed") ? false : 1500) });
  const result = useQuery({ queryKey: ["store", id, "file", edit.data?.result_asset_id], enabled: !!edit.data?.result_asset_id,
    queryFn: () => api<Asset>(storePath(id!, `/files/${edit.data!.result_asset_id}`)),
    refetchInterval: (q) => (q.state.data && q.state.data.status !== "ready" ? 1500 : false) });
  const use = useMutation({
    mutationFn: async (replace: boolean) => {
      await api(storePath(id!, `/products/${productId}/media`), { body: { asset_id: edit.data!.result_asset_id, alt: "" } });
      if (replace) await api(storePath(id!, `/products/${productId}/media/${mediaId}`), { method: "DELETE" });
    },
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["store", id, "product", productId] }); onClose(); },
  });
  if (!tools) return null;
  const busy = start.isPending || (!!editId && (!edit.data || edit.data.status === "queued" || edit.data.status === "running"));
  const out = result.data ? thumbOf(result.data) : undefined;
  const ops: { key: ImageEdit["operation"]; icon: typeof Eraser; on: boolean }[] = [
    { key: "remove_background", icon: Eraser, on: tools.remove_background },
    { key: "replace_background", icon: ImagePlus, on: tools.replace_background },
    { key: "enlarge", icon: Maximize2, on: tools.enlarge },
  ];
  return (
    <Modal open size="md" title={t("imgtools.title")} onClose={onClose}
      footer={edit.data?.status === "done"
        ? <><Button onClick={onClose}>{t("common.cancel")}</Button>
          <Button loading={use.isPending && use.variables === false} onClick={() => use.mutate(false)}>{t("imgtools.add")}</Button>
          <Button variant="primary" loading={use.isPending && use.variables === true} onClick={() => use.mutate(true)}>{t("imgtools.replace")}</Button></>
        : <><Button onClick={onClose}>{t("common.cancel")}</Button>
          <Button variant="primary" loading={busy} disabled={busy} onClick={() => start.mutate()}>{t("imgtools.start")}</Button></>}>
      {!tools.remove_background && <Banner tone="info">{t("imgtools.removal_off")}</Banner>}
      {(start.error || use.error) && <Banner tone="critical">{(start.error ?? use.error)!.message}</Banner>}
      {edit.data?.status === "failed" && <Banner tone="critical">{edit.data.error || t("imgtools.failed")}</Banner>}
      <div className="grid grid-cols-2 gap-3">
        <figure className="space-y-1">
          <div className="aspect-square overflow-hidden rounded-lg bg-stone-100 ring-1 ring-line">{preview && <img src={preview} alt="" className="size-full object-contain" />}</div>
          <figcaption className="text-center text-xs text-ink-muted">{t("imgtools.original")}</figcaption>
        </figure>
        <figure className="space-y-1">
          <div className="flex aspect-square items-center justify-center overflow-hidden rounded-lg bg-[conic-gradient(#eee_25%,#fff_0_50%,#eee_0_75%,#fff_0)] bg-[length:16px_16px] ring-1 ring-line">
            {out && result.data?.status === "ready" ? <img src={out} alt="" className="size-full object-contain" /> : busy || (edit.data?.status === "done") ? <Spinner /> : null}
          </div>
          <figcaption className="text-center text-xs text-ink-muted">{t("imgtools.result")}</figcaption>
        </figure>
      </div>
      {!editId && (
        <div className="space-y-3">
          <div className="grid gap-2 sm:grid-cols-3">
            {ops.map(({ key, icon: I, on }) => (
              <button key={key} type="button" disabled={!on} onClick={() => setOp(key)}
                className={cx("flex flex-col items-start gap-1 rounded-lg border p-3 text-start text-sm disabled:opacity-40",
                  op === key ? "border-brand bg-brand-tint/40" : "border-line hover:bg-muted")}>
                <I className="size-4 text-brand" /><span className="font-medium">{t(`imgtools.op.${key}` as Key)}</span>
                <span className="text-xs text-ink-muted">{t(`imgtools.op.${key}.hint` as Key)}</span>
              </button>
            ))}
          </div>
          {op === "replace_background" && (
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-sm">{t("imgtools.background")}</span>
              {presets.map((p) => (
                <button key={p} type="button" onClick={() => setPreset(p)} aria-label={t(`imgtools.preset.${p}` as Key)} title={t(`imgtools.preset.${p}` as Key)}
                  className={cx("size-8 rounded-full ring-1 ring-line", p !== "color" && swatch[p], preset === p && "ring-2 ring-brand ring-offset-2")}
                  style={p === "color" ? { background: color } : undefined} />
              ))}
              {preset === "color" && <input type="color" value={color} onChange={(e) => setColor(e.target.value)} aria-label={t("imgtools.preset.color")} className="h-8 w-12" />}
            </div>
          )}
          <p className="text-xs text-ink-muted">{t("imgtools.note")}</p>
        </div>
      )}
    </Modal>
  );
}
