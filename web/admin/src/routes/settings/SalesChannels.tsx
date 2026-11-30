// Settings › Sales channels (specs-v2/62): the merchant's own seller
// accounts on marketplaces. Amazon (.ae, .sa) connects with SP-API
// credentials (or "Authorize on Amazon" when Sooquna's app is set up);
// noon waits for its partner API. A connected channel shows its sync, its
// rules (prices, exchange rate, stock buffer), its listings and their
// problems, category mappings, and the orders it brought in.
import { useEffect, useState } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ExternalLink, RefreshCw, Store, X } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import type { Ref } from "../../lib/discounts";
import { Badge, Banner, Button, Card, confirmDialog, ErrorState, Field, fieldError, Input, Modal, Page, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { ResourcePicker } from "../discounts/Pickers";
import { CategoryPicker } from "../products/CategoryPicker";
import type { Key } from "../../locales/en";

type Marketplace = { id: string; name: string; country: string; currency: string; url: string };
type Settings = {
  price_rule: "same" | "markup"; markup: string; rates: Record<string, string>; stock_buffer: number; fulfillment: "merchant" | "marketplace";
  marketplace_invoices: boolean; import_orders: boolean; untracked_quantity: number; sandbox: boolean;
  language?: string; country?: string; remote?: Record<string, string>;
};

const catalogChannels = ["meta", "google", "tiktok", "snapchat"];
const isCatalog = (ch: string) => catalogChannels.includes(ch);
type Connection = {
  id: string; channel: string; name: string; marketplace_ids: string[]; marketplaces: Marketplace[]; status: string;
  credentials: Record<string, string>; settings: Settings; last_order_sync_at: string | null; last_stock_sync_at: string | null;
  last_error: string | null; listings: Record<string, number>; orders_30d: number; version: number;
};
type Channel = {
  channel: string; name: string; available: boolean; unavailable?: string; marketplaces: Marketplace[];
  fields: { key: string; secret: boolean; required: boolean }[]; docs_url: string; signup_url: string; oauth: boolean; connection: Connection | null;
};
type Issue = { code: string; message: string; severity: string };
type Listing = {
  id: string; marketplace_id: string; product_id: string; title: string; sku: string; external_id: string | null; status: string; errors: Issue[];
  price: string; price_override: string | null; currency: string; quantity: number | null; syncing: boolean;
};

const defaults: Settings = { price_rule: "same", markup: "0", rates: {}, stock_buffer: 0, fulfillment: "merchant", marketplace_invoices: true,
  import_orders: true, untracked_quantity: 10, sandbox: false };

export function SalesChannelsSettings() {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const q = useQuery({ queryKey: ["store", id, "channels"], enabled: !!id,
    queryFn: () => api<{ data: Channel[] }>(storePath(id!, "/channels")).then((r) => r.data) });
  const [connecting, setConnecting] = useState<Channel | null>(null);
  return (
    <Page title={t("ch.title")} description={t("ch.description")}>
      {q.isError ? <ErrorState error={q.error} /> : q.isPending ? <Card><Skeleton lines={4} /></Card> : (
        <div className="space-y-5">
          {q.data.map((c) => c.connection
            ? <ConnectionPanel key={c.channel} channel={c} conn={c.connection} />
            : (
              <Card key={c.channel}>
                <div className="flex flex-wrap items-start gap-4">
                  <span className="flex size-10 items-center justify-center rounded-lg bg-subtle"><Store className="size-5" /></span>
                  <div className="min-w-0 flex-1">
                    <p className="font-medium">{c.name}</p>
                    <p className="text-sm text-ink-muted">{(c.marketplaces ?? []).map((m) => m.name).join(" · ")}</p>
                    {isCatalog(c.channel) && c.available && <p className="text-sm text-ink-muted">{t(`ch.blurb.${c.channel}` as Key)}</p>}
                    {!c.available && <p className="mt-2 text-sm text-ink-muted">{t(`ch.unavailable.${c.unavailable ?? "partnership"}` as Key, { name: c.name })}</p>}
                  </div>
                  {c.available
                    ? <Button variant="primary" onClick={() => setConnecting(c)}>{t("ch.connect")}</Button>
                    : c.unavailable === "feed"
                      ? <Link to="/store/$handle/marketing/feeds" params={{ handle }}><Button>{t("ch.set_up_feed")}</Button></Link>
                      : <a href={c.docs_url} target="_blank" rel="noreferrer"><Button>{t("ch.learn_more")}<ExternalLink className="size-3.5" /></Button></a>}
                </div>
              </Card>
            ))}
          <CartLinkCard />
        </div>
      )}
      {connecting && <ConnectModal channel={connecting} onClose={() => setConnecting(null)} />}
    </Page>
  );
}

function SettingsFields({ s, set, mkts, err }: { s: Settings; set: (p: Partial<Settings>) => void; mkts: Marketplace[]; err: unknown }) {
  const { t } = useI18n();
  const { summary } = useStore();
  const cur = summary.data?.currency ?? "QAR";
  const foreign = [...new Set(mkts.map((m) => m.currency).filter((c) => c !== cur))];
  return (
    <div className="space-y-4">
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("ch.price_rule")} error={fieldError(err, "settings.price_rule")}>
          <Select value={s.price_rule} onChange={(e) => set({ price_rule: e.target.value as Settings["price_rule"] })}>
            <option value="same">{t("ch.price.same")}</option>
            <option value="markup">{t("ch.price.markup")}</option>
          </Select>
        </Field>
        {s.price_rule === "markup" && (
          <Field label={t("ch.markup")} hint={t("ch.markup_hint")} error={fieldError(err, "settings.markup")}>
            <Input inputMode="decimal" dir="ltr" value={s.markup} onChange={(e) => set({ markup: e.target.value })} />
          </Field>
        )}
      </div>
      {foreign.map((c) => (
        <Field key={c} label={t("ch.rate", { from: cur, to: c })} hint={t("ch.rate_hint", { from: cur, to: c })} error={fieldError(err, `settings.rates.${c}`)}>
          <Input inputMode="decimal" dir="ltr" value={s.rates[c] ?? ""} onChange={(e) => set({ rates: { ...s.rates, [c]: e.target.value } })} />
        </Field>
      ))}
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("ch.buffer")} hint={t("ch.buffer_hint")} error={fieldError(err, "settings.stock_buffer")}>
          <Input type="number" min={0} value={s.stock_buffer} onChange={(e) => set({ stock_buffer: Math.max(0, Number(e.target.value)) })} />
        </Field>
        <Field label={t("ch.untracked")} hint={t("ch.untracked_hint")} error={fieldError(err, "settings.untracked_quantity")}>
          <Input type="number" min={0} value={s.untracked_quantity} onChange={(e) => set({ untracked_quantity: Math.max(0, Number(e.target.value)) })} />
        </Field>
      </div>
      <Field label={t("ch.fulfillment")}>
        <Select value={s.fulfillment} onChange={(e) => set({ fulfillment: e.target.value as Settings["fulfillment"] })}>
          <option value="merchant">{t("ch.fulfillment.merchant")}</option>
          <option value="marketplace">{t("ch.fulfillment.marketplace")}</option>
        </Select>
      </Field>
      {[["import_orders", "ch.import_orders"], ["marketplace_invoices", "ch.marketplace_invoices"], ["sandbox", "ch.sandbox"]].map(([k, label]) => (
        <label key={k} className="flex items-start gap-2 text-sm">
          <input type="checkbox" className="mt-0.5" checked={s[k as keyof Settings] as boolean} onChange={(e) => set({ [k]: e.target.checked } as Partial<Settings>)} />
          <span><span className="font-medium">{t(label as Key)}</span><span className="block text-ink-muted">{t(`${label}_hint` as Key)}</span></span>
        </label>
      ))}
    </div>
  );
}

