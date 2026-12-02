import { useEffect, useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowDown, ArrowUp, Plus, Trash2 } from "lucide-react";
import { api, ApiError, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Banner, Button, Card, confirmDialog, ErrorState, Input, Modal, Page, SaveBar, SegmentedViews, Select, Skeleton, useToast } from "../../components/ui";
import { GenerateButton } from "../../components/Generate";
import { FamilyDisplayCard } from "../products/CombinedCard";
import type { Key } from "../../locales/en";

type Filter = { kind: string; key: string; label: string };
type Choice = { kind: string; key: string; label: string };
type Synonym = { id: string; terms: string[] };
type Term = { term: string; searches: number; results: number };

type Tab = "filters" | "synonyms" | "searches";

// Storefront > Search & discovery: filters, synonyms and search terms.
export function SearchDiscoveryPage() {
  const { t } = useI18n();
  const { id } = useStore();
  const [tab, setTab] = useState<Tab>("filters");
  const overview = useQuery({ queryKey: ["store", id, "search", "overview"], enabled: !!id,
    queryFn: () => api<{ enabled: boolean; top: Term[]; no_results: Term[] }>(storePath(id!, "/search/overview")) });
  return (
    <Page title={t("sd.title")} narrow>
      {overview.data && !overview.data.enabled && <Banner tone="warning">{t("sd.disabled")}</Banner>}
      <SegmentedViews label={t("sd.title")} value={tab} onChange={setTab}
        items={(["filters", "synonyms", "searches"] as const).map((k) => ({ value: k, label: t(`sd.tab.${k}`) }))} />
      {tab === "filters" && <><Filters /><FamilyDisplayCard path="/search/combined-display" field="search_display" permission="online_store.content" hint={t("combined.display_search_hint")} /></>}
      {tab === "synonyms" && <Synonyms />}
      {tab === "searches" && <Searches data={overview.data} loading={overview.isPending} enabled={!!overview.data?.enabled} />}
    </Page>
  );
}

function Filters() {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const list = useQuery({ queryKey: ["store", id, "search", "filters"], enabled: !!id, queryFn: () => api<{ data: Filter[] }>(storePath(id!, "/search/filters")) });
  const choices = useQuery({ queryKey: ["store", id, "search", "filter-choices"], enabled: !!id, queryFn: () => api<{ data: Choice[] }>(storePath(id!, "/search/filter-choices")) });
  const [form, setForm] = useState<Filter[]>([]);
  const [base, setBase] = useState<Filter[]>([]);
  const [adding, setAdding] = useState(false);
  useEffect(() => {
    if (list.data) {
      const f = list.data.data.map(({ kind, key, label }) => ({ kind, key, label }));
      setForm(f);
      setBase(f);
    }
  }, [list.data]);
  const save = useMutation({
    mutationFn: () => api<{ data: Filter[] }>(storePath(id!, "/search/filters"), { method: "PUT", body: { filters: form } }),
    onSuccess: () => { toast(t("common.saved")); qc.invalidateQueries({ queryKey: ["store", id, "search", "filters"] }); },
    onError: (e) => toast(e instanceof ApiError ? e.message : String(e), true),
  });
  const dirty = JSON.stringify(form) !== JSON.stringify(base);
  const move = (i: number, d: number) => {
    const n = [...form];
    [n[i], n[i + d]] = [n[i + d], n[i]];
    setForm(n);
  };
  const kindLabel = (f: Filter) => `${t(`sd.kind.${f.kind}` as Key)}${f.key ? ` · ${f.key}` : ""}`;
  const available = (choices.data?.data ?? []).filter((c) => !form.some((f) => f.kind === c.kind && f.key === c.key));
  if (list.isPending) return <Card><Skeleton lines={4} /></Card>;
  if (list.isError) return <ErrorState error={list.error} />;
  return (
    <Card actions={<Button onClick={() => setAdding(true)} disabled={available.length === 0}><Plus className="size-4" />{t("sd.add_filter")}</Button>}>
      <SaveBar dirty={dirty} saving={save.isPending} onSave={() => save.mutate()} onDiscard={() => setForm(base)} />
      <p className="mb-3 text-sm text-stone-600">{t("sd.filters_hint")}</p>
      {form.length === 0 ? <p className="py-6 text-center text-sm text-stone-500">{t("sd.no_filters")}</p> : (
        <ul className="divide-y divide-stone-100 rounded-lg border border-stone-200">
          {form.map((f, i) => (
            <li key={`${f.kind}:${f.key}`} className="flex items-center gap-2 px-3 py-2">
              <div className="flex flex-col">
                <button type="button" aria-label={t("sd.move_up")} disabled={i === 0} onClick={() => move(i, -1)} className="rounded p-0.5 text-stone-500 hover:bg-stone-100 disabled:opacity-30"><ArrowUp className="size-3.5" /></button>
                <button type="button" aria-label={t("sd.move_down")} disabled={i === form.length - 1} onClick={() => move(i, 1)} className="rounded p-0.5 text-stone-500 hover:bg-stone-100 disabled:opacity-30"><ArrowDown className="size-3.5" /></button>
              </div>
              <div className="min-w-0 flex-1">
                <Input aria-label={t("sd.filter_label")} value={f.label} onChange={(e) => setForm(form.map((x, j) => (j === i ? { ...x, label: e.target.value } : x)))} />
                <p className="mt-0.5 text-xs text-stone-500">{kindLabel(f)}</p>
              </div>
              <Button variant="plain" aria-label={t("common.remove")} onClick={() => setForm(form.filter((_, j) => j !== i))}><Trash2 className="size-4" /></Button>
            </li>
          ))}
        </ul>
      )}
      {adding && <AddFilter choices={available} onClose={() => setAdding(false)} onAdd={(c) => { setForm([...form, { kind: c.kind, key: c.key, label: c.label }]); setAdding(false); }} />}
    </Card>
  );
}

