import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Filter, Plus, Sparkles } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { useSegmentFields, useSegments, type Segment, type SegmentField, type SegmentPreview } from "../../lib/customers";
import { Badge, Banner, Button, Card, confirmDialog, cx, EmptyState, Field, fieldError, Input, Page, Select, Skeleton, Spinner, Textarea, useToast } from "../../components/ui";
import { useDebounced } from "../products/ProductList";
import { Avatar } from "./CustomerList";
import type { Key } from "../../locales/en";

export const segmentName = (s: Segment, t: (k: Key) => string) => (s.default_key ? t(`seg.default.${s.default_key}` as Key) : s.name);

export function SegmentList() {
  const { t, num, relative } = useI18n();
  const { id, handle, can } = useStore();
  const navigate = useNavigate();
  const segments = useSegments(id);
  return (
    <Page title={t("seg.title")} back={<Link to="/store/$handle/customers" params={{ handle }} className="text-sm text-stone-500 hover:text-stone-900">← {t("cust.title")}</Link>}
      actions={can("customers.edit") && <Link to="/store/$handle/customers/segments/$segmentId" params={{ handle, segmentId: "new" }}><Button variant="primary"><Plus className="size-4" />{t("seg.create")}</Button></Link>}>
      <p className="text-sm text-stone-600">{t("seg.intro")}</p>
      {segments.isPending ? <Card><Skeleton lines={5} /></Card> : !segments.data?.length ? (
        <Card><EmptyState icon={<Filter className="size-5" />} title={t("seg.empty")} /></Card>
      ) : (
        <div className="grid gap-3 sm:grid-cols-2">
          {segments.data.map((s) => (
            <button key={s.id} type="button" onClick={() => navigate({ to: "/store/$handle/customers/segments/$segmentId", params: { handle, segmentId: s.id } })}
              className="surface group p-4 text-start transition-colors hover:border-stone-300">
              <div className="flex items-start justify-between gap-2">
                <div className="min-w-0">
                  <div className="truncate font-medium">{segmentName(s, t)}</div>
                  <code className="mt-1 block truncate font-mono text-xs text-stone-500" dir="ltr">{s.query}</code>
                </div>
                {s.default_key && <Badge>{t("seg.default")}</Badge>}
              </div>
              <div className="mt-3 flex items-baseline gap-2">
                <span className="text-2xl font-semibold tracking-tight tabular">{s.count == null ? "—" : num(s.count)}</span>
                <span className="text-xs text-stone-500">{t("seg.customers")}{s.counted_at && ` · ${relative(s.counted_at)}`}</span>
              </div>
            </button>
          ))}
        </div>
      )}
    </Page>
  );
}

// opTokens: how each operator is written in the query language.
const opTokens: Record<string, string> = {
  "=": "=", "!=": "!=", ">": ">", ">=": ">=", "<": "<", "<=": "<=", between: "BETWEEN", contains: "CONTAINS",
  not_contains: "NOT CONTAINS", is_null: "IS NULL", is_not_null: "IS NOT NULL",
};
const quote = (v: string) => `'${v.replace(/'/g, "''")}'`;

function literal(f: SegmentField, v: string) {
  if (["number", "money", "percent", "date", "boolean"].includes(f.type)) return v.trim();
  return quote(v);
}

