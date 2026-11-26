// The help panel (specs-v2/59 §4): a drawer that searches the help center,
// shows an article inline (the site's embed page in a frame), suggests the
// article for the current page, and sends a support request with the store,
// page and recent errors attached. Opened by the "?" in the top bar, the
// sidebar's Help, and troubleshooting links on errors (useHelp().open).
import { useMutation, useQuery } from "@tanstack/react-query";
import { useRouterState } from "@tanstack/react-router";
import { ArrowLeft, CircleHelp, ExternalLink, LifeBuoy, Search, X } from "lucide-react";
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { api, ApiError, storePath } from "../lib/api";
import { helpEmbed, helpFor, helpPage, loadHelpIndex, recentErrors, searchHelp, type HelpArticle } from "../lib/help";
import { useI18n } from "../lib/i18n";
import type { Key } from "../locales/en";
import { meQuery, useStore } from "../lib/store";
import { Banner, Button, cx, Field, Input, Select, Spinner, Textarea } from "./ui";

type View = { kind: "home" } | { kind: "article"; slug: string } | { kind: "contact" };
type Help = { open: (slug?: string) => void; contact: () => void };

const HelpCtx = createContext<Help>({ open: () => {}, contact: () => {} });
export const useHelp = () => useContext(HelpCtx);

// Articles merchants open most, shown before they type.
const popular = ["orders/process-orders", "orders/cash-on-delivery", "products/add-a-product", "domains/connect-a-domain",
  "payments/payment-methods", "shipping/zones-and-rates", "whatsapp/connect"];
const topics = ["orders", "products", "payments", "shipping", "domains", "storefront", "billing", "account", "bug", "other"] as const;

export function HelpProvider({ children }: { children: ReactNode }) {
  const [view, setView] = useState<View | null>(null);
  const value = useMemo<Help>(() => ({
    open: (slug) => setView(slug ? { kind: "article", slug } : { kind: "home" }),
    contact: () => setView({ kind: "contact" }),
  }), []);
  return (
    <HelpCtx.Provider value={value}>
      {children}
      {view && <HelpDrawer view={view} setView={setView} onClose={() => setView(null)} />}
    </HelpCtx.Provider>
  );
}

/** HelpButton is the "?" in the top bar. */
export function HelpButton() {
  const { t } = useI18n();
  const help = useHelp();
  return (
    <button type="button" onClick={() => help.open()} title={t("help.open")} aria-label={t("help.open")}
      className="flex size-9 items-center justify-center rounded-md text-ink-muted hover:bg-muted hover:text-ink">
      <CircleHelp className="size-[18px]" strokeWidth={1.75} aria-hidden />
    </button>
  );
}

function HelpDrawer({ view, setView, onClose }: { view: View; setView: (v: View) => void; onClose: () => void }) {
  const { t, locale } = useI18n();
  const lang = locale === "ar" ? "ar" : "en";
  const pathname = useRouterState({ select: (s) => s.location.pathname });
  const index = useQuery({ queryKey: ["help-index"], queryFn: loadHelpIndex, staleTime: 3_600_000, retry: 1 });
  const closeRef = useRef(onClose);
  closeRef.current = onClose;
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => e.key === "Escape" && closeRef.current();
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  const byslug = useCallback((slug: string) => {
    const all = index.data?.articles ?? [];
    return all.find((a) => a.slug === slug && a.locale === lang) ?? all.find((a) => a.slug === slug && a.locale === "en");
  }, [index.data, lang]);

  const title = view.kind === "contact" ? t("help.contact") : view.kind === "article" ? (byslug(view.slug)?.title ?? t("help.title")) : t("help.title");
  const external = view.kind === "article" ? helpPage(view.slug, lang) : helpPage("", lang);

  return (
    <div className="fixed inset-0 z-50">
      <button type="button" aria-hidden tabIndex={-1} className="absolute inset-0 bg-black/30" onClick={onClose} />
      <section role="dialog" aria-modal="true" aria-label={t("help.title")}
        className="anim-sheet absolute inset-x-0 bottom-0 flex h-[85vh] flex-col rounded-t-2xl bg-white shadow-pop md:inset-y-0 md:end-0 md:start-auto md:h-auto md:w-[460px] md:rounded-none">
        <header className="flex h-14 shrink-0 items-center gap-1 border-b border-line px-3">
          {view.kind !== "home" && (
            <button type="button" onClick={() => setView({ kind: "home" })} aria-label={t("help.back")} title={t("help.back")}
              className="flex size-9 items-center justify-center rounded-md text-ink-muted hover:bg-muted hover:text-ink">
              <ArrowLeft className="size-[18px] rtl:-scale-x-100" aria-hidden />
            </button>
          )}
          <h2 className="min-w-0 flex-1 truncate px-1 text-[15px] font-semibold text-ink">{title}</h2>
          <a href={external} target="_blank" rel="noreferrer" title={view.kind === "article" ? t("help.open_tab") : t("help.open_center")}
            aria-label={view.kind === "article" ? t("help.open_tab") : t("help.open_center")}
            className="flex size-9 items-center justify-center rounded-md text-ink-muted hover:bg-muted hover:text-ink">
            <ExternalLink className="size-4 rtl:-scale-x-100" aria-hidden />
          </a>
          <button type="button" onClick={onClose} aria-label={t("help.close")} title={t("help.close")}
            className="flex size-9 items-center justify-center rounded-md text-ink-muted hover:bg-muted hover:text-ink">
            <X className="size-[18px]" aria-hidden />
          </button>
        </header>
        {view.kind === "home" && (
          <Home lang={lang} context={byslug(helpFor(pathname))} byslug={byslug} loading={index.isPending} failed={index.isError}
            search={(q) => (index.data ? searchHelp(index.data, q, lang) : [])} openArticle={(slug) => setView({ kind: "article", slug })}
            contact={() => setView({ kind: "contact" })} />
        )}
        {view.kind === "article" && <Article slug={view.slug} lang={lang} contact={() => setView({ kind: "contact" })} />}
        {view.kind === "contact" && <Contact pathname={pathname} lang={lang} />}
      </section>
    </div>
  );
}

