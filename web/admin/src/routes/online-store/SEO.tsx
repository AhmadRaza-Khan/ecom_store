// Online store › SEO (specs 27 §4): readiness for Google's product rich
// results, a bulk editor for product search titles and descriptions, image
// alt text, and internal links that lead nowhere.
import { useEffect, useMemo, useState } from "react";
import { Link } from "@tanstack/react-router";
import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, CheckCircle2, Image as ImageIcon, Link2Off, Search } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Banner, Button, Card, cx, ErrorState, Input, Page, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { useDebounced } from "../products/ProductList";
import type { Key } from "../../locales/en";

type Rich = {
  products: number; eligible: number; missing_image: number; missing_description: number; missing_brand: number; missing_gtin: number;
  with_reviews: number; missing_seo_title: number; missing_seo_description: number; images_missing_alt: number;
};
type SEOProduct = { id: string; title: string; handle: string; status: string; seo_title: string; seo_description: string; description: string; image?: string };
type AltImage = { media_id: string; product_id: string; product_title: string; image: string; alt: string };
type LinkReport = { checked: number; broken: { source: string; source_id: string; source_title: string; url: string; reason: string }[] };

const TABS = ["overview", "bulk", "alt", "links"] as const;
type Tab = (typeof TABS)[number];

export function SEOPage() {
  const { t } = useI18n();
  const [tab, setTab] = useState<Tab>(() => (TABS as readonly string[]).includes(new URLSearchParams(location.search).get("tab") ?? "") ? new URLSearchParams(location.search).get("tab") as Tab : "overview");
  return (
    <Page title={t("seo.title")} description={t("seo.description")}>
      <nav className="-mt-2 flex gap-1 overflow-x-auto border-b border-line" aria-label={t("seo.title")}>
        {TABS.map((x) => (
          <button key={x} type="button" onClick={() => setTab(x)}
            className={cx("whitespace-nowrap border-b-2 px-3 py-2 text-sm font-medium", tab === x ? "border-brand text-ink" : "border-transparent text-ink-muted hover:text-ink")}>
            {t(`seo.tab.${x}` as Key)}
          </button>
        ))}
      </nav>
      {tab === "overview" && <Overview go={setTab} />}
      {tab === "bulk" && <BulkEditor />}
      {tab === "alt" && <AltText />}
      {tab === "links" && <BrokenLinks />}
    </Page>
  );
}

function Overview({ go }: { go: (t: Tab) => void }) {
  const { t, num } = useI18n();
  const { id, handle } = useStore();
  const q = useQuery({ queryKey: ["store", id, "seo", "rich"], enabled: !!id, queryFn: () => api<Rich>(storePath(id!, "/seo/structured-data")) });
  if (q.isError) return <ErrorState error={q.error} retry={() => q.refetch()} />;
  if (!q.data) return <Card><Skeleton lines={6} /></Card>;
  const d = q.data;
  const rows: { key: Key; n: number; action?: () => void }[] = [
    { key: "seo.check.missing_image", n: d.missing_image },
    { key: "seo.check.missing_description", n: d.missing_description },
    { key: "seo.check.missing_brand", n: d.missing_brand },
    { key: "seo.check.missing_gtin", n: d.missing_gtin },
    { key: "seo.check.missing_seo_title", n: d.missing_seo_title, action: () => go("bulk") },
    { key: "seo.check.missing_seo_description", n: d.missing_seo_description, action: () => go("bulk") },
    { key: "seo.check.images_missing_alt", n: d.images_missing_alt, action: () => go("alt") },
  ];
  return <>
    <Card title={t("seo.rich")} description={t("seo.rich_hint")}>
      <div className="flex items-center gap-4">
        <div className="text-3xl font-semibold tabular-nums">{d.products ? Math.round((100 * d.eligible) / d.products) : 0}%</div>
        <p className="text-sm text-ink-muted">{t("seo.rich_count", { n: num(d.eligible), total: num(d.products) })}<br />{t("seo.with_reviews", { n: num(d.with_reviews) })}</p>
      </div>
    </Card>
    <Card title={t("seo.checks")}>
      <ul className="-my-3 divide-y divide-line">
        {rows.map((r) => (
          <li key={r.key} className="flex items-center gap-3 py-3 text-sm">
            {r.n === 0 ? <CheckCircle2 className="size-4 text-success" /> : <AlertTriangle className="size-4 text-warning" />}
            <span className="flex-1">{t(r.key)}</span>
            <span className="tabular-nums text-ink-muted">{num(r.n)}</span>
            {r.action && r.n > 0 && <Button size="sm" onClick={r.action}>{t("seo.fix")}</Button>}
          </li>
        ))}
      </ul>
    </Card>
    <Card title={t("seo.more")}>
      <ul className="space-y-2 text-sm">
        <li><Link to="/store/$handle/storefront/preferences" params={{ handle }} className="font-medium text-brand hover:underline">{t("seo.more.preferences")}</Link> — {t("seo.more.preferences_hint")}</li>
        <li><Link to="/store/$handle/marketing/feeds" params={{ handle }} className="font-medium text-brand hover:underline">{t("seo.more.feeds")}</Link> — {t("seo.more.feeds_hint")}</li>
        <li><span className="font-medium">{t("seo.more.sitemap")}</span> — <span dir="ltr" className="text-ink-muted">/sitemap.xml · /robots.txt</span></li>
      </ul>
    </Card>
  </>;
}

