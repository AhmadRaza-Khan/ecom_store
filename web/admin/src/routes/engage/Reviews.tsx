// Growth › Reviews (store feature "reviews"): moderate product and store
// reviews, approve customers' photos, feature the best, reply publicly,
// publish or reject in bulk, import from other review apps (specs-v2/48).
import { useRef, useState } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { BadgeCheck, Check, MessageSquareReply, Pin, Star, Store as StoreIcon, Trash2, Upload, X } from "lucide-react";
import { api, API_URL, ApiError, storePath } from "../../lib/api";
import { accessToken } from "../../lib/auth";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, BulkBar, Button, Card, confirmDialog, EmptyState, ErrorState, Input, Modal, Page, SegmentedViews, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { useDebounced } from "../products/ProductList";
import { FeatureOffBanner } from "../online-store/Features";
import type { Key } from "../../locales/en";

type Media = { id: string; kind: "image" | "video"; status: "pending" | "approved" | "rejected"; url: string; preview: string };
type Review = {
  id: string; kind: "product" | "store"; product_id: string | null; product_title: string; product_handle: string; author_name: string; author_email: string; rating: number;
  title: string; body: string; verified_buyer: boolean; status: "pending" | "published" | "rejected" | "spam"; reply: string; helpful_count: number;
  source: string; featured: boolean; spam_reasons: string[]; reward_code?: string; media: Media[]; created_at: string;
};
type Counts = { pending: number; published: number; rejected: number; spam: number; photos_pending: number; average: number };
type Status = "pending" | "published" | "rejected" | "spam" | "photos" | "";
type ImportResult = { imported: number; skipped: number; format: string; errors: string[] };

export function Stars({ n, size = "size-3.5" }: { n: number; size?: string }) {
  return (
    <span className="inline-flex" aria-label={`${n}/5`}>
      {[1, 2, 3, 4, 5].map((i) => <Star key={i} className={`${size} ${i <= n ? "fill-amber-400 text-amber-400" : "text-line-strong"}`} />)}
    </span>
  );
}

