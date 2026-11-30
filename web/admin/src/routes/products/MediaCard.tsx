import { Wand2 } from "lucide-react";
import { useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { thumbOf, uploadFile } from "../../lib/upload";
import type { Media } from "../../lib/catalog";
import { Button, Card, cx, Field, Input, Modal, Spinner, Textarea, useToast } from "../../components/ui";
import { GenerateButton } from "../../components/Generate";
import { ImageToolsModal, useImageTools } from "./ImageTools";

// StagedMedia is media added to a product that isn't saved yet; the editor
// attaches it right after the first save (media can be added before
// the product exists).
export type StagedMedia = { key: string; asset_id?: string; external_url?: string; alt: string; preview?: string };

type Tile = { id: string; kind: string; preview?: string; alt: string; external_url?: string; busy: boolean; asset_id?: string };

export function MediaCard({ productId, media, staged = [], onStage }: {
  productId?: string; media: Media[]; staged?: StagedMedia[]; onStage?: (m: StagedMedia[]) => void;
}) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const input = useRef<HTMLInputElement>(null);
  const [uploading, setUploading] = useState(0);
  const [drag, setDrag] = useState<string | null>(null);
  const [over, setOver] = useState(false);
  const [modal, setModal] = useState<null | { kind: "video" } | { kind: "alt"; tile: Tile } | { kind: "tools"; tile: Tile }>(null);
  const tools = useImageTools();
  const saved = !!productId;
  const refresh = () => qc.invalidateQueries({ queryKey: ["store", id, "product", productId] });
  const call = async (fn: () => Promise<unknown>) => {
    try {
      await fn();
    } catch (e) {
      toast((e as Error).message, true);
    } finally {
      if (saved) refresh();
    }
  };

  const tiles: Tile[] = saved
    ? media.map((m) => ({ id: m.id, kind: m.kind, preview: m.preview, alt: m.alt, external_url: m.external_url, busy: m.status === "processing" || m.status === "uploading",
      asset_id: m.asset_id }))
    : staged.map((m) => ({ id: m.key, kind: m.external_url ? "external_video" : "image", preview: m.preview, alt: m.alt, external_url: m.external_url, busy: false }));

  // Staged updates read the latest list through a ref: uploads finish one by one.
  const stagedRef = useRef(staged);
  stagedRef.current = staged;
  const stage = (next: StagedMedia[]) => { stagedRef.current = next; onStage?.(next); };

  const upload = async (files: FileList | null) => {
    if (!files) return;
    for (const file of Array.from(files)) {
      setUploading((n) => n + 1);
      await call(async () => {
        const asset = await uploadFile(id!, file, "product_media");
        if (saved) await api(storePath(id!, `/products/${productId}/media`), { body: { asset_id: asset.id, alt: "" } });
        else stage([...stagedRef.current, { key: asset.id, asset_id: asset.id, alt: "", preview: thumbOf(asset) }]);
      });
      setUploading((n) => n - 1);
    }
  };
  const reorder = (target: string) => {
    if (!drag || drag === target) return;
    const ids = tiles.map((m) => m.id).filter((x) => x !== drag);
    ids.splice(ids.indexOf(target), 0, drag);
    if (saved) call(() => api(storePath(id!, `/products/${productId}/media/order`), { method: "PUT", body: { ids } }));
    else stage(ids.map((k) => staged.find((m) => m.key === k)!));
  };
  const remove = (tile: Tile) => {
    if (saved) call(() => api(storePath(id!, `/products/${productId}/media/${tile.id}`), { method: "DELETE" }));
    else stage(staged.filter((m) => m.key !== tile.id));
  };
  const setAlt = (tile: Tile, alt: string) => {
    if (saved) call(() => api(storePath(id!, `/products/${productId}/media/${tile.id}`), { method: "PATCH", body: { alt } }));
    else stage(staged.map((m) => (m.key === tile.id ? { ...m, alt } : m)));
  };
  const addVideo = (url: string) => {
    if (saved) call(() => api(storePath(id!, `/products/${productId}/media`), { body: { external_url: url } }));
    else stage([...staged, { key: `v${Date.now()}`, external_url: url, alt: "" }]);
  };
  const host = (u?: string) => {
    try {
      return new URL(u ?? "").hostname;
    } catch {
      return u ?? "";
    }
  };

  return (
    <Card title={t("product.media")} actions={<Button variant="plain" onClick={() => setModal({ kind: "video" })}>{t("product.media_video")}</Button>}>
      <input ref={input} type="file" accept="image/*,video/*,.glb,.usdz" multiple hidden onChange={(e) => { upload(e.target.files); e.target.value = ""; }} />
      <div onDragOver={(e) => { if (e.dataTransfer.types.includes("Files")) { e.preventDefault(); setOver(true); } }} onDragLeave={() => setOver(false)}
        onDrop={(e) => { if (e.dataTransfer.files.length) { e.preventDefault(); setOver(false); upload(e.dataTransfer.files); } }}
        className={cx("grid grid-cols-3 gap-2 rounded-lg sm:grid-cols-5", over && "ring-2 ring-blue-500 ring-offset-2")}>
        {tiles.map((m, i) => (
          <div key={m.id} draggable onDragStart={() => setDrag(m.id)} onDragEnd={() => setDrag(null)}
            onDragOver={(e) => e.preventDefault()} onDrop={(e) => { e.preventDefault(); reorder(m.id); }}
            className={cx("group relative aspect-square overflow-hidden rounded-lg bg-stone-100 ring-1 ring-stone-200", i === 0 && "col-span-2 row-span-2", drag === m.id && "opacity-40")}>
            {m.busy ? <div className="flex size-full items-center justify-center"><Spinner /></div>
              : m.kind === "external_video" ? <div className="flex size-full items-center justify-center p-2 text-center text-xs text-stone-600">▶ {host(m.external_url)}</div>
              : m.preview ? <img src={m.preview} alt={m.alt} className="size-full object-cover" draggable={false} />
              : <div className="flex size-full items-center justify-center text-xs text-stone-500">{m.kind}</div>}
            <div className="absolute inset-x-0 bottom-0 flex justify-between gap-1 bg-black/50 p-1 opacity-0 transition group-hover:opacity-100 group-focus-within:opacity-100">
              <button type="button" className="rounded px-1.5 text-xs text-white hover:bg-white/20" onClick={() => setModal({ kind: "alt", tile: m })}>ALT</button>
              {saved && tools && m.kind === "image" && m.asset_id && !m.busy && (
                <button type="button" aria-label={t("imgtools.title")} title={t("imgtools.title")} className="rounded px-1.5 text-white hover:bg-white/20"
                  onClick={() => setModal({ kind: "tools", tile: m })}><Wand2 className="size-3.5" /></button>
              )}
              <button type="button" aria-label={t("common.remove")} className="rounded px-1.5 text-xs text-white hover:bg-white/20" onClick={() => remove(m)}>✕</button>
            </div>
          </div>
        ))}
        {Array.from({ length: uploading }, (_, i) => <div key={`u${i}`} className="flex aspect-square items-center justify-center rounded-lg bg-stone-50 ring-1 ring-stone-200"><Spinner /></div>)}
        <button type="button" onClick={() => input.current?.click()}
          className={cx("flex aspect-square flex-col items-center justify-center gap-1 rounded-lg border-2 border-dashed border-stone-300 p-2 text-center text-xs text-stone-600 hover:bg-stone-50", tiles.length === 0 && "col-span-3 aspect-auto py-8 sm:col-span-5")}>
          <span className="text-xl">+</span>{tiles.length === 0 ? t("product.media_add") : ""}
        </button>
      </div>
      {modal?.kind === "video" && <VideoModal onClose={() => setModal(null)} onSave={(u) => { addVideo(u); setModal(null); }} />}
      {modal?.kind === "alt" && <AltModal tile={modal.tile} productId={saved && modal.tile.kind === "image" ? productId : undefined}
        onClose={() => setModal(null)} onSave={(a) => { setAlt(modal.tile, a); setModal(null); }} />}
      {modal?.kind === "tools" && productId && <ImageToolsModal productId={productId} mediaId={modal.tile.id} assetId={modal.tile.asset_id!}
        preview={modal.tile.preview} onClose={() => setModal(null)} />}
    </Card>
  );
}