function ConnectModal({ channel, onClose }: { channel: Channel; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [mkts, setMkts] = useState<string[]>([channel.marketplaces[0]?.id].filter(Boolean) as string[]);
  const [creds, setCreds] = useState<Record<string, string>>({});
  const { summary } = useStore();
  const catalog = isCatalog(channel.channel);
  const [s, setS] = useState<Settings>({ ...defaults, language: (summary.data?.primary_locale ?? "en").slice(0, 2), country: summary.data?.country ?? "" });
  const save = useMutation({
    mutationFn: () => api(storePath(id!, "/channels"), { body: { channel: channel.channel, marketplace_ids: mkts, credentials: creds, settings: s } }),
    onSuccess: () => { toast(t("ch.connected", { name: channel.name })); void qc.invalidateQueries({ queryKey: ["store", id, "channels"] }); onClose(); },
  });
  const authorize = useMutation({
    mutationFn: () => api<{ url: string }>(storePath(id!, "/channels/amazon/authorize"), { body: { marketplace_id: mkts[0] } }),
    onSuccess: (r) => { window.location.href = r.url; },
  });
  const err = save.error ?? authorize.error;
  const steps = t(`ch.steps.${channel.channel}` as Key).split("\n");
  return (
    <Modal open variant="sheet" title={t("ch.connect_title", { name: channel.name })} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={save.isPending} disabled={!mkts.length} onClick={() => save.mutate()}>{t("ch.connect")}</Button></>}>
      <div className="space-y-5">
        {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{(err as Error).message}</Banner>}
        {!catalog && <Field label={t("ch.where")} error={fieldError(err, "marketplace_ids")}>
          <div className="flex flex-wrap gap-4">
            {(channel.marketplaces ?? []).map((m) => (
              <label key={m.id} className="flex items-center gap-2 text-sm">
                <input type="checkbox" checked={mkts.includes(m.id)} onChange={(e) => setMkts(e.target.checked ? [...mkts, m.id] : mkts.filter((x) => x !== m.id))} />
                {m.name} ({m.currency})
              </label>
            ))}
          </div>
        </Field>}
        {channel.oauth && (
          <div className="rounded-lg border border-line p-3 text-sm">
            <p className="mb-2">{t("ch.oauth_hint")}</p>
            <Button variant="primary" loading={authorize.isPending} disabled={mkts.length !== 1} onClick={() => authorize.mutate()}>{t("ch.authorize")}</Button>
          </div>
        )}
        <section className="rounded-lg border border-line bg-subtle/50 p-4">
          <h3 className="text-sm font-semibold">{t("ch.how_to")}</h3>
          <ol className="mt-2 list-decimal space-y-1.5 ps-5 text-sm text-ink-muted">{steps.map((x, i) => <li key={i}>{x}</li>)}</ol>
          <a className="mt-3 inline-flex items-center gap-1 text-sm font-medium text-brand hover:underline" href={channel.docs_url} target="_blank" rel="noreferrer">
            {t("ch.docs")}<ExternalLink className="size-3.5" /></a>
        </section>
        <div className="grid gap-3 sm:grid-cols-2">
          {(channel.fields ?? []).map((f) => (
            <Field key={f.key} label={t(`ch.field.${f.key}` as Key)} error={fieldError(err, `credentials.${f.key}`)}>
              {f.key === "service_account_json"
                ? <Textarea dir="ltr" rows={5} className="font-mono text-xs" value={creds[f.key] ?? ""} onChange={(e) => setCreds({ ...creds, [f.key]: e.target.value })} />
                : <Input dir="ltr" type={f.secret ? "password" : "text"} autoComplete={f.secret ? "new-password" : "off"} data-1p-ignore data-lpignore="true"
                  value={creds[f.key] ?? ""} onChange={(e) => setCreds({ ...creds, [f.key]: e.target.value })} />}
            </Field>
          ))}
        </div>
        {catalog ? (
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label={t("ch.language")} hint={t("ch.language_hint")} error={fieldError(err, "settings.language")}>
              <Select value={s.language} onChange={(e) => setS({ ...s, language: e.target.value })}>
                <option value="en">English</option><option value="ar">العربية</option>
              </Select>
            </Field>
            <Field label={t("ch.country")} hint={t("ch.country_hint")} error={fieldError(err, "settings.country")}>
              <Input dir="ltr" maxLength={2} value={s.country ?? ""} onChange={(e) => setS({ ...s, country: e.target.value.toUpperCase() })} />
            </Field>
          </div>
        ) : <SettingsFields s={s} set={(p) => setS({ ...s, ...p })} mkts={channel.marketplaces.filter((m) => mkts.includes(m.id))} err={err} />}
      </div>
    </Modal>
  );
}