const TITLE_MAX = 70, DESC_MAX = 320;

function BulkEditor() {
  const { t } = useI18n();
  const { id, can, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [filter, setFilter] = useState("missing_any");
  const [search, setSearch] = useState("");
  const q = useDebounced(search);
  const list = useInfiniteQuery({
    queryKey: ["store", id, "seo", "products", filter, q], enabled: !!id, initialPageParam: "",
    queryFn: ({ pageParam }) => api<{ data: SEOProduct[]; page_info: { has_next_page: boolean; end_cursor: string } }>(storePath(id!,
      `/seo/products?limit=50&filter=${filter}&q=${encodeURIComponent(q)}${pageParam ? `&after=${pageParam}` : ""}`)),
    getNextPageParam: (last) => (last.page_info.has_next_page ? last.page_info.end_cursor : undefined),
  });
  const rows = useMemo(() => list.data?.pages.flatMap((p) => p.data) ?? [], [list.data]);
  const [edits, setEdits] = useState<Record<string, { seo_title: string; seo_description: string }>>({});
  useEffect(() => setEdits({}), [filter, q]);
  const dirty = Object.keys(edits).length;
  const save = useMutation({
    mutationFn: () => api<{ updated: number }>(storePath(id!, "/seo/products"), { method: "PUT", body: { products: Object.entries(edits).map(([pid, v]) => ({ id: pid, ...v })) } }),
    onSuccess: (r) => { toast(t("seo.saved", { n: String(r.updated) })); setEdits({}); void qc.invalidateQueries({ queryKey: ["store", id, "seo"] }); },
    onError: (e) => toast((e as Error).message, true),
  });
  const editable = can("products.edit");
  const shop = (summary.data?.storefront_url ?? "").replace(/^https?:\/\//, "");
  return (
    <Card>
      <div className="-m-5">
        <div className="flex flex-wrap items-center gap-2 border-b border-line p-3">
          <div className="relative min-w-48 flex-1"><Search className="pointer-events-none absolute start-2.5 top-1/2 size-4 -translate-y-1/2 text-ink-subtle" />
            <Input type="search" className="ps-8" placeholder={t("seo.search")} value={search} onChange={(e) => setSearch(e.target.value)} /></div>
          <Select className="w-auto" value={filter} onChange={(e) => setFilter(e.target.value)}>
            {["missing_any", "missing_title", "missing_description", "all"].map((f) => <option key={f} value={f}>{t(`seo.filter.${f}` as Key)}</option>)}
          </Select>
          {editable && <Button variant="primary" disabled={!dirty} loading={save.isPending} onClick={() => save.mutate()}>{dirty ? t("seo.save_n", { n: String(dirty) }) : t("common.save")}</Button>}
        </div>
        {list.isPending ? <div className="p-4"><Skeleton lines={6} /></div> : list.isError ? <div className="p-4"><ErrorState error={list.error} /></div> : rows.length === 0 ? (
          <p className="p-8 text-center text-sm text-ink-muted">{t("seo.all_done")}</p>
        ) : (
          <ul className="divide-y divide-line">
            {rows.map((p) => {
              const v = edits[p.id] ?? { seo_title: p.seo_title, seo_description: p.seo_description };
              const set = (patch: Partial<typeof v>) => setEdits({ ...edits, [p.id]: { ...v, ...patch } });
              const shownTitle = v.seo_title || p.title;
              const shownDesc = v.seo_description || p.description;
              return (
                <li key={p.id} className={cx("grid gap-3 p-4 lg:grid-cols-[minmax(0,1fr)_minmax(0,1fr)]", edits[p.id] && "bg-brand-tint/30")}>
                  <div className="space-y-2">
                    <div className="flex items-center gap-2 text-sm font-medium">
                      <span className="size-8 shrink-0 overflow-hidden rounded bg-muted ring-1 ring-line">{p.image && <img src={p.image} alt="" className="size-full object-cover" />}</span>
                      <span className="truncate">{p.title}</span>
                    </div>
                    <div>
                      <Input aria-label={t("seo.page_title")} placeholder={p.title} disabled={!editable} value={v.seo_title} maxLength={TITLE_MAX} onChange={(e) => set({ seo_title: e.target.value })} />
                      <Counter n={v.seo_title.length} max={TITLE_MAX} />
                    </div>
                    <div>
                      <Textarea aria-label={t("seo.meta_description")} rows={2} placeholder={p.description} disabled={!editable} value={v.seo_description} maxLength={DESC_MAX}
                        onChange={(e) => set({ seo_description: e.target.value })} />
                      <Counter n={v.seo_description.length} max={DESC_MAX} ideal={160} />
                    </div>
                  </div>
                  <div className="self-start rounded-lg border border-line bg-white p-3 text-sm" aria-label={t("seo.search_preview")}>
                    <div className="truncate text-xs text-ink-muted" dir="ltr">{shop}/products/{p.handle}</div>
                    <div className="truncate text-[#1a0dab]">{shownTitle}</div>
                    <div className="line-clamp-2 text-[13px] text-ink-muted">{shownDesc || t("seo.no_description")}</div>
                  </div>
                </li>
              );
            })}
          </ul>
        )}
        {list.hasNextPage && <div className="border-t border-line p-3 text-center"><Button onClick={() => list.fetchNextPage()} loading={list.isFetchingNextPage}>{t("products.load_more")}</Button></div>}
      </div>
    </Card>
  );
}

function Counter({ n, max, ideal }: { n: number; max: number; ideal?: number }) {
  return <div className={cx("mt-0.5 text-end text-[11px] tabular-nums", n > (ideal ?? max) ? "text-warning" : "text-ink-subtle")}>{n}/{ideal ?? max}</div>;
}

function AltText() {
  const { t, num } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const list = useInfiniteQuery({
    queryKey: ["store", id, "seo", "alt"], enabled: !!id, initialPageParam: "",
    queryFn: ({ pageParam }) => api<{ images: number; missing: number; list: AltImage[]; next?: string }>(storePath(id!, `/seo/alt-text?limit=40${pageParam ? `&after=${pageParam}` : ""}`)),
    getNextPageParam: (last) => last.next || undefined,
  });
  const [alts, setAlts] = useState<Record<string, string>>({});
  const save = useMutation({
    mutationFn: () => api<{ updated: number }>(storePath(id!, "/seo/alt-text"), { method: "PUT", body: { images: Object.entries(alts).filter(([, a]) => a.trim()).map(([media_id, alt]) => ({ media_id, alt })) } }),
    onSuccess: (r) => { toast(t("seo.saved", { n: String(r.updated) })); setAlts({}); void qc.invalidateQueries({ queryKey: ["store", id, "seo"] }); },
    onError: (e) => toast((e as Error).message, true),
  });
  const first = list.data?.pages[0];
  const rows = list.data?.pages.flatMap((p) => p.list) ?? [];
  const dirty = Object.values(alts).filter((a) => a.trim()).length;
  return (
    <Card title={<span className="inline-flex items-center gap-2"><ImageIcon className="size-4" />{t("seo.alt_title")}</span>}
      description={first ? t("seo.alt_hint", { missing: num(first.missing), total: num(first.images) }) : undefined}
      actions={can("products.edit") && <Button variant="primary" disabled={!dirty} loading={save.isPending} onClick={() => save.mutate()}>{dirty ? t("seo.save_n", { n: String(dirty) }) : t("common.save")}</Button>}>
      {list.isError ? <ErrorState error={list.error} /> : !list.data ? <Skeleton lines={5} /> : rows.length === 0 ? (
        <p className="py-6 text-center text-sm text-ink-muted"><CheckCircle2 className="me-1 inline size-4 text-success" />{t("seo.alt_done")}</p>
      ) : (
        <ul className="-my-3 divide-y divide-line">
          {rows.map((a) => (
            <li key={a.media_id} className="flex items-center gap-3 py-3">
              <img src={a.image} alt="" className="size-14 shrink-0 rounded-md object-cover ring-1 ring-line" />
              <div className="min-w-0 flex-1">
                <div className="mb-1 truncate text-xs text-ink-muted">{a.product_title}</div>
                <Input aria-label={t("seo.alt_label")} placeholder={t("seo.alt_placeholder", { product: a.product_title })} disabled={!can("products.edit")}
                  value={alts[a.media_id] ?? ""} onChange={(e) => setAlts({ ...alts, [a.media_id]: e.target.value })} />
              </div>
            </li>
          ))}
        </ul>
      )}
      {list.hasNextPage && <div className="mt-3 text-center"><Button onClick={() => list.fetchNextPage()} loading={list.isFetchingNextPage}>{t("products.load_more")}</Button></div>}
    </Card>
  );
}

function BrokenLinks() {
  const { t, num } = useI18n();
  const { id, handle, can } = useStore();
  const check = useMutation({ mutationFn: () => api<LinkReport>(storePath(id!, "/seo/link-check"), { method: "POST" }) });
  const r = check.data;
  const where = (b: LinkReport["broken"][number]) => {
    switch (b.source) {
      case "menu": return <Link to="/store/$handle/storefront/menus/$menuId" params={{ handle, menuId: b.source_id } as never} className="text-brand hover:underline">{b.source_title}</Link>;
      case "page": return <Link to="/store/$handle/storefront/pages/$pageId" params={{ handle, pageId: b.source_id } as never} className="text-brand hover:underline">{b.source_title}</Link>;
      default: return <span>{b.source_title}</span>;
    }
  };
  return (
    <Card title={<span className="inline-flex items-center gap-2"><Link2Off className="size-4" />{t("seo.links_title")}</span>} description={t("seo.links_hint")}
      actions={can("online_store.content") && <Button variant="primary" loading={check.isPending} onClick={() => check.mutate()}>{r ? t("seo.check_again") : t("seo.check_links")}</Button>}>
      {check.isError && <Banner tone="critical">{check.error.message}</Banner>}
      {!r ? <p className="text-sm text-ink-muted">{t("seo.links_idle")}</p> : r.broken.length === 0 ? (
        <p className="text-sm"><CheckCircle2 className="me-1 inline size-4 text-success" />{t("seo.links_ok", { n: num(r.checked) })}</p>
      ) : <>
        <p className="mb-3 text-sm">{t("seo.links_found", { n: num(r.broken.length), checked: num(r.checked) })}</p>
        <ul className="-mx-5 divide-y divide-line border-t border-line">
          {r.broken.map((b, i) => (
            <li key={i} className="flex flex-wrap items-center gap-x-3 gap-y-1 px-5 py-2.5 text-sm">
              <span className="w-20 shrink-0 text-xs text-ink-muted">{t(`seo.source.${b.source}` as Key)}</span>
              <span className="min-w-0 flex-1 truncate">{where(b)}</span>
              <span className="truncate font-mono text-xs text-danger" dir="ltr">{b.url}</span>
            </li>
          ))}
        </ul>
      </>}
    </Card>
  );
}