export function ReviewsPage() {
  const { t, date, num } = useI18n();
  const { id, handle, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [status, setStatus] = useState<Status>("pending");
  const [rating, setRating] = useState("");
  const [search, setSearch] = useState("");
  const q = useDebounced(search);
  const [page, setPage] = useState(1);
  const [sel, setSel] = useState<string[]>([]);
  const [replying, setReplying] = useState<Review | null>(null);
  const key = ["store", id, "reviews", status, rating, q, page];
  const list = useQuery({ queryKey: key, enabled: !!id, placeholderData: (p) => p,
    queryFn: () => api<{ data: Review[]; counts: Counts; has_more: boolean }>(storePath(id!, `/reviews?${new URLSearchParams(
      status === "photos" ? { photos: "pending", rating, q, page: String(page) } : { status, rating, q, page: String(page) })}`)) });
  const media = useMutation({
    mutationFn: ({ rid, mid, status }: { rid: string; mid: string; status: string }) => api(storePath(id!, `/reviews/${rid}/media/${mid}`), { method: "PATCH", body: { status } }),
    onSuccess: () => refresh(),
    onError: (e) => toast((e as Error).message, true),
  });
  const file = useRef<HTMLInputElement>(null);
  const importCSV = useMutation({
    mutationFn: async (f: File) => {
      const res = await fetch(API_URL + storePath(id!, "/reviews/import"), { method: "POST", body: f,
        headers: { Authorization: `Bearer ${await accessToken()}`, "Content-Type": "text/csv" } });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) throw new ApiError(res.status, data);
      return data as ImportResult;
    },
    onSuccess: (r) => { refresh(); toast(t("rev.imported", { n: num(r.imported), skipped: num(r.skipped) })); },
    onError: (e) => toast((e as Error).message, true),
  });
  const refresh = () => { void qc.invalidateQueries({ queryKey: ["store", id, "reviews"] }); setSel([]); };
  const moderate = useMutation({
    mutationFn: ({ rid, body }: { rid: string; body: Record<string, unknown> }) => api(storePath(id!, `/reviews/${rid}`), { method: "PATCH", body }),
    onSuccess: () => { refresh(); toast(t("common.saved")); },
    onError: (e) => toast((e as Error).message, true),
  });
  const bulk = useMutation({
    mutationFn: (action: string) => api<{ updated: number }>(storePath(id!, "/reviews/bulk"), { body: { ids: sel, action } }),
    onSuccess: (r) => { refresh(); toast(t("rev.bulk_done", { n: String(r.updated) })); },
  });
  const remove = useMutation({
    mutationFn: (rid: string) => api(storePath(id!, `/reviews/${rid}`), { method: "DELETE" }),
    onSuccess: () => { refresh(); toast(t("rev.deleted")); },
  });
  const edit = can("reviews.moderate");
  const c = list.data?.counts;
  const rows = list.data?.data ?? [];
  return (
    <Page title={t("rev.title")} description={c ? t("rev.description", { average: c.average.toFixed(1), published: num(c.published) }) : undefined}
      actions={edit && (
        <>
          <input ref={file} type="file" accept=".csv,text/csv" hidden onChange={(e) => { const f = e.target.files?.[0]; e.target.value = ""; if (f) importCSV.mutate(f); }} />
          <Button loading={importCSV.isPending} onClick={() => file.current?.click()}><Upload className="size-4" />{t("rev.import")}</Button>
        </>
      )}>
      <FeatureOffBanner feature="reviews" />
      <div className="flex flex-wrap items-center gap-2">
        <SegmentedViews<Status> value={status} onChange={(v) => { setStatus(v); setPage(1); setSel([]); }} label={t("rev.title")} items={[
          { value: "pending", label: t("rev.pending"), count: c ? num(c.pending) : undefined },
          { value: "published", label: t("rev.published"), count: c ? num(c.published) : undefined },
          { value: "photos", label: t("rev.photos_pending"), count: c ? num(c.photos_pending) : undefined },
          { value: "rejected", label: t("rev.rejected"), count: c ? num(c.rejected) : undefined },
          { value: "spam", label: t("rev.spam"), count: c ? num(c.spam) : undefined },
          { value: "", label: t("rev.all") },
        ]} />
        <Select aria-label={t("rev.rating")} value={rating} onChange={(e) => { setRating(e.target.value); setPage(1); }} className="w-auto">
          <option value="">{t("rev.any_rating")}</option>
          {[5, 4, 3, 2, 1].map((n) => <option key={n} value={n}>{"★".repeat(n)}</option>)}
        </Select>
        <Input type="search" className="max-w-xs" placeholder={t("rev.search")} aria-label={t("rev.search")} value={search} onChange={(e) => { setSearch(e.target.value); setPage(1); }} />
      </div>
      {sel.length > 0 && edit && (
        <BulkBar label={t("rev.selected", { n: String(sel.length) })} onClear={() => setSel([])}>
          <Button size="sm" onClick={() => bulk.mutate("publish")}><Check className="size-3.5" />{t("rev.publish")}</Button>
          <Button size="sm" onClick={() => bulk.mutate("reject")}><X className="size-3.5" />{t("rev.reject")}</Button>
          <Button size="sm" onClick={() => bulk.mutate("spam")}>{t("rev.mark_spam")}</Button>
          <Button size="sm" variant="plain" onClick={async () => { if (await confirmDialog({ title: t("rev.delete_title"), body: t("rev.delete_body"), tone: "critical", confirmLabel: t("common.delete") })) bulk.mutate("delete"); }}>
            <Trash2 className="size-3.5" />{t("common.delete")}</Button>
        </BulkBar>
      )}
      {importCSV.data && importCSV.data.errors.length > 0 && (
        <Card><p className="text-sm font-medium">{t("rev.import_errors", { n: num(importCSV.data.errors.length) })}</p>
          <ul className="mt-2 max-h-40 list-disc space-y-0.5 overflow-y-auto ps-5 text-xs text-ink-muted">{importCSV.data.errors.map((e) => <li key={e}>{e}</li>)}</ul></Card>
      )}
      {list.isError ? <ErrorState error={list.error} retry={() => list.refetch()} /> : list.isPending ? <Card><Skeleton lines={6} /></Card> : rows.length === 0 ? (
        <Card><EmptyState icon={<Star className="size-5" />} title={status === "pending" ? t("rev.empty_pending") : t("rev.empty")} body={t("rev.empty_body")} /></Card>
      ) : (
        <div className="space-y-3">
          {rows.map((r) => (
            <Card key={r.id}>
              <div className="flex gap-3">
                {edit && <input type="checkbox" className="mt-1" aria-label={t("rev.select")} checked={sel.includes(r.id)}
                  onChange={(e) => setSel(e.target.checked ? [...sel, r.id] : sel.filter((x) => x !== r.id))} />}
                <div className="min-w-0 flex-1 space-y-1.5">
                  <div className="flex flex-wrap items-center gap-2 text-sm">
                    <Stars n={r.rating} />
                    <span className="font-medium">{r.author_name}</span>
                    {r.verified_buyer && <span className="inline-flex items-center gap-1 text-[12px] text-success"><BadgeCheck className="size-3.5" />{t("rev.verified")}</span>}
                    <Badge tone={r.status === "published" ? "success" : r.status === "pending" ? "warning" : "critical"}>{t(`rev.status.${r.status}` as Key)}</Badge>
                    {r.featured && <Badge tone="info"><Pin className="me-1 size-3" />{t("rev.featured")}</Badge>}
                    <span className="text-[12px] text-ink-subtle">{date(r.created_at, { dateStyle: "medium" })}</span>
                  </div>
                  {r.kind === "store" || !r.product_id
                    ? <span className="inline-flex items-center gap-1 text-[13px] text-ink-muted"><StoreIcon className="size-3.5" />{t("rev.store_review")}</span>
                    : <Link to="/store/$handle/products/$productId" params={{ handle, productId: r.product_id }} className="text-[13px] text-ink-muted hover:underline">{r.product_title}</Link>}
                  {r.status === "spam" && r.spam_reasons.length > 0 && (
                    <p className="text-xs text-critical">{t("rev.spam_why", { reasons: r.spam_reasons.map((x) => t(`rev.spam.${x}` as Key)).join(", ") })}</p>
                  )}
                  {r.title && <p className="text-sm font-semibold">{r.title}</p>}
                  {r.body && <p className="whitespace-pre-wrap text-sm">{r.body}</p>}
                  {r.media.length > 0 && (
                    <ul className="flex flex-wrap gap-2 pt-1">
                      {r.media.map((m) => (
                        <li key={m.id} className={`relative overflow-hidden rounded-md border ${m.status === "rejected" ? "border-critical opacity-50" : m.status === "pending" ? "border-warning" : "border-line"}`}>
                          <a href={m.url} target="_blank" rel="noreferrer" className="block size-20 bg-subtle">
                            {m.kind === "video" ? <video src={m.url} muted className="size-full object-cover" /> : <img src={m.preview || m.url} alt="" className="size-full object-cover" />}
                          </a>
                          {edit && m.status !== "approved" && <button type="button" className="absolute bottom-0 start-0 bg-success/90 px-1.5 text-[11px] text-white"
                            onClick={() => media.mutate({ rid: r.id, mid: m.id, status: "approved" })}>{t("rev.approve")}</button>}
                          {edit && m.status !== "rejected" && <button type="button" className="absolute bottom-0 end-0 bg-critical/90 px-1.5 text-[11px] text-white"
                            onClick={() => media.mutate({ rid: r.id, mid: m.id, status: "rejected" })}>{t("rev.hide")}</button>}
                        </li>
                      ))}
                    </ul>
                  )}
                  {r.reward_code && <p className="text-xs text-ink-muted">{t("rev.reward_sent", { code: r.reward_code })}</p>}
                  {r.reply && <p className="rounded-md border-s-2 border-brand bg-subtle px-3 py-2 text-[13px]"><span className="block text-xs font-medium text-ink-muted">{t("rev.your_reply")}</span>{r.reply}</p>}
                  <p className="text-xs text-ink-subtle" dir="ltr">{r.author_email}{r.helpful_count > 0 && ` · ${t("rev.helpful", { n: String(r.helpful_count) })}`}</p>
                </div>
                {edit && (
                  <div className="flex shrink-0 flex-col gap-1.5">
                    {r.status !== "published" && <Button size="sm" variant="primary" onClick={() => moderate.mutate({ rid: r.id, body: { status: "published" } })}>{t("rev.publish")}</Button>}
                    {r.status !== "rejected" && <Button size="sm" onClick={() => moderate.mutate({ rid: r.id, body: { status: "rejected" } })}>{t("rev.reject")}</Button>}
                    {r.status === "published" && <Button size="sm" variant="plain" onClick={() => moderate.mutate({ rid: r.id, body: { featured: !r.featured } })}>
                      <Pin className="size-3.5" />{r.featured ? t("rev.unfeature") : t("rev.feature")}</Button>}
                    {r.status !== "spam" && <Button size="sm" variant="plain" onClick={() => moderate.mutate({ rid: r.id, body: { status: "spam" } })}>{t("rev.mark_spam")}</Button>}
                    <Button size="sm" variant="plain" onClick={() => setReplying(r)}><MessageSquareReply className="size-3.5" />{t("rev.reply")}</Button>
                    <Button size="sm" variant="plain" aria-label={t("common.delete")} onClick={async () => {
                      if (await confirmDialog({ title: t("rev.delete_title"), body: t("rev.delete_body"), tone: "critical", confirmLabel: t("common.delete") })) remove.mutate(r.id);
                    }}><Trash2 className="size-3.5" /></Button>
                  </div>
                )}
              </div>
            </Card>
          ))}
          <div className="flex justify-between">
            <Button disabled={page <= 1} onClick={() => setPage(page - 1)}>{t("common.back")}</Button>
            <Button disabled={!list.data?.has_more} onClick={() => setPage(page + 1)}>{t("products.load_more")}</Button>
          </div>
        </div>
      )}
      {replying && <ReplyModal r={replying} onClose={() => setReplying(null)} onSave={(reply) => moderate.mutate({ rid: replying.id, body: { reply } }, { onSuccess: () => setReplying(null) })} />}
    </Page>
  );
}

function ReplyModal({ r, onClose, onSave }: { r: Review; onClose: () => void; onSave: (reply: string) => void }) {
  const { t } = useI18n();
  const [reply, setReply] = useState(r.reply);
  return (
    <Modal open title={t("rev.reply_title", { name: r.author_name })} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" onClick={() => onSave(reply)}>{t("rev.post_reply")}</Button></>}>
      <p className="mb-3 text-[13px] text-ink-muted">{t("rev.reply_hint")}</p>
      <Textarea rows={4} autoFocus maxLength={2000} value={reply} onChange={(e) => setReply(e.target.value)} />
    </Modal>
  );
}