function AddFilter({ choices, onClose, onAdd }: { choices: Choice[]; onClose: () => void; onAdd: (c: Choice) => void }) {
  const { t } = useI18n();
  const [pick, setPick] = useState(0);
  return (
    <Modal open size="sm" title={t("sd.add_filter")} onClose={onClose}
      footer={<><Button onClick={onClose}>{t("common.cancel")}</Button><Button variant="primary" onClick={() => onAdd(choices[pick])}>{t("common.add")}</Button></>}>
      <label className="block space-y-1 text-sm">
        <span className="font-medium">{t("sd.filter_source")}</span>
        <Select value={pick} onChange={(e) => setPick(Number(e.target.value))}>
          {choices.map((c, i) => <option key={`${c.kind}:${c.key}`} value={i}>{t(`sd.kind.${c.kind}` as Key)}{c.key ? ` · ${c.key}` : ""}</option>)}
        </Select>
      </label>
    </Modal>
  );
}

function Synonyms() {
  const { t } = useI18n();
  const { id } = useStore();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ["store", id, "search", "synonyms"];
  const list = useQuery({ queryKey: key, enabled: !!id, queryFn: () => api<{ data: Synonym[] }>(storePath(id!, "/search/synonyms")) });
  const [editing, setEditing] = useState<{ id?: string; text: string } | null>(null);
  const save = useMutation({
    mutationFn: (x: { id?: string; text: string }) => {
      const terms = x.text.split(/[,،\n]/).map((s) => s.trim()).filter(Boolean);
      return x.id ? api(storePath(id!, `/search/synonyms/${x.id}`), { method: "PUT", body: { terms } }) : api(storePath(id!, "/search/synonyms"), { body: { terms } });
    },
    onSuccess: () => { setEditing(null); qc.invalidateQueries({ queryKey: key }); toast(t("common.saved")); },
  });
  const remove = useMutation({
    mutationFn: (sid: string) => api(storePath(id!, `/search/synonyms/${sid}`), { method: "DELETE" }),
    onSuccess: () => qc.invalidateQueries({ queryKey: key }),
    onError: (e) => toast(String((e as Error).message), true),
  });
  // Suggested groups from searches that found nothing (specs-v2/54).
  const addMany = useMutation({
    mutationFn: async (groups: string[]) => {
      let n = 0;
      for (const g of groups) {
        const terms = g.split(/[,،]/).map((s) => s.trim()).filter(Boolean);
        if (terms.length < 2) continue;
        await api(storePath(id!, "/search/synonyms"), { body: { terms } });
        n++;
      }
      return n;
    },
    onSuccess: (n) => { qc.invalidateQueries({ queryKey: key }); toast(t("sd.synonyms_added", { n })); },
    onError: (e) => toast(String((e as Error).message), true),
  });
  return (
    <Card actions={<div className="flex items-center gap-2">
      <GenerateButton feature="search_synonyms" size="sm" label={t("sd.suggest_synonyms")} onUse={(f) => addMany.mutate(Array.isArray(f.groups) ? f.groups : [])} />
      <Button onClick={() => setEditing({ text: "" })}><Plus className="size-4" />{t("sd.add_group")}</Button>
    </div>}>
      <p className="mb-1 text-sm text-stone-600">{t("sd.synonyms_hint")}</p>
      <p className="mb-3 text-xs text-stone-500">{t("sd.synonyms_note")}</p>
      {list.isPending ? <Skeleton lines={3} /> : (list.data?.data.length ?? 0) === 0 ? <p className="py-6 text-center text-sm text-stone-500">{t("sd.no_synonyms")}</p> : (
        <ul className="divide-y divide-stone-100 rounded-lg border border-stone-200">
          {list.data!.data.map((s) => (
            <li key={s.id} className="flex items-center gap-2 px-3 py-2.5 text-sm">
              <button type="button" className="flex flex-1 flex-wrap gap-1.5 text-start" onClick={() => setEditing({ id: s.id, text: s.terms.join(", ") })}>
                {s.terms.map((w) => <span key={w} dir="auto" className="rounded-full bg-stone-100 px-2.5 py-0.5">{w}</span>)}
              </button>
              <Button variant="plain" aria-label={t("common.delete")} onClick={async () => {
                if (await confirmDialog({ title: t("common.delete"), confirmLabel: t("common.delete"), tone: "critical" })) remove.mutate(s.id);
              }}><Trash2 className="size-4" /></Button>
            </li>
          ))}
        </ul>
      )}
      {editing && (
        <Modal open size="sm" title={editing.id ? t("sd.tab.synonyms") : t("sd.add_group")} onClose={() => setEditing(null)}
          footer={<><Button onClick={() => setEditing(null)}>{t("common.cancel")}</Button><Button variant="primary" loading={save.isPending} onClick={() => save.mutate(editing)}>{t("common.save")}</Button></>}>
          {save.error && <Banner tone="critical">{(save.error as Error).message}</Banner>}
          <label className="block space-y-1 text-sm">
            <span className="font-medium">{t("sd.group_terms")}</span>
            <textarea className="field min-h-24" dir="auto" autoFocus value={editing.text} placeholder="عباية, abaya, abaaya" onChange={(e) => setEditing({ ...editing, text: e.target.value })} />
          </label>
        </Modal>
      )}
    </Card>
  );
}

