// Launchpad (specs-v2/57): timed sale events. An event lists changes — the
// theme, prices, which products and collections show, discounts, a menu,
// the password page — applied together at its start and put back at its
// end. The editor builds the changes; the side panel checks the event,
// schedules it, previews the store as it will be, and runs or retries it.
import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowDown, ArrowUp, CalendarClock, Eye, Plus, Rocket, Trash2, X } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { fromLocalInput, toLocalInput } from "../../lib/content";
import type { Ref } from "../../lib/discounts";
import { Badge, Banner, Button, Card, confirmDialog, EmptyState, ErrorState, Field, Input, Page, Select, Skeleton, Textarea, useToast } from "../../components/ui";
import { MenuButton } from "../../components/FilterPill";
import { ResourcePicker } from "../discounts/Pickers";
import type { Key } from "../../locales/en";

type Kind = "theme_publish" | "theme_file" | "products_publish" | "collections_publish" | "prices" | "discounts" | "menu" | "password";
const kinds: Kind[] = ["theme_publish", "prices", "products_publish", "collections_publish", "discounts", "menu", "password", "theme_file"];
type StepStatus = "pending" | "done" | "skipped" | "failed";
type Action = { id?: string; kind: Kind; params: Record<string, any>; start_status?: StepStatus; end_status?: StepStatus; error?: string | null; count?: number };
type Issue = { code: string; message: string; action_id?: string; event_id?: string };
type Status = "draft" | "scheduled" | "running" | "live" | "reverting" | "completed" | "failed" | "cancelled";
export type LaunchEvent = {
  id: string; name: string; starts_at: string; ends_at: string | null; status: Status; failed_phase: "start" | "end" | null; error: string | null;
  started_at: string | null; ended_at: string | null; preflight: { checked_at: string | null; errors: Issue[]; warnings: Issue[] };
  actions: Action[]; refs: Record<string, string>; version: number;
};

const tone = (s: Status) => ({ draft: "neutral", scheduled: "info", running: "warning", live: "success", reverting: "warning", completed: "neutral",
  failed: "critical", cancelled: "neutral" } as const)[s];

const useEvents = (id: string | undefined) => useQuery({ queryKey: ["store", id, "launch-events"], enabled: !!id,
  queryFn: () => api<{ data: LaunchEvent[] }>(storePath(id!, "/launch-events")).then((r) => r.data) });

