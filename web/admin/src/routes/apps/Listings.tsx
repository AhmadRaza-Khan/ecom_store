// Developer apps in the App Store (specs-v2/43 §6, pass 5): listings with
// filters, an app's page with screenshots, plans, data access and reviews,
// the page where a merchant approves what an app charges, and the charges
// of an installed app.
import { useState } from "react";
import { Link, useParams } from "@tanstack/react-router";
import { ArrowLeft, BadgeCheck, Blocks, Check, ExternalLink, Search, Star } from "lucide-react";
import { api, isAuthPrompt, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import {
  LISTING_CATEGORIES, major, useInstalledAppCharges, useListing, useListings, type AppCharge, type AppListing, type ChargeApproval, type ListingFilters, type Plan,
} from "../../lib/applistings";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Badge, Banner, Button, Card, cx, EmptyState, ErrorState, Field, Input, Modal, Page, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { Stars } from "../../components/Stars";
import type { Key } from "../../locales/en";

function ListingIcon({ l, size = "md" }: { l: Pick<AppListing, "icon" | "name">; size?: "md" | "lg" }) {
  const cls = size === "lg" ? "size-14 rounded-2xl" : "size-10 rounded-xl";
  if (l.icon) return <img src={l.icon.url} alt="" className={cx(cls, "shrink-0 object-cover")} loading="lazy" />;
  return <span className={cx(cls, "flex shrink-0 items-center justify-center bg-muted text-ink-muted")}><Blocks className="size-5" strokeWidth={1.75} aria-hidden /></span>;
}

// usePlanPrice: "Free", "Free plan available", or the lowest price.
function usePriceLabel() {
  const { t, money } = useI18n();
  const plan = (p: Plan) => {
    if (p.kind === "free" || p.price_minor === 0) return t("alist.free");
    const amount = money(major(p.price_minor), p.currency || "QAR");
    if (p.kind === "recurring") return t(p.interval === "year" ? "alist.per_year" : "alist.per_month", { amount });
    if (p.kind === "usage") return t("alist.usage_from", { amount });
    return t("alist.one_time", { amount });
  };
  const listing = (l: AppListing) => {
    if (l.free) return t("alist.free");
    const paid = l.plans.filter((p) => p.kind !== "free" && p.price_minor > 0).sort((a, b) => a.price_minor - b.price_minor);
    const hasFree = l.plans.some((p) => p.kind === "free" || p.price_minor === 0);
    const from = paid[0] ? plan(paid[0]) : t("alist.free");
    return hasFree ? t("alist.free_plan_and", { price: from }) : from;
  };
  return { plan, listing };
}

function BuiltBadge() {
  const { t } = useI18n();
  return <Badge tone="info"><BadgeCheck className="size-3" aria-hidden />{t("alist.built")}</Badge>;
}

// DeveloperApps: apps by developers, on the App Store page.
export function DeveloperApps() {
  const { t } = useI18n();
  const { handle } = useStore();
  const price = usePriceLabel();
  const [f, setF] = useState<ListingFilters>({ q: "", category: "", price: "", built: false, sort: "popular" });
  const [typed, setTyped] = useState("");
  const q = useListings(f);
  const anyFilter = f.q || f.category || f.price || f.built;
  // Nothing listed yet and no filter: say nothing.
  if (q.data && q.data.length === 0 && !anyFilter) return null;
  return (
    <section className="space-y-3" aria-labelledby="dev-apps">
      <div>
        <h2 id="dev-apps" className="text-base font-semibold text-ink">{t("alist.title")}</h2>
        <p className="text-[13px] text-ink-muted">{t("alist.hint")}</p>
      </div>
      <form className="flex flex-wrap items-center gap-2" onSubmit={(e) => { e.preventDefault(); setF({ ...f, q: typed.trim() }); }}>
        <div className="relative w-full max-w-xs">
          <Search className="pointer-events-none absolute start-3 top-1/2 size-4 -translate-y-1/2 text-ink-subtle" aria-hidden />
          <Input type="search" value={typed} onChange={(e) => { setTyped(e.target.value); if (!e.target.value) setF({ ...f, q: "" }); }}
            placeholder={t("alist.search")} aria-label={t("alist.search")} className="ps-9" />
        </div>
        <Select aria-label={t("alist.category")} value={f.category} onChange={(e) => setF({ ...f, category: e.target.value })} className="w-auto">
          <option value="">{t("alist.all_categories")}</option>
          {LISTING_CATEGORIES.map((c) => <option key={c} value={c}>{t(`alist.cat.${c}` as Key)}</option>)}
        </Select>
        <Select aria-label={t("alist.price")} value={f.price} onChange={(e) => setF({ ...f, price: e.target.value as ListingFilters["price"] })} className="w-auto">
          <option value="">{t("alist.any_price")}</option>
          <option value="free">{t("alist.free")}</option>
          <option value="paid">{t("alist.paid")}</option>
        </Select>
        <Select aria-label={t("alist.sort")} value={f.sort} onChange={(e) => setF({ ...f, sort: e.target.value as ListingFilters["sort"] })} className="w-auto">
          <option value="popular">{t("alist.sort.popular")}</option>
          <option value="rating">{t("alist.sort.rating")}</option>
          <option value="newest">{t("alist.sort.newest")}</option>
        </Select>
        <label className="flex items-center gap-2 text-[13px] text-ink">
          <input type="checkbox" className="size-4 accent-brand" checked={f.built} onChange={(e) => setF({ ...f, built: e.target.checked })} />{t("alist.built_only")}
        </label>
      </form>
      {q.isError ? <ErrorState error={q.error} retry={() => q.refetch()} /> : !q.data ? <Card><Skeleton lines={4} /></Card> : q.data.length === 0 ? (
        <Card><EmptyState icon={<Search />} title={t("astore.no_results")} /></Card>
      ) : (
        <ul className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
          {q.data.map((l) => (
            <li key={l.app_id}>
              <Link to="/store/$handle/apps/store/p/$listing" params={{ handle, listing: l.handle }}
                className="surface flex h-full flex-col gap-3 p-4 transition-shadow hover:shadow-md">
                <div className="flex items-start gap-3">
                  <ListingIcon l={l} />
                  <div className="min-w-0 flex-1">
                    <p className="truncate text-sm font-semibold text-ink" dir="auto">{l.name}</p>
                    <p className="truncate text-xs text-ink-muted" dir="auto">{t("astore.by", { developer: l.developer })}</p>
                  </div>
                  {l.installed && <Badge tone="success"><Check className="size-3" />{t("astore.installed")}</Badge>}
                </div>
                <p className="line-clamp-2 flex-1 text-[13px] text-ink-muted" dir="auto">{l.tagline}</p>
                <div className="flex flex-wrap items-center gap-2 text-[13px]">
                  {l.review_count > 0 ? <span className="flex items-center gap-1"><Stars rating={l.rating} label={t("alist.rating_label", { rating: l.rating.toFixed(1) })} /><span className="text-ink-muted">({l.review_count})</span></span>
                    : <span className="text-ink-subtle">{t("alist.no_reviews_yet")}</span>}
                  {l.built_for_sooquna && <BuiltBadge />}
                </div>
                <p className="text-[13px] font-medium text-ink">{price.listing(l)}</p>
              </Link>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

function embedVideo(url: string) {
  try {
    const u = new URL(url);
    if (u.hostname.endsWith("youtube.com")) {
      const v = u.searchParams.get("v");
      return v ? `https://www.youtube-nocookie.com/embed/${encodeURIComponent(v)}` : null;
    }
    if (u.hostname === "youtu.be") return `https://www.youtube-nocookie.com/embed/${encodeURIComponent(u.pathname.slice(1))}`;
    if (u.hostname.endsWith("vimeo.com")) {
      const id = u.pathname.split("/").filter(Boolean).pop();
      return id && /^\d+$/.test(id) ? `https://player.vimeo.com/video/${id}?dnt=1` : null;
    }
  } catch { /* not a URL */ }
  return null;
}

// ListingPage: one developer app in the App Store.
export function ListingPage() {
  const { t, date } = useI18n();
  const { handle, can } = useStore();
  const { listing } = useParams({ strict: false }) as { listing: string };
  const q = useListing(listing);
  const price = usePriceLabel();
  const [shot, setShot] = useState<number | null>(null);
  const back = <Link to="/store/$handle/apps/store" params={{ handle }} className="inline-flex items-center gap-1 text-sm text-ink-muted hover:text-ink"><ArrowLeft className="size-4 rtl:rotate-180" />{t("astore.store_title")}</Link>;
  if (q.isError) return <Page title={t("astore.store_title")} back={back}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!q.data) return <Page title={t("astore.store_title")} back={back}><Card><Skeleton lines={8} /></Card></Page>;
  const { listing: l, reviews } = q.data;
  const video = l.video_url ? embedVideo(l.video_url) : null;
  const link = (href: string, label: Key) => href && (
    <a href={href} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1 font-medium text-brand hover:underline">{t(label)}<ExternalLink className="size-3" aria-hidden /></a>
  );
  return (
    <Page title={l.name} back={back}
      actions={l.installed ? <Link to="/store/$handle/apps" params={{ handle }}><Button>{t("astore.open_installed")}</Button></Link>
        : can("apps.manage") && l.install_url && <a href={l.install_url}><Button variant="primary">{t("astore.install")}</Button></a>}>
      <Card>
        <div className="flex flex-wrap items-start gap-4">
          <ListingIcon l={l} size="lg" />
          <div className="min-w-0 flex-1">
            <p className="text-sm text-ink-muted" dir="auto">{t("astore.by", { developer: l.developer })} · {price.listing(l)}</p>
            <div className="mt-1 flex flex-wrap items-center gap-2">
              {l.review_count > 0 && <span className="flex items-center gap-1 text-[13px]"><Stars rating={l.rating} />
                <span className="text-ink-muted">{t("alist.rating_n", { rating: l.rating.toFixed(1), n: l.review_count })}</span></span>}
              {l.built_for_sooquna && <BuiltBadge />}
              {l.installed && <Badge tone="success"><Check className="size-3" />{t("astore.installed")}</Badge>}
              {l.categories.map((c) => <Badge key={c}>{t(`alist.cat.${c}` as Key)}</Badge>)}
            </div>
            <p className="mt-3 text-sm text-ink" dir="auto">{l.tagline}</p>
          </div>
        </div>
        {l.built_for_sooquna && <p className="mt-4 text-[13px] text-ink-muted">{t("alist.built_hint")}</p>}
      </Card>
      {(l.screenshots.length > 0 || video) && (
        <Card>
          <ul className="flex snap-x gap-3 overflow-x-auto pb-1">
            {video && <li className="aspect-video w-[min(32rem,85vw)] shrink-0 snap-start overflow-hidden rounded-lg bg-muted">
              <iframe src={video} title={t("alist.video", { name: l.name })} className="size-full" allow="encrypted-media; picture-in-picture" allowFullScreen loading="lazy"
                sandbox="allow-scripts allow-same-origin allow-presentation" referrerPolicy="strict-origin-when-cross-origin" />
            </li>}
            {l.screenshots.map((s, i) => (
              <li key={s.id} className="shrink-0 snap-start">
                <button type="button" onClick={() => setShot(i)} className="block overflow-hidden rounded-lg border border-line">
                  <img src={s.url} alt={s.alt || t("alist.screenshot_n", { n: i + 1 })} className="h-56 w-auto object-cover" loading="lazy" />
                </button>
              </li>
            ))}
          </ul>
        </Card>
      )}
      <div className="grid gap-4 lg:grid-cols-[1fr_20rem]">
        <div className="space-y-4">
          <Card title={t("alist.about")}><p className="whitespace-pre-line text-sm text-ink" dir="auto">{l.description}</p></Card>
          {l.plans.length > 0 && (
            <Card title={t("alist.pricing")}>
              <ul className="grid gap-3 sm:grid-cols-2">
                {l.plans.map((p, i) => (
                  <li key={i} className="rounded-lg border border-line p-4">
                    <p className="text-sm font-semibold text-ink" dir="auto">{p.name}</p>
                    <p className="mt-0.5 text-sm text-ink">{price.plan(p)}</p>
                    {!!p.trial_days && <p className="text-xs text-ink-muted">{t("alist.trial_days", { n: p.trial_days })}</p>}
                    {p.features.length > 0 && <ul className="mt-2 space-y-1 text-[13px] text-ink-muted">
                      {p.features.map((x) => <li key={x} className="flex gap-1.5" dir="auto"><Check className="mt-0.5 size-3.5 shrink-0 text-success" />{x}</li>)}
                    </ul>}
                  </li>
                ))}
              </ul>
              <p className="mt-3 text-xs text-ink-muted">{t("alist.pricing_hint")}</p>
            </Card>
          )}
          <ListingReviews l={l} reviews={reviews} onSaved={() => q.refetch()} />
        </div>
        <div className="space-y-4">
          <Card title={t("alist.data_access")}>
            {l.data_access.length === 0 ? <p className="text-sm text-ink-muted">{t("alist.no_data")}</p> : (
              <ul className="space-y-1.5 text-[13px] text-ink">
                {l.data_access.map((s) => <li key={s.key} className="flex items-start gap-2"><Badge tone={s.write ? "warning" : "neutral"}>{t(s.write ? "alist.edit" : "alist.view")}</Badge>
                  <span>{s.description}</span></li>)}
              </ul>
            )}
          </Card>
          <Card title={t("alist.details")}>
            <dl className="space-y-2 text-[13px]">
              <div><dt className="text-ink-muted">{t("astore.developer")}</dt><dd className="text-ink" dir="auto">{l.developer}</dd></div>
              {l.languages.length > 0 && <div><dt className="text-ink-muted">{t("alist.languages")}</dt><dd className="text-ink">{l.languages.map((x) => x.toUpperCase()).join(", ")}</dd></div>}
              {l.listed_at && <div><dt className="text-ink-muted">{t("alist.listed")}</dt><dd className="text-ink">{date(l.listed_at)}</dd></div>}
              <div><dt className="text-ink-muted">{t("alist.installs")}</dt><dd className="text-ink">{l.installs.toLocaleString()}</dd></div>
            </dl>
            <div className="mt-4 flex flex-col gap-1.5 text-[13px]">
              {link(l.support_url, "alist.support")}
              {l.support_email && <a href={`mailto:${l.support_email}`} className="font-medium text-brand hover:underline" dir="ltr">{l.support_email}</a>}
              {link(l.docs_url, "alist.docs")}
              {link(l.privacy_url, "alist.privacy")}
            </div>
          </Card>
        </div>
      </div>
      {shot !== null && l.screenshots[shot] && (
        <Modal open size="full" title={t("alist.screenshot_n", { n: shot + 1 })} onClose={() => setShot(null)}
          footer={l.screenshots.length > 1 && <>
            <Button onClick={() => setShot((shot - 1 + l.screenshots.length) % l.screenshots.length)}>{t("alist.prev")}</Button>
            <Button onClick={() => setShot((shot + 1) % l.screenshots.length)}>{t("alist.next")}</Button>
          </>}>
          <img src={l.screenshots[shot].url} alt={l.screenshots[shot].alt} className="mx-auto max-h-[70vh] w-auto" />
        </Modal>
      )}
    </Page>
  );
}

function ListingReviews({ l, reviews, onSaved }: { l: AppListing; reviews: { id: string; author: string; rating: number; body: string; reply: string; created_at: string }[]; onSaved: () => void }) {
  const { t, date } = useI18n();
  const { id, can } = useStore();
  const toast = useToast();
  const [editing, setEditing] = useState(false);
  const [rating, setRating] = useState(l.my_review?.rating ?? 5);
  const [body, setBody] = useState(l.my_review?.body ?? "");
  const path = storePath(id!, `/app-store/listings/${l.handle}/review`);
  const save = useMutation({
    mutationFn: () => api(path, { method: "PUT", body: { rating, body } }),
    onSuccess: () => { toast(t("alist.review_saved")); setEditing(false); onSaved(); },
    onError: (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const remove = useMutation({
    mutationFn: () => api(path, { method: "DELETE" }),
    onSuccess: () => { toast(t("alist.review_deleted")); setEditing(false); setBody(""); setRating(5); onSaved(); },
    onError: (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const canReview = can("apps.manage") && l.installed;
  return (
    <Card title={l.review_count ? t("alist.reviews_n", { n: l.review_count, rating: l.rating.toFixed(1) }) : t("alist.reviews")}
      actions={canReview && !editing && <Button variant="plain" onClick={() => setEditing(true)}>{l.my_review ? t("alist.edit_review") : t("alist.write_review")}</Button>}>
      {editing && (
        <div className="mb-5 space-y-3 rounded-lg border border-line p-4">
          <fieldset>
            <legend className="mb-1 text-sm font-medium text-ink">{t("alist.your_rating")}</legend>
            <div className="flex gap-1">
              {[1, 2, 3, 4, 5].map((i) => (
                <button key={i} type="button" aria-label={t("alist.stars", { n: i })} aria-pressed={rating === i} onClick={() => setRating(i)}>
                  <Star className={`size-6 ${i <= rating ? "fill-amber-400 text-amber-400" : "text-line-strong"}`} />
                </button>
              ))}
            </div>
          </fieldset>
          <Field label={t("alist.your_review")} optional><Textarea rows={4} maxLength={2000} value={body} onChange={(e) => setBody(e.target.value)} /></Field>
          <div className="flex flex-wrap gap-2">
            <Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>
            <Button onClick={() => setEditing(false)}>{t("common.cancel")}</Button>
            {l.my_review && <Button variant="plain" loading={remove.isPending} onClick={() => remove.mutate()}><span className="text-danger">{t("common.delete")}</span></Button>}
          </div>
        </div>
      )}
      {!l.installed && !editing && <p className="mb-3 text-xs text-ink-muted">{t("alist.review_after_install")}</p>}
      {reviews.length === 0 ? <p className="text-sm text-ink-muted">{t("alist.no_reviews")}</p> : (
        <ul className="space-y-4">
          {reviews.map((r) => (
            <li key={r.id} className="text-sm">
              <div className="flex flex-wrap items-center gap-2"><Stars rating={r.rating} label={t("alist.rating_label", { rating: String(r.rating) })} /><span className="font-medium text-ink" dir="auto">{r.author}</span>
                <span className="text-xs text-ink-muted">{date(r.created_at)}</span></div>
              {r.body && <p className="mt-1 whitespace-pre-line text-ink" dir="auto">{r.body}</p>}
              {r.reply && <p className="mt-2 border-s-2 border-line ps-3 text-ink-muted" dir="auto">
                <span className="block text-xs font-medium">{t("alist.reply_from", { developer: l.developer })}</span>{r.reply}</p>}
            </li>
          ))}
        </ul>
      )}
    </Card>
  );
}

// useChargeLabel: what a charge costs, in words.
export function useChargeLabel() {
  const { t, money } = useI18n();
  return (c: Pick<AppCharge, "kind" | "price_minor" | "currency" | "interval" | "capped_amount_minor">) => {
    if (c.kind === "usage") return t("alist.charge.usage", { cap: money(major(c.capped_amount_minor ?? 0), c.currency) });
    const amount = money(major(c.price_minor), c.currency);
    if (c.kind === "one_time") return t("alist.one_time", { amount });
    return t(c.interval === "year" ? "alist.per_year" : "alist.per_month", { amount });
  };
}

const statusTone = { pending: "warning", active: "success", cancelled: "neutral", declined: "neutral", expired: "neutral" } as const;

// ChargeApprovalPage: where an app sends the merchant to approve a charge
// (its confirmation URL). Approving or declining goes back to the app.
export function ChargeApprovalPage() {
  const { t, date, money } = useI18n();
  const { id, handle, can } = useStore();
  const { chargeId } = useParams({ strict: false }) as { chargeId: string };
  const token = new URLSearchParams(location.search).get("token") ?? "";
  const label = useChargeLabel();
  const toast = useToast();
  const q = useQuery({
    queryKey: ["store", id, "app-charge", chargeId], enabled: !!id, retry: false,
    queryFn: () => api<ChargeApproval>(storePath(id!, `/app-charges/${chargeId}?token=${encodeURIComponent(token)}`)),
  });
  const qc = useQueryClient();
  const decide = useMutation({
    mutationFn: (approve: boolean) => api<{ charge: AppCharge; return_url: string }>(storePath(id!, `/app-charges/${chargeId}/${approve ? "approve" : "decline"}`), { body: { token } }),
    onSuccess: (r) => {
      void qc.invalidateQueries({ queryKey: ["store", id, "installed-apps"] });
      toast(t(r.charge.status === "active" ? "alist.charge.approved" : "alist.charge.declined"));
      if (/^https:\/\//.test(r.return_url) || r.return_url.startsWith(location.origin)) window.location.assign(r.return_url);
      else void q.refetch();
    },
    onError: (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const title = t("alist.charge.title");
  if (q.isError) return <Page title={title} narrow><ErrorState error={q.error} /></Page>;
  if (!q.data) return <Page title={title} narrow><Card><Skeleton lines={6} /></Card></Page>;
  const c = q.data;
  const trial = c.trial_days > 0 && !c.trial_used;
  const row = (k: Key, v: React.ReactNode) => <div className="flex flex-wrap justify-between gap-2 py-2.5 text-sm"><dt className="text-ink-muted">{t(k)}</dt><dd className="text-end text-ink">{v}</dd></div>;
  return (
    <Page title={title} narrow>
      {c.test && <Banner tone="info">{t("alist.charge.test")}</Banner>}
      <Card>
        <p className="text-sm text-ink-muted" dir="auto">{t("alist.charge.asks", { app: c.app_name, developer: c.developer })}</p>
        <p className="mt-3 text-lg font-semibold text-ink" dir="auto">{c.name}</p>
        <p className="text-base text-ink">{label(c)}</p>
        <dl className="mt-4 divide-y divide-line">
          {row("alist.charge.kind", t(`alist.charge.kind.${c.kind}` as Key))}
          {c.kind === "usage" && row("alist.charge.cap", money(major(c.capped_amount_minor ?? 0), c.currency))}
          {c.trial_days > 0 && row("alist.charge.trial", trial ? t("alist.trial_days", { n: c.trial_days }) : t("alist.charge.trial_used"))}
          {row("alist.charge.status", <Badge tone={statusTone[c.status]}>{t(`alist.charge.status.${c.status}` as Key)}</Badge>)}
          {row("alist.charge.asked", date(c.created_at))}
        </dl>
        {c.terms && <p className="mt-4 whitespace-pre-line rounded-lg bg-muted p-3 text-[13px] text-ink" dir="auto">{c.terms}</p>}
      </Card>
      {c.replaces && <Banner tone="info">{t("alist.charge.replaces", { name: c.replaces.name, price: label(c.replaces) })}</Banner>}
      {c.status === "pending" ? (<>
        <p className="text-[13px] text-ink-muted">{t(c.kind === "one_time" ? "alist.charge.how_once" : "alist.charge.how")}</p>
        {can("billing.manage") ? (
          <div className="flex flex-wrap justify-end gap-2">
            <Button loading={decide.isPending && decide.variables === false} onClick={() => decide.mutate(false)}>{t("alist.charge.decline")}</Button>
            <Button variant="primary" loading={decide.isPending && decide.variables === true} onClick={() => decide.mutate(true)}>{t("alist.charge.approve")}</Button>
          </div>
        ) : <Banner tone="warning">{t("alist.charge.no_permission")}</Banner>}
      </>) : (
        <div className="flex justify-end"><Link to="/store/$handle/apps" params={{ handle }}><Button>{t("astore.title")}</Button></Link></div>
      )}
    </Page>
  );
}

// AppChargesModal: what an installed app charges this store.
export function AppChargesModal({ app, name, onClose }: { app: string; name: string; onClose: () => void }) {
  const { t, date, money } = useI18n();
  const { handle } = useStore();
  const q = useInstalledAppCharges(app, true);
  const label = useChargeLabel();
  const list = q.data ?? [];
  return (
    <Modal open title={t("alist.charges_title", { name })} onClose={onClose}>
      {q.isError ? <ErrorState error={q.error} retry={() => q.refetch()} /> : !q.data ? <Skeleton lines={4} /> : list.length === 0 ? (
        <p className="text-sm text-ink-muted">{t("alist.no_charges")}</p>
      ) : (
        <ul className="divide-y divide-line">
          {list.map((c) => (
            <li key={c.id} className="space-y-1 py-3 text-sm">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="font-medium text-ink" dir="auto">{c.name}</span>
                <span className="flex items-center gap-2">{c.test && <Badge tone="info">{t("alist.charge.test_badge")}</Badge>}
                  <Badge tone={statusTone[c.status]}>{t(`alist.charge.status.${c.status}` as Key)}</Badge></span>
              </div>
              <p className="text-ink">{label(c)}</p>
              <p className="text-xs text-ink-muted">
                {c.activated_at && t("alist.charge.since", { date: date(c.activated_at) })}
                {c.trial_ends_at && new Date(c.trial_ends_at) > new Date() && " · " + t("alist.charge.trial_until", { date: date(c.trial_ends_at) })}
                {c.cancelled_at && t("alist.charge.ended", { date: date(c.cancelled_at) })}
                {c.kind === "usage" && c.status === "active" && " · " + t("alist.charge.used", { used: money(major(c.balance_used_minor ?? 0), c.currency), cap: money(major(c.capped_amount_minor ?? 0), c.currency) })}
              </p>
            </li>
          ))}
        </ul>
      )}
      <p className="mt-4 text-xs text-ink-muted">{t("alist.charges_hint")}{" "}
        <Link to="/store/$handle/settings/billing" params={{ handle }} className="font-medium text-brand hover:underline">{t("alist.see_billing")}</Link></p>
    </Modal>
  );
}
