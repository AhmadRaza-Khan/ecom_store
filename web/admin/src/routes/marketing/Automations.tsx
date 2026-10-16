// Marketing › Automations (specs 27 §2): a trigger, then steps (wait,
// condition, email, tag, discount code, notify staff), from ready recipes
// or from scratch. Abandoned checkout reminders are a store feature with
// their own settings; they show here as the first automation.
import { useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowDown, ArrowUp, Cake, Clock, Filter, Gift, Heart, Mail, Plus, ShoppingCart, Sparkles, Tag, Trash2, UserPlus, Users, Zap, BellRing, Crown } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { major } from "../../lib/orders";
import { CONDITIONS, STEP_TYPES, TRIGGERS, cleanContent, type Content, type Flow, type Recipe, type Step } from "../../lib/marketing";
import { Badge, Banner, Button, Card, confirmDialog, cx, ErrorState, Field, fieldError, Input, Modal, Page, Select, Skeleton, Switch, useToast } from "../../components/ui";
import { useFeature } from "../online-store/Features";
import { EmailEditor, newBlock } from "./EmailEditor";
import { MarketingTabs } from "./Marketing";
import type { Key } from "../../locales/en";

const recipeIcons: Record<string, typeof Mail> = { welcome: UserPlus, thank_you: Heart, win_back: Sparkles, birthday: Cake, vip: Crown };
const stepIcons: Record<Step["type"], typeof Mail> = { wait: Clock, condition: Filter, send_email: Mail, add_tag: Tag, issue_discount: Gift, notify_staff: BellRing };

export function AutomationList() {
  const { t, num, money } = useI18n();
  const { id, handle, can, summary } = useStore();
  const navigate = useNavigate();
  const toast = useToast();
  const cur = summary.data?.currency ?? "QAR";
  const flows = useQuery({ queryKey: ["store", id, "flows"], enabled: !!id, queryFn: () => api<{ data: Flow[] }>(storePath(id!, "/marketing/flows")).then((r) => r.data) });
  const recipes = useQuery({ queryKey: ["store", id, "flow-recipes"], enabled: !!id, queryFn: () => api<{ data: Recipe[] }>(storePath(id!, "/marketing/flows/recipes")).then((r) => r.data) });
  const { feature: abandoned } = useFeature("abandoned_cart");
  const create = useMutation({
    mutationFn: (recipe: string) => api<Flow>(storePath(id!, "/marketing/flows"), { method: "POST", body: recipe === "custom"
      ? { recipe: "custom", name: t("mkt.flow.untitled"), trigger: { type: "customer_subscribed" }, steps: [] } : { recipe } }),
    onSuccess: (f) => void navigate({ to: "/store/$handle/marketing/automations/$flowId", params: { handle, flowId: f.id } }),
    onError: (e) => toast((e as Error).message, true),
  });
  const edit = can("marketing.manage");
  return (
    <Page title={t("mkt.automations")} actions={edit && <Button variant="primary" loading={create.isPending && create.variables === "custom"} onClick={() => create.mutate("custom")}><Plus className="size-4" />{t("mkt.flow.create")}</Button>}>
      <MarketingTabs />
      {flows.isError ? <ErrorState error={flows.error} retry={() => flows.refetch()} /> : !flows.data ? <Card><Skeleton lines={5} /></Card> : (
        <Card className="overflow-hidden">
          <ul className="-m-5 divide-y divide-line">
            <li className="flex flex-wrap items-center gap-3 px-5 py-3">
              <span className="flex size-9 items-center justify-center rounded-lg bg-brand-tint text-brand"><ShoppingCart className="size-[18px]" /></span>
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-2 text-sm font-medium">{t("mkt.flow.abandoned")}{abandoned && <Badge tone={abandoned.enabled ? "success" : undefined}>{t(abandoned.enabled ? "mkt.flow.on" : "mkt.flow.off")}</Badge>}</div>
                <p className="text-[13px] text-ink-muted">{t("mkt.flow.abandoned_hint")}</p>
              </div>
              <Link to="/store/$handle/storefront/features" params={{ handle }} search={{ options: "abandoned_cart" } as never}><Button size="sm">{t("mkt.flow.settings")}</Button></Link>
            </li>
            {flows.data.map((f) => (
              <li key={f.id} className="flex cursor-pointer flex-wrap items-center gap-3 px-5 py-3 hover:bg-muted/50"
                onClick={() => navigate({ to: "/store/$handle/marketing/automations/$flowId", params: { handle, flowId: f.id } })}>
                <span className="flex size-9 items-center justify-center rounded-lg bg-muted text-ink-muted">{(() => { const I = recipeIcons[f.recipe] ?? Zap; return <I className="size-[18px]" />; })()}</span>
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-2 text-sm font-medium">{f.name}<FlowStatus f={f} /></div>
                  <p className="text-[13px] text-ink-muted">{t(`mkt.trigger.${f.trigger.type}` as Key, { days: String(f.trigger.days ?? "") })} · {t("mkt.flow.steps", { n: String(f.steps.length) })}</p>
                </div>
                <div className="text-end text-xs text-ink-muted">
                  <div>{t("mkt.flow.sent", { n: num(f.stats.sent) })} · {t("mkt.flow.in_progress", { n: num(f.stats.active) })}</div>
                  <div>{t("mkt.stat.sales")}: <span className="font-medium text-ink">{money(major(f.stats.sales, cur), cur)}</span></div>
                </div>
              </li>
            ))}
          </ul>
        </Card>
      )}
      {edit && (
        <Card title={t("mkt.flow.recipes")} description={t("mkt.flow.recipes_hint")}>
          {!recipes.data ? <Skeleton lines={3} /> : (
            <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
              {recipes.data.map((r) => {
                const I = recipeIcons[r.key] ?? Zap;
                return (
                  <button key={r.key} type="button" disabled={create.isPending} onClick={() => create.mutate(r.key)}
                    className="flex flex-col items-start gap-2 rounded-lg border border-line p-4 text-start hover:border-brand hover:bg-brand-tint/40 disabled:opacity-60">
                    <I className="size-5 text-brand" />
                    <span className="text-sm font-medium">{r.name}</span>
                    <span className="text-[13px] text-ink-muted">{r.description}</span>
                  </button>
                );
              })}
            </div>
          )}
        </Card>
      )}
    </Page>
  );
}