export function LaunchList() {
  const { t, date, num } = useI18n();
  const { id, handle, can } = useStore();
  const q = useEvents(id);
  const when = (iso: string | null) => (iso ? date(iso, { dateStyle: "medium", timeStyle: "short" }) : "—");
  const create = can("launchpad.manage") && (
    <Link to="/store/$handle/launchpad/new" params={{ handle }}><Button variant="primary"><Plus className="size-4" />{t("lp.new")}</Button></Link>
  );
  return (
    <Page title={t("lp.title")} description={t("lp.description")} actions={create}>
      {q.isError ? <ErrorState error={q.error} /> : q.isPending ? <Card><Skeleton lines={4} /></Card> : q.data.length === 0 ? (
        <Card><EmptyState icon={<Rocket className="size-6" />} title={t("lp.empty_title")} body={t("lp.empty_body")} action={create || undefined} /></Card>
      ) : (
        <Card className="overflow-x-auto p-0">
          <table className="w-full min-w-[640px] text-sm">
            <thead className="bg-subtle text-ink-muted"><tr>
              <th className="px-4 py-2 text-start font-medium">{t("lp.col.event")}</th>
              <th className="px-4 py-2 text-start font-medium">{t("lp.col.status")}</th>
              <th className="px-4 py-2 text-start font-medium">{t("lp.col.starts")}</th>
              <th className="px-4 py-2 text-start font-medium">{t("lp.col.ends")}</th>
              <th className="px-4 py-2 text-end font-medium">{t("lp.col.changes")}</th>
            </tr></thead>
            <tbody className="divide-y divide-line">
              {q.data.map((e) => (
                <tr key={e.id} className="hover:bg-subtle/60">
                  <td className="px-4 py-2.5"><Link to="/store/$handle/launchpad/$eventId" params={{ handle, eventId: e.id }} className="font-medium hover:underline">{e.name}</Link></td>
                  <td className="px-4 py-2.5"><Badge tone={tone(e.status)}>{t(`lp.status.${e.status}` as Key)}</Badge></td>
                  <td className="px-4 py-2.5">{when(e.starts_at)}</td>
                  <td className="px-4 py-2.5">{e.ends_at ? when(e.ends_at) : t("lp.no_end")}</td>
                  <td className="px-4 py-2.5 text-end num">{num(e.actions.length)}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </Card>
      )}
      <p className="mt-3 text-xs text-ink-muted">{t("lp.list_hint")}</p>
    </Page>
  );
}

type Form = { name: string; starts_at: string; ends: boolean; ends_at: string; actions: Action[] };
const blank = (): Form => ({ name: "", starts_at: "", ends: true, ends_at: "", actions: [] });
const formOf = (e: LaunchEvent): Form => ({ name: e.name, starts_at: toLocalInput(e.starts_at), ends: !!e.ends_at, ends_at: toLocalInput(e.ends_at),
  actions: e.actions.map((a) => ({ ...a, params: a.params ?? {} })) });

const defaults: Record<Kind, () => Record<string, any>> = {
  theme_publish: () => ({ theme_id: "" }),
  theme_file: () => ({ theme_id: null, path: "templates/index.json", content: "" }),
  products_publish: () => ({ ids: [], publish: true }),
  collections_publish: () => ({ ids: [], publish: true }),
  prices: () => ({ mode: "percent", collection_id: null, product_ids: [], percent: "20", compare_at: "original" }),
  discounts: () => ({ ids: [], active: true }),
  menu: () => ({ menu_id: "", items: [] }),
  password: () => ({ enabled: false }),
};

export function LaunchEditor() {
  const { t, date } = useI18n();
  const { id, handle, can } = useStore();
  const { eventId } = useParams({ strict: false }) as { eventId?: string };
  const isNew = !eventId;
  const qc = useQueryClient();
  const toast = useToast();
  const navigate = useNavigate();
  const key = ["store", id, "launch-events", eventId];
  const q = useQuery({ queryKey: key, enabled: !!id && !isNew, queryFn: () => api<LaunchEvent>(storePath(id!, `/launch-events/${eventId}`)),
    refetchInterval: (query) => (["running", "reverting"].includes(query.state.data?.status ?? "") ? 2000 : false) });
  const ev = q.data;
  const [f, setF] = useState<Form>(blank);
  const [saved, setSaved] = useState<Form>(blank);
  const [refs, setRefs] = useState<Record<string, string>>({});
  useEffect(() => { if (ev) { const v = formOf(ev); setF(v); setSaved(v); setRefs((r) => ({ ...r, ...ev.refs })); } }, [ev]);
  const dirty = useMemo(() => JSON.stringify(f) !== JSON.stringify(saved), [f, saved]);
  const manage = can("launchpad.manage");
  const editable = manage && (isNew || ["draft", "scheduled", "failed"].includes(ev?.status ?? "") && !(ev?.status === "failed" && ev?.failed_phase === "end"));
  const liveEdit = manage && ev?.status === "live";
  const body = () => ({
    name: f.name, starts_at: fromLocalInput(f.starts_at), ends_at: f.ends ? fromLocalInput(f.ends_at) : null, version: ev?.version ?? 0,
    actions: f.actions.map((a) => ({ kind: a.kind, params: a.params })),
  });
  const done = (v: LaunchEvent, msg?: string) => {
    qc.setQueryData(["store", id, "launch-events", v.id], v);
    void qc.invalidateQueries({ queryKey: ["store", id, "launch-events"], exact: true });
    const form = formOf(v);
    setF(form); setSaved(form); setRefs((r) => ({ ...r, ...v.refs }));
    if (msg) toast(msg);
  };
  const save = useMutation({
    mutationFn: () => isNew ? api<LaunchEvent>(storePath(id!, "/launch-events"), { body: body() })
      : api<LaunchEvent>(storePath(id!, `/launch-events/${eventId}`), { method: "PUT", body: body() }),
    onSuccess: (v) => {
      done(v, t("common.saved"));
      if (isNew) navigate({ to: "/store/$handle/launchpad/$eventId", params: { handle, eventId: v.id }, replace: true });
    },
  });
  const act = useMutation({
    mutationFn: (path: string) => api<LaunchEvent>(storePath(id!, `/launch-events/${eventId}${path}`), { method: "POST" }),
    onSuccess: (v) => done(v),
    onError: () => void q.refetch(), // a refused check is kept on the event
  });
  const preview = useMutation({
    mutationFn: () => api<{ url: string }>(storePath(id!, `/launch-events/${eventId}/preview`), { method: "POST" }),
    onSuccess: (p) => window.open(p.url, "_blank", "noopener"),
    onError: (e) => toast((e as Error).message, true),
  });
  const del = useMutation({
    mutationFn: () => api(storePath(id!, `/launch-events/${eventId}`), { method: "DELETE" }),
    onSuccess: () => { void qc.invalidateQueries({ queryKey: ["store", id, "launch-events"] }); navigate({ to: "/store/$handle/launchpad", params: { handle } }); },
    onError: (e) => toast((e as Error).message, true),
  });
  const back = <Link to="/store/$handle/launchpad" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-stone-200" aria-label={t("lp.title")}>←</Link>;
  if (!isNew && q.isError) return <Page title={t("lp.title")} back={back}><ErrorState error={q.error} /></Page>;
  if (!isNew && !ev) return <Page title="…" back={back}><Card><Skeleton lines={6} /></Card></Page>;
  const err = save.error ?? act.error;
  const errorsFor = (i: number) => err instanceof ApiError ? err.errors.filter((x) => x.field?.startsWith(`actions[${i}]`)).map((x) => x.message) : [];
  const fieldMsg = (name: string) => err instanceof ApiError ? err.errors.find((x) => x.field === name)?.message : undefined;
  const setAction = (i: number, a: Action) => setF((x) => ({ ...x, actions: x.actions.map((y, j) => (j === i ? a : y)) }));
  const move = (i: number, d: number) => setF((x) => {
    const list = [...x.actions];
    [list[i], list[i + d]] = [list[i + d], list[i]];
    return { ...x, actions: list };
  });
  const status = ev?.status;
  const when = (iso: string | null) => (iso ? date(iso, { dateStyle: "medium", timeStyle: "short" }) : "—");
  const busy = act.isPending || save.isPending;
  const failedStep = ev?.actions.find((a) => (ev.failed_phase === "end" ? a.end_status : a.start_status) === "failed");
  return (
    <Page title={isNew ? t("lp.new") : ev!.name} back={back}
      actions={!isNew && manage && ["draft", "scheduled", "completed", "cancelled"].concat(ev?.failed_phase === "start" ? ["failed"] : []).includes(status ?? "") && (
        <Button variant="plain" aria-label={t("common.delete")} onClick={async () => {
          if (await confirmDialog({ title: t("lp.delete_title"), body: t("lp.delete_body"), tone: "critical", confirmLabel: t("common.delete") })) del.mutate();
        }}><Trash2 className="size-4" /></Button>
      )}>
      {err && !(err instanceof ApiError && err.errors.length) && <div className="mb-4"><Banner tone="critical">{err.message}</Banner></div>}
      <div className="grid gap-5 lg:grid-cols-3">
        <div className="space-y-5 lg:col-span-2">
          <Card title={t("lp.event")}>
            <div className="space-y-4">
              <Field label={t("lp.name")} hint={t("lp.name_hint")} error={fieldMsg("name")}>
                <Input disabled={!editable && !liveEdit} value={f.name} maxLength={255} onChange={(e) => setF({ ...f, name: e.target.value })} />
              </Field>
              <div className="grid gap-3 sm:grid-cols-2">
                <Field label={t("lp.starts_at")} error={fieldMsg("starts_at")}>
                  <Input type="datetime-local" disabled={!editable} value={f.starts_at} onChange={(e) => setF({ ...f, starts_at: e.target.value })} />
                </Field>
                <Field label={t("lp.ends_at")} error={fieldMsg("ends_at")}>
                  {f.ends
                    ? <Input type="datetime-local" disabled={!editable && !liveEdit} value={f.ends_at} onChange={(e) => setF({ ...f, ends_at: e.target.value })} />
                    : <p className="py-2 text-sm text-ink-muted">{t("lp.no_end")}</p>}
                </Field>
              </div>
              <label className="flex items-center gap-2 text-sm">
                <input type="checkbox" disabled={!editable && !liveEdit} checked={f.ends} onChange={(e) => setF({ ...f, ends: e.target.checked })} />
                {t("lp.ends_toggle")}
              </label>
              <p className="text-xs text-ink-muted">{f.ends ? t("lp.ends_hint") : t("lp.no_end_hint")}</p>
            </div>
          </Card>
          <Card title={t("lp.changes")} actions={editable && f.actions.length < 50 && (
            <MenuButton label={<span className="inline-flex items-center gap-1 text-sm font-medium"><Plus className="size-4" />{t("lp.add_change")}</span>}>
              {(close) => kinds.map((k) => (
                <button key={k} type="button" role="menuitem" className="block w-full rounded-lg px-2 py-1.5 text-start text-sm hover:bg-stone-50"
                  onClick={() => { close(); setF((x) => ({ ...x, actions: [...x.actions, { kind: k, params: defaults[k]() }] })); }}>{t(`lp.kind.${k}` as Key)}</button>
              ))}
            </MenuButton>
          )}>
            {f.actions.length === 0 ? <p className="text-sm text-ink-muted">{t("lp.no_changes")}</p> : (
              <ol className="space-y-3">
                {f.actions.map((a, i) => (
                  <li key={a.id ?? `new-${i}`} className="rounded-lg border border-line p-3">
                    <div className="mb-3 flex items-center gap-2">
                      <span className="flex size-6 items-center justify-center rounded-full bg-subtle text-xs font-medium">{i + 1}</span>
                      <span className="flex-1 text-sm font-medium">{t(`lp.kind.${a.kind}` as Key)}</span>
                      {a.start_status && status !== "draft" && <StepBadge a={a} phase={ev?.failed_phase === "end" || ["reverting", "completed"].includes(status ?? "") ? "end" : "start"} />}
                      {editable && <>
                        <Button variant="plain" aria-label={t("lp.move_up")} disabled={i === 0} onClick={() => move(i, -1)}><ArrowUp className="size-4" /></Button>
                        <Button variant="plain" aria-label={t("lp.move_down")} disabled={i === f.actions.length - 1} onClick={() => move(i, 1)}><ArrowDown className="size-4" /></Button>
                        <Button variant="plain" aria-label={t("common.remove")} onClick={() => setF((x) => ({ ...x, actions: x.actions.filter((_, j) => j !== i) }))}><X className="size-4" /></Button>
                      </>}
                    </div>
                    <ActionForm a={a} disabled={!editable} refs={refs} addRefs={(r) => setRefs((x) => ({ ...x, ...r }))} onChange={(v) => setAction(i, v)} />
                    {errorsFor(i).map((m) => <p key={m} className="mt-2 text-sm text-red-700">{m}</p>)}
                    {a.error && <p className="mt-2 text-sm text-red-700">{a.error}</p>}
                  </li>
                ))}
              </ol>
            )}
            <p className="mt-3 text-xs text-ink-muted">{t("lp.changes_hint")}</p>
          </Card>
          {(editable || liveEdit) && (
            <div className="flex justify-end">
              <Button variant="primary" loading={save.isPending} disabled={!dirty && !isNew} onClick={() => save.mutate()}>{t("common.save")}</Button>
            </div>
          )}
        </div>
        {!isNew && ev && (
          <div className="space-y-5">
            <Card title={t("lp.status_title")}>
              <div className="space-y-3 text-sm">
                <div className="flex items-center gap-2"><Badge tone={tone(ev.status)}>{t(`lp.status.${ev.status}` as Key)}</Badge>
                  {ev.status === "failed" && ev.failed_phase && <span className="text-ink-muted">{t(`lp.failed_${ev.failed_phase}` as Key)}</span>}</div>
                <dl className="grid grid-cols-[auto,1fr] gap-x-3 gap-y-1">
                  <dt className="text-ink-muted">{t("lp.starts_at")}</dt><dd>{when(ev.starts_at)}</dd>
                  <dt className="text-ink-muted">{t("lp.ends_at")}</dt><dd>{ev.ends_at ? when(ev.ends_at) : t("lp.no_end")}</dd>
                  {ev.started_at && <><dt className="text-ink-muted">{t("lp.started")}</dt><dd>{when(ev.started_at)}</dd></>}
                  {ev.ended_at && <><dt className="text-ink-muted">{t("lp.ended")}</dt><dd>{when(ev.ended_at)}</dd></>}
                </dl>
                {ev.error && <Banner tone="critical">{ev.error}</Banner>}
                {manage && dirty && <Banner tone="warning">{t("lp.save_first")}</Banner>}
                {manage && !dirty && (
                  <div className="flex flex-wrap gap-2">
                    {["draft", "scheduled"].includes(ev.status) && <Button loading={busy} onClick={() => act.mutate("/check")}>{t("lp.check")}</Button>}
                    {ev.status === "draft" && <Button variant="primary" loading={busy} onClick={() => act.mutate("/schedule")}><CalendarClock className="size-4" />{t("lp.schedule")}</Button>}
                    {ev.status === "scheduled" && <Button loading={busy} onClick={() => act.mutate("/unschedule")}>{t("lp.unschedule")}</Button>}
                    {["draft", "scheduled", "failed"].includes(ev.status) && ev.failed_phase !== "end" && (
                      <Button variant="plain" loading={preview.isPending} onClick={() => preview.mutate()}><Eye className="size-4" />{t("lp.preview")}</Button>)}
                    {["draft", "scheduled"].includes(ev.status) && <Button loading={busy} onClick={async () => {
                      if (await confirmDialog({ title: t("lp.start_title"), body: t("lp.start_body"), confirmLabel: t("lp.start_now") })) act.mutate("/start");
                    }}><Rocket className="size-4" />{t("lp.start_now")}</Button>}
                    {ev.status === "live" && <Button loading={busy} onClick={async () => {
                      if (await confirmDialog({ title: t("lp.end_title"), body: t("lp.end_body"), confirmLabel: t("lp.end_now") })) act.mutate("/end");
                    }}>{t("lp.end_now")}</Button>}
                    {ev.status === "failed" && <Button variant="primary" loading={busy} onClick={() => act.mutate("/retry")}>{t("lp.retry")}</Button>}
                    {ev.status === "failed" && failedStep?.id && <Button loading={busy} onClick={() => act.mutate(`/actions/${failedStep.id}/skip`)}>{t("lp.skip_step")}</Button>}
                  </div>
                )}
                <p className="text-xs text-ink-muted">{t(`lp.explain.${ev.status}` as Key)}</p>
              </div>
            </Card>
            <Card title={t("lp.check_title")}>
              {!ev.preflight.checked_at ? <p className="text-sm text-ink-muted">{t("lp.not_checked")}</p> : (
                <div className="space-y-2 text-sm">
                  <p className="text-xs text-ink-muted">{t("lp.checked_at", { date: when(ev.preflight.checked_at) })}</p>
                  {ev.preflight.errors.length === 0 && ev.preflight.warnings.length === 0 && <Banner tone="success">{t("lp.check_ok")}</Banner>}
                  {ev.preflight.errors.map((x, i) => <Banner key={`e${i}`} tone="critical">{stepLabel(ev, x, t)}{x.message}</Banner>)}
                  {ev.preflight.warnings.map((x, i) => <Banner key={`w${i}`} tone="warning">{x.message}</Banner>)}
                </div>
              )}
            </Card>
          </div>
        )}
      </div>
    </Page>
  );
}

function stepLabel(ev: LaunchEvent, x: Issue, t: ReturnType<typeof useI18n>["t"]) {
  const i = ev.actions.findIndex((a) => a.id === x.action_id);
  return i < 0 ? "" : `${t("lp.step", { n: i + 1 })} `;
}

function StepBadge({ a, phase }: { a: Action; phase: "start" | "end" }) {
  const { t } = useI18n();
  const s = (phase === "end" ? a.end_status : a.start_status) ?? "pending";
  const tn = ({ pending: "neutral", done: "success", skipped: "neutral", failed: "critical" } as const)[s];
  return <Badge tone={tn}>{t(`lp.step_status.${s}` as Key)}</Badge>;
}

type Theme = { id: string; name: string; role: string };
type Named = { id: string; title: string };

function ActionForm({ a, disabled, refs, addRefs, onChange }: {
  a: Action; disabled: boolean; refs: Record<string, string>; addRefs: (r: Record<string, string>) => void; onChange: (a: Action) => void;
}) {
  const { t, money } = useI18n();
  const { id, summary } = useStore();
  const cur = summary.data?.currency ?? "QAR";
  const p = a.params;
  const set = (patch: Record<string, any>) => onChange({ ...a, params: { ...p, ...patch } });
  const asRefs = (list: string[] = []): Ref[] => list.map((x) => ({ id: x, title: refs[x] ?? "…" }));
  const pick = (v: Ref[]) => { addRefs(Object.fromEntries(v.map((r) => [r.id, r.title]))); return v.map((r) => r.id); };
  const themes = useQuery({ queryKey: ["store", id, "themes"], enabled: !!id && (a.kind === "theme_publish" || a.kind === "theme_file"),
    queryFn: () => api<{ data: Theme[] }>(storePath(id!, "/themes")).then((r) => r.data) });
  const discounts = useQuery({ queryKey: ["store", id, "discounts", "launch"], enabled: !!id && a.kind === "discounts",
    queryFn: () => api<{ data: Named[] }>(storePath(id!, "/discounts?limit=250")).then((r) => r.data) });
  const menus = useQuery({ queryKey: ["store", id, "menus"], enabled: !!id && a.kind === "menu",
    queryFn: () => api<{ data: (Named & { items: unknown[] })[] }>(storePath(id!, "/menus")).then((r) => r.data) });
  const [variantProduct, setVariantProduct] = useState<Ref[]>([]);
  const productVariants = useQuery({ queryKey: ["store", id, "products", variantProduct[0]?.id, "launch-variants"], enabled: !!id && !!variantProduct[0],
    queryFn: () => api<{ title: string; variants: { id: string; title: string; price: string; compare_at_price: string | null }[] }>(storePath(id!, `/products/${variantProduct[0].id}`)) });
  useEffect(() => {
    const pv = productVariants.data;
    if (!pv || a.kind !== "prices") return;
    const have = new Set((p.changes ?? []).map((c: any) => c.variant_id));
    const added = pv.variants.filter((v) => !have.has(v.id));
    if (!added.length) return;
    addRefs(Object.fromEntries(added.map((v) => [v.id, v.title === "Default Title" ? pv.title : `${pv.title} — ${v.title}`])));
    set({ changes: [...(p.changes ?? []), ...added.map((v) => ({ variant_id: v.id, price: v.price, compare_at_price: v.compare_at_price ?? "" }))] });
    setVariantProduct([]);
  }, [productVariants.data]);

  switch (a.kind) {
    case "theme_publish":
      return (
        <Field label={t("lp.theme")} hint={t("lp.theme_hint")}>
          <Select disabled={disabled} value={p.theme_id} onChange={(e) => set({ theme_id: e.target.value })}>
            <option value="" disabled>{t("lp.choose_theme")}</option>
            {(themes.data ?? []).filter((th) => th.role !== "development").map((th) => <option key={th.id} value={th.id}>{th.name}{th.role === "main" ? ` (${t("lp.live")})` : ""}</option>)}
          </Select>
        </Field>
      );
    case "theme_file":
      return (
        <div className="space-y-3">
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label={t("lp.theme")}>
              <Select disabled={disabled} value={p.theme_id ?? ""} onChange={(e) => set({ theme_id: e.target.value || null })}>
                <option value="">{t("lp.live_at_start")}</option>
                {(themes.data ?? []).filter((th) => th.role !== "development").map((th) => <option key={th.id} value={th.id}>{th.name}</option>)}
              </Select>
            </Field>
            <Field label={t("lp.file_path")} hint={t("lp.file_path_hint")}><Input dir="ltr" disabled={disabled} value={p.path} onChange={(e) => set({ path: e.target.value })} /></Field>
          </div>
          <Field label={t("lp.file_content")} hint={t("lp.file_content_hint")}>
            <Textarea dir="ltr" rows={8} className="font-mono text-xs" disabled={disabled} value={p.content} onChange={(e) => set({ content: e.target.value })} />
          </Field>
        </div>
      );
    case "products_publish":
    case "collections_publish":
      return (
        <div className="space-y-3">
          <div className="flex gap-4 text-sm">
            <label className="flex items-center gap-2"><input type="radio" disabled={disabled} checked={p.publish} onChange={() => set({ publish: true })} />{t("lp.publish_show")}</label>
            <label className="flex items-center gap-2"><input type="radio" disabled={disabled} checked={!p.publish} onChange={() => set({ publish: false })} />{t("lp.publish_hide")}</label>
          </div>
          <ResourcePicker kind={a.kind === "products_publish" ? "product" : "collection"} disabled={disabled} value={asRefs(p.ids)} onChange={(v) => set({ ids: pick(v) })} />
          <p className="text-xs text-ink-muted">{t("lp.publish_hint")}</p>
        </div>
      );
    case "prices":
      return (
        <div className="space-y-3">
          <Select disabled={disabled} value={p.mode} onChange={(e) => set(e.target.value === "percent" ? { mode: "percent", percent: "20", compare_at: "original", changes: undefined } : { mode: "variants", changes: [], collection_id: null, product_ids: [] })}>
            <option value="percent">{t("lp.prices.percent")}</option>
            <option value="variants">{t("lp.prices.variants")}</option>
          </Select>
          {p.mode === "percent" ? (
            <>
              <div className="flex gap-4 text-sm">
                <label className="flex items-center gap-2"><input type="radio" disabled={disabled} checked={p.collection_id !== null && p.collection_id !== undefined} onChange={() => set({ collection_id: "", product_ids: [] })} />{t("lp.prices.of_collection")}</label>
                <label className="flex items-center gap-2"><input type="radio" disabled={disabled} checked={p.collection_id === null || p.collection_id === undefined} onChange={() => set({ collection_id: null })} />{t("lp.prices.of_products")}</label>
              </div>
              {p.collection_id !== null && p.collection_id !== undefined
                ? <ResourcePicker kind="collection" disabled={disabled} value={p.collection_id ? asRefs([p.collection_id]) : []} onChange={(v) => set({ collection_id: pick(v.slice(-1))[0] ?? "" })} />
                : <ResourcePicker kind="product" disabled={disabled} value={asRefs(p.product_ids)} onChange={(v) => set({ product_ids: pick(v) })} />}
              <div className="grid gap-3 sm:grid-cols-2">
                <Field label={t("lp.prices.percent_off")}><Input inputMode="decimal" dir="ltr" disabled={disabled} value={p.percent} onChange={(e) => set({ percent: e.target.value })} /></Field>
                <Field label={t("lp.prices.compare_at")}>
                  <Select disabled={disabled} value={p.compare_at} onChange={(e) => set({ compare_at: e.target.value })}>
                    {["original", "keep", "clear"].map((k) => <option key={k} value={k}>{t(`lp.prices.compare.${k}` as Key)}</option>)}
                  </Select>
                </Field>
              </div>
            </>
          ) : (
            <>
              {!disabled && <Field label={t("lp.prices.add_product")} hint={t("lp.prices.add_product_hint")}>
                <ResourcePicker kind="product" value={variantProduct} onChange={(v) => setVariantProduct(v.slice(-1))} />
              </Field>}
              {(p.changes ?? []).length > 0 && (
                <div className="overflow-x-auto">
                  <table className="w-full min-w-[480px] text-sm">
                    <thead className="text-ink-muted"><tr>
                      <th className="py-1 text-start font-medium">{t("lp.prices.variant")}</th>
                      <th className="py-1 text-start font-medium">{t("lp.prices.new_price", { currency: cur })}</th>
                      <th className="py-1 text-start font-medium">{t("lp.prices.new_compare", { currency: cur })}</th>
                      <th />
                    </tr></thead>
                    <tbody className="divide-y divide-line">
                      {(p.changes as any[]).map((c, i) => (
                        <tr key={c.variant_id}>
                          <td className="py-1.5 pe-2">{refs[c.variant_id] ?? "…"}</td>
                          <td className="py-1.5 pe-2"><Input inputMode="decimal" dir="ltr" disabled={disabled} value={c.price}
                            onChange={(e) => set({ changes: p.changes.map((x: any, j: number) => (j === i ? { ...x, price: e.target.value } : x)) })} /></td>
                          <td className="py-1.5 pe-2"><Input inputMode="decimal" dir="ltr" disabled={disabled} value={c.compare_at_price ?? ""} placeholder={t("lp.prices.keep")}
                            onChange={(e) => set({ changes: p.changes.map((x: any, j: number) => (j === i ? { ...x, compare_at_price: e.target.value } : x)) })} /></td>
                          <td className="py-1.5">{!disabled && <Button variant="plain" aria-label={t("common.remove")}
                            onClick={() => set({ changes: p.changes.filter((_: any, j: number) => j !== i) })}><X className="size-4" /></Button>}</td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </>
          )}
          <p className="text-xs text-ink-muted">{t("lp.prices.hint", { example: money(100, cur) })}</p>
        </div>
      );
    case "discounts":
      return (
        <div className="space-y-3">
          <div className="flex gap-4 text-sm">
            <label className="flex items-center gap-2"><input type="radio" disabled={disabled} checked={p.active} onChange={() => set({ active: true })} />{t("lp.discounts.on")}</label>
            <label className="flex items-center gap-2"><input type="radio" disabled={disabled} checked={!p.active} onChange={() => set({ active: false })} />{t("lp.discounts.off")}</label>
          </div>
          <div className="max-h-56 space-y-1 overflow-y-auto rounded-lg border border-line p-2">
            {discounts.isPending ? <Skeleton lines={2} /> : (discounts.data ?? []).length === 0 ? <p className="text-sm text-ink-muted">{t("lp.discounts.none")}</p> :
              discounts.data!.map((d) => (
                <label key={d.id} className="flex items-center gap-2 text-sm">
                  <input type="checkbox" disabled={disabled} checked={(p.ids ?? []).includes(d.id)}
                    onChange={(e) => set({ ids: e.target.checked ? [...(p.ids ?? []), d.id] : p.ids.filter((x: string) => x !== d.id) })} />
                  {d.title}
                </label>
              ))}
          </div>
          <p className="text-xs text-ink-muted">{t("lp.discounts.hint")}</p>
        </div>
      );
    case "menu":
      return (
        <div className="space-y-3">
          <div className="grid gap-3 sm:grid-cols-2">
            <Field label={t("lp.menu.target")}>
              <Select disabled={disabled} value={p.menu_id} onChange={(e) => set({ menu_id: e.target.value })}>
                <option value="" disabled>{t("lp.menu.choose")}</option>
                {(menus.data ?? []).map((m) => <option key={m.id} value={m.id}>{m.title}</option>)}
              </Select>
            </Field>
            <Field label={t("lp.menu.source")} hint={t("lp.menu.source_hint")}>
              <Select disabled={disabled} value="" onChange={(e) => { const m = menus.data?.find((x) => x.id === e.target.value); if (m) set({ items: m.items }); }}>
                <option value="">{t("lp.menu.pick_source")}</option>
                {(menus.data ?? []).filter((m) => m.id !== p.menu_id).map((m) => <option key={m.id} value={m.id}>{m.title}</option>)}
              </Select>
            </Field>
          </div>
          <p className="text-sm">{t("lp.menu.items", { n: (p.items ?? []).length })}</p>
        </div>
      );
    case "password":
      return (
        <div className="space-y-2 text-sm">
          <label className="flex items-center gap-2"><input type="radio" disabled={disabled} checked={!p.enabled} onChange={() => set({ enabled: false })} />{t("lp.password.open")}</label>
          <label className="flex items-center gap-2"><input type="radio" disabled={disabled} checked={p.enabled} onChange={() => set({ enabled: true })} />{t("lp.password.close")}</label>
          <p className="text-xs text-ink-muted">{t("lp.password.hint")}</p>
        </div>
      );
  }
}
