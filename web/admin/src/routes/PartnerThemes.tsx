// Partner dashboard › Themes (specs-v2/47 §3): theme store listings, the
// versions submitted for review, and sales.
import { useRef, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { API_URL, ApiError, api, isAuthPrompt } from "../lib/api";
import { accessToken } from "../lib/auth";
import { useI18n } from "../lib/i18n";
import { major, type Facets, type PartnerListing, type Preset, type Sale, type Version } from "../lib/themestore";
import { Badge, Banner, Button, Card, Field, fieldError, Input, Modal, Select, Skeleton, Textarea, useToast } from "../components/ui";
import type { Key } from "../locales/en";

type DemoStore = { id: string; name: string; is_development: boolean };

const versionTone = { pending: "warning", approved: "success", rejected: "critical", withdrawn: "neutral" } as const;
const listingTone = { draft: "neutral", listed: "success", delisted: "warning" } as const;

async function submitVersion(org: string, listing: string, file: File, changelog: string) {
  const res = await fetch(`${API_URL}/admin/v1/partners/${org}/themes/${listing}/versions?changelog=${encodeURIComponent(changelog)}`, {
    method: "POST", body: file, headers: { "Content-Type": "application/zip", Authorization: `Bearer ${await accessToken()}` },
  });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new ApiError(res.status, body);
  return body as Version;
}

export function PartnerThemes({ org, approved, canManage, stores }: { org: string; approved: boolean; canManage: boolean; stores: DemoStore[] }) {
  const { t, money, date } = useI18n();
  const qc = useQueryClient();
  const toast = useToast();
  const base = `/admin/v1/partners/${org}/themes`;
  const key = ["partner", org, "themes"];
  const q = useQuery({ queryKey: key, enabled: approved, queryFn: () => api<{ data: PartnerListing[]; facets: Facets }>(base) });
  const sales = useQuery({ queryKey: [...key, "sales"], enabled: approved, queryFn: () => api<{ data: Sale[] }>(`${base}/sales`).then((r) => r.data) });
  const [editing, setEditing] = useState<PartnerListing | "new" | null>(null);
  const [submitting, setSubmitting] = useState<PartnerListing | null>(null);
  const refresh = () => qc.invalidateQueries({ queryKey: key });
  const withdraw = useMutation({
    mutationFn: ({ l, v }: { l: PartnerListing; v: Version }) => api(`${base}/${l.id}/versions/${v.id}/withdraw`, { body: {} }),
    onSuccess: () => { toast(t("pthemes.withdrawn")); void refresh(); },
    onError: (e) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  return (
    <Card title={t("pthemes.title")} description={t("pthemes.hint")}
      actions={approved && canManage ? <Button size="sm" onClick={() => setEditing("new")}>{t("pthemes.create")}</Button> : undefined}>
      {!approved ? <p className="text-sm text-ink-muted">{t("pthemes.pending")}</p> : q.isPending ? <Skeleton /> : (q.data?.data ?? []).length === 0 ? (
        <p className="text-sm text-ink-muted">{t("common.none")}</p>
      ) : (
        <ul className="-my-2 divide-y divide-line">
          {q.data!.data.map((l) => (
            <li key={l.id} className="space-y-3 py-4">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="font-medium">{l.name}</span>
                  <Badge tone={listingTone[l.status]}>{t(`pthemes.status.${l.status}` as Key)}</Badge>
                  <span className="text-xs text-ink-muted">{l.price_minor ? money(major(l.price_minor), l.currency) : t("tstore.free")}
                    {" · "}{t("pthemes.stats", { sales: l.sales, installs: l.installs })}
                    {l.earned_minor > 0 && " · " + t("pthemes.earned", { amount: money(major(l.earned_minor), l.currency) })}</span>
                </div>
                {canManage && <div className="flex flex-wrap gap-2">
                  <Button size="sm" onClick={() => setEditing(l)}>{t("pthemes.edit")}</Button>
                  <Button size="sm" disabled={l.pending_count > 0} onClick={() => setSubmitting(l)}>{t("pthemes.submit")}</Button>
                </div>}
              </div>
              {l.status === "delisted" && l.status_note && <Banner tone="warning">{l.status_note}</Banner>}
              {l.versions.length > 0 && (
                <ul className="space-y-2 text-sm">
                  {l.versions.slice(0, 5).map((v) => (
                    <li key={v.id} className="rounded-lg border border-line p-3">
                      <div className="flex flex-wrap items-center justify-between gap-2">
                        <span className="flex items-center gap-2"><span className="font-medium">{v.version}</span>
                          <Badge tone={versionTone[v.status]}>{t(`pthemes.vstatus.${v.status}` as Key)}</Badge>
                          <span className="text-xs text-ink-muted">{date(v.submitted_at)}</span></span>
                        {canManage && v.status === "pending" && <Button size="sm" variant="plain" loading={withdraw.isPending}
                          onClick={() => withdraw.mutate({ l, v })}>{t("pthemes.withdraw")}</Button>}
                      </div>
                      {v.review_notes && <p className="mt-2 whitespace-pre-line text-ink-muted">{v.review_notes}</p>}
                      {v.checks.some((c) => c.status === "warn") && (
                        <ul className="mt-2 space-y-1 text-xs text-ink-muted">
                          {v.checks.filter((c) => c.status === "warn").map((c) => <li key={c.key}>⚠ {t(`pthemes.check.${c.key}` as Key)}: {c.detail}</li>)}
                        </ul>
                      )}
                    </li>
                  ))}
                </ul>
              )}
            </li>
          ))}
        </ul>
      )}
      {approved && (sales.data ?? []).length > 0 && (
        <div className="mt-6 border-t border-line pt-4">
          <p className="mb-2 text-sm font-medium">{t("pthemes.sales")}</p>
          <ul className="space-y-1 text-sm">
            {sales.data!.slice(0, 20).map((s, i) => (
              <li key={i} className="flex flex-wrap justify-between gap-2">
                <span>{s.listing} · <span className="text-ink-muted">{date(s.created_at)}</span></span>
                <span>{money(major(s.amount_minor), s.currency)} <Badge>{t(`pthemes.sale.${s.status}` as Key)}</Badge>
                  {s.status === "accrued" && s.payable_after && <span className="ms-1 text-xs text-ink-muted">{t("pthemes.payable_after", { date: date(s.payable_after) })}</span>}</span>
              </li>
            ))}
          </ul>
        </div>
      )}
      {editing && q.data && <ListingModal org={org} listing={editing === "new" ? null : editing} facets={q.data.facets}
        stores={stores} onClose={() => setEditing(null)} onSaved={() => { setEditing(null); void refresh(); }} />}
      {submitting && <SubmitModal org={org} listing={submitting} onClose={() => setSubmitting(null)} onDone={() => { setSubmitting(null); void refresh(); }} />}
    </Card>
  );
}

function ListingModal({ org, listing, facets, stores, onClose, onSaved }: {
  org: string; listing: PartnerListing | null; facets: Facets; stores: DemoStore[]; onClose: () => void; onSaved: () => void;
}) {
  const { t } = useI18n();
  const toast = useToast();
  const [f, setF] = useState({
    handle: listing?.handle ?? "", name: listing?.name ?? "", tagline: listing?.tagline ?? "", description: listing?.description ?? "",
    price: listing ? String(listing.price_minor / 100) : "0", industries: listing?.industries ?? [], catalog_size: listing?.catalog_size ?? "any",
    features: listing?.features ?? [], presets: listing?.presets.length ? listing.presets : [{ name: "Default" } as Preset],
    docs_url: listing?.docs_url ?? "", support_email: listing?.support_email ?? "", support_url: listing?.support_url ?? "",
  });
  const save = useMutation({
    mutationFn: () => {
      const body = { ...f, price_minor: Math.round(Number(f.price || "0") * 100), version: listing?.version ?? 0,
        presets: f.presets.map((p) => ({ name: p.name, demo_store_id: p.demo_store_id })) };
      return listing ? api(`/admin/v1/partners/${org}/themes/${listing.id}`, { method: "PUT", body }) : api(`/admin/v1/partners/${org}/themes`, { body });
    },
    onSuccess: () => { toast(t("pthemes.saved")); onSaved(); },
    onError: (e) => { if (!isAuthPrompt(e)) toast(e.message, true); },
  });
  const err = (field: string) => fieldError(save.error, field);
  const toggle = (k: "industries" | "features", v: string) => setF((o) => ({ ...o, [k]: o[k].includes(v) ? o[k].filter((x) => x !== v) : [...o[k], v] }));
  const setPreset = (i: number, p: Partial<Preset>) => setF((o) => ({ ...o, presets: o.presets.map((x, j) => (j === i ? { ...x, ...p } : x)) }));
  return (
    <Modal open title={listing ? t("pthemes.edit_title", { name: listing.name }) : t("pthemes.create")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button></>}>
      <div className="space-y-4">
        {!listing && <Field label={t("pthemes.handle")} hint={t("pthemes.handle_hint")} error={err("handle")}>
          <Input dir="ltr" value={f.handle} onChange={(e) => setF({ ...f, handle: e.target.value.toLowerCase() })} /></Field>}
        <Field label={t("pthemes.name")} error={err("name")}><Input maxLength={60} value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} /></Field>
        <Field label={t("pthemes.tagline")} error={err("tagline")}><Input maxLength={140} value={f.tagline} onChange={(e) => setF({ ...f, tagline: e.target.value })} /></Field>
        <Field label={t("pthemes.description")} optional error={err("description")}>
          <Textarea rows={4} maxLength={5000} value={f.description} onChange={(e) => setF({ ...f, description: e.target.value })} /></Field>
        <Field label={t("pthemes.price")} hint={t("pthemes.price_hint")} error={err("price_minor")}>
          <Input type="number" min={0} step="0.01" dir="ltr" value={f.price} onChange={(e) => setF({ ...f, price: e.target.value })} /></Field>
        <Field label={t("tstore.catalog")} error={err("catalog_size")}>
          <Select value={f.catalog_size} onChange={(e) => setF({ ...f, catalog_size: e.target.value as typeof f.catalog_size })}>
            {["any", ...facets.catalog_sizes].map((v) => <option key={v} value={v}>{t(`tstore.size.${v}` as Key)}</option>)}
          </Select></Field>
        <fieldset><legend className="mb-1 text-sm font-medium">{t("tstore.industry")}</legend>
          <div className="flex flex-wrap gap-2">{facets.industries.map((v) => (
            <label key={v} className="flex items-center gap-1 text-sm"><input type="checkbox" checked={f.industries.includes(v)} onChange={() => toggle("industries", v)} />{t(`tstore.ind.${v}` as Key)}</label>))}</div>
          {err("industries") && <p className="mt-1 text-sm text-danger">{err("industries")}</p>}
        </fieldset>
        <fieldset><legend className="mb-1 text-sm font-medium">{t("tstore.feature")}</legend>
          <div className="flex flex-wrap gap-2">{facets.features.map((v) => (
            <label key={v} className="flex items-center gap-1 text-sm"><input type="checkbox" checked={f.features.includes(v)} onChange={() => toggle("features", v)} />{t(`tstore.feat.${v}` as Key)}</label>))}</div>
        </fieldset>
        <fieldset className="space-y-2"><legend className="mb-1 text-sm font-medium">{t("tstore.presets")}</legend>
          <p className="text-xs text-ink-muted">{t("pthemes.presets_hint")}</p>
          {f.presets.map((p, i) => (
            <div key={i} className="flex flex-wrap gap-2">
              <Input className="flex-1" aria-label={t("pthemes.preset_name")} placeholder={t("pthemes.preset_name")} value={p.name} onChange={(e) => setPreset(i, { name: e.target.value })} />
              <Select aria-label={t("pthemes.demo_store")} value={p.demo_store_id ?? ""} onChange={(e) => setPreset(i, { demo_store_id: e.target.value || undefined })}>
                <option value="">{t("pthemes.demo_store")}</option>
                {stores.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
              </Select>
              {f.presets.length > 1 && <Button variant="plain" onClick={() => setF({ ...f, presets: f.presets.filter((_, j) => j !== i) })}>{t("common.remove")}</Button>}
            </div>
          ))}
          {f.presets.length < 8 && <Button size="sm" variant="plain" onClick={() => setF({ ...f, presets: [...f.presets, { name: "" }] })}>{t("pthemes.add_preset")}</Button>}
          {err("presets") && <p className="text-sm text-danger">{err("presets")}</p>}
        </fieldset>
        <Field label={t("tstore.docs")} error={err("docs_url")}><Input dir="ltr" type="url" placeholder="https://" value={f.docs_url} onChange={(e) => setF({ ...f, docs_url: e.target.value })} /></Field>
        <Field label={t("pthemes.support_email")} error={err("support_email")}><Input dir="ltr" type="email" value={f.support_email} onChange={(e) => setF({ ...f, support_email: e.target.value })} /></Field>
        <Field label={t("tstore.support_page")} optional error={err("support_url")}><Input dir="ltr" type="url" placeholder="https://" value={f.support_url} onChange={(e) => setF({ ...f, support_url: e.target.value })} /></Field>
      </div>
    </Modal>
  );
}

function SubmitModal({ org, listing, onClose, onDone }: { org: string; listing: PartnerListing; onClose: () => void; onDone: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const fileRef = useRef<HTMLInputElement>(null);
  const [file, setFile] = useState<File | null>(null);
  const [changelog, setChangelog] = useState("");
  const submit = useMutation({
    mutationFn: () => submitVersion(org, listing.id, file!, changelog),
    onSuccess: (v) => { toast(t("pthemes.submitted", { version: v.version })); onDone(); },
    onError: (e) => { if (!isAuthPrompt(e) && !(e instanceof ApiError && e.errors.length)) toast(e.message, true); },
  });
  const failed = submit.error instanceof ApiError ? submit.error.errors : [];
  return (
    <Modal open title={t("pthemes.submit_title", { name: listing.name })} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>
        <Button variant="primary" disabled={!file || !changelog.trim()} loading={submit.isPending} onClick={() => submit.mutate()}>{t("pthemes.submit")}</Button></>}>
      <div className="space-y-4">
        <p className="text-sm text-ink-muted">{t("pthemes.submit_hint")}</p>
        {failed.length > 0 && (
          <Banner tone="critical">
            <p className="font-medium">{submit.error!.message}</p>
            <ul className="mt-1 list-disc ps-5 text-xs">{failed.map((x) => (
              <li key={x.field}>{t(`pthemes.check.${x.field.replace("checks.", "")}` as Key)}: {x.message}</li>))}</ul>
          </Banner>
        )}
        <Field label={t("pthemes.zip")}>
          <div className="flex items-center gap-2">
            <input ref={fileRef} type="file" accept=".zip,application/zip" className="hidden" onChange={(e) => setFile(e.target.files?.[0] ?? null)} />
            <Button onClick={() => fileRef.current?.click()}>{t("pthemes.choose_zip")}</Button>
            <span className="truncate text-sm text-ink-muted">{file?.name}</span>
          </div>
        </Field>
        <Field label={t("pthemes.changelog")}><Textarea rows={4} maxLength={1500} value={changelog} onChange={(e) => setChangelog(e.target.value)} /></Field>
      </div>
    </Modal>
  );
}