function ConnectionPanel({ channel, conn }: { channel: Channel; conn: Connection }) {
  const { t, date, num } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [s, setS] = useState<Settings>(conn.settings);
  const [mkts, setMkts] = useState<string[]>(conn.marketplace_ids);
  useEffect(() => { setS(conn.settings); setMkts(conn.marketplace_ids); }, [conn]);
  const refresh = () => { void qc.invalidateQueries({ queryKey: ["store", id, "channels"] }); void qc.invalidateQueries({ queryKey: ["store", id, "channel", conn.id] }); };
  const save = useMutation({
    mutationFn: (paused?: boolean) => api(storePath(id!, `/channels/${conn.id}`), { method: "PUT",
      body: { marketplace_ids: mkts, settings: s, paused: paused ?? conn.status === "paused", version: conn.version } }),
    onSuccess: () => { toast(t("common.saved")); refresh(); },
  });
  const sync = useMutation({
    mutationFn: () => api(storePath(id!, `/channels/${conn.id}/sync`), { method: "POST" }),
    onSuccess: () => { toast(t("ch.synced")); refresh(); },
    onError: (e) => toast((e as Error).message, true),
  });
  const disconnect = useMutation({
    mutationFn: () => api(storePath(id!, `/channels/${conn.id}`), { method: "DELETE" }),
    onSuccess: () => { toast(t("ch.disconnected")); refresh(); },
  });
  const when = (iso: string | null) => (iso ? date(iso, { dateStyle: "medium", timeStyle: "short" }) : t("ch.never"));
  const tone = conn.status === "connected" ? "success" : conn.status === "paused" ? "neutral" : "critical";
  return (
    <div className="space-y-5">
      <Card title={channel.name} actions={<Badge tone={tone}>{t(`ch.status.${conn.status}` as Key)}</Badge>}>
        <div className="space-y-3 text-sm">
          {conn.last_error && <Banner tone="critical">{conn.last_error}</Banner>}
          <dl className="grid gap-x-4 gap-y-1 sm:grid-cols-[auto,1fr]">
            {isCatalog(conn.channel) ? <>
              <dt className="text-ink-muted">{t("ch.account")}</dt><dd dir="ltr">{conn.credentials.catalog_id ?? conn.credentials.merchant_id}
                {conn.settings.remote?.catalog_name ? ` · ${conn.settings.remote.catalog_name}` : ""}</dd>
              <dt className="text-ink-muted">{t("ch.catalog_for")}</dt><dd dir="ltr">{conn.settings.language} · {conn.settings.country}</dd>
            </> : <>
              <dt className="text-ink-muted">{t("ch.seller")}</dt><dd dir="ltr">{conn.credentials.seller_id}</dd>
              <dt className="text-ink-muted">{t("ch.selling_on")}</dt><dd>{(conn.marketplaces ?? []).map((m) => m.name).join(", ")}</dd>
              <dt className="text-ink-muted">{t("ch.last_orders")}</dt><dd>{when(conn.last_order_sync_at)}</dd>
            </>}
            <dt className="text-ink-muted">{t("ch.last_stock")}</dt><dd>{when(conn.last_stock_sync_at)}</dd>
            <dt className="text-ink-muted">{t("ch.listing_counts")}</dt>
            <dd>{t("ch.counts", { active: num(conn.listings.active ?? 0), pending: num(conn.listings.pending ?? 0), error: num(conn.listings.error ?? 0) })}</dd>
            {!isCatalog(conn.channel) && <><dt className="text-ink-muted">{t("ch.orders_30d")}</dt><dd>{num(conn.orders_30d)}</dd></>}
          </dl>
          <div className="flex flex-wrap gap-2">
            <Button loading={sync.isPending} onClick={() => sync.mutate()}><RefreshCw className="size-4" />{t("ch.sync_now")}</Button>
            <Button onClick={() => save.mutate(conn.status !== "paused")}>{conn.status === "paused" ? t("ch.resume") : t("ch.pause")}</Button>
            <Button variant="critical" onClick={async () => {
              if (await confirmDialog({ title: t("ch.disconnect_title", { name: channel.name }), body: t("ch.disconnect_body"), tone: "critical", confirmLabel: t("ch.disconnect") }))
                disconnect.mutate();
            }}>{t("ch.disconnect")}</Button>
          </div>
        </div>
      </Card>
      {isCatalog(conn.channel) ? <Card title={t("ch.catalog_rules")}><p className="text-sm text-ink-muted">{t("ch.catalog_rules_hint", { ns: `social.${conn.channel}` })}</p></Card> :
      <Card title={t("ch.rules")}>
        {save.error && !(save.error instanceof ApiError && save.error.errors.length) && <div className="mb-3"><Banner tone="critical">{save.error.message}</Banner></div>}
        <div className="space-y-4">
          <Field label={t("ch.where")}>
            <div className="flex flex-wrap gap-4">
              {(channel.marketplaces ?? []).map((m) => (
                <label key={m.id} className="flex items-center gap-2 text-sm">
                  <input type="checkbox" checked={mkts.includes(m.id)} onChange={(e) => setMkts(e.target.checked ? [...mkts, m.id] : mkts.filter((x) => x !== m.id))} />
                  {m.name} ({m.currency})
                </label>
              ))}
            </div>
          </Field>
          <SettingsFields s={s} set={(p) => setS({ ...s, ...p })} mkts={channel.marketplaces.filter((m) => mkts.includes(m.id))} err={save.error} />
          <div className="flex justify-end"><Button variant="primary" loading={save.isPending} onClick={() => save.mutate(undefined)}>{t("common.save")}</Button></div>
        </div>
      </Card>
      }
      <ListingsCard conn={conn} />
      {isCatalog(conn.channel) ? <IssuesCard conn={conn} /> : <><MappingsCard conn={conn} /><OrdersCard conn={conn} /></>}
    </div>
  );
}

