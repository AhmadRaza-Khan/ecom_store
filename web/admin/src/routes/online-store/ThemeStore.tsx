import { useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ExternalLink, Search, Star } from "lucide-react";
import { api, isAuthPrompt, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { major, type Detail, type Facets, type License, type Listing } from "../../lib/themestore";
import { Badge, Banner, Button, Card, confirmDialog, EmptyState, ErrorState, Field, Input, Modal, Page, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import type { Key } from "../../locales/en";
import { ThemeArt } from "./Themes";

type Checkout = { id: string; status: "pending" | "paid" | "failed" | "expired" | "cancelled"; pay_url?: string };

export function Stars({ rating, size = "size-3.5" }: { rating: number; size?: string }) {
  return (
    <span className="inline-flex" aria-hidden>
      {[1, 2, 3, 4, 5].map((i) => <Star key={i} className={`${size} ${i <= Math.round(rating) ? "fill-amber-400 text-amber-400" : "text-stone-300"}`} />)}
    </span>
  );
}

function usePrice() {
  const { t, money } = useI18n();
  return (l: Pick<Listing, "price_minor" | "currency">) => (l.price_minor === 0 ? t("tstore.free") : money(major(l.price_minor), l.currency));
}

const back = (handle: string) => <Link to="/store/$handle/storefront/themes" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200">←</Link>;

// Storefront › Themes › Theme store: Sooquna's and partners' themes, with
// filters, and the themes this store bought.
export function ThemeStorePage() {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const price = usePrice();
  const navigate = useNavigate();
  const [f, setF] = useState({ q: "", industry: "", feature: "", catalog_size: "", price: "", sort: "" });
  const qs = new URLSearchParams(Object.entries(f).filter(([, v]) => v)).toString();
  const list = useQuery({ queryKey: ["store", id, "theme-store", qs], enabled: !!id, placeholderData: (p) => p,
    queryFn: () => api<{ data: Listing[]; facets: Facets }>(storePath(id!, `/theme-store/listings${qs ? "?" + qs : ""}`)) });
  const facets = list.data?.facets;
  const set = (k: keyof typeof f) => (e: { target: { value: string } }) => setF((o) => ({ ...o, [k]: e.target.value }));
  return (
    <Page title={t("tstore.title")} description={t("tstore.subtitle")} back={back(handle)}>
      <div className="flex flex-wrap gap-2">
        <div className="relative min-w-[12rem] flex-1">
          <Search className="pointer-events-none absolute start-3 top-1/2 size-4 -translate-y-1/2 text-stone-400" />
          <Input className="ps-9" placeholder={t("tstore.search")} aria-label={t("tstore.search")} value={f.q} onChange={set("q")} />
        </div>
        <Select aria-label={t("tstore.industry")} value={f.industry} onChange={set("industry")}>
          <option value="">{t("tstore.any_industry")}</option>
          {facets?.industries.map((v) => <option key={v} value={v}>{t(`tstore.ind.${v}` as Key)}</option>)}
        </Select>
        <Select aria-label={t("tstore.feature")} value={f.feature} onChange={set("feature")}>
          <option value="">{t("tstore.any_feature")}</option>
          {facets?.features.map((v) => <option key={v} value={v}>{t(`tstore.feat.${v}` as Key)}</option>)}
        </Select>
        <Select aria-label={t("tstore.catalog")} value={f.catalog_size} onChange={set("catalog_size")}>
          <option value="">{t("tstore.any_catalog")}</option>
          {facets?.catalog_sizes.map((v) => <option key={v} value={v}>{t(`tstore.size.${v}` as Key)}</option>)}
        </Select>
        <Select aria-label={t("tstore.price")} value={f.price} onChange={set("price")}>
          <option value="">{t("tstore.any_price")}</option>
          <option value="free">{t("tstore.free")}</option>
          <option value="paid">{t("tstore.paid")}</option>
        </Select>
        <Select aria-label={t("tstore.sort")} value={f.sort} onChange={set("sort")}>
          <option value="">{t("tstore.sort_popular")}</option>
          <option value="rating">{t("tstore.sort_rating")}</option>
          <option value="newest">{t("tstore.sort_newest")}</option>
          <option value="price">{t("tstore.sort_price")}</option>
        </Select>
      </div>
      {list.isPending ? <Card><Skeleton lines={6} /></Card> : list.isError ? <ErrorState error={list.error} retry={() => list.refetch()} /> :
        list.data.data.length === 0 ? <EmptyState title={t("tstore.none")} body={t("tstore.none_body")} /> : (
          <ul className="grid gap-5 sm:grid-cols-2 lg:grid-cols-3">
            {list.data.data.map((l) => (
              <li key={l.id}>
                <button type="button" className="block w-full space-y-2 rounded-xl text-start focus-visible:outline focus-visible:outline-2"
                  onClick={() => navigate({ to: "/store/$handle/storefront/themes/store/$themeHandle", params: { handle, themeHandle: l.handle } })}>
                  <ThemeArt name={l.name} themeKey={l.handle} small />
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0">
                      <p className="truncate font-medium">{l.name}</p>
                      <p className="truncate text-xs text-stone-500">{t("tstore.by", { partner: l.partner })}</p>
                    </div>
                    <span className="shrink-0 text-sm font-medium">{price(l)}</span>
                  </div>
                  <p className="line-clamp-2 text-sm text-stone-600">{l.tagline}</p>
                  <div className="flex flex-wrap items-center gap-2 text-xs text-stone-500">
                    {l.review_count > 0 ? <><Stars rating={l.rating} /><span>{l.rating.toFixed(1)} ({l.review_count})</span></> : <span>{t("tstore.no_reviews")}</span>}
                    {l.installed ? <Badge tone="success">{t("tstore.installed")}</Badge> : l.licensed && l.price_minor > 0 && <Badge tone="info">{t("tstore.owned")}</Badge>}
                  </div>
                </button>
              </li>
            ))}
          </ul>
        )}
      <Licenses />
    </Page>
  );
}

// Themes the store bought, with refunds while allowed.
function Licenses() {
  const { t, money, date } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [refunding, setRefunding] = useState<License | null>(null);
  const [reason, setReason] = useState("");
  const lics = useQuery({ queryKey: ["store", id, "theme-store", "licenses"], enabled: !!id,
    queryFn: () => api<{ data: License[] }>(storePath(id!, "/theme-store/licenses")).then((r) => r.data) });
  const refund = useMutation({
    mutationFn: (l: License) => api(storePath(id!, `/theme-store/licenses/${l.id}/refund`), { body: { reason } }),
    onSuccess: () => { toast(t("tstore.refunded")); setRefunding(null); setReason(""); qc.invalidateQueries({ queryKey: ["store", id] }); },
    onError: (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  if (!lics.data?.length) return null;
  return (
    <Card title={t("tstore.purchased")}>
      <ul className="-mx-5 -mb-5 divide-y divide-stone-100 border-t border-stone-100">
        {lics.data.map((l) => (
          <li key={l.id} className="flex flex-wrap items-center gap-3 px-5 py-3 text-sm">
            <div className="min-w-0 flex-1">
              <p className="font-medium">{l.name}</p>
              <p className="text-xs text-stone-500">
                {t("tstore.bought_on", { date: date(l.purchased_at), price: money(major(l.price_minor), l.currency) })}
                {l.refundable_until && " · " + t("tstore.refundable_until", { date: date(l.refundable_until) })}
              </p>
            </div>
            {l.refunded_at ? <Badge>{t("tstore.refunded_badge")}</Badge> : l.published_at ? <Badge tone="success">{t("tstore.published_badge")}</Badge> : null}
            {l.refundable_until && can("billing.manage") && <Button variant="plain" onClick={() => setRefunding(l)}>{t("tstore.refund")}</Button>}
          </li>
        ))}
      </ul>
      {refunding && (
        <Modal open title={t("tstore.refund_title", { name: refunding.name })} onClose={() => setRefunding(null)}
          footer={<><Button onClick={() => setRefunding(null)}>{t("common.cancel")}</Button>
            <Button variant="primary" loading={refund.isPending} onClick={() => refund.mutate(refunding)}>{t("tstore.refund")}</Button></>}>
          <p className="mb-3 text-sm text-stone-600">{t("tstore.refund_body")}</p>
          <Field label={t("tstore.refund_reason")} optional><Textarea rows={3} maxLength={500} value={reason} onChange={(e) => setReason(e.target.value)} /></Field>
        </Modal>
      )}
    </Card>
  );
}

// Back from the payment page: wait for the payment, then say how it went.
function usePurchaseReturn(onPaid: () => void) {
  const { id } = useStore();
  const toast = useToast();
  const { t } = useI18n();
  const [checking, setChecking] = useState(false);
  useEffect(() => {
    const co = new URLSearchParams(location.search).get("checkout");
    if (!co || !id) return;
    history.replaceState(history.state, "", location.pathname);
    setChecking(true);
    let tries = 0;
    const poll = async () => {
      try {
        const c = await api<Checkout>(storePath(id, `/theme-store/checkouts/${co}`));
        if (c.status === "pending" && tries++ < 10) return void setTimeout(poll, 2000);
        if (c.status === "paid") toast(t("tstore.paid_done"));
        else if (c.status === "pending") toast(t("tstore.paid_pending"));
        else toast(t("tstore.paid_failed"), true);
      } catch {
        toast(t("tstore.paid_pending"));
      }
      setChecking(false);
      onPaid();
    };
    void poll();
  }, [id]); // eslint-disable-line react-hooks/exhaustive-deps
  return checking;
}

// A theme's page in the theme store.
export function ThemeStoreListingPage() {
  const { t, date } = useI18n();
  const { id, handle, can } = useStore();
  const { themeHandle } = useParams({ strict: false }) as { themeHandle: string };
  const qc = useQueryClient();
  const toast = useToast();
  const navigate = useNavigate();
  const price = usePrice();
  const key = ["store", id, "theme-store", "listing", themeHandle];
  const q = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<Detail>(storePath(id!, `/theme-store/listings/${themeHandle}`)) });
  const refresh = () => qc.invalidateQueries({ queryKey: ["store", id] });
  const checking = usePurchaseReturn(refresh);
  const fail = (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); };
  const install = useMutation({
    mutationFn: () => api<{ name: string }>(storePath(id!, `/theme-store/listings/${themeHandle}/install`), { body: {} }),
    onSuccess: (th) => { toast(t("themes.added", { name: th.name })); refresh(); navigate({ to: "/store/$handle/storefront/themes", params: { handle } }); },
    onError: fail,
  });
  const buy = useMutation({
    mutationFn: () => api<Checkout>(storePath(id!, `/theme-store/listings/${themeHandle}/purchase`), { body: {} }),
    onSuccess: (co) => { if (co.pay_url) location.assign(co.pay_url); },
    onError: fail,
  });
  if (q.isPending) return <Page title={t("tstore.title")} back={back(handle)}><Card><Skeleton lines={8} /></Card></Page>;
  if (q.isError) return <Page title={t("tstore.title")} back={back(handle)}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  const l = q.data;
  const paid = l.price_minor > 0;
  const publish = can("online_store.themes.publish");
  const action = !publish ? null : !paid || l.licensed ? (
    <Button variant="primary" loading={install.isPending} onClick={() => install.mutate()}>{l.installed ? t("tstore.add_another") : t("tstore.add")}</Button>
  ) : can("billing.manage") ? (
    <Button variant="primary" loading={buy.isPending} onClick={async () => {
      if (await confirmDialog({ title: t("tstore.buy_title", { name: l.name }), body: t("tstore.buy_body", { price: price(l) }), confirmLabel: t("tstore.buy_confirm") }))
        buy.mutate();
    }}>{t("tstore.buy", { price: price(l) })}</Button>
  ) : <p className="text-sm text-stone-500">{t("tstore.buy_needs_billing")}</p>;

  return (
    <Page title={l.name} description={t("tstore.by", { partner: l.partner })} back={<Link to="/store/$handle/storefront/themes/store" params={{ handle }}
      className="rounded-lg px-2 py-1 hover:bg-stone-200">←</Link>} actions={action}>
      {checking && <Banner tone="info">{t("tstore.checking")}</Banner>}
      {l.status !== "listed" && <Banner tone="warning">{t("tstore.delisted")}</Banner>}
      <div className="grid gap-6 lg:grid-cols-[minmax(0,1fr)_20rem]">
        <div className="space-y-6">
          <Card>
            <ThemeArt name={l.name} live themeKey={l.handle} />
            <p className="mt-4 text-base font-medium">{l.tagline}</p>
            {l.description && <p className="mt-2 whitespace-pre-line text-sm text-stone-600">{l.description}</p>}
          </Card>
          <Card title={t("tstore.presets")}>
            <ul className="space-y-2">
              {l.presets.map((p) => (
                <li key={p.name} className="flex items-center justify-between gap-3 text-sm">
                  <span>{p.name}</span>
                  {p.demo_url && <a href={p.demo_url} target="_blank" rel="noreferrer" className="inline-flex items-center gap-1 font-medium text-brand hover:underline">
                    {t("tstore.view_demo")}<ExternalLink className="size-3.5" /></a>}
                </li>
              ))}
            </ul>
          </Card>
          <ReviewsCard l={l} onSaved={() => qc.invalidateQueries({ queryKey: key })} />
        </div>
        <div className="space-y-6">
          <Card>
            <dl className="space-y-3 text-sm">
              <div><dt className="text-stone-500">{t("tstore.price")}</dt><dd className="font-medium">{price(l)}{paid && <span className="block text-xs font-normal text-stone-500">{t("tstore.price_note")}</span>}</dd></div>
              {l.latest_version && <div><dt className="text-stone-500">{t("tstore.version")}</dt><dd>{l.latest_version}</dd></div>}
              <div><dt className="text-stone-500">{t("tstore.catalog")}</dt><dd>{t(`tstore.size.${l.catalog_size}` as Key)}</dd></div>
              {l.industries.length > 0 && <div><dt className="text-stone-500">{t("tstore.industry")}</dt><dd>{l.industries.map((v) => t(`tstore.ind.${v}` as Key)).join(" · ")}</dd></div>}
              {l.features.length > 0 && <div><dt className="text-stone-500">{t("tstore.feature")}</dt>
                <dd className="mt-1 flex flex-wrap gap-1">{l.features.map((v) => <Badge key={v}>{t(`tstore.feat.${v}` as Key)}</Badge>)}</dd></div>}
            </dl>
          </Card>
          {(l.docs_url || l.support_email || l.support_url) && (
            <Card title={t("tstore.support")}>
              <ul className="space-y-2 text-sm">
                {l.docs_url && <li><a href={l.docs_url} target="_blank" rel="noreferrer" className="text-brand hover:underline">{t("tstore.docs")}</a></li>}
                {l.support_url && <li><a href={l.support_url} target="_blank" rel="noreferrer" className="text-brand hover:underline">{t("tstore.support_page")}</a></li>}
                {l.support_email && <li><a href={`mailto:${l.support_email}`} dir="ltr" className="text-brand hover:underline">{l.support_email}</a></li>}
              </ul>
            </Card>
          )}
          <Card title={t("tstore.versions")}>
            <ul className="space-y-3 text-sm">
              {l.versions.map((v) => (
                <li key={v.version}>
                  <p className="font-medium">{v.version} <span className="text-xs font-normal text-stone-500">{date(v.published_at)}</span></p>
                  {v.changelog && <p className="whitespace-pre-line text-stone-600">{v.changelog}</p>}
                </li>
              ))}
            </ul>
          </Card>
        </div>
      </div>
    </Page>
  );
}

function ReviewsCard({ l, onSaved }: { l: Detail; onSaved: () => void }) {
  const { t, date } = useI18n();
  const { id, can } = useStore();
  const toast = useToast();
  const [editing, setEditing] = useState(false);
  const [rating, setRating] = useState(l.my_review?.rating ?? 5);
  const [body, setBody] = useState(l.my_review?.body ?? "");
  const save = useMutation({
    mutationFn: () => api(storePath(id!, `/theme-store/listings/${l.handle}/review`), { method: "PUT", body: { rating, body } }),
    onSuccess: () => { toast(t("tstore.review_saved")); setEditing(false); onSaved(); },
    onError: (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const canReview = can("online_store.themes.publish") && (l.installed || (l.licensed && l.price_minor > 0));
  return (
    <Card title={l.review_count ? t("tstore.reviews_n", { n: l.review_count, rating: l.rating.toFixed(1) }) : t("tstore.reviews")}
      actions={canReview && !editing && <Button variant="plain" onClick={() => setEditing(true)}>{l.my_review ? t("tstore.edit_review") : t("tstore.write_review")}</Button>}>
      {editing && (
        <div className="mb-5 space-y-3 rounded-lg border border-stone-200 p-4">
          <fieldset>
            <legend className="mb-1 text-sm font-medium">{t("tstore.your_rating")}</legend>
            <div className="flex gap-1">
              {[1, 2, 3, 4, 5].map((i) => (
                <button key={i} type="button" aria-label={t("tstore.stars", { n: i })} aria-pressed={rating === i} onClick={() => setRating(i)}>
                  <Star className={`size-6 ${i <= rating ? "fill-amber-400 text-amber-400" : "text-stone-300"}`} />
                </button>
              ))}
            </div>
          </fieldset>
          <Field label={t("tstore.your_review")} optional><Textarea rows={4} maxLength={2000} value={body} onChange={(e) => setBody(e.target.value)} /></Field>
          <div className="flex gap-2">
            <Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>
            <Button onClick={() => setEditing(false)}>{t("common.cancel")}</Button>
          </div>
        </div>
      )}
      {l.reviews.length === 0 ? <p className="text-sm text-stone-500">{t("tstore.no_reviews")}</p> : (
        <ul className="space-y-4">
          {l.reviews.map((r) => (
            <li key={r.id} className="text-sm">
              <div className="flex flex-wrap items-center gap-2"><Stars rating={r.rating} /><span className="font-medium">{r.author}</span>
                <span className="text-xs text-stone-500">{date(r.created_at)}</span></div>
              {r.body && <p className="mt-1 whitespace-pre-line text-stone-700">{r.body}</p>}
              {r.partner_reply && <p className="mt-2 border-s-2 border-stone-200 ps-3 text-stone-600">
                <span className="block text-xs font-medium text-stone-500">{t("tstore.reply_from", { partner: l.partner })}</span>{r.partner_reply}</p>}
            </li>
          ))}
        </ul>
      )}
    </Card>
  );
}