function FlowStatus({ f }: { f: Pick<Flow, "status"> }) {
  const { t } = useI18n();
  return <Badge tone={f.status === "active" ? "success" : f.status === "paused" ? "warning" : undefined}>{t(`mkt.flow.status.${f.status}` as Key)}</Badge>;
}

export function AutomationEditor() {
  const { t, num, money } = useI18n();
  const { id, handle, can, summary } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const navigate = useNavigate();
  const { flowId } = useParams({ strict: false }) as { flowId: string };
  const q = useQuery({ queryKey: ["store", id, "flow", flowId], enabled: !!id, queryFn: () => api<Flow>(storePath(id!, `/marketing/flows/${flowId}`)) });
  const f = q.data;
  const [d, setD] = useState<Pick<Flow, "name" | "trigger" | "steps"> | null>(null);
  const [emailStep, setEmailStep] = useState<number | null>(null);
  useEffect(() => { if (f) setD({ name: f.name, trigger: f.trigger, steps: f.steps }); }, [f]);
  const edit = can("marketing.manage");
  const done = (out: Flow) => { qc.setQueryData(["store", id, "flow", flowId], out); void qc.invalidateQueries({ queryKey: ["store", id, "flows"] }); };
  const save = useMutation({
    mutationFn: () => api<Flow>(storePath(id!, `/marketing/flows/${flowId}`), { method: "PUT", body: {
      ...d, steps: d!.steps.map((s) => (s.content ? { ...s, content: cleanContent(s.content) } : s)), version: f!.version } }),
    onSuccess: (out) => { done(out); toast(t("common.saved")); },
  });
  const status = useMutation({
    mutationFn: async (st: "active" | "paused") => {
      const saved = await save.mutateAsync();
      return api<Flow>(storePath(id!, `/marketing/flows/${flowId}/status`), { method: "POST", body: { status: st, version: saved.version } });
    },
    onSuccess: (out) => { done(out); toast(t(out.status === "active" ? "mkt.flow.activated" : "mkt.flow.paused")); },
    onError: (e) => toast((e as Error).message, true),
  });
  const del = useMutation({
    mutationFn: () => api(storePath(id!, `/marketing/flows/${flowId}`), { method: "DELETE" }),
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["store", id, "flows"] }); void navigate({ to: "/store/$handle/marketing/automations", params: { handle } }); },
  });
  const back = <Link to="/store/$handle/marketing/automations" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-muted" aria-label={t("mkt.automations")}>←</Link>;
  if (q.isError) return <Page title={t("mkt.automations")} back={back}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!f || !d) return <Page title="…" back={back}><Card><Skeleton lines={8} /></Card></Page>;
  const err = save.error ?? status.error;
  const setStep = (i: number, s: Step) => setD({ ...d, steps: d.steps.map((x, k) => (k === i ? s : x)) });
  const move = (i: number, dir: -1 | 1) => {
    const j = i + dir;
    if (j < 0 || j >= d.steps.length) return;
    const next = [...d.steps];
    [next[i], next[j]] = [next[j], next[i]];
    setD({ ...d, steps: next });
  };
  const cur = summary.data?.currency ?? "QAR";
  const locale = summary.data?.primary_locale ?? "en";
  return (
    <Page sticky back={back} title={<span className="flex items-center gap-3">{f.name}<FlowStatus f={f} /></span>}
      actions={<div className="flex flex-wrap items-center gap-2">
        {edit && <Button variant="plain" aria-label={t("common.delete")} onClick={async () => {
          if (await confirmDialog({ title: t("mkt.flow.delete"), body: t("mkt.flow.delete_body"), tone: "critical", confirmLabel: t("common.delete") })) del.mutate();
        }}><Trash2 className="size-4 text-danger" /></Button>}
        {edit && <Button loading={save.isPending && !status.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>}
        {edit && <label className="flex items-center gap-2 rounded-lg border border-line px-3 py-1.5 text-sm font-medium">
          {t(f.status === "active" ? "mkt.flow.on" : "mkt.flow.off")}
          <Switch checked={f.status === "active"} disabled={status.isPending} label={t("mkt.flow.turn_on")} onChange={(on) => status.mutate(on ? "active" : "paused")} />
        </label>}
      </div>}>
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      <div className="grid grid-cols-2 gap-3 md:grid-cols-4">
        <Card><div className="text-xs text-ink-muted">{t("mkt.flow.runs")}</div><div className="text-xl font-semibold tabular-nums">{num(f.stats.runs)}</div></Card>
        <Card><div className="text-xs text-ink-muted">{t("mkt.stat.delivered")}</div><div className="text-xl font-semibold tabular-nums">{num(f.stats.sent)}</div></Card>
        <Card><div className="text-xs text-ink-muted">{t("mkt.stat.clicked")}</div><div className="text-xl font-semibold tabular-nums">{num(f.stats.clicked)}</div></Card>
        <Card><div className="text-xs text-ink-muted">{t("mkt.stat.sales")}</div><div className="text-xl font-semibold tabular-nums">{money(major(f.stats.sales, cur), cur)}</div></Card>
      </div>
      <Card>
        <div className="grid gap-4 md:grid-cols-2">
          <Field label={t("mkt.flow.name")} error={fieldError(err, "name")}><Input value={d.name} disabled={!edit} onChange={(e) => setD({ ...d, name: e.target.value })} /></Field>
          <div className="grid grid-cols-[1fr_auto] gap-3">
            <Field label={t("mkt.flow.trigger")} error={fieldError(err, "trigger.type")}>
              <Select value={d.trigger.type} disabled={!edit} onChange={(e) => setD({ ...d, trigger: { type: e.target.value, days: e.target.value === "win_back" ? 90 : undefined } })}>
                {TRIGGERS.map((tr) => <option key={tr} value={tr}>{t(`mkt.trigger.${tr}.short` as Key)}</option>)}
              </Select>
            </Field>
            {d.trigger.type === "win_back" && (
              <Field label={t("mkt.flow.days_without_order")} error={fieldError(err, "trigger.days")}>
                <Input type="number" min={14} max={730} className="w-24" disabled={!edit} value={d.trigger.days ?? 90} onChange={(e) => setD({ ...d, trigger: { ...d.trigger, days: Number(e.target.value) } })} />
              </Field>
            )}
          </div>
        </div>
        <p className="mt-2 text-[13px] text-ink-muted">{t(`mkt.trigger.${d.trigger.type}.hint` as Key)}</p>
      </Card>
      <Card title={t("mkt.flow.steps_title")}>
        <ol className="relative space-y-3 before:absolute before:inset-y-2 before:start-[17px] before:w-px before:bg-line">
          <li className="relative flex items-center gap-3">
            <span className="z-10 flex size-9 items-center justify-center rounded-full bg-brand text-white"><Zap className="size-4" /></span>
            <span className="text-sm font-medium">{t(`mkt.trigger.${d.trigger.type}` as Key, { days: String(d.trigger.days ?? "") })}</span>
          </li>
          {d.steps.map((s, i) => {
            const I = stepIcons[s.type];
            const stepErr = err instanceof ApiError ? err.errors.find((x) => x.field.startsWith(`steps.${i}.`)) : undefined;
            return (
              <li key={i} className="relative flex gap-3">
                <span className="z-10 flex size-9 shrink-0 items-center justify-center rounded-full border border-line bg-white text-ink-muted"><I className="size-4" /></span>
                <div className={cx("min-w-0 flex-1 rounded-lg border p-3", stepErr ? "border-danger" : "border-line")}>
                  <div className="mb-2 flex items-center gap-2">
                    <span className="flex-1 text-sm font-medium">{t(`mkt.step.${s.type}` as Key)}</span>
                    {edit && <>
                      <button type="button" aria-label={t("mkt.move_up")} className="rounded p-1 hover:bg-muted disabled:opacity-30" disabled={i === 0} onClick={() => move(i, -1)}><ArrowUp className="size-4" /></button>
                      <button type="button" aria-label={t("mkt.move_down")} className="rounded p-1 hover:bg-muted disabled:opacity-30" disabled={i === d.steps.length - 1} onClick={() => move(i, 1)}><ArrowDown className="size-4" /></button>
                      <button type="button" aria-label={t("common.delete")} className="rounded p-1 text-danger hover:bg-muted" onClick={() => setD({ ...d, steps: d.steps.filter((_, k) => k !== i) })}><Trash2 className="size-4" /></button>
                    </>}
                  </div>
                  <StepForm step={s} disabled={!edit} onChange={(x) => setStep(i, x)} onEditEmail={() => setEmailStep(i)} />
                  {stepErr && <p className="mt-2 text-xs text-danger">{stepErr.message}</p>}
                </div>
              </li>
            );
          })}
        </ol>
        {edit && (
          <div className="mt-4 flex flex-wrap gap-1.5 ps-12">
            {STEP_TYPES.map((st) => {
              const I = stepIcons[st];
              return <Button key={st} size="sm" onClick={() => setD({ ...d, steps: [...d.steps, defaultStep(st, t, locale)] })}><I className="size-3.5" />{t(`mkt.step.${st}` as Key)}</Button>;
            })}
          </div>
        )}
      </Card>
      {emailStep !== null && d.steps[emailStep] && (
        <EmailStepModal step={d.steps[emailStep]} locale={locale} disabled={!edit} onClose={() => setEmailStep(null)}
          onSave={(s) => { setStep(emailStep, s); setEmailStep(null); }} />
      )}
    </Page>
  );
}