function Searches({ data, loading, enabled }: { data?: { top: Term[]; no_results: Term[] }; loading: boolean; enabled: boolean }) {
  const { t } = useI18n();
  const { id } = useStore();
  const toast = useToast();
  const rebuild = useMutation({
    mutationFn: () => api(storePath(id!, "/search/reindex"), { method: "POST" }),
    onSuccess: () => toast(t("sd.rebuilding")),
    onError: (e) => toast((e as Error).message, true),
  });
  const table = (title: string, rows: Term[], hint?: string) => (
    <Card title={title}>
      {hint && <p className="-mt-2 mb-3 text-xs text-stone-500">{hint}</p>}
      {rows.length === 0 ? <p className="text-sm text-stone-500">{t("sd.nothing_yet")}</p> : (
        <table className="w-full text-sm">
          <thead className="text-xs text-stone-500"><tr><th className="py-1 text-start font-medium">{t("sd.term")}</th><th className="py-1 text-end font-medium">{t("sd.count")}</th></tr></thead>
          <tbody className="divide-y divide-stone-100">
            {rows.map((r) => <tr key={r.term}><td className="py-1.5" dir="auto">{r.term}</td><td className="py-1.5 text-end tabular-nums">{r.searches}</td></tr>)}
          </tbody>
        </table>
      )}
    </Card>
  );
  if (loading) return <Card><Skeleton lines={4} /></Card>;
  return (
    <div className="space-y-4">
      <p className="text-xs text-stone-500">{t("sd.last_30")}</p>
      <div className="grid gap-4 md:grid-cols-2">
        {table(t("sd.top"), data?.top ?? [])}
        {table(t("sd.no_results"), data?.no_results ?? [], t("sd.no_results_hint"))}
      </div>
      <Card title={t("sd.rebuild")}>
        <p className="mb-3 text-sm text-stone-600">{t("sd.rebuild_body")}</p>
        <Button disabled={!enabled} loading={rebuild.isPending} onClick={() => rebuild.mutate()}>{t("sd.rebuild")}</Button>
      </Card>
    </div>
  );
}
