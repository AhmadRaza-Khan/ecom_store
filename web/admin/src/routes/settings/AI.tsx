// Settings › AI (specs-v2/54): the brand voice every draft, translation and
// assistant answer follows; how automatic translation works; smart search;
// this month's credits.
import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Plus, Trash2 } from "lucide-react";
import { aiApi, useAIStatus, type BrandProfile } from "../../lib/ai";
import { ApiError } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { TagsInput } from "../../components/TagsInput";
import { Banner, Card, Choice, ErrorState, Field, fieldError, Input, Page, SaveBar, Select, SettingCheck, Skeleton, Textarea, useToast } from "../../components/ui";
import type { Key } from "../../locales/en";

export function AISettings() {
  const { t, num, date } = useI18n();
  const { id, can } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const status = useAIStatus(id);
  const q = useQuery({ queryKey: ["store", id, "ai-brand"], enabled: !!id, queryFn: () => aiApi(id!).brand() });
  const [f, setF] = useState<BrandProfile | null>(null);
  useEffect(() => { if (q.data) setF(q.data); }, [q.data]);
  const save = useMutation({
    mutationFn: () => aiApi(id!).saveBrand(f!),
    onSuccess: (b) => { qc.setQueryData(["store", id, "ai-brand"], b); toast(t("common.saved")); },
  });
  const edit = can("settings.general");
  if (q.isError) return <Page title={t("aiset.title")} narrow><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!f || !q.data) return <Page title={t("aiset.title")} narrow><Card><Skeleton lines={8} /></Card></Page>;
  const dirty = JSON.stringify(f) !== JSON.stringify(q.data);
  const err = save.error;
  const c = status?.credits;
  return (
    <Page title={t("aiset.title")} description={t("aiset.description")} narrow>
      {edit && <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setF(q.data!)} />}
      {status && !status.enabled && <Banner tone="warning">{t(status.reason === "no_permission" ? "aiset.no_permission" : status.reason === "no_key" ? "ai.off_no_key" : "ai.off")}</Banner>}
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}

      {c && (
        <Card title={t("aiset.credits")} description={t("aiset.credits_hint", { date: date(c.renews_at) })}>
          <div className="grid grid-cols-2 gap-4 text-sm">
            <Meter label={t("aiset.this_month")} used={c.used_month} cap={c.monthly_cap} num={num} />
            <Meter label={t("aiset.today")} used={c.used_today} cap={c.daily_cap} num={num} />
          </div>
        </Card>
      )}

      <Card title={t("aiset.voice")} description={t("aiset.voice_hint")}>
        <div className="space-y-4">
          <Field label={t("gen.tone")} error={fieldError(err, "tone")}>
            <Select value={f.tone} disabled={!edit} onChange={(e) => setF({ ...f, tone: e.target.value })}>
              {(status?.tones ?? [f.tone]).map((x) => <option key={x} value={x}>{t(`gen.tone.${x}` as Key)}</option>)}
            </Select>
          </Field>
          <Field label={t("aiset.about")} optional hint={t("aiset.about_hint")} error={fieldError(err, "about")}>
            <Textarea rows={3} maxLength={1000} disabled={!edit} value={f.about} onChange={(e) => setF({ ...f, about: e.target.value })} />
          </Field>
          <Field label={t("aiset.banned")} optional hint={t("aiset.banned_hint")} error={fieldError(err, "banned_words")}>
            <TagsInput value={f.banned_words} onChange={(v) => setF({ ...f, banned_words: v })} />
          </Field>
          <div className="space-y-2">
            <div className="text-sm font-medium">{t("aiset.glossary")}</div>
            <p className="text-[13px] text-ink-muted">{t("aiset.glossary_hint")}</p>
            {fieldError(err, "glossary") && <p className="text-xs text-danger">{fieldError(err, "glossary")}</p>}
            {f.glossary.map((g, i) => (
              <div key={i} className="grid grid-cols-[1fr_1fr_auto] gap-2">
                <Input placeholder={t("aiset.term")} disabled={!edit} value={g.term} onChange={(e) => setF({ ...f, glossary: f.glossary.map((x, k) => (k === i ? { ...x, term: e.target.value } : x)) })} />
                <Input placeholder={t("aiset.term_ar")} dir="rtl" disabled={!edit} value={g.ar ?? ""} onChange={(e) => setF({ ...f, glossary: f.glossary.map((x, k) => (k === i ? { ...x, ar: e.target.value } : x)) })} />
                {edit && <button type="button" aria-label={t("common.delete")} className="rounded p-2 text-danger hover:bg-muted" onClick={() => setF({ ...f, glossary: f.glossary.filter((_, k) => k !== i) })}><Trash2 className="size-4" /></button>}
              </div>
            ))}
            {edit && <button type="button" className="inline-flex items-center gap-1 text-sm font-medium text-brand" onClick={() => setF({ ...f, glossary: [...f.glossary, { term: "", ar: "" }] })}>
              <Plus className="size-4" />{t("aiset.add_term")}</button>}
          </div>
        </div>
      </Card>

      <Card title={t("aiset.arabic")} description={t("aiset.arabic_hint")}>
        <div className="space-y-3">
          <Choice name="arabic" checked={f.arabic === "native"} disabled={!edit} label={t("aiset.arabic.native")} description={t("aiset.arabic.native_hint")} onChange={() => setF({ ...f, arabic: "native" })} />
          <Choice name="arabic" checked={f.arabic === "translate"} disabled={!edit} label={t("aiset.arabic.translate")} description={t("aiset.arabic.translate_hint")} onChange={() => setF({ ...f, arabic: "translate" })} />
          <Field label={t("aiset.dialect")}>
            <Select value={f.dialect} disabled={!edit} onChange={(e) => setF({ ...f, dialect: e.target.value as BrandProfile["dialect"] })}>
              <option value="msa">{t("aiset.dialect.msa")}</option><option value="gulf">{t("aiset.dialect.gulf")}</option>
            </Select>
          </Field>
        </div>
      </Card>

      <Card title={t("aiset.translation")} description={t("aiset.translation_hint")}>
        <div className="space-y-3">
          {(["auto", "ai", "mt"] as const).map((k) => (
            <Choice key={k} name="translation" checked={f.translation === k} disabled={!edit} label={t(`aiset.translation.${k}` as Key)}
              description={t(`aiset.translation.${k}_hint` as Key)} onChange={() => setF({ ...f, translation: k })} />
          ))}
        </div>
      </Card>

      <Card title={t("aiset.search")}>
        <SettingCheck label={t("aiset.smart_search")} description={status?.smart_search_available ? t("aiset.smart_search_hint") : t("aiset.smart_search_off")}
          checked={f.smart_search} disabled={!edit || !status?.smart_search_available} onChange={(v) => setF({ ...f, smart_search: v })} />
      </Card>

      <Card title={t("aiset.privacy")}><p className="text-sm text-ink-muted">{t("aiset.privacy_body")}</p></Card>
    </Page>
  );
}

function Meter({ label, used, cap, num }: { label: string; used: number; cap: number; num: (n: number) => string }) {
  const pct = cap > 0 ? Math.min(100, (used / cap) * 100) : 0;
  return (
    <div>
      <div className="flex justify-between text-ink-muted"><span>{label}</span><span className="tabular-nums text-ink">{num(Math.round(used))} / {num(cap)}</span></div>
      <div className="mt-1.5 h-2 overflow-hidden rounded-full bg-muted"><div className="h-full rounded-full bg-brand" style={{ width: `${pct}%` }} /></div>
    </div>
  );
}