function Builder({ fields, onAdd }: { fields: SegmentField[]; onAdd: (cond: string, join: "AND" | "OR") => void }) {
  const { t, locale } = useI18n();
  const usable = fields.filter((f) => !f.function);
  const [name, setName] = useState(usable[0]?.name ?? "");
  const f = usable.find((x) => x.name === name) ?? usable[0];
  const [op, setOp] = useState(f?.operators[0] ?? "=");
  const [v1, setV1] = useState("");
  const [v2, setV2] = useState("");
  const [join, setJoin] = useState<"AND" | "OR">("AND");
  useEffect(() => { setOp(f?.operators[0] ?? "="); setV1(f?.type === "boolean" ? "true" : f?.values?.[0] ?? ""); setV2(""); }, [name]); // eslint-disable-line react-hooks/exhaustive-deps
  if (!f) return null;
  const noValue = op === "is_null" || op === "is_not_null";
  const ready = noValue || (v1.trim() !== "" && (op !== "between" || v2.trim() !== ""));
  const build = () => {
    let cond = `${f.name} ${opTokens[op]}`;
    if (!noValue) cond += ` ${literal(f, v1)}`;
    if (op === "between") cond += ` AND ${literal(f, v2)}`;
    onAdd(cond, join);
    setV1(f.type === "boolean" ? "true" : f.values?.[0] ?? "");
    setV2("");
  };
  const valueInput = (v: string, set: (s: string) => void) => {
    if (f.values) return <Select value={v} onChange={(e) => set(e.target.value)}>{f.values.map((x) => <option key={x} value={x}>{x}</option>)}</Select>;
    if (f.type === "boolean") return <Select value={v} onChange={(e) => set(e.target.value)}><option value="true">true</option><option value="false">false</option></Select>;
    if (f.type === "date") return (
      <div className="flex gap-1">
        <Input dir="ltr" placeholder="-30d / 2026-01-31" value={v} onChange={(e) => set(e.target.value)} />
        <Select className="w-auto" value="" onChange={(e) => e.target.value && set(e.target.value)} aria-label={t("seg.presets")}>
          <option value="">…</option>{["-7d", "-30d", "-90d", "-6m", "-1y"].map((p) => <option key={p} value={p}>{t(`seg.rel.${p}` as Key)}</option>)}
        </Select>
      </div>
    );
    return <Input dir="ltr" inputMode={["number", "money", "percent"].includes(f.type) ? "decimal" : undefined} value={v} onChange={(e) => set(e.target.value)} />;
  };
  return (
    <div className="space-y-2 rounded-lg border border-dashed border-stone-300 p-3">
      <div className="grid gap-2 sm:grid-cols-[1fr_9rem_1fr]">
        <Select value={f.name} onChange={(e) => setName(e.target.value)} aria-label={t("seg.field")}>
          {usable.map((x) => <option key={x.name} value={x.name}>{x.label[locale] ?? x.label.en}{x.available ? "" : ` (${t("seg.soon")})`}</option>)}
        </Select>
        <Select value={op} onChange={(e) => setOp(e.target.value)} aria-label={t("seg.operator")}>
          {f.operators.map((o) => <option key={o} value={o}>{t(`seg.op.${o}` as Key)}</option>)}
        </Select>
        {!noValue && (op === "between"
          ? <div className="flex items-center gap-1">{valueInput(v1, setV1)}<span className="text-xs text-stone-500">{t("seg.and")}</span>{valueInput(v2, setV2)}</div>
          : valueInput(v1, setV1))}
      </div>
      <div className="flex flex-wrap items-center gap-2">
        <Select className="w-auto" value={join} onChange={(e) => setJoin(e.target.value as "AND" | "OR")} aria-label={t("seg.join")}>
          <option value="AND">{t("seg.join_and")}</option><option value="OR">{t("seg.join_or")}</option>
        </Select>
        <Button disabled={!ready} onClick={build}><Plus className="size-4" />{t("seg.add_condition")}</Button>
        {(f.description?.[locale] ?? f.description?.en) && <span className="text-xs text-stone-500">{f.description?.[locale] ?? f.description?.en}</span>}
      </div>
    </div>
  );
}

