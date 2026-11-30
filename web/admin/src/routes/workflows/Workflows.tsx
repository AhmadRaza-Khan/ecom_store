// Workflows (specs-v2/55): "when this happens, if these are true, do
// this". A trigger, then steps: conditions with two branches, actions,
// waits and loops. Each run keeps a step-by-step log for 30 days.
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowDown, ArrowUp, Braces, CircleCheck, CircleDashed, CircleX, Clock, FlaskConical, GitBranch, History, Play, Plus, Repeat, Trash2, Workflow as WorkflowIcon, Zap } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import {
  asGroup, fieldsFor, fromGroup, hasRecord, listOp, newStep, noValue, opsFor, runResource, stepPath, triggerGroup,
  type ActionDef, type Catalog, type Cond, type Definition, type Field, type Param, type Run, type RunStep, type Step, type StepType, type Trigger, type Workflow,
} from "../../lib/workflows";
import { Badge, Banner, Button, Card, confirmDialog, cx, EmptyState, ErrorState, Field as FormField, fieldError, Input, Modal, Page, SegmentedViews, Select, Skeleton, Switch, Textarea, useToast } from "../../components/ui";
import { Picker, type PickerOption } from "../../components/Picker";
import { MenuButton } from "../../components/FilterPill";
import { TagsInput } from "../../components/TagsInput";
import type { Key } from "../../locales/en";

type T = (key: Key, vars?: Record<string, string | number>) => string;

// A label from the dictionary, or the fallback when there's none.
const label = (t: T, key: string, fallback: string) => {
  const s = t(key as Key);
  return s === key ? fallback : s;
};
const humanize = (s: string) => s.replace(/_/g, " ").replace(/^./, (c) => c.toUpperCase());
export const fieldLabel = (t: T, path: string) => path.split(".").map((seg) => label(t, `flows.seg.${seg}`, humanize(seg))).join(" › ");
const triggerLabel = (t: T, key: string) => label(t, `flows.trigger.${key}`, humanize(key));
const actionLabel = (t: T, key: string) => label(t, `flows.action.${key}`, humanize(key));

export function useCatalog() {
  const { id } = useStore();
  return useQuery({ queryKey: ["store", id, "workflow-catalog"], enabled: !!id, staleTime: 5 * 60_000,
    queryFn: () => api<Catalog>(storePath(id!, "/workflows/catalog")) });
}

function StatusBadge({ w }: { w: Pick<Workflow, "status" | "paused_reason"> }) {
  const { t } = useI18n();
  return (
    <Badge tone={w.status === "active" ? "success" : w.status === "paused" ? "warning" : undefined}>
      {t(`flows.status.${w.status}` as Key)}{w.paused_reason ? ` · ${label(t, `flows.paused.${w.paused_reason}`, w.paused_reason)}` : ""}
    </Badge>
  );
}

export function RunBadge({ r }: { r: Pick<Run, "status" | "test"> }) {
  const { t } = useI18n();
  const tone = r.status === "succeeded" ? "success" : r.status === "failed" ? "critical" : r.status === "waiting" ? "info" : r.status === "running" ? "warning" : undefined;
  return <span className="inline-flex gap-1"><Badge tone={tone}>{t(`flows.run.${r.status}` as Key)}</Badge>{r.test && <Badge>{t("flows.run.test")}</Badge>}</span>;
}

// ---------- list ----------

