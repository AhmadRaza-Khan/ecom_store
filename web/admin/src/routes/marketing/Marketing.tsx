// Marketing (specs 27 §6): what each channel and campaign brought in
// (UTM attribution, 26), email and abandoned checkout results, the month's
// email quota, and a UTM link builder.
import { useMemo, useState } from "react";
import { Link, useRouterState } from "@tanstack/react-router";
import { useQuery } from "@tanstack/react-query";
import { Copy, Link2, Mail, ShoppingCart, Workflow } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { major } from "../../lib/orders";
import { Card, cx, ErrorState, Field, Input, Page, Select, Skeleton, useToast } from "../../components/ui";
import { RangePicker, useRange } from "../analytics/Analytics";
import type { Key } from "../../locales/en";

type Overview = {
  currency: string; sessions: number; orders: number; sales: number;
  channels: { source: string; medium: string; campaign: string; channel: string; sessions: number; orders: number; sales: number; conversion: number }[];
  email: { sent: number; opened: number; clicked: number; orders: number; sales: number };
  recovery: { abandoned: number; reminded: number; recovered: number; sales: number };
  usage: { limit: number; used: number };
};

const TABS = [
  { to: "/marketing", label: "mkt.overview" },
  { to: "/marketing/campaigns", label: "mkt.campaigns" },
  { to: "/marketing/automations", label: "mkt.automations" },
  { to: "/marketing/whatsapp", label: "mkt.whatsapp" },
  { to: "/marketing/offers", label: "mkt.offers" },
  { to: "/marketing/feeds", label: "mkt.feeds" },
] as const;

export function MarketingTabs() {
  const { t } = useI18n();
  const { handle } = useStore();
  const path = useRouterState({ select: (s) => s.location.pathname });
  const base = `/store/${handle}`;
  const active = [...TABS].reverse().find((x) => path.startsWith(base + x.to))?.to;
  return (
    <nav className="-mt-2 flex gap-1 overflow-x-auto border-b border-line" aria-label={t("nav.marketing")}>
      {TABS.map((x) => (
        <Link key={x.to} to={`/store/$handle${x.to}` as never} params={{ handle } as never}
          className={cx("whitespace-nowrap border-b-2 px-3 py-2 text-sm font-medium", active === x.to ? "border-brand text-ink" : "border-transparent text-ink-muted hover:text-ink")}>
          {t(x.label)}
        </Link>
      ))}
    </nav>
  );
}

