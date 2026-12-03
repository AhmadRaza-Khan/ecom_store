// Partner dashboard › Connected apps › App Store listing (specs-v2/43 §6):
// the listing (text, icon, screenshots, plans, links), the checks a
// submission gets, submitting for review, the review history, merchants'
// reviews with replies; and the app earnings card.
import { useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Trash2 } from "lucide-react";
import { ApiError, api, isAuthPrompt } from "../lib/api";
import { useI18n } from "../lib/i18n";
import type { AppVersion, PartnerApp } from "../lib/apps";
import {
  LISTING_CATEGORIES, major, uploadListingImage, type AppEarning, type AppReview, type PartnerListing, type Plan,
} from "../lib/applistings";
import { Badge, Banner, Button, Card, confirmDialog, Field, fieldError, Input, Modal, Select, Skeleton, Textarea, useToast } from "../components/ui";
import { Stars } from "../components/Stars";
import type { Key } from "../locales/en";

const checkTone = { pass: "success", warn: "warning", fail: "critical" } as const;
const statusTone = { draft: "neutral", in_review: "warning", listed: "success", rejected: "critical", delisted: "neutral" } as const;
const subTone = { pending: "warning", approved: "success", rejected: "critical", withdrawn: "neutral" } as const;
const LANGS = ["ar", "en", "fr", "ur", "hi"];

type Form = {
  tagline: string; description: string; categories: string[]; languages: string[]; video_url: string; support_email: string; support_url: string;
  privacy_url: string; docs_url: string; plans: (Plan & { featuresText: string; price: string })[];
};

function toForm(l: PartnerListing): Form {
  return {
    tagline: l.tagline, description: l.description, categories: l.categories, languages: l.languages, video_url: l.video_url, support_email: l.support_email,
    support_url: l.support_url, privacy_url: l.privacy_url, docs_url: l.docs_url,
    plans: l.plans.map((p) => ({ ...p, featuresText: p.features.join("\n"), price: p.price_minor ? String(major(p.price_minor)) : "" })),
  };
}

export function AppListingModal({ org, app, onClose }: { org: string; app: PartnerApp; onClose: () => void }) {
  const { t, date } = useI18n();
  const qc = useQueryClient();
  const toast = useToast();
  const base = `/admin/v1/partners/${org}/apps/${app.id}`;
  const key = ["partner", org, "apps", app.id, "listing"];
  const q = useQuery({ queryKey: key, queryFn: () => api<PartnerListing>(`${base}/listing`) });
  const [tab, setTab] = useState<"listing" | "review" | "reviews">("listing");
  const refresh = () => qc.invalidateQueries({ queryKey: key });
  return (
    <Modal open variant="sheet" title={t("plist.title", { name: app.name })} onClose={onClose}>
      {q.isError ? <Banner tone="critical">{(q.error as Error).message}</Banner> : !q.data ? <Skeleton lines={8} /> : (
        <div className="space-y-4">
          <div className="flex flex-wrap items-center gap-2">
            <Badge tone={statusTone[q.data.status]}>{t(`plist.status.${q.data.status}` as Key)}</Badge>
            {q.data.built_for_sooquna && <Badge tone="info">{t("alist.built")}</Badge>}
            {q.data.status === "listed" && <span className="text-xs text-ink-muted">{t("plist.share", { percent: q.data.revenue_share_percent })}</span>}
          </div>
          {q.data.status_note && <Banner tone={q.data.status === "rejected" || q.data.status === "delisted" ? "warning" : "info"}>{q.data.status_note}</Banner>}
          <div className="flex gap-1 border-b border-line" role="tablist">
            {(["listing", "review", "reviews"] as const).map((x) => (
              <button key={x} type="button" role="tab" aria-selected={tab === x} onClick={() => setTab(x)}
                className={`-mb-px border-b-2 px-3 py-2 text-sm font-medium ${tab === x ? "border-brand text-ink" : "border-transparent text-ink-muted hover:text-ink"}`}>
                {t(`plist.tab.${x}` as Key)}
              </button>
            ))}
          </div>
          {tab === "listing" && <ListingForm org={org} app={app} l={q.data} onSaved={() => { toast(t("plist.saved")); void refresh(); }} />}
          {tab === "review" && <ReviewTab org={org} app={app} l={q.data} onChanged={refresh} />}
          {tab === "reviews" && <ReviewsTab org={org} app={app} />}
          <p className="text-xs text-ink-muted">{t("plist.updated", { date: date(q.data.updated_at) })}</p>
        </div>
      )}
    </Modal>
  );
}