function VideoModal({ onClose, onSave }: { onClose: () => void; onSave: (url: string) => void }) {
  const { t } = useI18n();
  const [url, setUrl] = useState("");
  const valid = /^https:\/\/(www\.)?(youtube\.com|youtu\.be|vimeo\.com)\//.test(url.trim());
  return (
    <Modal open size="sm" title={t("product.media_video")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" disabled={!valid} onClick={() => onSave(url.trim())}>{t("common.add")}</Button></>}>
      <Field label={t("product.media_video_prompt")}>
        <Input autoFocus dir="ltr" type="url" placeholder="https://www.youtube.com/watch?v=…" value={url} onChange={(e) => setUrl(e.target.value)} />
      </Field>
    </Modal>
  );
}

function AltModal({ tile, productId, onClose, onSave }: { tile: Tile; productId?: string; onClose: () => void; onSave: (alt: string) => void }) {
  const { t } = useI18n();
  const [alt, setAlt] = useState(tile.alt);
  return (
    <Modal open size="sm" title={t("product.media_alt")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" onClick={() => onSave(alt.trim())}>{t("common.save")}</Button></>}>
      {tile.preview && <img src={tile.preview} alt="" className="mx-auto max-h-48 rounded-lg object-contain" />}
      {productId && <div className="flex justify-end"><GenerateButton feature="alt_text" resource_id={productId} media_id={tile.id}
        onUse={(f) => setAlt(String(f.alt ?? ""))} /></div>}
      <Field label={t("product.media_alt")} hint={t("product.media_alt_hint")}>
        <Textarea autoFocus rows={2} maxLength={512} value={alt} onChange={(e) => setAlt(e.target.value)} />
      </Field>
    </Modal>
  );
}
