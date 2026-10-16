// Growth › Reviews (store feature "reviews"): moderate product reviews,
// reply publicly, publish or reject in bulk.
import { useState } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { BadgeCheck, Check, MessageSquareReply, Star, Trash2, X } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, BulkBar, Button, Card, confirmDialog, EmptyState, ErrorState, Input, Modal, Page, SegmentedViews, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { useDebounced } from "../products/ProductList";
import { FeatureOffBanner } from "../online-store/Features";
import type { Key } from "../../locales/en";

type Review = {
  id: string; product_id: string; product_title: string; product_handle: string; author_name: string; author_email: string; rating: number;
  title: string; body: string; verified_buyer: boolean; status: "pending" | "published" | "rejected"; reply: string; helpful_count: number;
  source: string; created_at: string;
};
type Counts = { pending: number; published: number; rejected: number; average: number };
type Status = "pending" | "published" | "rejected" | "";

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
    queryFn: () => api<{ data: Review[]; counts: Counts; has_more: boolean }>(storePath(id!, `/reviews?${new URLSearchParams({ status, rating, q, page: String(page) })}`)) });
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
  const edit = can("products.edit");
  const c = list.data?.counts;
  const rows = list.data?.data ?? [];
  return (
    <Page title={t("rev.title")} description={c ? t("rev.description", { average: c.average.toFixed(1), published: num(c.published) }) : undefined}>
      <FeatureOffBanner feature="reviews" />
      <div className="flex flex-wrap items-center gap-2">
        <SegmentedViews<Status> value={status} onChange={(v) => { setStatus(v); setPage(1); setSel([]); }} label={t("rev.title")} items={[
          { value: "pending", label: t("rev.pending"), count: c ? num(c.pending) : undefined },
          { value: "published", label: t("rev.published"), count: c ? num(c.published) : undefined },
          { value: "rejected", label: t("rev.rejected"), count: c ? num(c.rejected) : undefined },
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
          <Button size="sm" variant="plain" onClick={async () => { if (await confirmDialog({ title: t("rev.delete_title"), body: t("rev.delete_body"), tone: "critical", confirmLabel: t("common.delete") })) bulk.mutate("delete"); }}>
            <Trash2 className="size-3.5" />{t("common.delete")}</Button>
        </BulkBar>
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
                    <span className="text-[12px] text-ink-subtle">{date(r.created_at, { dateStyle: "medium" })}</span>
                  </div>
                  <Link to="/store/$handle/products/$productId" params={{ handle, productId: r.product_id }} className="text-[13px] text-ink-muted hover:underline">{r.product_title}</Link>
                  {r.title && <p className="text-sm font-semibold">{r.title}</p>}
                  {r.body && <p className="whitespace-pre-wrap text-sm">{r.body}</p>}
                  {r.reply && <p className="rounded-md border-s-2 border-brand bg-subtle px-3 py-2 text-[13px]"><span className="block text-xs font-medium text-ink-muted">{t("rev.your_reply")}</span>{r.reply}</p>}
                  <p className="text-xs text-ink-subtle" dir="ltr">{r.author_email}{r.helpful_count > 0 && ` · ${t("rev.helpful", { n: String(r.helpful_count) })}`}</p>
                </div>
                {edit && (
                  <div className="flex shrink-0 flex-col gap-1.5">
                    {r.status !== "published" && <Button size="sm" variant="primary" onClick={() => moderate.mutate({ rid: r.id, body: { status: "published" } })}>{t("rev.publish")}</Button>}
                    {r.status !== "rejected" && <Button size="sm" onClick={() => moderate.mutate({ rid: r.id, body: { status: "rejected" } })}>{t("rev.reject")}</Button>}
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