export function WorkflowList() {
  const { t, num, relative } = useI18n();
  const { id, handle } = useStore();
  const navigate = useNavigate();
  const toast = useToast();
  const catalog = useCatalog();
  const list = useQuery({ queryKey: ["store", id, "workflows"], enabled: !!id,
    queryFn: () => api<{ data: Workflow[] }>(storePath(id!, "/workflows")).then((r) => r.data) });
  const create = useMutation({
    mutationFn: (key: string) => {
      const tpl = catalog.data?.templates.find((x) => x.key === key);
      const body = tpl
        ? { name: label(t, `flows.template.${key}.name`, humanize(key)), template: key, definition: tpl.definition }
        : { name: t("flows.untitled"), definition: { trigger: { type: "order_created" }, steps: [] } };
      return api<Workflow>(storePath(id!, "/workflows"), { method: "POST", body });
    },
    onSuccess: (w) => void navigate({ to: "/store/$handle/workflows/$workflowId", params: { handle, workflowId: w.id } }),
    onError: (e) => toast((e as Error).message, true),
  });
  const open = (w: Workflow) => navigate({ to: "/store/$handle/workflows/$workflowId", params: { handle, workflowId: w.id } });
  return (
    <Page title={t("flows.title")} description={t("flows.subtitle")}
      actions={<Button variant="primary" loading={create.isPending && create.variables === ""} onClick={() => create.mutate("")}><Plus className="size-4" />{t("flows.create")}</Button>}>
      {list.isError ? <ErrorState error={list.error} retry={() => list.refetch()} /> : !list.data ? <Card><Skeleton lines={5} /></Card> : list.data.length === 0 ? (
        <Card><EmptyState icon={<WorkflowIcon className="size-6" />} title={t("flows.empty")} body={t("flows.empty_body")} /></Card>
      ) : (
        <Card className="overflow-hidden">
          <div className="-m-5 overflow-x-auto">
            <table className="data-table w-full text-sm">
              <thead className="hidden text-start md:table-header-group">
                <tr>
                  <th className="px-5 py-2 text-start font-medium">{t("flows.col.name")}</th>
                  <th className="px-3 py-2 text-start font-medium">{t("flows.col.trigger")}</th>
                  <th className="px-3 py-2 text-end font-medium">{t("flows.col.runs")}</th>
                  <th className="px-3 py-2 text-end font-medium">{t("flows.col.failed")}</th>
                  <th className="px-5 py-2 text-end font-medium">{t("flows.col.last_run")}</th>
                </tr>
              </thead>
              <tbody>
                {list.data.map((w) => (
                  <tr key={w.id} className="cursor-pointer border-t border-line hover:bg-muted/50" onClick={() => open(w)}>
                    <td className="px-5 py-3">
                      <Link to="/store/$handle/workflows/$workflowId" params={{ handle, workflowId: w.id }} className="font-medium text-ink" onClick={(e) => e.stopPropagation()}>{w.name}</Link>
                      <div className="mt-1"><StatusBadge w={w} /></div>
                    </td>
                    <td className="px-3 py-3 text-ink-muted">{triggerLabel(t, w.definition.trigger.type)}</td>
                    <td className="px-3 py-3 text-end tabular-nums">{num(w.runs_30d)}</td>
                    <td className={cx("px-3 py-3 text-end tabular-nums", w.failed_30d > 0 && "font-medium text-danger")}>{num(w.failed_30d)}</td>
                    <td className="px-5 py-3 text-end text-ink-muted">{w.last_run_at ? relative(w.last_run_at) : "—"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Card>
      )}
      <Card title={t("flows.templates")} description={t("flows.templates_hint")}>
        {!catalog.data ? <Skeleton lines={3} /> : (
          <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
            {catalog.data.templates.map((tpl) => (
              <button key={tpl.key} type="button" disabled={create.isPending} onClick={() => create.mutate(tpl.key)}
                className="flex flex-col items-start gap-1.5 rounded-lg border border-line p-4 text-start hover:border-brand hover:bg-brand-tint/40 disabled:opacity-60">
                <span className="text-xs font-medium uppercase tracking-wide text-ink-muted">{label(t, `flows.category.${tpl.category}`, humanize(tpl.category))}</span>
                <span className="text-sm font-medium">{label(t, `flows.template.${tpl.key}.name`, humanize(tpl.key))}</span>
                <span className="text-[13px] text-ink-muted">{label(t, `flows.template.${tpl.key}.desc`, "")}</span>
              </button>
            ))}
          </div>
        )}
      </Card>
    </Page>
  );
}

// ---------- editor ----------

type Ctx = { catalog: Catalog; fields: Field[]; resource: string; err: unknown; disabled: boolean; all: Step[] };

export function WorkflowEditor() {
  const { t, date } = useI18n();
  const { id, handle } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const navigate = useNavigate();
  const { workflowId } = useParams({ strict: false }) as { workflowId: string };
  const q = useQuery({ queryKey: ["store", id, "workflow", workflowId], enabled: !!id,
    queryFn: () => api<Workflow>(storePath(id!, `/workflows/${workflowId}`)) });
  const catalog = useCatalog();
  const w = q.data;
  const [d, setD] = useState<{ name: string; definition: Definition } | null>(null);
  const [tab, setTab] = useState<"editor" | "runs">("editor");
  const [testing, setTesting] = useState(false);
  useEffect(() => { if (w) setD({ name: w.name, definition: w.definition }); }, [w]);
  const done = (out: Workflow) => {
    qc.setQueryData(["store", id, "workflow", workflowId], out);
    void qc.invalidateQueries({ queryKey: ["store", id, "workflows"] });
  };
  const save = useMutation({
    mutationFn: () => api<Workflow>(storePath(id!, `/workflows/${workflowId}`), { method: "PUT", body: { ...d, version: w!.version } }),
    onSuccess: (out) => { done(out); toast(t("common.saved")); },
  });
  const status = useMutation({
    mutationFn: async (on: boolean) => {
      if (dirty) await save.mutateAsync();
      return api<Workflow>(storePath(id!, `/workflows/${workflowId}/${on ? "activate" : "pause"}`), { method: "POST" });
    },
    onSuccess: (out) => { done(out); toast(t(out.status === "active" ? "flows.turned_on" : "flows.turned_off")); },
    onError: (e) => { if (!(e instanceof ApiError && e.errors.length)) toast((e as Error).message, true); },
  });
  const del = useMutation({
    mutationFn: () => api(storePath(id!, `/workflows/${workflowId}`), { method: "DELETE" }),
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["store", id, "workflows"] }); void navigate({ to: "/store/$handle/workflows", params: { handle } }); },
  });
  const back = <Link to="/store/$handle/workflows" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-muted" aria-label={t("flows.title")}>←</Link>;
  const dirty = !!w && !!d && (d.name !== w.name || JSON.stringify(d.definition) !== JSON.stringify(w.definition));
  if (q.isError) return <Page title={t("flows.title")} back={back}><ErrorState error={q.error} retry={() => q.refetch()} /></Page>;
  if (!w || !d || !catalog.data) return <Page title="…" back={back}><Card><Skeleton lines={8} /></Card></Page>;
  const err = save.error ?? status.error;
  const def = d.definition;
  const setDef = (x: Definition) => setD({ ...d, definition: x });
  const resource = runResource(catalog.data, def.trigger);
  const ctx: Ctx = { catalog: catalog.data, fields: fieldsFor(catalog.data, def.trigger), resource, err, disabled: false, all: def.steps };
  const stepsErr = fieldError(err, "steps");
  return (
    <Page sticky back={back} title={<span className="flex flex-wrap items-center gap-3">{w.name}<StatusBadge w={w} /></span>}
      actions={<div className="flex flex-wrap items-center gap-2">
        <Button variant="plain" aria-label={t("common.delete")} onClick={async () => {
          if (await confirmDialog({ title: t("flows.delete"), body: t("flows.delete_body"), tone: "critical", confirmLabel: t("common.delete") })) del.mutate();
        }}><Trash2 className="size-4 text-danger" /></Button>
        <Button disabled={dirty} title={dirty ? t("flows.save_first") : undefined} onClick={() => setTesting(true)}><FlaskConical className="size-4" />{t("flows.test")}</Button>
        <Button loading={save.isPending && !status.isPending} disabled={!dirty} onClick={() => save.mutate()}>{t("common.save")}</Button>
        <label className="flex items-center gap-2 rounded-lg border border-line px-3 py-1.5 text-sm font-medium">
          {t(w.status === "active" ? "flows.on" : "flows.off")}
          <Switch checked={w.status === "active"} disabled={status.isPending} label={t("flows.turn_on")} onChange={(on) => status.mutate(on)} />
        </label>
      </div>}>
      {w.status === "paused" && w.paused_reason && <Banner tone="warning">{label(t, `flows.paused.${w.paused_reason}.body`, t("flows.paused_body"))}</Banner>}
      {err && !(err instanceof ApiError && err.errors.length) && <Banner tone="critical">{err.message}</Banner>}
      {err instanceof ApiError && err.errors.length > 0 && <Banner tone="critical">{t("flows.fix_errors")}: {err.errors[0].message}</Banner>}
      <SegmentedViews label={t("flows.title")} value={tab} onChange={setTab}
        items={[{ value: "editor", label: t("flows.tab.editor") }, { value: "runs", label: t("flows.tab.runs") }]} />
      {tab === "runs" ? <RunHistory workflowId={workflowId} /> : (
        <>
          <Card>
            <FormField label={t("flows.name")} error={fieldError(err, "name")}>
              <Input value={d.name} onChange={(e) => setD({ ...d, name: e.target.value })} />
            </FormField>
            <p className="mt-3 text-[13px] text-ink-muted">
              {t("flows.version", { n: w.version_number })} · {t("flows.updated", { at: date(w.updated_at, { dateStyle: "medium", timeStyle: "short" }) })}
              {w.next_run_at && w.status === "active" && <> · {t("flows.next_run", { at: date(w.next_run_at, { dateStyle: "medium", timeStyle: "short" }) })}</>}
            </p>
          </Card>
          <Card>
            <ol className="relative space-y-3">
              <li className="relative flex gap-3">
                <span className="z-10 flex size-9 shrink-0 items-center justify-center rounded-full bg-brand text-white"><Zap className="size-4" /></span>
                <div className="min-w-0 flex-1 rounded-lg border border-line p-3">
                  <div className="mb-2 text-sm font-medium">{t("flows.trigger")}</div>
                  <TriggerForm ctx={ctx} trigger={def.trigger} onChange={(tr) => setDef({ ...def, trigger: tr })} />
                </div>
              </li>
            </ol>
            <StepList ctx={ctx} steps={def.steps} path="steps" onChange={(steps) => setDef({ ...def, steps })} />
            {stepsErr && <p className="mt-2 ps-12 text-xs text-danger">{stepsErr}</p>}
          </Card>
        </>
      )}
      {testing && <TestDialog w={w} catalog={catalog.data} onClose={() => setTesting(false)} />}
    </Page>
  );
}

function TriggerForm({ ctx, trigger: tr, onChange }: { ctx: Ctx; trigger: Trigger; onChange: (t: Trigger) => void }) {
  const { t } = useI18n();
  const options: PickerOption[] = ctx.catalog.triggers.map((x) => ({ value: x.key, label: triggerLabel(t, x.key), group: triggerGroup(x.key),
    description: label(t, `flows.trigger.${x.key}.hint`, "") || undefined }));
  return (
    <div className="space-y-3">
      <Picker value={tr.type} options={options} groupLabel={(g) => label(t, `flows.category.${g}`, humanize(g))} invalid={!!fieldError(ctx.err, "trigger.type")}
        onChange={(v) => onChange(v === "schedule" ? { type: v, every: "day", at: "09:00" } : v === "manual" ? { type: v, resource: "order" } : { type: v })} />
      {tr.type === "schedule" && (
        <div className="flex flex-wrap items-end gap-3">
          <FormField label={t("flows.every")} error={fieldError(ctx.err, "trigger.every")}>
            <Select value={tr.every ?? "day"} onChange={(e) => onChange({ ...tr, every: e.target.value })}>
              {["hour", "day", "week"].map((x) => <option key={x} value={x}>{t(`flows.every.${x}` as Key)}</option>)}
            </Select>
          </FormField>
          {tr.every === "week" && (
            <FormField label={t("flows.weekday")} error={fieldError(ctx.err, "trigger.weekday")}>
              <Select value={tr.weekday ?? 0} onChange={(e) => onChange({ ...tr, weekday: Number(e.target.value) })}>
                {[0, 1, 2, 3, 4, 5, 6].map((n) => <option key={n} value={n}>{t(`flows.day.${n}` as Key)}</option>)}
              </Select>
            </FormField>
          )}
          {tr.every !== "hour" && (
            <FormField label={t("flows.at")} error={fieldError(ctx.err, "trigger.at")}>
              <Input type="time" value={tr.at ?? "09:00"} onChange={(e) => onChange({ ...tr, at: e.target.value })} />
            </FormField>
          )}
          <p className="w-full text-[13px] text-ink-muted">{t("flows.schedule_hint")}</p>
        </div>
      )}
      {tr.type === "manual" && (
        <FormField label={t("flows.runs_on")} hint={t("flows.manual_hint")} error={fieldError(ctx.err, "trigger.resource")}>
          <Select value={tr.resource ?? "order"} onChange={(e) => onChange({ ...tr, resource: e.target.value })}>
            {["order", "product", "customer"].map((x) => <option key={x} value={x}>{t(`flows.resource.${x}` as Key)}</option>)}
          </Select>
        </FormField>
      )}
      {tr.type !== "schedule" && tr.type !== "manual" && <p className="text-[13px] text-ink-muted">{label(t, `flows.trigger.${tr.type}.hint`, "")}</p>}
    </div>
  );
}

const stepIcon: Record<StepType, typeof Zap> = { condition: GitBranch, action: Play, wait: Clock, foreach: Repeat };

function StepList({ ctx, steps, path, onChange, inLoop }: { ctx: Ctx; steps: Step[]; path: string; onChange: (s: Step[]) => void; inLoop?: boolean }) {
  const { t } = useI18n();
  const set = (i: number, s: Step) => onChange(steps.map((x, k) => (k === i ? s : x)));
  const move = (i: number, dir: -1 | 1) => {
    const j = i + dir;
    if (j < 0 || j >= steps.length) return;
    const next = [...steps];
    [next[i], next[j]] = [next[j], next[i]];
    onChange(next);
  };
  const add = (type: StepType) => onChange([...steps, newStep(ctx.all, type)]);
  return (
    <div className="mt-3 space-y-3">
      {steps.map((s, i) => {
        const p = stepPath(path, i);
        const I = stepIcon[s.type];
        const errs = ctx.err instanceof ApiError ? ctx.err.errors.filter((x) => x.field === p || x.field.startsWith(p + ".") && !/\.(then|else|do)\./.test(x.field.slice(p.length))) : [];
        return (
          <div key={s.id} className="relative flex gap-3">
            <span className="z-10 flex size-9 shrink-0 items-center justify-center rounded-full border border-line bg-white text-ink-muted"><I className="size-4" /></span>
            <div className={cx("min-w-0 flex-1 rounded-lg border p-3", errs.length ? "border-danger" : "border-line")}>
              <div className="mb-2 flex items-center gap-2">
                <span className="flex-1 text-sm font-medium">{t(`flows.step.${s.type}` as Key)}
                  {s.type === "action" && s.action && <span className="text-ink-muted"> · {actionLabel(t, s.action)}</span>}
                  <span className="ms-2 font-mono text-[11px] text-ink-muted">{s.id}</span></span>
                <button type="button" aria-label={t("flows.move_up")} className="rounded p-1 hover:bg-muted disabled:opacity-30" disabled={i === 0} onClick={() => move(i, -1)}><ArrowUp className="size-4" /></button>
                <button type="button" aria-label={t("flows.move_down")} className="rounded p-1 hover:bg-muted disabled:opacity-30" disabled={i === steps.length - 1} onClick={() => move(i, 1)}><ArrowDown className="size-4" /></button>
                <button type="button" aria-label={t("common.delete")} className="rounded p-1 text-danger hover:bg-muted" onClick={() => onChange(steps.filter((_, k) => k !== i))}><Trash2 className="size-4" /></button>
              </div>
              <StepBody ctx={ctx} step={s} path={p} inLoop={inLoop} onChange={(x) => set(i, x)} />
              {errs.map((e) => <p key={e.field} className="mt-2 text-xs text-danger">{e.message}</p>)}
            </div>
          </div>
        );
      })}
      <div className="ps-12">
        <MenuButton label={<><Plus className="size-4" />{t("flows.add_step")}</>}>
          {(close) => (
            <>
              {(["condition", "action", "wait", "foreach"] as StepType[]).filter((x) => !(inLoop && x === "wait")).map((x) => {
                const I = stepIcon[x];
                return (
                  <button key={x} type="button" role="menuitem" className="flex w-full items-start gap-2 rounded-lg px-2 py-1.5 text-start text-sm hover:bg-muted"
                    onClick={() => { close(); add(x); }}>
                    <I className="mt-0.5 size-4 text-ink-muted" />
                    <span><span className="block font-medium">{t(`flows.step.${x}` as Key)}</span><span className="block text-xs text-ink-muted">{t(`flows.step.${x}.hint` as Key)}</span></span>
                  </button>
                );
              })}
            </>
          )}
        </MenuButton>
      </div>
    </div>
  );
}

function Branch({ title, children }: { title: ReactNode; children: ReactNode }) {
  return (
    <div className="mt-3 border-s-2 border-line ps-3">
      <div className="text-xs font-semibold uppercase tracking-wide text-ink-muted">{title}</div>
      {children}
    </div>
  );
}

function StepBody({ ctx, step: s, path, inLoop, onChange }: { ctx: Ctx; step: Step; path: string; inLoop?: boolean; onChange: (s: Step) => void }) {
  const { t } = useI18n();
  switch (s.type) {
    case "condition":
      return (
        <>
          <CondEditor ctx={ctx} cond={s.if} onChange={(c) => onChange({ ...s, if: c })} />
          <Branch title={t("flows.then")}><StepList ctx={ctx} steps={s.then ?? []} path={`${path}.then`} inLoop={inLoop} onChange={(x) => onChange({ ...s, then: x })} /></Branch>
          <Branch title={t("flows.otherwise")}><StepList ctx={ctx} steps={s.else ?? []} path={`${path}.else`} inLoop={inLoop} onChange={(x) => onChange({ ...s, else: x })} /></Branch>
        </>
      );
    case "action":
      return <ActionForm ctx={ctx} step={s} onChange={onChange} />;
    case "wait": {
      const until = s.until !== undefined && s.until !== "";
      const m = s.minutes ?? 60;
      const unit = m % 1440 === 0 ? "days" : m % 60 === 0 ? "hours" : "minutes";
      const per = { minutes: 1, hours: 60, days: 1440 }[unit];
      return (
        <div className="flex flex-wrap items-center gap-2 text-sm">
          <Select className="w-auto" value={until ? "until" : "for"} onChange={(e) => onChange(e.target.value === "until" ? { ...s, minutes: 0, until: "09:00" } : { ...s, minutes: 60, until: "" })}>
            <option value="for">{t("flows.wait.for")}</option><option value="until">{t("flows.wait.until")}</option>
          </Select>
          {until ? <Input type="time" className="w-32" value={s.until} onChange={(e) => onChange({ ...s, until: e.target.value })} /> : <>
            <Input type="number" min={1} className="w-24" value={m / per} onChange={(e) => onChange({ ...s, minutes: Math.max(1, Number(e.target.value)) * per })} />
            <Select className="w-auto" value={unit} onChange={(e) => onChange({ ...s, minutes: Math.max(1, Math.round(m / per)) * { minutes: 1, hours: 60, days: 1440 }[e.target.value as "days"] })}>
              {["minutes", "hours", "days"].map((u) => <option key={u} value={u}>{t(`flows.unit.${u}` as Key)}</option>)}
            </Select>
          </>}
          <span className="w-full text-[13px] text-ink-muted">{t("flows.wait_hint")}</span>
        </div>
      );
    }
    case "foreach": {
      const lists = ctx.fields.filter((f) => f.type === "list");
      return (
        <>
          <div className="flex flex-wrap items-center gap-2 text-sm">
            <span>{t("flows.foreach.over")}</span>
            <Select className="w-auto" value={s.over ?? ""} onChange={(e) => onChange({ ...s, over: e.target.value })}>
              <option value="">{t("flows.choose")}</option>
              {lists.map((f) => <option key={f.path} value={f.path}>{fieldLabel(t, f.path)}</option>)}
            </Select>
          </div>
          <p className="mt-1 text-[13px] text-ink-muted">{t("flows.foreach_hint")}</p>
          <Branch title={t("flows.foreach.do")}>
            <StepList ctx={{ ...ctx, fields: [...ctx.fields, ...itemFields(ctx, s.over)] }} steps={s.do ?? []} path={`${path}.do`} inLoop onChange={(x) => onChange({ ...s, do: x })} />
          </Branch>
        </>
      );
    }
  }
}

// The fields of a loop's element ("item.…").
function itemFields(ctx: Ctx, over?: string): Field[] {
  if (over === "order.lines") return ctx.catalog.line_fields;
  return over ? [{ path: "item", type: "string" }] : [];
}

function CondEditor({ ctx, cond, onChange, fields }: { ctx: Ctx; cond?: Cond; onChange: (c: Cond) => void; fields?: Field[] }) {
  const { t } = useI18n();
  const g = asGroup(cond);
  const list = fields ?? ctx.fields;
  const set = (rules: Cond[], mode = g.mode) => onChange(fromGroup(mode, rules));
  return (
    <div className="space-y-2">
      <div className="flex items-center gap-2 text-sm">
        <span>{t("flows.cond.match")}</span>
        <Select className="w-auto" value={g.mode} onChange={(e) => set(g.rules, e.target.value as "all")}>
          <option value="all">{t("flows.cond.all")}</option><option value="any">{t("flows.cond.any")}</option>
        </Select>
        <span>{t("flows.cond.of")}</span>
      </div>
      {g.rules.map((r, i) => {
        const f = list.find((x) => x.path === r.field);
        const ops = opsFor(f?.type);
        return (
          <div key={i} className="rounded-lg bg-subtle p-2">
            <div className="flex flex-wrap items-center gap-2">
              <Picker className="min-w-48 flex-1" value={r.field ?? ""} placeholder={t("flows.cond.field")}
                options={list.map((x) => ({ value: x.path, label: fieldLabel(t, x.path), text: `${fieldLabel(t, x.path)} ${x.path}`, group: x.path.split(".")[0] }))}
                groupLabel={(x) => label(t, `flows.seg.${x}`, humanize(x))}
                onChange={(v) => { const nf = list.find((x) => x.path === v); set(g.rules.map((y, k) => (k === i ? { field: v, op: opsFor(nf?.type)[0], value: "" } : y))); }} />
              <Select className="w-auto" value={r.op ?? ops[0]} onChange={(e) => set(g.rules.map((y, k) => (k === i ? { ...y, op: e.target.value, where: listOp(e.target.value) ? y.where ?? { all: [] } : undefined } : y)))}>
                {ops.map((o) => <option key={o} value={o}>{t(`flows.op.${o}` as Key)}</option>)}
              </Select>
              {!noValue(r.op) && !listOp(r.op) && (f?.type === "boolean" ? (
                <Select className="w-auto" value={String(r.value ?? "true")} onChange={(e) => set(g.rules.map((y, k) => (k === i ? { ...y, value: e.target.value } : y)))}>
                  <option value="true">{t("flows.yes")}</option><option value="false">{t("flows.no")}</option>
                </Select>
              ) : (
                <Input className="w-40" value={String(r.value ?? "")} placeholder={r.op === "in" || r.op === "not_in" ? t("flows.cond.comma") : ""}
                  onChange={(e) => set(g.rules.map((y, k) => (k === i ? { ...y, value: e.target.value } : y)))} />
              ))}
              <button type="button" aria-label={t("common.delete")} className="rounded p-1 text-danger hover:bg-muted" onClick={() => set(g.rules.filter((_, k) => k !== i))}><Trash2 className="size-4" /></button>
            </div>
            {listOp(r.op) && (
              <div className="mt-2 border-s-2 border-line ps-3">
                <p className="mb-1 text-xs text-ink-muted">{t(`flows.cond.where.${r.op}` as Key)}</p>
                <CondEditor ctx={ctx} cond={r.where} fields={r.field === "order.lines" ? ctx.catalog.line_fields : [{ path: "item", type: "string" }]}
                  onChange={(w) => set(g.rules.map((y, k) => (k === i ? { ...y, where: w } : y)))} />
              </div>
            )}
          </div>
        );
      })}
      <Button size="sm" variant="plain" onClick={() => set([...g.rules, { field: "", op: "eq", value: "" }])}><Plus className="size-3.5" />{t("flows.cond.add")}</Button>
    </div>
  );
}

function ActionForm({ ctx, step: s, onChange }: { ctx: Ctx; step: Step; onChange: (s: Step) => void }) {
  const { t } = useI18n();
  const def = ctx.catalog.actions.find((a) => a.key === s.action);
  const options: PickerOption[] = ctx.catalog.actions.map((a) => ({ value: a.key, label: actionLabel(t, a.key), group: a.group,
    description: hasRecord(ctx.resource, a.needs) ? label(t, `flows.action.${a.key}.hint`, "") || undefined : t("flows.needs", { what: t(`flows.resource.${a.needs}` as Key) }) }));
  const params = s.params ?? {};
  const setParam = (k: string, v: unknown) => onChange({ ...s, params: { ...params, [k]: v } });
  return (
    <div className="space-y-3">
      <Picker value={s.action ?? ""} options={options} placeholder={t("flows.choose_action")} groupLabel={(g) => label(t, `flows.category.${g}`, humanize(g))}
        onChange={(v) => onChange({ ...s, action: v, params: {} })} />
      {def && !hasRecord(ctx.resource, def.needs) && <p className="text-xs text-danger">{t("flows.needs", { what: t(`flows.resource.${def.needs}` as Key) })}</p>}
      {def?.params.map((p) => (
        <ParamInput key={p.key} p={p} def={def} value={params[p.key]} fields={ctx.fields} onChange={(v) => setParam(p.key, v)} />
      ))}
    </div>
  );
}

function ParamInput({ p, def, value, fields, onChange }: { p: Param; def: ActionDef; value: unknown; fields: Field[]; onChange: (v: unknown) => void }) {
  const { t } = useI18n();
  const name = label(t, `flows.param.${p.key}`, humanize(p.key));
  const hint = label(t, `flows.param.${def.key}.${p.key}.hint`, "") || undefined;
  const insert = (path: string) => onChange(`${typeof value === "string" ? value : ""}{{${path}}}`);
  const vars = <VariablePicker fields={fields} onPick={p.type === "tags" ? (path) => onChange([...((value as string[]) ?? []), `{{${path}}}`]) : insert} />;
  let input: ReactNode;
  switch (p.type) {
    case "textarea":
      input = <Textarea rows={3} value={String(value ?? "")} onChange={(e) => onChange(e.target.value)} />;
      break;
    case "tags":
      input = <TagsInput value={(value as string[]) ?? []} onChange={onChange} />;
      break;
    case "select":
      input = (
        <Select value={String(value ?? "")} onChange={(e) => onChange(e.target.value)}>
          <option value="">{t("flows.choose")}</option>
          {p.options?.map((o) => <option key={o} value={o}>{label(t, `flows.opt.${o}`, humanize(o))}</option>)}
        </Select>
      );
      break;
    case "boolean":
      return <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={value === true} onChange={(e) => onChange(e.target.checked)} />{name}</label>;
    case "number":
      input = <Input type="text" inputMode="decimal" value={String(value ?? "")} onChange={(e) => onChange(e.target.value)} />;
      break;
    default:
      input = <Input type={p.type === "url" ? "url" : "text"} dir={p.type === "url" || p.type === "id" ? "ltr" : undefined} value={String(value ?? "")} onChange={(e) => onChange(e.target.value)} />;
  }
  return (
    <FormField label={<span className="flex items-center justify-between gap-2">{name}{p.type !== "select" && vars}</span>} hint={hint} optional={!p.required}>
      {input}
    </FormField>
  );
}

function VariablePicker({ fields, onPick }: { fields: Field[]; onPick: (path: string) => void }) {
  const { t } = useI18n();
  const [q, setQ] = useState("");
  const shown = useMemo(() => fields.filter((f) => `${f.path} ${fieldLabel(t, f.path)}`.toLowerCase().includes(q.toLowerCase())), [fields, q, t]);
  return (
    <MenuButton label={<span className="inline-flex items-center gap-1 text-xs font-normal text-brand"><Braces className="size-3.5" />{t("flows.insert_variable")}</span>}>
      {(close) => (
        <div className="w-72">
          <Input autoFocus placeholder={t("flows.search_variables")} value={q} onChange={(e) => setQ(e.target.value)} className="mb-1" />
          <div className="max-h-64 overflow-y-auto">
            {shown.map((f) => (
              <button key={f.path} type="button" role="menuitem" className="block w-full rounded-lg px-2 py-1.5 text-start text-sm hover:bg-muted"
                onClick={() => { close(); onPick(f.path); }}>
                <span className="block">{fieldLabel(t, f.path)}</span>
                <span className="block font-mono text-[11px] text-ink-muted" dir="ltr">{`{{${f.path}}}`}</span>
              </button>
            ))}
            {shown.length === 0 && <p className="px-2 py-1.5 text-sm text-ink-muted">{t("flows.no_variables")}</p>}
          </div>
        </div>
      )}
    </MenuButton>
  );
}

// ---------- tests and runs ----------

const recordPaths: Record<string, { path: string; label: (x: Record<string, unknown>) => string }> = {
  order: { path: "/orders?limit=25", label: (x) => `${x.name} · ${x.total ?? ""} ${x.currency ?? ""}` },
  product: { path: "/products?limit=25", label: (x) => String(x.title) },
  customer: { path: "/customers?limit=25", label: (x) => String(x.display_name || x.email || x.phone || x.id) },
};

function TestDialog({ w, catalog, onClose }: { w: Workflow; catalog: Catalog; onClose: () => void }) {
  const { t } = useI18n();
  const { id } = useStore();
  const resource = runResource(catalog, w.definition.trigger);
  const recent = recordPaths[resource];
  const records = useQuery({ queryKey: ["store", id, "workflow-test-records", resource], enabled: !!id && !!recent,
    queryFn: () => api<{ data: Record<string, unknown>[] }>(storePath(id!, recent!.path)).then((r) => r.data) });
  const [record, setRecord] = useState("");
  const [runId, setRunId] = useState("");
  const run = useMutation({
    mutationFn: () => api<{ run_ids: string[] }>(storePath(id!, `/workflows/${w.id}/test`), { method: "POST",
      body: resource ? { resource, ids: [record] } : { resource: "none", ids: [] } }),
    onSuccess: (r) => setRunId(r.run_ids[0] ?? ""),
  });
  return (
    <Modal open title={t("flows.test")} size={runId ? "full" : "md"} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("flows.close")}</Button>
        {!runId && <Button variant="primary" loading={run.isPending} disabled={!!resource && !record} onClick={() => run.mutate()}><FlaskConical className="size-4" />{t("flows.run_test")}</Button>}</>}>
      {runId ? <RunDetail runId={runId} /> : <>
        <p className="text-sm text-ink-muted">{t("flows.test_hint")}</p>
        {run.error && <Banner tone="critical">{run.error.message}</Banner>}
        {resource && (recent ? (
          <FormField label={t(`flows.resource.${resource}` as Key)}>
            {records.isPending ? <Skeleton lines={1} /> : (
              <Select value={record} onChange={(e) => setRecord(e.target.value)}>
                <option value="">{t("flows.choose")}</option>
                {records.data?.map((x) => <option key={String(x.id)} value={String(x.id)}>{recent.label(x)}</option>)}
              </Select>
            )}
          </FormField>
        ) : (
          <FormField label={t("flows.record_id", { what: t(`flows.resource.${resource}` as Key) })}>
            <Input dir="ltr" value={record} onChange={(e) => setRecord(e.target.value.trim())} placeholder="00000000-0000-0000-0000-000000000000" />
          </FormField>
        ))}
      </>}
    </Modal>
  );
}