function Home({ lang, context, byslug, loading, failed, search, openArticle, contact }: {
  lang: string; context?: HelpArticle; byslug: (s: string) => HelpArticle | undefined; loading: boolean; failed: boolean;
  search: (q: string) => HelpArticle[]; openArticle: (slug: string) => void; contact: () => void;
}) {
  const { t } = useI18n();
  const [q, setQ] = useState("");
  const results = useMemo(() => search(q), [search, q]);
  // Searches with no result are the content backlog (counted, nothing else).
  const reported = useRef(new Set<string>());
  useEffect(() => {
    const query = q.trim();
    if (loading || failed || query.length < 3 || results.length > 0) return;
    const h = setTimeout(() => {
      if (reported.current.has(query)) return;
      reported.current.add(query);
      api("/public/v1/help-searches", { body: { query, locale: lang } }).catch(() => {});
    }, 1200);
    return () => clearTimeout(h);
  }, [q, results.length, loading, failed, lang]);

  const row = (a: HelpArticle) => (
    <li key={a.slug}>
      <button type="button" onClick={() => openArticle(a.slug)} className="block w-full rounded-lg px-3 py-2.5 text-start hover:bg-muted">
        <span className="block text-sm font-medium text-ink">{a.title}</span>
        {a.description && <span className="mt-0.5 line-clamp-2 block text-[13px] text-ink-muted">{a.description}</span>}
      </button>
    </li>
  );

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="shrink-0 p-4 pb-2">
        <label className="relative block">
          <Search className="pointer-events-none absolute inset-y-0 start-3 my-auto size-4 text-ink-subtle" aria-hidden />
          <Input autoFocus value={q} onChange={(e) => setQ(e.target.value)} placeholder={t("help.search")} aria-label={t("help.search")} className="ps-9" />
        </label>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto px-2 pb-4">
        {loading ? <div className="flex justify-center p-8"><Spinner /></div>
          : failed ? <div className="p-2"><Banner tone="warning">{t("help.unavailable")}</Banner></div>
          : q.trim() ? (
            results.length > 0 ? (<>
              <p className="px-3 pb-1 pt-2 text-xs font-semibold uppercase tracking-wide text-ink-subtle">{t("help.results")}</p>
              <ul>{results.map(row)}</ul>
            </>) : <p className="px-3 py-6 text-center text-sm text-ink-muted">{t("help.no_results", { q: q.trim() })}</p>
          ) : (<>
            {context && (<>
              <p className="px-3 pb-1 pt-2 text-xs font-semibold uppercase tracking-wide text-ink-subtle">{t("help.for_this_page")}</p>
              <ul>{row(context)}</ul>
            </>)}
            <p className="px-3 pb-1 pt-4 text-xs font-semibold uppercase tracking-wide text-ink-subtle">{t("help.popular")}</p>
            <ul>{popular.filter((s) => s !== context?.slug).map(byslug).filter((a): a is HelpArticle => !!a).map(row)}</ul>
          </>)}
      </div>
      <div className="shrink-0 border-t border-line p-3">
        <Button variant="secondary" className="w-full justify-center" onClick={contact}>
          <LifeBuoy className="size-4" aria-hidden />{t("help.contact")}
        </Button>
      </div>
    </div>
  );
}