function ListingForm({ org, app, l, onSaved }: { org: string; app: PartnerApp; l: PartnerListing; onSaved: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [f, setF] = useState<Form>(() => toForm(l));
  const base = `/admin/v1/partners/${org}/apps/${app.id}`;
  const save = useMutation({
    mutationFn: () => api<PartnerListing>(`${base}/listing`, { method: "PUT", body: {
      ...f, version: l.version,
      plans: f.plans.map(({ featuresText, price, ...p }) => ({
        ...p, price_minor: p.kind === "free" ? 0 : Math.round(Number(price || 0) * 100), currency: p.kind === "free" ? "" : (p.currency || "QAR"),
        interval: p.kind === "recurring" ? (p.interval || "month") : "", trial_days: p.kind === "recurring" ? Number(p.trial_days || 0) : 0,
        features: featuresText.split("\n").map((x) => x.trim()).filter(Boolean),
      })),
    } }),
    onSuccess: onSaved,
  });
  const err = save.error;
  const toggle = (list: string[], v: string) => (list.includes(v) ? list.filter((x) => x !== v) : [...list, v]);
  const setPlan = (i: number, p: Partial<Form["plans"][number]>) => setF({ ...f, plans: f.plans.map((x, j) => (j === i ? { ...x, ...p } : x)) });
  return (
    <div className="space-y-4">
      {err && !(err instanceof ApiError && err.errors.length) && !isAuthPrompt(err) && <Banner tone="critical">{err.message}</Banner>}
      {l.status === "listed" && <Banner tone="info">{t("plist.live_edits")}</Banner>}
      <Images org={org} app={app} l={l} onChanged={() => toast(t("plist.saved"))} />
      <Field label={t("plist.tagline")} hint={t("plist.tagline_hint")} error={fieldError(err, "tagline")}>
        <Input value={f.tagline} maxLength={100} onChange={(e) => setF({ ...f, tagline: e.target.value })} />
      </Field>
      <Field label={t("plist.description")} hint={t("plist.description_hint")} error={fieldError(err, "description")}>
        <Textarea rows={8} maxLength={5000} value={f.description} onChange={(e) => setF({ ...f, description: e.target.value })} />
      </Field>
      <fieldset>
        <legend className="mb-1 text-sm font-medium text-ink">{t("plist.categories")}</legend>
        <p className="mb-2 text-xs text-ink-muted">{t("plist.categories_hint")}</p>
        <div className="flex flex-wrap gap-2">
          {LISTING_CATEGORIES.map((c) => (
            <label key={c} className="flex items-center gap-1.5 rounded-full border border-line px-3 py-1 text-[13px]">
              <input type="checkbox" className="size-3.5 accent-brand" checked={f.categories.includes(c)}
                disabled={!f.categories.includes(c) && f.categories.length >= 3} onChange={() => setF({ ...f, categories: toggle(f.categories, c) })} />
              {t(`alist.cat.${c}` as Key)}
            </label>
          ))}
        </div>
        {fieldError(err, "categories") && <p className="mt-1 text-xs text-danger">{fieldError(err, "categories")}</p>}
      </fieldset>
      <fieldset>
        <legend className="mb-1 text-sm font-medium text-ink">{t("plist.languages")}</legend>
        <div className="flex flex-wrap gap-2">
          {LANGS.map((c) => (
            <label key={c} className="flex items-center gap-1.5 rounded-full border border-line px-3 py-1 text-[13px]">
              <input type="checkbox" className="size-3.5 accent-brand" checked={f.languages.includes(c)} onChange={() => setF({ ...f, languages: toggle(f.languages, c) })} />
              {c.toUpperCase()}
            </label>
          ))}
        </div>
        {fieldError(err, "languages") && <p className="mt-1 text-xs text-danger">{fieldError(err, "languages")}</p>}
      </fieldset>
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("plist.support_email")} error={fieldError(err, "support_email")}><Input type="email" dir="ltr" value={f.support_email} onChange={(e) => setF({ ...f, support_email: e.target.value })} /></Field>
        <Field label={t("plist.support_url")} optional error={fieldError(err, "support_url")}><Input type="url" dir="ltr" placeholder="https://" value={f.support_url} onChange={(e) => setF({ ...f, support_url: e.target.value })} /></Field>
        <Field label={t("plist.privacy_url")} error={fieldError(err, "privacy_url")}><Input type="url" dir="ltr" placeholder="https://" value={f.privacy_url} onChange={(e) => setF({ ...f, privacy_url: e.target.value })} /></Field>
        <Field label={t("plist.docs_url")} optional error={fieldError(err, "docs_url")}><Input type="url" dir="ltr" placeholder="https://" value={f.docs_url} onChange={(e) => setF({ ...f, docs_url: e.target.value })} /></Field>
      </div>
      <Field label={t("plist.video_url")} hint={t("plist.video_hint")} optional error={fieldError(err, "video_url")}>
        <Input type="url" dir="ltr" placeholder="https://www.youtube.com/watch?v=…" value={f.video_url} onChange={(e) => setF({ ...f, video_url: e.target.value })} />
      </Field>
      <section className="space-y-2">
        <div className="flex items-center justify-between gap-2">
          <p className="text-sm font-medium text-ink">{t("plist.plans")}</p>
          {f.plans.length < 6 && <Button size="sm" onClick={() => setF({ ...f, plans: [...f.plans, { name: "", kind: "free", price_minor: 0, features: [], featuresText: "", price: "" }] })}>{t("plist.add_plan")}</Button>}
        </div>
        <p className="text-xs text-ink-muted">{t("plist.plans_hint")}</p>
        {fieldError(err, "plans") && <p className="text-xs text-danger">{fieldError(err, "plans")}</p>}
        {f.plans.map((p, i) => (
          <div key={i} className="space-y-3 rounded-lg border border-line p-3">
            <div className="grid gap-3 sm:grid-cols-[1fr_10rem_auto]">
              <Field label={t("plist.plan_name")} error={fieldError(err, `plans.${i}.name`)}><Input value={p.name} maxLength={50} onChange={(e) => setPlan(i, { name: e.target.value })} /></Field>
              <Field label={t("plist.plan_kind")}>
                <Select value={p.kind} onChange={(e) => setPlan(i, { kind: e.target.value as Plan["kind"] })}>
                  {(["free", "recurring", "one_time", "usage"] as const).map((k) => <option key={k} value={k}>{t(`plist.kind.${k}` as Key)}</option>)}
                </Select>
              </Field>
              <div className="flex items-end"><Button variant="plain" aria-label={t("common.delete")} onClick={() => setF({ ...f, plans: f.plans.filter((_, j) => j !== i) })}><Trash2 className="size-4" /></Button></div>
            </div>
            {p.kind !== "free" && (
              <div className="grid gap-3 sm:grid-cols-4">
                <Field label={t("plist.price")} error={fieldError(err, `plans.${i}.price_minor`)}><Input type="number" min={0} step="0.01" dir="ltr" value={p.price} onChange={(e) => setPlan(i, { price: e.target.value })} /></Field>
                <Field label={t("plist.currency")}><Input dir="ltr" maxLength={3} value={p.currency || "QAR"} onChange={(e) => setPlan(i, { currency: e.target.value.toUpperCase() })} /></Field>
                {p.kind === "recurring" && <>
                  <Field label={t("plist.interval")}>
                    <Select value={p.interval || "month"} onChange={(e) => setPlan(i, { interval: e.target.value as "month" | "year" })}>
                      <option value="month">{t("plist.month")}</option><option value="year">{t("plist.year")}</option>
                    </Select>
                  </Field>
                  <Field label={t("plist.trial_days")}><Input type="number" min={0} max={90} value={String(p.trial_days ?? 0)} onChange={(e) => setPlan(i, { trial_days: Number(e.target.value) || 0 })} /></Field>
                </>}
              </div>
            )}
            <Field label={t("plist.plan_features")} hint={t("plist.plan_features_hint")}><Textarea rows={3} value={p.featuresText} onChange={(e) => setPlan(i, { featuresText: e.target.value })} /></Field>
          </div>
        ))}
      </section>
      <div className="flex justify-end"><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></div>
    </div>
  );
}

