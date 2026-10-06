import { useRef, useState } from "react";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { uploadFile } from "../../lib/upload";
import { Badge, Banner, Button, Card, confirmDialog, cx, EmptyState, Input, Page, Skeleton, Spinner, useToast } from "../../components/ui";
import { BackToSettings } from "./Settings";

type Asset = {
  id: string; kind: string; filename: string; content_type: string; size: number; width?: number; height?: number;
  alt: string; status: string; error?: string; url?: string; dominant_color?: string;
  variants: { width: number; format: string; url: string }[]; created_at: string;
};

export function FilesSettings() {
  const { t, bytes } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [q, setQ] = useState("");
  const [uploads, setUploads] = useState<{ name: string; progress: number }[]>([]);
  const [drag, setDrag] = useState(false);
  const input = useRef<HTMLInputElement>(null);

  const usage = useQuery({ queryKey: ["store", id, "files", "storage"], enabled: !!id, queryFn: () => api<{ bytes_used: number; quota_bytes: number }>(storePath(id!, "/files/storage")) });
  const list = useInfiniteQuery({
    queryKey: ["store", id, "files", q],
    enabled: !!id,
    initialPageParam: "",
    queryFn: ({ pageParam }) => api<{ data: Asset[]; page_info: { has_next_page: boolean; end_cursor?: string } }>(
      storePath(id!, `/files?${new URLSearchParams({ q, ...(pageParam ? { after: pageParam } : {}) })}`)),
    getNextPageParam: (last) => (last.page_info.has_next_page ? last.page_info.end_cursor : undefined),
    // processing assets update via the event stream; poll as a fallback while any is pending
    refetchInterval: (query) => (query.state.data?.pages.some((p) => p.data.some((a) => a.status === "processing")) ? 4000 : false),
  });

  const uploadOne = async (file: File) => {
    const name = file.name;
    setUploads((u) => [...u, { name, progress: 0 }]);
    try {
      await uploadFile(id!, file, "library", (p) => setUploads((u) => u.map((x) => (x.name === name ? { ...x, progress: p } : x))));
    } catch (e) {
      toast(`${name}: ${(e as Error).message}`, true);
    } finally {
      setUploads((u) => u.filter((x) => x.name !== name));
      qc.invalidateQueries({ queryKey: ["store", id, "files"] });
    }
  };
  const uploadAll = (files: FileList | null) => files && Array.from(files).forEach(uploadOne);

  const del = useMutation({
    mutationFn: (a: Asset) => api(storePath(id!, `/files/${a.id}`), { method: "DELETE" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["store", id, "files"] }),
    onError: (e) => toast(e.message, true),
  });

  const assets = list.data?.pages.flatMap((p) => p.data) ?? [];
  const thumb = (a: Asset) => a.variants.find((v) => v.width <= 400 && v.format === "webp")?.url ?? a.variants[0]?.url ?? (a.kind === "image" ? a.url : undefined);

  return (
    <Page title={t("files.title")} back={<BackToSettings />}
      actions={<><input ref={input} type="file" multiple hidden onChange={(e) => { uploadAll(e.target.files); e.target.value = ""; }} />
        <Button variant="primary" onClick={() => input.current?.click()}>{t("files.upload")}</Button></>}>
      {usage.data && (
        <div className="space-y-1">
          <p className="text-sm text-stone-600">{t("files.storage", { used: bytes(usage.data.bytes_used), quota: bytes(usage.data.quota_bytes) })}</p>
          <div className="h-1.5 overflow-hidden rounded-full bg-stone-200"><div className="h-full bg-stone-800" style={{ width: `${Math.min(100, (usage.data.bytes_used / Math.max(1, usage.data.quota_bytes)) * 100)}%` }} /></div>
        </div>
      )}
      {uploads.map((u) => (
        <Banner key={u.name} tone="info">{t("files.uploading", { name: u.name })} — {Math.round(u.progress * 100)}%</Banner>
      ))}
      <Input type="search" placeholder={t("common.search")} value={q} onChange={(e) => setQ(e.target.value)} />
      <div
        onDragOver={(e) => { e.preventDefault(); setDrag(true); }} onDragLeave={() => setDrag(false)}
        onDrop={(e) => { e.preventDefault(); setDrag(false); uploadAll(e.dataTransfer.files); }}
        className={cx("rounded-xl transition", drag && "ring-2 ring-blue-500 ring-offset-4")}>
        <Card>
          {list.isPending ? <Skeleton /> : assets.length === 0 ? <EmptyState title={t("files.drop")} body={t("files.empty")} /> : (
            <ul className="grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-5">
              {assets.map((a) => (
                <li key={a.id} className="group overflow-hidden rounded-lg ring-1 ring-stone-200">
                  <div className="flex aspect-square items-center justify-center bg-stone-100" style={{ background: a.dominant_color }}>
                    {a.status === "processing" ? <Spinner /> : thumb(a) ? <img src={thumb(a)} alt={a.alt} loading="lazy" className="size-full object-cover" /> :
                      <span className="text-xs uppercase text-stone-500">{a.filename.split(".").pop()}</span>}
                  </div>
                  <div className="space-y-1 p-2">
                    <div className="truncate text-xs font-medium" title={a.filename} dir="ltr">{a.filename}</div>
                    <div className="flex items-center justify-between gap-1 text-xs text-stone-500">
                      <span>{bytes(a.size)}</span>
                      {a.status === "failed" ? <Badge tone="critical">{t("files.failed")}</Badge> : a.status === "processing" && <Badge>{t("files.processing")}</Badge>}
                    </div>
                    <div className="flex gap-1 opacity-100 sm:opacity-0 sm:group-hover:opacity-100">
                      {a.url && <Button variant="plain" className="px-1.5 text-xs" onClick={() => navigator.clipboard.writeText(a.url!).then(() => toast(t("files.copied")))}>{t("files.copy_link")}</Button>}
                      <Button variant="plain" className="px-1.5 text-xs text-red-700" onClick={async () => { if (await confirmDialog({ title: t("files.delete_confirm", { name: a.filename }), confirmLabel: t("common.delete"), tone: "critical" })) del.mutate(a); }}>{t("common.delete")}</Button>
                    </div>
                  </div>
                </li>
              ))}
            </ul>
          )}
          {list.hasNextPage && <div className="mt-3 text-center"><Button onClick={() => list.fetchNextPage()} loading={list.isFetchingNextPage}>{t("chooser.load_more")}</Button></div>}
        </Card>
      </div>
    </Page>
  );
}