function Article({ slug, lang, contact }: { slug: string; lang: string; contact: () => void }) {
  const { t } = useI18n();
  const [voted, setVoted] = useState<boolean | null>(null);
  const [loaded, setLoaded] = useState(false);
  const vote = (helpful: boolean) => {
    setVoted(helpful);
    api("/public/v1/docs-feedback", { body: { path: `${lang === "ar" ? "/ar" : ""}/help/${slug}`, locale: lang, helpful } }).catch(() => {});
  };
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="relative min-h-0 flex-1">
        {!loaded && <div className="absolute inset-0 flex justify-center p-8"><Spinner /></div>}
        <iframe key={slug} src={helpEmbed(slug, lang)} title={slug} onLoad={() => setLoaded(true)}
          sandbox="allow-scripts allow-same-origin allow-popups allow-popups-to-escape-sandbox"
          className={cx("size-full border-0", !loaded && "opacity-0")} />
      </div>
      <div className="flex shrink-0 flex-wrap items-center gap-2 border-t border-line p-3">
        {voted === null ? (<>
          <span className="text-sm text-ink-muted">{t("help.helpful")}</span>
          <Button size="sm" onClick={() => vote(true)}>{t("help.yes")}</Button>
          <Button size="sm" onClick={() => vote(false)}>{t("help.no")}</Button>
        </>) : <span className="text-sm text-ink-muted">{t("help.thanks")}</span>}
        <div className="flex-1" />
        <Button size="sm" variant="plain" onClick={contact}><LifeBuoy className="size-4" aria-hidden />{t("help.contact")}</Button>
      </div>
    </div>
  );
}

function Contact({ pathname, lang }: { pathname: string; lang: string }) {
  const { t } = useI18n();
  const { id } = useStore();
  const me = useQuery(meQuery);
  const errors = useMemo(() => recentErrors(), []);
  const [topic, setTopic] = useState<(typeof topics)[number]>(errors.length > 0 ? "bug" : "other");
  const [subject, setSubject] = useState("");
  const [message, setMessage] = useState("");
  const send = useMutation({
    mutationFn: () => api<{ reference: string }>(storePath(id!, "/support/requests"), {
      body: { topic, subject, message, page: pathname, locale: lang, errors } }),
  });
  if (!id) return <div className="p-4"><Banner tone="info">{t("help.no_store")}</Banner></div>;
  if (send.data) {
    return (
      <div className="space-y-2 p-5" role="status">
        <p className="text-[15px] font-semibold text-ink">{t("help.sent_title")}</p>
        <p className="text-sm text-ink-muted">{t("help.sent_body", { ref: send.data.reference, email: me.data?.email ?? "" })}</p>
      </div>
    );
  }
  const err = send.error instanceof ApiError ? send.error : null;
  const fe = (f: string) => err?.errors.find((x) => x.field === f)?.message;
  return (
    <form className="flex min-h-0 flex-1 flex-col" onSubmit={(e) => { e.preventDefault(); send.mutate(); }}>
      <div className="min-h-0 flex-1 space-y-4 overflow-y-auto p-4">
        <p className="text-sm text-ink-muted">{t("help.contact_hint")}</p>
        {err && !err.errors.length && <Banner tone="critical">{err.message}</Banner>}
        <Field label={t("help.topic")}>
          <Select value={topic} onChange={(e) => setTopic(e.target.value as typeof topic)}>
            {topics.map((x) => <option key={x} value={x}>{t(`help.topic.${x}` as Key)}</option>)}
          </Select>
        </Field>
        <Field label={t("help.subject")} error={fe("subject")}>
          <Input value={subject} onChange={(e) => setSubject(e.target.value)} maxLength={150} required />
        </Field>
        <Field label={t("help.message")} hint={t("help.message_hint")} error={fe("message")}>
          <Textarea value={message} onChange={(e) => setMessage(e.target.value)} rows={7} maxLength={5000} required />
        </Field>
        {errors.length > 0 && <p className="text-[13px] text-ink-muted">{t("help.attach", { n: errors.length })}</p>}
      </div>
      <div className="shrink-0 border-t border-line p-3">
        <Button type="submit" variant="primary" className="w-full justify-center" loading={send.isPending}>{t("help.send")}</Button>
      </div>
    </form>
  );
}