function Images({ org, app, l, onChanged }: { org: string; app: PartnerApp; l: PartnerListing; onChanged: () => void }) {
  const { t } = useI18n();
  const qc = useQueryClient();
  const toast = useToast();
  const iconRef = useRef<HTMLInputElement>(null);
  const shotRef = useRef<HTMLInputElement>(null);
  const key = ["partner", org, "apps", app.id, "listing"];
  const upload = useMutation({
    mutationFn: ({ kind, file }: { kind: "icon" | "screenshot"; file: File }) => uploadListingImage(org, app.id, kind, file, ""),
    onSuccess: () => { onChanged(); void qc.invalidateQueries({ queryKey: key }); },
    onError: (e: Error) => toast(e.message, true),
  });
  const remove = useMutation({
    mutationFn: (id: string) => api(`/admin/v1/partners/${org}/apps/${app.id}/listing/images/${id}`, { method: "DELETE" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: key }),
    onError: (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const pick = (kind: "icon" | "screenshot") => (e: React.ChangeEvent<HTMLInputElement>) => {
    for (const file of Array.from(e.target.files ?? [])) upload.mutate({ kind, file });
    e.target.value = "";
  };
  return (
    <section className="space-y-3">
      <div className="flex flex-wrap items-center gap-3">
        {l.icon ? <img src={l.icon.url} alt="" className="size-16 rounded-2xl border border-line object-cover" />
          : <span className="flex size-16 items-center justify-center rounded-2xl border border-dashed border-line text-xs text-ink-subtle">{t("plist.icon")}</span>}
        <div>
          <Button size="sm" loading={upload.isPending && upload.variables?.kind === "icon"} onClick={() => iconRef.current?.click()}>{l.icon ? t("plist.replace_icon") : t("plist.upload_icon")}</Button>
          <p className="mt-1 text-xs text-ink-muted">{t("plist.icon_hint")}</p>
        </div>
        <input ref={iconRef} type="file" accept="image/png,image/jpeg,image/webp" className="hidden" onChange={pick("icon")} />
      </div>
      <div>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <p className="text-sm font-medium text-ink">{t("plist.screenshots")}</p>
          {l.screenshots.length < 8 && <Button size="sm" loading={upload.isPending && upload.variables?.kind === "screenshot"} onClick={() => shotRef.current?.click()}>{t("plist.add_screenshots")}</Button>}
          <input ref={shotRef} type="file" multiple accept="image/png,image/jpeg,image/webp" className="hidden" onChange={pick("screenshot")} />
        </div>
        <p className="mb-2 text-xs text-ink-muted">{t("plist.screenshots_hint")}</p>
        {l.screenshots.length > 0 && (
          <ul className="flex gap-2 overflow-x-auto pb-1">
            {l.screenshots.map((s) => (
              <li key={s.id} className="relative shrink-0">
                <img src={s.url} alt={s.alt} className="h-24 w-auto rounded-md border border-line" />
                <button type="button" aria-label={t("common.delete")} onClick={() => remove.mutate(s.id)}
                  className="absolute end-1 top-1 rounded bg-surface/90 p-1 text-ink-muted hover:text-danger"><Trash2 className="size-3.5" /></button>
              </li>
            ))}
          </ul>
        )}
      </div>
    </section>
  );
}

function ReviewTab({ org, app, l, onChanged }: { org: string; app: PartnerApp; l: PartnerListing; onChanged: () => void }) {
  const { t, date } = useI18n();
  const toast = useToast();
  const base = `/admin/v1/partners/${org}/apps/${app.id}`;
  const versions = useQuery({ queryKey: ["partner", org, "apps", app.id, "versions"], queryFn: () => api<{ data: AppVersion[] }>(`${base}/versions`).then((r) => r.data) });
  const drafts = (versions.data ?? []).filter((v) => v.status === "draft");
  const [versionID, setVersionID] = useState("");
  const [message, setMessage] = useState("");
  const pending = l.submissions.find((s) => s.status === "pending");
  const failed = l.checks.some((c) => c.status === "fail");
  const submit = useMutation({
    mutationFn: () => api(`${base}/listing/submit`, { body: { message, version_id: versionID || null } }),
    onSuccess: () => { toast(t("plist.submitted")); setMessage(""); onChanged(); },
    onError: (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const withdraw = useMutation({
    mutationFn: () => api(`${base}/listing/withdraw`, { body: {} }),
    onSuccess: () => { toast(t("plist.withdrawn")); onChanged(); },
    onError: (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  return (
    <div className="space-y-4">
      <p className="text-[13px] text-ink-muted">{t("plist.review_hint")}</p>
      <section>
        <p className="mb-2 text-sm font-medium text-ink">{t("plist.checks")}</p>
        <ul className="space-y-1.5">
          {l.checks.map((c) => (
            <li key={c.key} className="flex items-start gap-2 text-[13px]">
              <Badge tone={checkTone[c.status]}>{t(`papps.v.check.${c.status}` as Key)}</Badge>
              <span className="text-ink">{t(`plist.check.${c.key}` as Key)}{c.detail && <span className="block text-xs text-ink-muted">{c.detail}</span>}</span>
            </li>
          ))}
        </ul>
      </section>
      {pending ? (
        <Banner tone="info" action={<Button size="sm" loading={withdraw.isPending} onClick={() => withdraw.mutate()}>{t("plist.withdraw")}</Button>}>
          {t("plist.pending", { date: date(pending.created_at) })}
        </Banner>
      ) : (
        <section className="space-y-3 rounded-lg border border-line p-4">
          <p className="text-sm font-medium text-ink">{l.status === "listed" ? t("plist.submit_update") : t("plist.submit")}</p>
          {drafts.length > 0 && (
            <Field label={t("plist.with_version")} hint={t("plist.with_version_hint")} optional>
              <Select value={versionID} onChange={(e) => setVersionID(e.target.value)}>
                <option value="">{t("plist.no_version")}</option>
                {drafts.map((v) => <option key={v.id} value={v.id}>v{v.version}</option>)}
              </Select>
            </Field>
          )}
          <Field label={t("plist.message")} hint={t("plist.message_hint")} optional><Textarea rows={3} maxLength={2000} value={message} onChange={(e) => setMessage(e.target.value)} /></Field>
          {failed && <p className="text-xs text-danger">{t("plist.fix_first")}</p>}
          <div className="flex flex-wrap justify-end gap-2">
            {l.status === "listed" && <Button onClick={async () => {
              if (await confirmDialog({ title: t("plist.unlist_title"), body: t("plist.unlist_body"), tone: "critical", confirmLabel: t("plist.unlist") })) withdraw.mutate();
            }}>{t("plist.unlist")}</Button>}
            <Button variant="primary" disabled={failed} loading={submit.isPending} onClick={() => submit.mutate()}>{t("plist.send")}</Button>
          </div>
        </section>
      )}
      {l.submissions.length > 0 && (
        <section>
          <p className="mb-2 text-sm font-medium text-ink">{t("plist.history")}</p>
          <ul className="divide-y divide-line rounded-lg border border-line">
            {l.submissions.map((s) => (
              <li key={s.id} className="space-y-1 px-3 py-2 text-[13px]">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span className="text-ink">{date(s.created_at)}{s.version && ` · v${s.version}`}</span>
                  <Badge tone={subTone[s.status]}>{t(`plist.sub.${s.status}` as Key)}</Badge>
                </div>
                {s.scopes_new.length > 0 && <p className="text-xs text-ink-muted">{t("plist.new_scopes", { scopes: s.scopes_new.join(", ") })}</p>}
                {s.note && <p className="whitespace-pre-line text-ink-muted">{s.note}</p>}
              </li>
            ))}
          </ul>
        </section>
      )}
    </div>
  );
}

function ReviewsTab({ org, app }: { org: string; app: PartnerApp }) {
  const { t, date } = useI18n();
  const key = ["partner", org, "apps", app.id, "reviews"];
  const q = useQuery({ queryKey: key, queryFn: () => api<{ data: AppReview[] }>(`/admin/v1/partners/${org}/apps/${app.id}/reviews`).then((r) => r.data) });
  if (!q.data) return <Skeleton lines={4} />;
  if (q.data.length === 0) return <p className="text-sm text-ink-muted">{t("alist.no_reviews")}</p>;
  return (
    <ul className="space-y-4">
      {q.data.map((r) => (
        <li key={r.id} className="space-y-2 text-sm">
          <div className="flex flex-wrap items-center gap-2"><Stars rating={r.rating} label={t("alist.rating_label", { rating: String(r.rating) })} /><span className="font-medium text-ink" dir="auto">{r.author}</span>
            <span className="text-xs text-ink-muted">{date(r.created_at)}</span>{r.hidden && <Badge tone="warning">{t("plist.hidden")}</Badge>}</div>
          {r.body && <p className="whitespace-pre-line text-ink" dir="auto">{r.body}</p>}
          <ReplyBox org={org} app={app} r={r} />
        </li>
      ))}
    </ul>
  );
}

function ReplyBox({ org, app, r }: { org: string; app: PartnerApp; r: AppReview }) {
  const { t } = useI18n();
  const toast = useToast();
  const qc = useQueryClient();
  const [open, setOpen] = useState(false);
  const [reply, setReply] = useState(r.reply);
  const save = useMutation({
    mutationFn: () => api(`/admin/v1/partners/${org}/apps/${app.id}/reviews/${r.id}/reply`, { method: "PUT", body: { reply } }),
    onSuccess: () => { toast(t("plist.reply_saved")); setOpen(false); void qc.invalidateQueries({ queryKey: ["partner", org, "apps", app.id, "reviews"] }); },
    onError: (e: Error) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  if (!open) return (
    <div className="border-s-2 border-line ps-3">
      {r.reply && <p className="whitespace-pre-line text-ink-muted" dir="auto">{r.reply}</p>}
      <button type="button" className="text-[13px] font-medium text-brand hover:underline" onClick={() => setOpen(true)}>{r.reply ? t("plist.edit_reply") : t("plist.reply")}</button>
    </div>
  );
  return (
    <div className="space-y-2 border-s-2 border-line ps-3">
      <Textarea rows={3} maxLength={2000} value={reply} aria-label={t("plist.reply")} onChange={(e) => setReply(e.target.value)} />
      <div className="flex gap-2">
        <Button size="sm" variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>
        <Button size="sm" onClick={() => setOpen(false)}>{t("common.cancel")}</Button>
      </div>
    </div>
  );
}

// AppEarningsCard: what the org earned from app charges.
export function AppEarningsCard({ org, approved }: { org: string; approved: boolean }) {
  const { t, date, money } = useI18n();
  const q = useQuery({
    queryKey: ["partner", org, "app-earnings"], enabled: approved,
    queryFn: () => api<{ data: AppEarning[]; revenue_minor: number; free_threshold_minor: number }>(`/admin/v1/partners/${org}/app-earnings`),
  });
  if (!approved || !q.data) return null;
  const { data, revenue_minor, free_threshold_minor } = q.data;
  if (data.length === 0 && revenue_minor === 0) return null;
  const left = Math.max(0, free_threshold_minor - revenue_minor);
  return (
    <Card title={t("plist.earnings")} description={left > 0
      ? t("plist.earnings_free_left", { amount: money(major(left), "QAR") })
      : t("plist.earnings_shared")}>
      <ul className="-my-2 divide-y divide-line text-sm">
        {data.slice(0, 50).map((e, i) => (
          <li key={i} className="flex flex-wrap items-center justify-between gap-2 py-2">
            <span className="min-w-0 truncate text-ink" dir="auto">{e.app_name} <span className="text-xs text-ink-muted">· {date(e.created_at)}</span></span>
            <span className="flex items-center gap-2">
              <span className="text-ink">{money(major(e.amount_minor), e.currency)}</span>
              {e.gross_minor !== e.amount_minor && <span className="text-xs text-ink-muted">{t("plist.of_gross", { gross: money(major(e.gross_minor), e.currency) })}</span>}
              <Badge tone={e.paid_out ? "success" : e.payable_after && new Date(e.payable_after) > new Date() ? "neutral" : "info"}>
                {e.paid_out ? t("plist.paid_out") : e.payable_after && new Date(e.payable_after) > new Date() ? t("plist.payable_on", { date: date(e.payable_after) }) : t("plist.payable")}
              </Badge>
            </span>
          </li>
        ))}
      </ul>
    </Card>
  );
}
