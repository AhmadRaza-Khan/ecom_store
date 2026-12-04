import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Banknote, CalendarClock, Copy, CreditCard, ExternalLink, Landmark, Plus, ShieldCheck, Wallet, X } from "lucide-react";
import { api, ApiError, requireStepUp, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Badge, Banner, Button, Card, ErrorState, Field, fieldError, Input, Modal, Page, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { TagsInput } from "../../components/TagsInput";
import { CountrySelect, useCountryOptions } from "../../components/CountrySelect";
import { BackToSettings } from "./Settings";
import en, { type Key } from "../../locales/en";

type COD = { fee_type: "none" | "fixed" | "percent"; fee: string; min_total: string; max_total: string; instructions: string; blocked_tags?: string[] | null;
  countries?: string[] | null; max_open_per_phone?: number };
type Manual = { name?: string; instructions: string };
type GatewayField = { key: string; secret: boolean; required: boolean; options?: string[] };
type Gateway = {
  provider: string; name: string; kind: "cards" | "pay_later"; countries: string[]; currencies: string[]; methods: string[];
  fields: GatewayField[]; webhook: boolean; return_url: boolean; signup_url: string; docs_url: string;
};
type Provider = {
  provider: string; enabled: boolean; installed: boolean; test_mode: boolean; configured: boolean; available: boolean; credentials: Record<string, string>;
  gateway?: Gateway; cod?: COD; manual?: Manual; return_url?: string; webhook_url?: string; currencies: string[]; version: number;
  // Providers with two kinds of merchant account (SkipCash): one-time or recurring payments (saved cards).
  account_type?: "one_time" | "recurring";
};

const METHOD_LABELS: Record<string, string> = {
  visa: "Visa", mastercard: "Mastercard", amex: "Amex", apple_pay: "Apple Pay", google_pay: "Google Pay", mada: "mada", knet: "KNET", benefit: "Benefit", tabby: "Tabby", tamara: "Tamara", paylater: "PayLater",
};

const FIELD_HINTS = new Set(["key_secret", "webhook_key", "secret_key", "api_key", "country", "webhook_secret", "merchant_id", "website",
  "merchant_code", "api_token", "notification_token", "client_secret", "outlet_id"]);

// Settings > Payment methods: payment providers that take cards, pay-later
// providers, and manual methods like cash on delivery and bank transfer.
export function PaymentsSettings() {
  const { t } = useI18n();
  const { id, handle, can, summary } = useStore();
  const edit = can("settings.payments");
  const [modal, setModal] = useState<string | null>(null);
  const [opening, setOpening] = useState<string | null>(null);
  // Saving needs a recent second-factor sign-in, so it's asked for before the
  // form opens (never on Save, which would lose what was typed). Verifying
  // leaves the page and comes back with ?manage=… to reopen the form.
  const manage = async (kind: string) => {
    setOpening(kind);
    try {
      if (await requireStepUp(`${location.pathname}?manage=${kind}`)) setModal(kind);
    } finally {
      setOpening(null);
    }
  };
  useEffect(() => {
    const kind = new URLSearchParams(location.search).get("manage");
    if (!kind || !/^[a-z_]+$/.test(kind)) return;
    history.replaceState(history.state, "", location.pathname);
    void manage(kind);
  }, []);
  const q = useQuery({ queryKey: ["store", id, "payments"], enabled: !!id,
    queryFn: () => api<{ data: Provider[] }>(storePath(id!, "/payments/providers")).then((r) => r.data) });
  if (q.isError) return <Page title={t("pay.title")} back={<BackToSettings />}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  const list = q.data ?? [];
  const cur = summary.data?.currency ?? "QAR";
  const none = q.data && !q.data.some((p) => p.enabled);
  const status = (p: Provider) => p.enabled
    ? <Badge tone={p.test_mode && p.gateway ? "warning" : "success"}>{p.test_mode && p.gateway ? t("pay.test_mode") : t("pay.active")}</Badge>
    : <Badge>{t("pay.inactive")}</Badge>;
  const open = modal ? list.find((p) => p.provider === modal) : undefined;

  const row = (p: Provider, icon: React.ReactNode, name: string, hint: string, extra?: React.ReactNode) => (
    <li key={p.provider} className="flex flex-wrap items-start gap-4 py-4 first:pt-0 last:pb-0">
      <span className={`flex size-10 shrink-0 items-center justify-center rounded-lg ${p.gateway ? "bg-ink text-white" : "bg-subtle text-ink-muted"}`}>{icon}</span>
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-2"><span className="font-medium text-ink">{name}</span>{status(p)}</div>
        <p className="text-sm text-ink-muted">{hint}</p>
        {extra}
      </div>
      {edit && (p.available || p.enabled
        ? <Button loading={opening === p.provider} onClick={() => manage(p.provider)}>{p.configured && (p.enabled || p.gateway) ? t("pay.manage") : t("pay.activate")}</Button>
        : <span className="self-center text-xs text-ink-muted">{t("pay.unavailable", { cur })}</span>)}
    </li>
  );
  const gatewayRow = (p: Provider) => {
    const g = p.gateway!;
    return row(p, g.kind === "pay_later" ? <CalendarClock className="size-5" /> : <CreditCard className="size-5" />, g.name, t(`pay.gw.${g.provider}.hint` as Key),
      <p className="mt-1 text-xs text-ink-muted" dir="auto">{[...g.methods.map((m) => METHOD_LABELS[m] ?? m), g.currencies.join(" · ")].join(" · ")}</p>);
  };
  // Card and pay-later providers are apps: only those installed show here
  // (one switched on but not installed shows too, so it can be turned off).
  const listed = (p: Provider) => p.installed || p.enabled;
  const cards = list.filter((p) => p.gateway?.kind === "cards" && listed(p));
  const later = list.filter((p) => p.gateway?.kind === "pay_later" && listed(p));
  const addProvider = <Link to="/store/$handle/apps/store" params={{ handle }} search={{ category: "payments" } as never}>
    <Button size="sm"><Plus className="size-4" />{t("pay.add_provider")}</Button></Link>;
  const byName = (n: string) => list.find((p) => p.provider === n);
  const cod = byName("cod"), bank = byName("bank_transfer"), custom = byName("manual");

  return (
    <Page title={t("pay.title")} back={<BackToSettings />} narrow>
      {none && <Banner tone="warning">{t("pay.none_active")}</Banner>}
      {summary.data?.is_development && <Banner tone="info">{t("pay.dev_store")}</Banner>}

      <Card title={t("pay.providers")} description={t("pay.providers_hint")} actions={edit && addProvider}>
        {!q.data ? <Skeleton lines={4} /> : cards.length === 0 ? <p className="text-sm text-ink-muted">{t("pay.none_installed")}</p>
          : <ul className="divide-y divide-line">{cards.map(gatewayRow)}</ul>}
        <p className="mt-4 flex items-center gap-2 text-xs text-ink-muted"><ShieldCheck className="size-3.5 shrink-0" />{t("pay.pci")}</p>
      </Card>

      {later.length > 0 && (
        <Card title={t("pay.pay_later")} description={t("pay.pay_later_hint")}>
          <ul className="divide-y divide-line">{later.map(gatewayRow)}</ul>
        </Card>
      )}

      <Card title={t("pay.manual")} description={t("pay.manual_hint")}>
        {!q.data ? <Skeleton lines={3} /> : (
          <ul className="divide-y divide-line">
            {cod && row(cod, <Banknote className="size-5" />, t("pay.cod"), t("pay.cod_hint"),
              cod.enabled && cod.cod && cod.cod.fee_type !== "none" && (
                <p className="mt-1 text-xs text-ink-muted">{cod.cod.fee_type === "percent" ? t("pay.fee_percent", { n: cod.cod.fee }) : t("pay.fee_fixed", { n: cod.cod.fee })}</p>
              ))}
            {bank && row(bank, <Landmark className="size-5" />, t("pay.bank"), t("pay.bank_hint"))}
            {custom && row(custom, <Wallet className="size-5" />, custom.manual?.name || t("pay.custom"), t("pay.custom_hint"))}
          </ul>
        )}
      </Card>

      {open?.gateway && <GatewayModal p={open} onClose={() => setModal(null)} />}
      {open?.provider === "cod" && <CODModal p={open} onClose={() => setModal(null)} />}
      {(open?.provider === "bank_transfer" || open?.provider === "manual") && <ManualModal p={open} onClose={() => setModal(null)} />}
    </Page>
  );
}

function CopyField({ label, value }: { label: string; value: string }) {
  const { t } = useI18n();
  const toast = useToast();
  return (
    <Field label={label}>
      <div className="flex gap-2">
        <Input readOnly dir="ltr" value={value} onFocus={(e) => e.target.select()} />
        <Button onClick={() => { void navigator.clipboard.writeText(value); toast(t("pay.copied")); }} aria-label={t("pay.copy")}><Copy className="size-4" /></Button>
      </div>
    </Field>
  );
}

function GatewayModal({ p, onClose }: { p: Provider; onClose: () => void }) {
  const { t, locale } = useI18n();
  const { id, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const g = p.gateway!;
  const [f, setF] = useState({ enabled: p.enabled || !p.configured, test_mode: p.test_mode, credentials: {} as Record<string, string>,
    account_type: p.account_type });
  const refresh = () => qc.invalidateQueries({ queryKey: ["store", id, "payments"] });
  const save = useMutation({
    mutationFn: () => api<Provider>(storePath(id!, `/payments/providers/${g.provider}`), { method: "PUT", body: { ...f, version: p.version } }),
    onSuccess: () => { toast(t("common.saved")); refresh(); onClose(); },
  });
  const test = useMutation({
    mutationFn: () => api(storePath(id!, `/payments/providers/${g.provider}/test`), { method: "POST" }),
    onSuccess: () => toast(t("pay.connection_ok", { name: g.name })),
  });
  const err = save.error;
  const cur = summary.data?.currency ?? "";
  const regions = new Intl.DisplayNames([locale], { type: "region" });
  // A provider can word a shared field's hint its own way (pay.field.<provider>.<field>_hint).
  const hint = (k: string) => {
    const own = `pay.field.${g.provider}.${k}_hint`;
    if (own in en) return t(own as Key);
    return FIELD_HINTS.has(k) ? t(`pay.field.${k}_hint` as Key) : undefined;
  };
  const steps = t(`pay.gw.${g.provider}.steps` as Key).split("\n");
  return (
    <Modal open variant="sheet" title={p.configured ? t("pay.manage_title", { name: g.name }) : t("pay.activate_title", { name: g.name })} onClose={onClose}
      footer={<>
        {p.configured && <Button className="me-auto" loading={test.isPending} onClick={() => test.mutate()}>{t("pay.test_connection")}</Button>}
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>
      </>}>
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      {test.error && <Banner tone="critical">{test.error.message}</Banner>}
      {!p.available && <Banner tone="warning">{t("pay.only_currencies", { name: g.name, list: g.currencies.join(", "), cur })}</Banner>}

      <section className="rounded-lg border border-line bg-subtle/50 p-4">
        <h3 className="text-sm font-semibold text-ink">{t("pay.how_to", { name: g.name })}</h3>
        <ol className="mt-2 list-decimal space-y-1.5 ps-5 text-sm text-ink-muted marker:text-ink-muted">
          {steps.map((s, i) => <li key={i}>{s}</li>)}
        </ol>
        <div className="mt-3 flex flex-wrap gap-4 text-sm">
          <a className="inline-flex items-center gap-1 font-medium text-brand hover:underline" href={g.signup_url} target="_blank" rel="noreferrer">{t("pay.signup")}<ExternalLink className="size-3.5" /></a>
          <a className="inline-flex items-center gap-1 font-medium text-brand hover:underline" href={g.docs_url} target="_blank" rel="noreferrer">{t("pay.docs")}<ExternalLink className="size-3.5" /></a>
        </div>
        {g.provider === "skipcash" && (
          <p className="mt-3 text-sm text-ink-muted">{t("pay.gw.skipcash.manager")}{" "}
            <a className="font-medium text-brand hover:underline" href="tel:+97455999163" dir="ltr">+974 5599 9163</a></p>
        )}
      </section>

      <div className="grid gap-3 sm:grid-cols-2">
        {g.fields.map((fd) => (
          <Field key={fd.key} label={t(`pay.field.${fd.key}` as Key)} optional={!fd.required} hint={hint(fd.key)} error={fieldError(err, fd.key)}>
            {fd.options ? (
              <Select value={f.credentials[fd.key] ?? p.credentials[fd.key] ?? ""} onChange={(e) => setF({ ...f, credentials: { ...f.credentials, [fd.key]: e.target.value } })}>
                <option value="" disabled>{t("pay.choose_country")}</option>
                {fd.options.map((o) => <option key={o} value={o}>{regions.of(o) ?? o}</option>)}
              </Select>
            ) : (
              // Not a login form: keep password managers from filling or saving these.
              <Input dir="ltr" type={fd.secret ? "password" : "text"} name={`${g.provider}_${fd.key}`} autoComplete={fd.secret ? "new-password" : "off"}
                data-1p-ignore data-lpignore="true" value={f.credentials[fd.key] ?? ""} placeholder={p.credentials[fd.key] || ""}
                onChange={(e) => setF({ ...f, credentials: { ...f.credentials, [fd.key]: e.target.value } })} />
            )}
          </Field>
        ))}
      </div>
      {p.configured && <p className="text-xs text-ink-muted">{t("pay.blank_keeps")}</p>}

      {p.account_type && (
        <section className="space-y-2 rounded-lg border border-line bg-white p-3">
          <Field label={t("pay.account_type")} error={fieldError(err, "account_type")}>
            <Select value={f.account_type} onChange={(e) => setF({ ...f, account_type: e.target.value as Provider["account_type"] })}>
              <option value="one_time">{t("pay.account_type.one_time")}</option>
              <option value="recurring">{t("pay.account_type.recurring")}</option>
            </Select>
          </Field>
          <p className="text-xs text-ink-muted">{f.account_type === "recurring" ? t("pay.account_type.recurring_hint", { name: g.name }) : t("pay.account_type.one_time_hint", { name: g.name })}</p>
          <p className="text-xs text-ink-muted">{t("pay.account_type.check", { name: g.name })}</p>
        </section>
      )}

      {(p.return_url || p.webhook_url) && (
        <div className="space-y-3 rounded-lg border border-line bg-white p-3">
          <div className="text-sm font-medium">{t("pay.portal_setup", { name: g.name })}</div>
          <p className="text-xs text-ink-muted">{t("pay.portal_setup_hint")}</p>
          {p.return_url && <CopyField label={t("pay.return_url")} value={p.return_url} />}
          {p.webhook_url && <CopyField label={t("pay.webhook_url")} value={p.webhook_url} />}
        </div>
      )}
      <label className="flex items-start gap-3 text-sm">
        <input type="checkbox" className="mt-0.5" checked={f.test_mode} disabled={summary.data?.is_development} onChange={(e) => setF({ ...f, test_mode: e.target.checked })} />
        <span><span className="font-medium">{t("pay.test_mode_label")}</span><span className="block text-ink-muted">{t("pay.test_mode_hint")}</span></span>
      </label>
      <label className="flex items-start gap-3 text-sm">
        <input type="checkbox" className="mt-0.5" checked={f.enabled} onChange={(e) => setF({ ...f, enabled: e.target.checked })} />
        <span><span className="font-medium">{t("pay.enable", { name: g.name })}</span>
          <span className="block text-ink-muted">{g.kind === "pay_later" ? t("pay.enable_later_hint", { name: g.name }) : t("pay.enable_cards_hint", { name: g.name })}</span></span>
      </label>
    </Modal>
  );
}

function CODModal({ p, onClose }: { p: Provider; onClose: () => void }) {
  const { t } = useI18n();
  const { id, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const cur = summary.data?.currency ?? "QAR";
  const c = p.cod ?? { fee_type: "none", fee: "", min_total: "", max_total: "", instructions: "" };
  const [f, setF] = useState({ ...c, blocked_tags: c.blocked_tags ?? [], countries: c.countries ?? [], max_open_per_phone: c.max_open_per_phone ?? 0 });
  const countryOptions = useCountryOptions();
  const nameOf = (code: string) => countryOptions.find((x) => x.code === code)?.name ?? code;
  const save = useMutation({
    mutationFn: (enabled: boolean) => api<Provider>(storePath(id!, "/payments/providers/cod"), { method: "PUT", body: { ...f, enabled, version: p.version } }),
    onSuccess: () => { toast(t("common.saved")); qc.invalidateQueries({ queryKey: ["store", id, "payments"] }); onClose(); },
  });
  const err = save.error;
  return (
    <Modal open variant="sheet" title={t("pay.cod")} onClose={onClose}
      footer={<>
        {p.enabled && <Button variant="critical" className="me-auto" loading={save.isPending} onClick={() => save.mutate(false)}>{t("pay.deactivate")}</Button>}
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={save.isPending} onClick={() => save.mutate(true)}>{p.enabled ? t("common.save") : t("pay.activate")}</Button>
      </>}>
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      <p className="text-sm text-ink-muted">{t("pay.cod_intro")}</p>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("pay.fee")}>
          <Select value={f.fee_type} onChange={(e) => setF({ ...f, fee_type: e.target.value as COD["fee_type"] })}>
            <option value="none">{t("pay.fee_none")}</option>
            <option value="fixed">{t("pay.fee_type_fixed", { cur })}</option>
            <option value="percent">{t("pay.fee_type_percent")}</option>
          </Select>
        </Field>
        {f.fee_type !== "none" && (
          <Field label={f.fee_type === "percent" ? t("pay.fee_percent_label") : t("pay.fee_amount", { cur })} error={fieldError(err, "fee")}>
            <Input inputMode="decimal" dir="ltr" value={f.fee} onChange={(e) => setF({ ...f, fee: e.target.value })} />
          </Field>
        )}
        <Field label={t("pay.min_total", { cur })} optional error={fieldError(err, "min_total")}>
          <Input inputMode="decimal" dir="ltr" value={f.min_total} onChange={(e) => setF({ ...f, min_total: e.target.value })} />
        </Field>
        <Field label={t("pay.max_total", { cur })} optional hint={t("pay.max_total_hint")} error={fieldError(err, "max_total")}>
          <Input inputMode="decimal" dir="ltr" value={f.max_total} onChange={(e) => setF({ ...f, max_total: e.target.value })} />
        </Field>
      </div>
      <Field label={t("pay.instructions")} optional hint={t("pay.instructions_hint")} error={fieldError(err, "instructions")}>
        <Textarea rows={2} maxLength={500} value={f.instructions} onChange={(e) => setF({ ...f, instructions: e.target.value })} />
      </Field>
      <Field label={t("pay.cod_blocked_tags")} optional hint={t("pay.cod_blocked_tags_hint")} error={fieldError(err, "blocked_tags")}>
        <TagsInput value={f.blocked_tags} onChange={(v) => setF({ ...f, blocked_tags: v })} />
      </Field>
      <Field label={t("pay.cod_max_open")} optional hint={t("pay.cod_max_open_hint")} error={fieldError(err, "max_open_per_phone")}>
        <Input type="number" min={0} max={100} inputMode="numeric" dir="ltr" className="max-w-32" value={String(f.max_open_per_phone)}
          onChange={(e) => setF({ ...f, max_open_per_phone: Math.max(0, Math.min(100, Number(e.target.value) || 0)) })} />
      </Field>
      <Field label={t("pay.cod_countries")} optional hint={t("pay.cod_countries_hint")} error={fieldError(err, "countries")}>
        <div className="space-y-2">
          <CountrySelect value={null} placeholder={t("pay.cod_add_country")}
            onChange={(code) => code && !f.countries.includes(code) && setF({ ...f, countries: [...f.countries, code] })} />
          {f.countries.length > 0 && (
            <div className="flex flex-wrap gap-1.5">
              {f.countries.map((code) => (
                <span key={code} className="inline-flex h-7 items-center gap-1 rounded-full bg-muted ps-3 pe-1 text-sm text-ink">
                  {nameOf(code)}
                  <button type="button" aria-label={t("common.remove")} className="rounded-full p-1 hover:bg-line"
                    onClick={() => setF({ ...f, countries: f.countries.filter((x) => x !== code) })}><X className="size-3" /></button>
                </span>
              ))}
            </div>
          )}
        </div>
      </Field>
    </Modal>
  );
}

// Bank transfer (account details) and the custom manual method (a name and
// instructions).
function ManualModal({ p, onClose }: { p: Provider; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const bank = p.provider === "bank_transfer";
  const [f, setF] = useState({ name: p.manual?.name ?? "", instructions: p.manual?.instructions ?? "" });
  const save = useMutation({
    mutationFn: (enabled: boolean) => api<Provider>(storePath(id!, `/payments/providers/${p.provider}`), { method: "PUT", body: { ...f, enabled, version: p.version } }),
    onSuccess: () => { toast(t("common.saved")); qc.invalidateQueries({ queryKey: ["store", id, "payments"] }); onClose(); },
  });
  const err = save.error;
  return (
    <Modal open variant="sheet" title={bank ? t("pay.bank") : t("pay.custom")} onClose={onClose}
      footer={<>
        {p.enabled && <Button variant="critical" className="me-auto" loading={save.isPending} onClick={() => save.mutate(false)}>{t("pay.deactivate")}</Button>}
        <Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" loading={save.isPending} onClick={() => save.mutate(true)}>{p.enabled ? t("common.save") : t("pay.activate")}</Button>
      </>}>
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      <p className="text-sm text-ink-muted">{bank ? t("pay.bank_intro") : t("pay.custom_intro")}</p>
      {!bank && (
        <Field label={t("pay.custom_name")} hint={t("pay.custom_name_hint")} error={fieldError(err, "name")}>
          <Input maxLength={60} value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} />
        </Field>
      )}
      <Field label={bank ? t("pay.bank_details") : t("pay.instructions")} hint={bank ? t("pay.bank_details_hint") : undefined} optional={!bank} error={fieldError(err, "instructions")}>
        <Textarea rows={bank ? 5 : 3} maxLength={1000} value={f.instructions} onChange={(e) => setF({ ...f, instructions: e.target.value })} />
      </Field>
    </Modal>
  );
}