function defaultStep(type: Step["type"], t: (k: Key) => string, _locale: string): Step {
  switch (type) {
    case "wait": return { type, hours: 24 };
    case "condition": return { type, condition: "not_ordered_since_start" };
    case "send_email": return { type, subject: "", preheader: "", content: { style: {}, blocks: [newBlock("header", t), newBlock("heading", t), newBlock("text", t), newBlock("button", t)] } };
    case "add_tag": return { type, value: "" };
    case "issue_discount": return { type, percent: 10, days: 14 };
    case "notify_staff": return { type, title: "" };
  }
}

function StepForm({ step: s, onChange, disabled, onEditEmail }: { step: Step; onChange: (s: Step) => void; disabled: boolean; onEditEmail: () => void }) {
  const { t } = useI18n();
  switch (s.type) {
    case "wait": {
      const days = (s.hours ?? 0) % 24 === 0 && (s.hours ?? 0) >= 24;
      return (
        <div className="flex items-center gap-2 text-sm">
          <Input type="number" min={1} className="w-24" disabled={disabled} value={days ? (s.hours ?? 24) / 24 : s.hours ?? 1}
            onChange={(e) => onChange({ ...s, hours: Math.max(1, Number(e.target.value)) * (days ? 24 : 1) })} />
          <Select className="w-auto" disabled={disabled} value={days ? "days" : "hours"} onChange={(e) => onChange({ ...s, hours: e.target.value === "days" ? Math.max(1, Math.round((s.hours ?? 24) / 24)) * 24 : Math.min(s.hours ?? 1, 23) })}>
            <option value="hours">{t("mkt.unit.hours")}</option><option value="days">{t("mkt.unit.days")}</option>
          </Select>
        </div>
      );
    }
    case "condition":
      return (
        <div className="flex flex-wrap items-center gap-2">
          <Select className="w-auto" disabled={disabled} value={s.condition} onChange={(e) => onChange({ ...s, condition: e.target.value, value: "" })}>
            {CONDITIONS.map((c) => <option key={c} value={c}>{t(`mkt.cond.${c}` as Key)}</option>)}
          </Select>
          {["orders_count_gte", "total_spent_gte", "has_tag", "not_has_tag"].includes(s.condition ?? "") && (
            <Input className="w-40" disabled={disabled} type={s.condition?.endsWith("_gte") ? "number" : "text"} value={s.value ?? ""} onChange={(e) => onChange({ ...s, value: e.target.value })} />
          )}
          <span className="w-full text-[13px] text-ink-muted">{t("mkt.cond.stop_hint")}</span>
        </div>
      );
    case "send_email":
      return (
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="min-w-0 text-sm"><div className="truncate font-medium">{s.subject || t("mkt.no_subject")}</div>
            <div className="text-xs text-ink-muted">{t("mkt.flow.blocks", { n: String(s.content?.blocks.length ?? 0) })} · {t("mkt.flow.subscribed_only")}</div></div>
          <Button size="sm" onClick={onEditEmail}>{disabled ? t("mkt.view_email") : t("mkt.edit_email")}</Button>
        </div>
      );
    case "add_tag":
      return <Input placeholder={t("mkt.step.tag_placeholder")} disabled={disabled} value={s.value ?? ""} onChange={(e) => onChange({ ...s, value: e.target.value })} />;
    case "issue_discount":
      return (
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <Input type="number" min={1} max={90} className="w-20" disabled={disabled} value={s.percent ?? 10} onChange={(e) => onChange({ ...s, percent: Number(e.target.value) })} />
          <span>{t("mkt.step.percent_off")}</span>
          <Input type="number" min={1} max={365} className="w-20" disabled={disabled} value={s.days ?? 14} onChange={(e) => onChange({ ...s, days: Number(e.target.value) })} />
          <span>{t("mkt.step.days_valid")}</span>
          <span className="w-full text-[13px] text-ink-muted">{t("mkt.step.discount_hint")}</span>
        </div>
      );
    case "notify_staff":
      return <Input placeholder={t("mkt.step.staff_placeholder")} disabled={disabled} value={s.title ?? ""} onChange={(e) => onChange({ ...s, title: e.target.value })} />;
  }
}

function EmailStepModal({ step, locale, disabled, onClose, onSave }: { step: Step; locale: string; disabled: boolean; onClose: () => void; onSave: (s: Step) => void }) {
  const { t } = useI18n();
  const [v, setV] = useState({ subject: step.subject ?? "", preheader: step.preheader ?? "", locale, content: step.content ?? ({ style: {}, blocks: [] } as Content) });
  return (
    <Modal open title={t("mkt.edit_email")} onClose={onClose} size="full"
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button>{!disabled && <Button variant="primary" onClick={() => onSave({ ...step, ...v })}>{t("mkt.done")}</Button>}</>}>
      <EmailEditor value={v} onChange={setV} disabled={disabled} />
      <p className="mt-3 flex items-center gap-1.5 text-[13px] text-ink-muted"><Users className="size-3.5" />{t("mkt.flow.discount_tag_hint")}</p>
    </Modal>
  );
}