function RunHistory({ workflowId }: { workflowId: string }) {
  const { t, relative, date } = useI18n();
  const { id } = useStore();
  const [status, setStatus] = useState("");
  const [open, setOpen] = useState("");
  const runs = useQuery({ queryKey: ["store", id, "workflow-runs", workflowId, status], enabled: !!id, refetchInterval: 10_000,
    queryFn: () => api<{ data: Run[] }>(storePath(id!, `/workflows/${workflowId}/runs?limit=100${status ? `&status=${status}` : ""}`)).then((r) => r.data) });
  return (
    <Card title={t("flows.tab.runs")} description={t("flows.runs_hint")}>
      <SegmentedViews className="mb-4" label={t("flows.tab.runs")} value={status} onChange={setStatus}
        items={["", "failed", "waiting", "succeeded"].map((s) => ({ value: s, label: s ? t(`flows.run.${s}` as Key) : t("flows.all") }))} />
      {runs.isError ? <ErrorState error={runs.error} retry={() => runs.refetch()} /> : !runs.data ? <Skeleton lines={5} /> : runs.data.length === 0 ? (
        <EmptyState icon={<History className="size-6" />} title={t("flows.no_runs")} body={t("flows.no_runs_body")} />
      ) : (
        <div className="-mx-5 overflow-x-auto">
          <table className="data-table w-full text-sm">
            <tbody>
              {runs.data.map((r) => (
                <tr key={r.id} className="cursor-pointer border-t border-line hover:bg-muted/50" onClick={() => setOpen(r.id)}>
                  <td className="px-5 py-2.5"><RunBadge r={r} /></td>
                  <td className="px-3 py-2.5 text-ink-muted">{r.resource_type && r.resource_type !== "none" ? t(`flows.resource.${r.resource_type}` as Key) : triggerLabel(t, r.trigger)}</td>
                  <td className="px-3 py-2.5 text-ink-muted">{t("flows.version", { n: r.version_number })}</td>
                  <td className="max-w-xs truncate px-3 py-2.5 text-danger">{r.error ?? ""}</td>
                  <td className="px-5 py-2.5 text-end text-ink-muted" title={date(r.started_at, { dateStyle: "medium", timeStyle: "medium" })}>{relative(r.started_at)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {open && <Modal open size="full" title={t("flows.run_detail")} onClose={() => setOpen("")}><RunDetail runId={open} /></Modal>}
    </Card>
  );
}

const stepStatusIcon = (s: RunStep["status"]) =>
  s === "succeeded" ? <CircleCheck className="size-4 text-success" /> : s === "failed" ? <CircleX className="size-4 text-danger" />
    : s === "waiting" ? <Clock className="size-4 text-info" /> : <CircleDashed className="size-4 text-ink-muted" />;

export function RunDetail({ runId }: { runId: string }) {
  const { t, date } = useI18n();
  const { id, handle } = useStore();
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["store", id, "workflow-run", runId], enabled: !!id,
    queryFn: () => api<Run>(storePath(id!, `/workflow-runs/${runId}`)),
    refetchInterval: (query) => (query.state.data?.status === "running" || !query.state.data ? 1500 : false) });
  const cancel = useMutation({
    mutationFn: () => api(storePath(id!, `/workflow-runs/${runId}/cancel`), { method: "POST" }),
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["store", id, "workflow-run", runId] }); void qc.invalidateQueries({ queryKey: ["store", id, "workflow-runs"] }); },
  });
  if (q.isError) return <ErrorState error={q.error} retry={() => q.refetch()} />;
  const r = q.data;
  if (!r) return <Skeleton lines={6} />;
  const what = t(`flows.resource.${r.resource_type}` as Key);
  const cls = "text-brand hover:underline";
  const link = r.resource_type === "order" ? <Link to="/store/$handle/orders/$orderId" params={{ handle, orderId: r.resource_id }} className={cls}>{t("flows.open_record", { what })}</Link>
    : r.resource_type === "product" ? <Link to="/store/$handle/products/$productId" params={{ handle, productId: r.resource_id }} className={cls}>{t("flows.open_record", { what })}</Link>
      : r.resource_type === "customer" ? <Link to="/store/$handle/customers/$customerId" params={{ handle, customerId: r.resource_id }} className={cls}>{t("flows.open_record", { what })}</Link> : null;
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center gap-3 text-sm">
        <RunBadge r={r} />
        <span className="text-ink-muted">{date(r.started_at, { dateStyle: "medium", timeStyle: "medium" })}</span>
        <span className="text-ink-muted">{t("flows.version", { n: r.version_number })}</span>
        {link}
        {r.depth > 0 && <Badge>{t("flows.started_by_workflow")}</Badge>}
        {(r.status === "waiting" || r.status === "running") && <Button size="sm" variant="critical" loading={cancel.isPending} onClick={() => cancel.mutate()}>{t("flows.cancel_run")}</Button>}
      </div>
      {r.test && <Banner tone="info">{t("flows.test_banner")}</Banner>}
      {r.status === "waiting" && r.wake_at && <Banner tone="info">{t("flows.waiting_until", { at: date(r.wake_at, { dateStyle: "medium", timeStyle: "short" }) })}</Banner>}
      {r.error && <Banner tone="critical">{r.error}</Banner>}
      {r.status === "running" && <p className="text-sm text-ink-muted">{t("flows.running")}</p>}
      <ol className="space-y-2">
        {(r.steps ?? []).map((s) => (
          <li key={s.seq} className="rounded-lg border border-line p-3">
            <div className="flex flex-wrap items-center gap-2 text-sm">
              {stepStatusIcon(s.status)}
              <span className="font-medium">{s.kind === "action" ? actionLabel(t, s.name) : t(`flows.step.${s.kind}` as Key)}</span>
              <span className="font-mono text-[11px] text-ink-muted">{s.step_id}</span>
              <span className="ms-auto text-xs text-ink-muted">{t(`flows.stepstatus.${s.status}` as Key)}</span>
            </div>
            {s.error && <p className="mt-1 text-sm text-danger">{s.error}</p>}
            <div className="mt-2 grid gap-2 md:grid-cols-2">
              <Json title={t("flows.input")} v={s.input} />
              <Json title={t("flows.output")} v={s.output} />
            </div>
          </li>
        ))}
      </ol>
    </div>
  );
}

function Json({ title, v }: { title: string; v: Record<string, unknown> }) {
  if (!v || Object.keys(v).length === 0) return null;
  return (
    <div className="min-w-0">
      <div className="mb-1 text-xs font-medium text-ink-muted">{title}</div>
      <pre dir="ltr" className="max-h-48 overflow-auto rounded-md bg-subtle p-2 text-[12px] leading-5">{JSON.stringify(v, null, 2)}</pre>
    </div>
  );
}