export function SegmentEditor() {
  const { t, num, money, locale } = useI18n();
  const { id, handle, can } = useStore();
  const { segmentId } = useParams({ strict: false }) as { segmentId: string };
  const isNew = segmentId === "new";
  const navigate = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const fields = useSegmentFields(id);
  const existing = useQuery({
    queryKey: ["store", id, "segments", segmentId], enabled: !!id && !isNew,
    queryFn: () => api<Segment>(storePath(id!, `/segments/${segmentId}`)),
  });
  const [name, setName] = useState("");
  const [query, setQuery] = useState("");
  useEffect(() => {
    if (existing.data) { setName(segmentName(existing.data, t)); setQuery(existing.data.query); }
  }, [existing.data]); // eslint-disable-line react-hooks/exhaustive-deps
  const debounced = useDebounced(query, 400);
  const preview = useQuery({
    queryKey: ["store", id, "segment-preview", debounced], enabled: !!id && debounced.trim() !== "",
    queryFn: () => api<SegmentPreview>(storePath(id!, "/segments/preview"), { body: { query: debounced } }),
    placeholderData: (prev) => prev,
  });
  const save = useMutation({
    mutationFn: () => isNew
      ? api<Segment>(storePath(id!, "/segments"), { body: { name, query } })
      : api<Segment>(storePath(id!, `/segments/${segmentId}`), { method: "PUT", body: { name, query, version: existing.data!.version } }),
    onSuccess: (s) => {
      qc.invalidateQueries({ queryKey: ["store", id, "segments"] });
      toast(t("common.saved"));
      if (isNew) navigate({ to: "/store/$handle/customers/segments/$segmentId", params: { handle, segmentId: s.id }, replace: true });
    },
  });
  const remove = useMutation({
    mutationFn: () => api(storePath(id!, `/segments/${segmentId}`), { method: "DELETE" }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["store", id, "segments"] }); navigate({ to: "/store/$handle/customers/segments", params: { handle } }); },
    onError: (e) => toast(e.message, true),
  });
  const p = preview.data;
  const edit = can("customers.edit");
  const add = (cond: string, join: "AND" | "OR") => setQuery((q) => (q.trim() ? `${q.trim()} ${join} ${cond}` : cond));
  const errorAt = p && !p.valid && p.error ? p.error.position : -1;
  const snippet = useMemo(() => {
    if (errorAt < 0) return null;
    const start = Math.max(0, errorAt - 30);
    return { text: debounced.slice(start, errorAt + 30), caret: errorAt - start };
  }, [errorAt, debounced]);
  const pct = p && p.total > 0 ? Math.round((p.count / p.total) * 1000) / 10 : 0;

  if (!isNew && existing.isPending) return <Page title="…"><Card><Skeleton lines={5} /></Card></Page>;
  return (
    <Page sticky title={isNew ? t("seg.new") : name || t("seg.title")}
      back={<Link to="/store/$handle/customers/segments" params={{ handle }} className="text-sm text-stone-500 hover:text-stone-900">← {t("seg.title")}</Link>}
      actions={<>
        {!isNew && <Link to="/store/$handle/customers" params={{ handle }} search={{ segment: segmentId }}><Button>{t("seg.view_customers")}</Button></Link>}
        {edit && !isNew && !existing.data?.default_key && <Button variant="critical" onClick={async () => (await confirmDialog({ title: t("seg.delete_title"), body: t("seg.delete_body"), confirmLabel: t("common.delete"), tone: "critical" })) && remove.mutate()}>{t("common.delete")}</Button>}
        {edit && <Button variant="primary" disabled={!name.trim() || !query.trim() || (p ? !p.valid : false)} loading={save.isPending} onClick={() => save.mutate()}>{t("common.save")}</Button>}
      </>}>
      {save.error && !fieldError(save.error, "name") && <Banner tone="critical">{save.error.message}</Banner>}
      <div className="grid gap-5 lg:grid-cols-3">
        <div className="space-y-5 lg:col-span-2">
          <Card>
            <div className="space-y-4">
              <Field label={t("seg.name")} error={fieldError(save.error, "name")}><Input value={name} disabled={!edit} onChange={(e) => setName(e.target.value)} placeholder={t("seg.name_placeholder")} /></Field>
              <Field label={t("seg.query")} hint={t("seg.query_hint")}>
                <Textarea dir="ltr" rows={4} spellCheck={false} disabled={!edit} value={query} onChange={(e) => setQuery(e.target.value)}
                  className={cx("font-mono text-[13px] leading-relaxed", errorAt >= 0 && "border-red-600 focus:border-red-600")} placeholder="number_of_orders >= 3 AND last_order_date > -90d" />
              </Field>
              {snippet && p?.error && (
                <div className="rounded-lg border border-red-100 bg-red-50 p-3 text-sm text-red-700" role="alert">
                  <div className="font-medium">{p.error.message}</div>
                  <pre dir="ltr" className="mt-2 overflow-x-auto font-mono text-xs text-stone-700">{snippet.text}{"\n"}{" ".repeat(Math.max(0, snippet.caret))}<span className="text-red-600">^</span></pre>
                </div>
              )}
              {edit && fields.data && <Builder fields={fields.data} onAdd={add} />}
            </div>
          </Card>

          <Card title={t("seg.preview")} actions={preview.isFetching && <Spinner className="size-4" />}>
            {!query.trim() ? <p className="text-sm text-stone-500">{t("seg.preview_empty")}</p> : !p ? <Skeleton /> : !p.valid ? (
              <p className="text-sm text-stone-500">{t("seg.fix_query")}</p>
            ) : (
              <div className="space-y-4">
                <div className="flex items-baseline gap-3">
                  <span className="text-3xl font-semibold tracking-tight tabular">{num(p.count)}</span>
                  <span className="text-sm text-stone-500">{t("seg.of_total", { total: num(p.total), pct })}</span>
                </div>
                <div className="h-1.5 overflow-hidden rounded-full bg-stone-100"><div className="h-full rounded-full bg-stone-900 transition-all" style={{ width: `${Math.min(100, pct)}%` }} /></div>
                {p.sample.length > 0 && (
                  <ul className="-mx-5 divide-y divide-stone-100 border-t border-stone-100">
                    {p.sample.map((c) => (
                      <li key={c.id}>
                        <Link to="/store/$handle/customers/$customerId" params={{ handle, customerId: c.id }} className="flex items-center gap-3 px-5 py-2 text-sm hover:bg-stone-50">
                          <Avatar c={c} />
                          <span className="min-w-0 flex-1"><span className="block truncate font-medium">{c.display_name}</span><span className="block truncate text-xs text-stone-500" dir="ltr">{c.email ?? c.phone}</span></span>
                          <span className="text-stone-600">{money(Number(c.amount_spent), c.currency)}</span>
                        </Link>
                      </li>
                    ))}
                  </ul>
                )}
              </div>
            )}
          </Card>
        </div>

        <Card title={t("seg.fields")} className="self-start">
          <p className="mb-3 text-xs text-stone-500">{t("seg.fields_hint")}</p>
          <ul className="space-y-1">
            {fields.data?.map((f) => (
              <li key={f.name}>
                <button type="button" disabled={!edit} onClick={() => setQuery((q) => (q.trim() ? `${q.trim()} AND ${f.example}` : f.example))}
                  className="w-full rounded-md px-2 py-1.5 text-start hover:bg-stone-100 disabled:hover:bg-transparent">
                  <span className="flex items-center gap-2 text-sm">{f.label[locale] ?? f.label.en}{!f.available && <Badge>{t("seg.soon")}</Badge>}</span>
                  <code className="block truncate font-mono text-xs text-stone-500" dir="ltr">{f.example}</code>
                </button>
              </li>
            ))}
          </ul>
          <div className="mt-3 flex items-start gap-2 rounded-lg bg-stone-50 p-3 text-xs text-stone-600"><Sparkles className="mt-0.5 size-3.5 shrink-0" />{t("seg.syntax")}</div>
        </Card>
      </div>
    </Page>
  );
}
