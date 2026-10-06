import { useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { uploadFile } from "../../lib/upload";
import type { Media } from "../../lib/catalog";
import { Button, Card, cx, Spinner, useToast } from "../../components/ui";

export function MediaCard({ productId, media }: { productId?: string; media: Media[] }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const input = useRef<HTMLInputElement>(null);
  const [uploading, setUploading] = useState(0);
  const [drag, setDrag] = useState<string | null>(null);
  const [over, setOver] = useState(false);
  const refresh = () => qc.invalidateQueries({ queryKey: ["store", id, "product", productId] });
  const call = async (fn: () => Promise<unknown>) => {
    try {
      await fn();
    } catch (e) {
      toast((e as Error).message, true);
    } finally {
      refresh();
    }
  };

  if (!productId) return <Card title={t("product.media")}><p className="text-sm text-stone-500">{t("product.media_save_first")}</p></Card>;

  const upload = async (files: FileList | null) => {
    if (!files) return;
    for (const file of Array.from(files)) {
      setUploading((n) => n + 1);
      await call(async () => {
        const asset = await uploadFile(id!, file, "product_media");
        await api(storePath(id!, `/products/${productId}/media`), { body: { asset_id: asset.id, alt: "" } });
      });
      setUploading((n) => n - 1);
    }
  };
  const reorder = (target: string) => {
    if (!drag || drag === target) return;
    const ids = media.map((m) => m.id).filter((x) => x !== drag);
    ids.splice(ids.indexOf(target), 0, drag);
    call(() => api(storePath(id!, `/products/${productId}/media/order`), { method: "PUT", body: { ids } }));
  };

  return (
    <Card title={t("product.media")} actions={<Button variant="plain" onClick={() => {
      const url = prompt(t("product.media_video_prompt"));
      if (url) call(() => api(storePath(id!, `/products/${productId}/media`), { body: { external_url: url } }));
    }}>{t("product.media_video")}</Button>}>
      <input ref={input} type="file" accept="image/*,video/*,.glb,.usdz" multiple hidden onChange={(e) => { upload(e.target.files); e.target.value = ""; }} />
      <div onDragOver={(e) => { if (e.dataTransfer.types.includes("Files")) { e.preventDefault(); setOver(true); } }} onDragLeave={() => setOver(false)}
        onDrop={(e) => { if (e.dataTransfer.files.length) { e.preventDefault(); setOver(false); upload(e.dataTransfer.files); } }}
        className={cx("grid grid-cols-3 gap-2 rounded-lg sm:grid-cols-5", over && "ring-2 ring-blue-500 ring-offset-2")}>
        {media.map((m, i) => (
          <div key={m.id} draggable onDragStart={() => setDrag(m.id)} onDragEnd={() => setDrag(null)}
            onDragOver={(e) => e.preventDefault()} onDrop={(e) => { e.preventDefault(); reorder(m.id); }}
            className={cx("group relative aspect-square overflow-hidden rounded-lg bg-stone-100 ring-1 ring-stone-200", i === 0 && "col-span-2 row-span-2", drag === m.id && "opacity-40")}>
            {m.status === "processing" || m.status === "uploading" ? <div className="flex size-full items-center justify-center"><Spinner /></div>
              : m.kind === "external_video" ? <div className="flex size-full items-center justify-center p-2 text-center text-xs text-stone-600">▶ {new URL(m.external_url!).hostname}</div>
              : m.preview ? <img src={m.preview} alt={m.alt} className="size-full object-cover" draggable={false} />
              : <div className="flex size-full items-center justify-center text-xs text-stone-500">{m.kind}</div>}
            <div className="absolute inset-x-0 bottom-0 flex justify-between gap-1 bg-black/50 p-1 opacity-0 transition group-hover:opacity-100 group-focus-within:opacity-100">
              <button type="button" className="rounded px-1.5 text-xs text-white hover:bg-white/20" onClick={() => {
                const alt = prompt(t("product.media_alt"), m.alt);
                if (alt !== null) call(() => api(storePath(id!, `/products/${productId}/media/${m.id}`), { method: "PATCH", body: { alt } }));
              }}>ALT</button>
              <button type="button" aria-label={t("common.remove")} className="rounded px-1.5 text-xs text-white hover:bg-white/20"
                onClick={() => call(() => api(storePath(id!, `/products/${productId}/media/${m.id}`), { method: "DELETE" }))}>✕</button>
            </div>
          </div>
        ))}
        {Array.from({ length: uploading }, (_, i) => <div key={`u${i}`} className="flex aspect-square items-center justify-center rounded-lg bg-stone-50 ring-1 ring-stone-200"><Spinner /></div>)}
        <button type="button" onClick={() => input.current?.click()}
          className="flex aspect-square flex-col items-center justify-center gap-1 rounded-lg border-2 border-dashed border-stone-300 p-2 text-center text-xs text-stone-600 hover:bg-stone-50">
          <span className="text-xl">+</span>{media.length === 0 ? t("product.media_add") : ""}
        </button>
      </div>
    </Card>
  );
}