function ListingsCard({ conn }: { conn: Connection }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const [status, setStatus] = useState("");
  const [query, setQuery] = useState("");
  const [adding, setAdding] = useState<Ref[]>([]);
  const key = ["store", id, "channel", conn.id, "listings", status, query];
  const q = useQuery({ queryKey: key, enabled: !!id,
    queryFn: () => api<{ data: Listing[] }>(storePath(id!, `/channels/${conn.id}/listings?status=${status}&query=${encodeURIComponent(query)}`)).then((r) => r.data) });
  const refresh = () => void qc.invalidateQueries({ queryKey: ["store", id, "channel", conn.id] });
  const publish = useMutation({
    mutationFn: () => api<{ listed: number; skipped: string[] }>(storePath(id!, `/channels/${conn.id}/listings`), { body: { product_ids: adding.map((r) => r.id) } }),
    onSuccess: (r) => { toast(t("ch.listed", { n: r.listed })); if (r.skipped.length) toast(r.skipped.slice(0, 3).join(" · "), true); setAdding([]); refresh(); },
    onError: (e) => toast((e as Error).message, true),
  });
  const remove = useMutation({
    mutationFn: (productID: string) => api(storePath(id!, `/channels/${conn.id}/listings/remove`), { body: { product_ids: [productID] } }),
    onSuccess: () => { toast(t("ch.removed")); refresh(); },
  });
  const patch = useMutation({
    mutationFn: ({ lid, body }: { lid: string; body: unknown }) => api(storePath(id!, `/channels/${conn.id}/listings/${lid}`), { method: "PATCH", body }),
    onSuccess: () => { toast(t("common.saved")); refresh(); },
    onError: (e) => toast((e as Error).message, true),
  });
  const mkt = (mid: string) => conn.marketplaces.find((m) => m.id === mid)?.name ?? mid;
  const tone = (s: string) => ({ active: "success", pending: "info", error: "critical", inactive: "neutral" } as const)[s as "active"] ?? "neutral";
  return (
    <Card title={t("ch.listings")}>
      <div className="space-y-4">
        <Field label={t("ch.add_products")} hint={t("ch.add_products_hint")}>
          <div className="space-y-2">
            <ResourcePicker kind="product" value={adding} onChange={setAdding} />
            {adding.length > 0 && <Button variant="primary" loading={publish.isPending} onClick={() => publish.mutate()}>{t("ch.list_on", { name: conn.name })}</Button>}
          </div>
        </Field>
        <div className="flex flex-wrap gap-2">
          <Select aria-label={t("ch.filter")} value={status} onChange={(e) => setStatus(e.target.value)}>
            {["", "error", "pending", "active", "inactive"].map((s) => <option key={s} value={s}>{t(`ch.lstatus.${s || "all"}` as Key)}</option>)}
          </Select>
          <Input className="max-w-xs" placeholder={t("ch.search")} value={query} onChange={(e) => setQuery(e.target.value)} />
        </div>
        {q.isPending ? <Skeleton lines={3} /> : (q.data ?? []).length === 0 ? <p className="text-sm text-ink-muted">{t("ch.no_listings")}</p> : (
          <div className="overflow-x-auto">
            <table className="w-full min-w-[640px] text-sm">
              <thead className="text-ink-muted"><tr>
                <th className="py-1.5 text-start font-medium">{t("ch.col.product")}</th>
                <th className="py-1.5 text-start font-medium">{t("ch.col.status")}</th>
                <th className="py-1.5 text-start font-medium">{t("ch.col.price")}</th>
                <th className="py-1.5 text-end font-medium">{t("ch.col.quantity")}</th>
                <th />
              </tr></thead>
              <tbody className="divide-y divide-line">
                {q.data!.map((l) => (
                  <tr key={l.id} className="align-top">
                    <td className="py-2 pe-3">
                      <p className="font-medium">{l.title}</p>
                      <p className="text-xs text-ink-muted" dir="ltr">{l.sku}{l.external_id ? ` · ${l.external_id}` : ""} · {mkt(l.marketplace_id)}</p>
                      {l.errors.filter((x) => x.severity === "ERROR").map((x, i) => <p key={i} className="mt-1 text-xs text-red-700">{x.message}</p>)}
                    </td>
                    <td className="py-2 pe-3"><Badge tone={tone(l.status)}>{t(`ch.lstatus.${l.status}` as Key)}</Badge>{l.syncing && <p className="mt-1 text-xs text-ink-muted">{t("ch.syncing")}</p>}</td>
                    <td className="py-2 pe-3">
                      {isCatalog(conn.channel) ? <span className="num" dir="ltr">{l.price || "—"}</span> :
                      <Input className="w-28" inputMode="decimal" dir="ltr" defaultValue={l.price_override ?? ""} placeholder={l.price ? `${l.currency} ${l.price}` : l.currency}
                        onBlur={(e) => { if (e.target.value !== (l.price_override ?? "")) patch.mutate({ lid: l.id, body: { price_override: e.target.value || null } }); }} />}
                    </td>
                    <td className="py-2 pe-3 text-end num">{l.quantity ?? "—"}</td>
                    <td className="py-2 text-end">
                      {l.status === "error" && <Button variant="plain" onClick={() => patch.mutate({ lid: l.id, body: { price_override: l.price_override, retry: true } })}>{t("ch.retry")}</Button>}
                      {l.status !== "inactive" && <Button variant="plain" aria-label={t("ch.remove")} onClick={() => remove.mutate(l.product_id)}><X className="size-4" /></Button>}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        <p className="text-xs text-ink-muted">{t("ch.listings_hint")}</p>
      </div>
    </Card>
  );
}

type Mapping = { taxonomy_id: string; external_category: string; attributes: Record<string, unknown> };
type Attribute = { name: string; title: string; required: boolean };

function MappingsCard({ conn }: { conn: Connection }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const q = useQuery({ queryKey: ["store", id, "channel", conn.id, "mappings"], enabled: !!id,
    queryFn: () => api<{ data: Mapping[] }>(storePath(id!, `/channels/${conn.id}/mappings`)).then((r) => r.data) });
  const [cat, setCat] = useState<string | null>(null);
  const [search, setSearch] = useState("");
  const [type, setType] = useState("");
  const [attrs, setAttrs] = useState<Record<string, string>>({});
  const types = useQuery({ queryKey: ["store", id, "channel", conn.id, "types", search], enabled: !!id && search.length >= 3,
    queryFn: () => api<{ data: { name: string; display_name: string }[] }>(storePath(id!, `/channels/${conn.id}/product-types?q=${encodeURIComponent(search)}`)).then((r) => r.data) });
  const reqs = useQuery({ queryKey: ["store", id, "channel", conn.id, "reqs", type], enabled: !!id && !!type,
    queryFn: () => api<{ data: Attribute[] }>(storePath(id!, `/channels/${conn.id}/product-types/${encodeURIComponent(type)}/requirements`)).then((r) => r.data) });
  const save = useMutation({
    mutationFn: () => api(storePath(id!, `/channels/${conn.id}/mappings`), { method: "PUT",
      body: { taxonomy_id: cat, external_category: type, attributes: Object.fromEntries(Object.entries(attrs).filter(([, v]) => v.trim())) } }),
    onSuccess: () => { toast(t("common.saved")); setCat(null); setType(""); setAttrs({}); void qc.invalidateQueries({ queryKey: ["store", id, "channel", conn.id] }); },
    onError: (e) => toast((e as Error).message, true),
  });
  const del = useMutation({
    mutationFn: (tax: string) => api(storePath(id!, `/channels/${conn.id}/mappings/${encodeURIComponent(tax)}`), { method: "DELETE" }),
    onSuccess: () => void qc.invalidateQueries({ queryKey: ["store", id, "channel", conn.id, "mappings"] }),
  });
  return (
    <Card title={t("ch.categories")}>
      <p className="-mt-2 mb-3 text-sm text-ink-muted">{t("ch.categories_hint")}</p>
      {(q.data ?? []).length > 0 && (
        <ul className="mb-4 divide-y divide-line rounded-lg border border-line text-sm">
          {q.data!.map((m) => (
            <li key={m.taxonomy_id} className="flex items-center gap-3 px-3 py-2">
              <span className="flex-1"><span dir="ltr">{m.taxonomy_id}</span> → <strong dir="ltr">{m.external_category}</strong>
                {Object.keys(m.attributes ?? {}).length > 0 && <span className="text-ink-muted"> · {Object.keys(m.attributes).join(", ")}</span>}</span>
              <Button variant="plain" aria-label={t("common.remove")} onClick={() => del.mutate(m.taxonomy_id)}><X className="size-4" /></Button>
            </li>
          ))}
        </ul>
      )}
      <div className="space-y-3">
        <Field label={t("ch.our_category")}><CategoryPicker value={cat} onChange={setCat} /></Field>
        <Field label={t("ch.their_category", { name: conn.name })} hint={t("ch.their_category_hint")}>
          <Input value={search} placeholder={t("ch.search_types")} onChange={(e) => setSearch(e.target.value)} />
        </Field>
        {(types.data ?? []).length > 0 && (
          <Select value={type} onChange={(e) => { setType(e.target.value); setAttrs({}); }}>
            <option value="">{t("ch.choose_type")}</option>
            {types.data!.map((x) => <option key={x.name} value={x.name}>{x.display_name} ({x.name})</option>)}
          </Select>
        )}
        {types.isError && <Banner tone="critical">{(types.error as Error).message}</Banner>}
        {type && (reqs.data ?? []).length > 0 && (
          <div className="space-y-2 rounded-lg border border-line p-3">
            <p className="text-sm font-medium">{t("ch.required_attrs")}</p>
            {reqs.data!.map((a) => (
              <Field key={a.name} label={a.title} hint={a.name}>
                <Input value={attrs[a.name] ?? ""} onChange={(e) => setAttrs({ ...attrs, [a.name]: e.target.value })} />
              </Field>
            ))}
            <p className="text-xs text-ink-muted">{t("ch.attrs_hint", { ns: `marketplace.${conn.channel}` })}</p>
          </div>
        )}
        <Button variant="primary" disabled={!cat || !type} loading={save.isPending} onClick={() => save.mutate()}>{t("ch.save_mapping")}</Button>
      </div>
    </Card>
  );
}

type COrder = { external_order_id: string; marketplace_id: string; order_id: string | null; order_name: string | null; status: string;
  fulfilled_by: string; currency: string; gross: number; fees: number | null; error: string | null; synced_at: string };

function OrdersCard({ conn }: { conn: Connection }) {
  const { t, date } = useI18n();
  const { id } = useStore();
  const q = useQuery({ queryKey: ["store", id, "channel", conn.id, "orders"], enabled: !!id,
    queryFn: () => api<{ data: COrder[] }>(storePath(id!, `/channels/${conn.id}/orders`)).then((r) => r.data) });
  const amount = (n: number, c: string) => `${c} ${(n / 100).toFixed(2)}`;
  return (
    <Card title={t("ch.orders")}>
      {q.isPending ? <Skeleton lines={2} /> : (q.data ?? []).length === 0 ? <p className="text-sm text-ink-muted">{t("ch.no_orders")}</p> : (
        <div className="overflow-x-auto">
          <table className="w-full min-w-[560px] text-sm">
            <thead className="text-ink-muted"><tr>
              <th className="py-1.5 text-start font-medium">{t("ch.col.marketplace_order")}</th>
              <th className="py-1.5 text-start font-medium">{t("ch.col.order")}</th>
              <th className="py-1.5 text-start font-medium">{t("ch.col.status")}</th>
              <th className="py-1.5 text-end font-medium">{t("ch.col.total")}</th>
              <th className="py-1.5 text-end font-medium">{t("ch.col.fees")}</th>
            </tr></thead>
            <tbody className="divide-y divide-line">
              {q.data!.map((o) => (
                <tr key={o.external_order_id}>
                  <td className="py-2 pe-3" dir="ltr">{o.external_order_id}<p className="text-xs text-ink-muted">{date(o.synced_at, { dateStyle: "medium", timeStyle: "short" })}</p></td>
                  <td className="py-2 pe-3">{o.order_name ?? "—"}{o.error && <p className="text-xs text-red-700">{o.error}</p>}</td>
                  <td className="py-2 pe-3"><Badge tone={o.status === "error" ? "critical" : o.status === "cancelled" ? "neutral" : "success"}>{t(`ch.ostatus.${o.status}` as Key)}</Badge></td>
                  <td className="py-2 pe-3 text-end num" dir="ltr">{amount(o.gross, o.currency)}</td>
                  <td className="py-2 text-end num" dir="ltr">{o.fees === null ? "—" : amount(o.fees, o.currency)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      <p className="mt-3 text-xs text-ink-muted">{t("ch.orders_hint")}</p>
    </Card>
  );
}

type SyncIssue = { id: string; product_id: string; variant_id: string; title: string; code: string; message: string; severity: string; attribute: string; fix_path: string };

function IssuesCard({ conn }: { conn: Connection }) {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const q = useQuery({ queryKey: ["store", id, "channel", conn.id, "issues"], enabled: !!id,
    queryFn: () => api<{ data: SyncIssue[] }>(storePath(id!, `/channels/${conn.id}/issues`)).then((r) => r.data) });
  const tone = (s: string) => (s === "error" ? "critical" : s === "warning" ? "warning" : "neutral");
  return (
    <Card title={t("ch.issues")}>
      <p className="-mt-2 mb-3 text-sm text-ink-muted">{t("ch.issues_hint", { name: conn.name })}</p>
      {q.isPending ? <Skeleton lines={2} /> : (q.data ?? []).length === 0 ? <Banner tone="success">{t("ch.no_issues")}</Banner> : (
        <ul className="divide-y divide-line rounded-lg border border-line text-sm">
          {q.data!.map((i) => (
            <li key={i.id} className="flex flex-wrap items-start gap-3 px-3 py-2">
              <Badge tone={tone(i.severity)}>{t(`ch.severity.${i.severity}` as Key)}</Badge>
              <div className="min-w-0 flex-1">
                <p className="font-medium">{i.title}</p>
                <p className="text-ink-muted">{i.message}{i.attribute && <span dir="ltr"> ({i.attribute})</span>}</p>
              </div>
              <a href={`/store/${handle}${i.fix_path}`} className="text-sm font-medium text-blue-700 hover:underline">{t("ch.fix")}</a>
            </li>
          ))}
        </ul>
      )}
    </Card>
  );
}

// CartLinkCard builds cart permalinks: /cart/{variant}:{qty},…?discount=…
// for social posts, influencers and WhatsApp chats.
function CartLinkCard() {
  const { t } = useI18n();
  const { id, summary } = useStore();
  const toast = useToast();
  const [products, setProducts] = useState<Ref[]>([]);
  const [code, setCode] = useState("");
  const [source, setSource] = useState("");
  const [toCart, setToCart] = useState(false);
  const variants = useQuery({ queryKey: ["store", id, "cart-link", products.map((p) => p.id).join(",")], enabled: !!id && products.length > 0,
    queryFn: () => Promise.all(products.map((p) => api<{ variants: { id: string; title: string }[] }>(storePath(id!, `/products/${p.id}`))
      .then((r) => ({ product: p, variant: r.variants[0] })))) });
  const [qty, setQty] = useState<Record<string, number>>({});
  const base = (summary.data?.storefront_url ?? "").replace(/\/$/, "");
  const items = (variants.data ?? []).filter((x) => x.variant).map((x) => `${x.variant.id}:${qty[x.variant.id] ?? 1}`);
  const q = new URLSearchParams();
  if (code.trim()) q.set("discount", code.trim());
  if (source.trim()) { q.set("utm_source", source.trim()); q.set("utm_medium", "social"); }
  if (toCart) q.set("to", "cart");
  const link = items.length ? `${base}/cart/${items.join(",")}${q.toString() ? `?${q}` : ""}` : "";
  return (
    <Card title={t("ch.cart_links")}>
      <p className="-mt-2 mb-3 text-sm text-ink-muted">{t("ch.cart_links_hint")}</p>
      <div className="space-y-3">
        <ResourcePicker kind="product" value={products} onChange={setProducts} />
        {(variants.data ?? []).filter((x) => x.variant).map((x) => (
          <div key={x.variant.id} className="flex items-center gap-3 text-sm">
            <span className="min-w-0 flex-1 truncate">{x.product.title}</span>
            <Input type="number" min={1} className="w-20" value={qty[x.variant.id] ?? 1} onChange={(e) => setQty({ ...qty, [x.variant.id]: Math.max(1, Number(e.target.value)) })} />
          </div>
        ))}
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label={t("ch.link_discount")} optional><Input dir="ltr" value={code} onChange={(e) => setCode(e.target.value)} /></Field>
          <Field label={t("ch.link_source")} hint={t("ch.link_source_hint")} optional><Input dir="ltr" value={source} placeholder="instagram" onChange={(e) => setSource(e.target.value)} /></Field>
        </div>
        <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={toCart} onChange={(e) => setToCart(e.target.checked)} />{t("ch.link_to_cart")}</label>
        {link && (
          <div className="flex gap-2">
            <Input readOnly dir="ltr" value={link} onFocus={(e) => e.target.select()} />
            <Button onClick={() => { void navigator.clipboard.writeText(link); toast(t("ch.copied")); }}>{t("ch.copy")}</Button>
          </div>
        )}
      </div>
    </Card>
  );
}