export function MarketingOverview() {
  const { t, num, money } = useI18n();
  const { id, handle } = useStore();
  const [range, setRange] = useRange();
  const q = useQuery({ queryKey: ["store", id, "marketing", "overview", range.from, range.to], enabled: !!id, placeholderData: (p) => p,
    queryFn: () => api<Overview>(storePath(id!, `/marketing/overview?from=${range.from}&to=${range.to}`)) });
  const d = q.data;
  const m = (n: number) => money(major(n, d?.currency ?? "QAR"), d?.currency ?? "QAR");
  const pct = (n: number, of: number) => (of > 0 ? `${Math.round((1000 * n) / of) / 10}%` : "—");
  return (
    <Page title={t("nav.marketing")} description={t("mkt.description")}>
      <MarketingTabs />
      <RangePicker value={range} onChange={setRange} />
      {q.isError ? <ErrorState error={q.error} retry={() => q.refetch()} /> : !d ? <Card><Skeleton lines={8} /></Card> : <>
        <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
          <Tile label={t("mkt.kpi.sessions")} value={num(d.sessions)} />
          <Tile label={t("mkt.kpi.orders")} value={num(d.orders)} />
          <Tile label={t("mkt.kpi.sales")} value={m(d.sales)} />
          <Tile label={t("mkt.kpi.conversion")} value={pct(d.orders, d.sessions)} />
        </div>
        <div className="grid gap-4 lg:grid-cols-2">
          <Card title={<span className="inline-flex items-center gap-2"><Mail className="size-4" />{t("mkt.email_results")}</span>}
            actions={<Link to="/store/$handle/marketing/campaigns" params={{ handle }} className="text-sm font-medium text-brand hover:underline">{t("mkt.campaigns")}</Link>}>
            <dl className="grid grid-cols-2 gap-3 text-sm">
              <Metric label={t("mkt.stat.delivered")} value={num(d.email.sent)} />
              <Metric label={t("mkt.stat.opened")} value={pct(d.email.opened, d.email.sent)} />
              <Metric label={t("mkt.stat.clicked")} value={pct(d.email.clicked, d.email.sent)} />
              <Metric label={t("mkt.stat.sales")} value={m(d.email.sales)} sub={t("mkt.stat.orders", { n: num(d.email.orders) })} />
            </dl>
            {d.usage.limit > 0 && <Quota used={d.usage.used} limit={d.usage.limit} />}
          </Card>
          <Card title={<span className="inline-flex items-center gap-2"><ShoppingCart className="size-4" />{t("mkt.recovery_results")}</span>}
            actions={<Link to="/store/$handle/orders/recovered" params={{ handle }} className="text-sm font-medium text-brand hover:underline">{t("ab.title")}</Link>}>
            <dl className="grid grid-cols-2 gap-3 text-sm">
              <Metric label={t("mkt.rec.abandoned")} value={num(d.recovery.abandoned)} />
              <Metric label={t("mkt.rec.reminded")} value={num(d.recovery.reminded)} />
              <Metric label={t("mkt.rec.recovered")} value={num(d.recovery.recovered)} sub={pct(d.recovery.recovered, d.recovery.reminded)} />
              <Metric label={t("mkt.rec.sales")} value={m(d.recovery.sales)} />
            </dl>
            <Link to="/store/$handle/marketing/automations" params={{ handle }} className="mt-4 inline-flex items-center gap-1.5 text-sm font-medium text-brand hover:underline">
              <Workflow className="size-4" />{t("mkt.see_automations")}</Link>
          </Card>
        </div>
        <Card title={t("mkt.channels")} description={t("mkt.channels_hint")}>
          {d.channels.length === 0 ? <p className="py-4 text-center text-sm text-ink-muted">{t("an.no_data")}</p> : (
            <div className="-mx-5 -mb-5 overflow-x-auto border-t border-line">
              <table className="data-table w-full text-sm">
                <thead className="bg-muted/60 text-xs text-ink-muted">
                  <tr>
                    <th className="px-4 py-2 text-start font-medium">{t("mkt.col.source")}</th>
                    <th className="px-3 py-2 text-start font-medium">{t("mkt.col.campaign")}</th>
                    <th className="px-3 py-2 text-end font-medium">{t("mkt.kpi.sessions")}</th>
                    <th className="px-3 py-2 text-end font-medium">{t("mkt.kpi.orders")}</th>
                    <th className="px-3 py-2 text-end font-medium">{t("mkt.kpi.conversion")}</th>
                    <th className="px-4 py-2 text-end font-medium">{t("mkt.kpi.sales")}</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-line">
                  {d.channels.map((c, i) => (
                    <tr key={i}>
                      <td className="px-4 py-2"><div className="font-medium">{c.source || t(`an.channel.${c.channel}` as Key)}</div>
                        <div className="text-xs text-ink-muted">{c.medium || t(`an.channel.${c.channel}` as Key)}</div></td>
                      <td className="px-3 py-2 text-ink-muted">{c.campaign || "—"}</td>
                      <td className="px-3 py-2 text-end tabular-nums">{num(c.sessions)}</td>
                      <td className="px-3 py-2 text-end tabular-nums">{num(c.orders)}</td>
                      <td className="px-3 py-2 text-end tabular-nums">{c.conversion}%</td>
                      <td className="px-4 py-2 text-end tabular-nums">{m(c.sales)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </Card>
      </>}
      <UTMBuilder />
    </Page>
  );
}

function Tile({ label, value }: { label: string; value: string }) {
  return <Card><div className="text-xs text-ink-muted">{label}</div><div className="mt-1 text-xl font-semibold tabular-nums">{value}</div></Card>;
}

function Metric({ label, value, sub }: { label: string; value: string; sub?: string }) {
  return <div><dt className="text-xs text-ink-muted">{label}</dt><dd className="text-lg font-semibold tabular-nums">{value}</dd>{sub && <dd className="text-xs text-ink-subtle">{sub}</dd>}</div>;
}

function Quota({ used, limit }: { used: number; limit: number }) {
  const { t, num } = useI18n();
  const share = Math.min(100, (used / limit) * 100);
  return (
    <div className="mt-4">
      <div className="mb-1 flex justify-between text-xs text-ink-muted"><span>{t("mkt.quota")}</span><span className="tabular-nums">{num(used)} / {num(limit)}</span></div>
      <div className="h-1.5 overflow-hidden rounded bg-muted" role="progressbar" aria-valuenow={used} aria-valuemax={limit} aria-label={t("mkt.quota")}>
        <div className={cx("h-full rounded", share >= 90 ? "bg-danger" : "bg-brand")} style={{ width: `${share}%` }} />
      </div>
    </div>
  );
}

const SOURCES = ["instagram", "facebook", "tiktok", "snapchat", "google", "whatsapp", "x", "newsletter", "influencer"];
const MEDIUMS = ["social", "paid_social", "cpc", "email", "sms", "whatsapp", "referral", "influencer", "qr"];

function UTMBuilder() {
  const { t } = useI18n();
  const { summary } = useStore();
  const toast = useToast();
  const shop = summary.data?.storefront_url ?? "";
  const [v, setV] = useState({ path: "/", source: "instagram", medium: "social", campaign: "", content: "", term: "" });
  const url = useMemo(() => {
    try {
      const u = new URL(v.path.startsWith("http") ? v.path : shop.replace(/\/$/, "") + (v.path.startsWith("/") ? v.path : "/" + v.path));
      const slug = (s: string) => s.trim().toLowerCase().replace(/\s+/g, "-");
      if (v.source) u.searchParams.set("utm_source", slug(v.source));
      if (v.medium) u.searchParams.set("utm_medium", slug(v.medium));
      if (v.campaign) u.searchParams.set("utm_campaign", slug(v.campaign));
      if (v.content) u.searchParams.set("utm_content", slug(v.content));
      if (v.term) u.searchParams.set("utm_term", slug(v.term));
      return u.toString();
    } catch { return ""; }
  }, [v, shop]);
  return (
    <Card title={<span className="inline-flex items-center gap-2"><Link2 className="size-4" />{t("mkt.utm.title")}</span>} description={t("mkt.utm.hint")}>
      <div className="grid gap-3 md:grid-cols-3">
        <Field label={t("mkt.utm.page")} hint={t("mkt.utm.page_hint")}><Input dir="ltr" value={v.path} onChange={(e) => setV({ ...v, path: e.target.value })} /></Field>
        <Field label={t("mkt.utm.source")}>
          <Input dir="ltr" list="utm-sources" value={v.source} onChange={(e) => setV({ ...v, source: e.target.value })} />
          <datalist id="utm-sources">{SOURCES.map((s) => <option key={s} value={s} />)}</datalist>
        </Field>
        <Field label={t("mkt.utm.medium")}>
          <Select value={v.medium} onChange={(e) => setV({ ...v, medium: e.target.value })}>{MEDIUMS.map((s) => <option key={s} value={s}>{s}</option>)}</Select>
        </Field>
        <Field label={t("mkt.utm.campaign")}><Input dir="ltr" value={v.campaign} placeholder="ramadan-sale" onChange={(e) => setV({ ...v, campaign: e.target.value })} /></Field>
        <Field label={t("mkt.utm.content")} optional><Input dir="ltr" value={v.content} onChange={(e) => setV({ ...v, content: e.target.value })} /></Field>
        <Field label={t("mkt.utm.term")} optional><Input dir="ltr" value={v.term} onChange={(e) => setV({ ...v, term: e.target.value })} /></Field>
      </div>
      <div className="mt-4 flex gap-2">
        <Input readOnly dir="ltr" value={url} onFocus={(e) => e.target.select()} aria-label={t("mkt.utm.result")} />
        <button type="button" className="inline-flex shrink-0 items-center gap-1.5 rounded-lg border border-line px-3 text-sm font-medium hover:bg-muted disabled:opacity-50" disabled={!url}
          onClick={() => { void navigator.clipboard.writeText(url); toast(t("ab.copied")); }}><Copy className="size-4" />{t("ab.copy")}</button>
      </div>
    </Card>
  );
}
