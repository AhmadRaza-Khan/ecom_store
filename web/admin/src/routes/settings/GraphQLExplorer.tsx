// Settings › Apps › GraphQL explorer (specs-v2/56): run Admin API GraphQL
// queries against the store as yourself (your permissions), with the schema
// alongside. Mutations change the store like the admin does.
import { useMemo, useState } from "react";
import { Link } from "@tanstack/react-router";
import { useMutation, useQuery } from "@tanstack/react-query";
import { BookOpen, Play } from "lucide-react";
import { api, storePath } from "../../lib/api";
import { useI18n } from "../../lib/i18n";
import { useStore } from "../../lib/store";
import { Banner, Button, Card, Input, Page, Skeleton, Textarea } from "../../components/ui";

const sample = `{
  products(first: 5) {
    nodes {
      id
      title
      totalInventory
      priceRange { minVariantPrice { amount currencyCode } }
    }
    pageInfo { hasNextPage endCursor }
  }
}`;

type TypeRef = { kind: string; name: string | null; ofType: TypeRef | null };
type Field = { name: string; description: string | null; type: TypeRef; args: { name: string; type: TypeRef }[] };
type SchemaType = { kind: string; name: string; description: string | null; fields: Field[] | null; inputFields: Field[] | null; enumValues: { name: string }[] | null };

const introspection = `{ __schema { types { kind name description
  fields { name description args { name type { ...T } } type { ...T } }
  inputFields { name description type { ...T } }
  enumValues { name } } } }
fragment T on __Type { kind name ofType { kind name ofType { kind name ofType { kind name } } } }`;

function typeName(t: TypeRef | null): string {
  if (!t) return "";
  if (t.kind === "NON_NULL") return `${typeName(t.ofType)}!`;
  if (t.kind === "LIST") return `[${typeName(t.ofType)}]`;
  return t.name ?? "";
}

function baseName(t: TypeRef | null): string {
  return t?.name ?? (t?.ofType ? baseName(t.ofType) : "");
}

type Result = { data?: unknown; errors?: { message: string }[]; extensions?: { cost?: { requestedQueryCost: number; actualQueryCost: number | null } } };

export function GraphQLExplorer() {
  const { t } = useI18n();
  const { id, handle } = useStore();
  const [query, setQuery] = useState(sample);
  const [vars, setVars] = useState("{}");
  const [selected, setSelected] = useState("Query");
  const [filter, setFilter] = useState("");
  const run = useMutation({
    mutationFn: () => {
      let variables: unknown = {};
      try {
        variables = vars.trim() ? JSON.parse(vars) : {};
      } catch {
        throw new Error(t("gql.bad_variables"));
      }
      return api<Result>(storePath(id!, "/graphql"), { body: { query, variables } });
    },
  });
  const schema = useQuery({ queryKey: ["store", id, "graphql-schema"], enabled: !!id, staleTime: Infinity,
    queryFn: () => api<{ data: { __schema: { types: SchemaType[] } } }>(storePath(id!, "/graphql"), { body: { query: introspection } }) });
  const types = useMemo(() => (schema.data?.data.__schema.types ?? []).filter((x) => !x.name.startsWith("__")), [schema.data]);
  const current = types.find((x) => x.name === selected);
  const shown = types.filter((x) => x.name.toLowerCase().includes(filter.toLowerCase()) && x.kind !== "SCALAR").sort((a, b) => a.name.localeCompare(b.name));
  const cost = run.data?.extensions?.cost;
  return (
    <Page title={t("gql.title")} description={t("gql.description")}
      back={<Link to="/store/$handle/settings/apps" params={{ handle }} className="rounded-lg px-2 py-1 hover:bg-subtle" aria-label={t("apps.title")}>←</Link>}
      actions={<a href="https://sooquna.com/docs/api/graphql/admin" target="_blank" rel="noreferrer"><Button><BookOpen className="size-4" />{t("gql.reference")}</Button></a>}>
      <Banner tone="info">{t("gql.as_you")}</Banner>
      <div className="grid gap-4 lg:grid-cols-[1fr_1fr_18rem]">
        <Card title={t("gql.query")} actions={<Button variant="primary" size="sm" loading={run.isPending} onClick={() => run.mutate()}><Play className="size-3.5" />{t("gql.run")}</Button>}>
          <Textarea dir="ltr" rows={18} spellCheck={false} className="font-mono text-[13px]" value={query} aria-label={t("gql.query")}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => { if ((e.metaKey || e.ctrlKey) && e.key === "Enter") { e.preventDefault(); run.mutate(); } }} />
          <label className="mt-3 block text-sm font-medium text-ink">{t("gql.variables")}</label>
          <Textarea dir="ltr" rows={4} spellCheck={false} className="mt-1 font-mono text-[13px]" value={vars} onChange={(e) => setVars(e.target.value)} />
        </Card>
        <Card title={t("gql.result")} actions={cost && <span className="text-xs text-ink-muted">{t("gql.cost", { requested: String(cost.requestedQueryCost), actual: String(cost.actualQueryCost ?? "–") })}</span>}>
          {run.error && <Banner tone="critical">{run.error.message}</Banner>}
          <pre dir="ltr" className="max-h-[34rem] overflow-auto rounded-md bg-subtle p-3 text-[12px] leading-relaxed text-ink">
            {run.data ? JSON.stringify(run.data, null, 2) : t("gql.empty")}
          </pre>
        </Card>
        <Card title={t("gql.schema")}>
          {schema.isPending ? <Skeleton lines={6} /> : (
            <div className="space-y-3">
              <Input placeholder={t("gql.find_type")} value={filter} onChange={(e) => setFilter(e.target.value)} />
              {current && (
                <div className="rounded-md border border-line p-2">
                  <p className="font-mono text-sm font-medium text-ink" dir="ltr">{current.name}</p>
                  {current.description && <p className="mt-1 text-xs text-ink-muted">{current.description}</p>}
                  <ul className="mt-2 max-h-72 space-y-1.5 overflow-auto text-xs" dir="ltr">
                    {(current.fields ?? current.inputFields ?? []).map((f) => (
                      <li key={f.name}>
                        <span className="font-mono text-ink">{f.name}</span>
                        {f.args?.length ? <span className="text-ink-subtle">({f.args.map((a) => a.name).join(", ")})</span> : null}
                        {": "}
                        <button type="button" className="font-mono text-brand hover:underline" onClick={() => setSelected(baseName(f.type))}>{typeName(f.type)}</button>
                        {f.description && <span className="block text-ink-muted">{f.description}</span>}
                      </li>
                    ))}
                    {current.enumValues?.map((v) => <li key={v.name} className="font-mono">{v.name}</li>)}
                  </ul>
                </div>
              )}
              <ul className="max-h-64 space-y-0.5 overflow-auto text-xs" dir="ltr">
                {shown.map((x) => (
                  <li key={x.name}><button type="button" onClick={() => setSelected(x.name)}
                    className={`w-full rounded px-1.5 py-0.5 text-start font-mono hover:bg-subtle ${x.name === selected ? "bg-subtle font-medium text-ink" : "text-ink-muted"}`}>{x.name}</button></li>
                ))}
              </ul>
            </div>
          )}
        </Card>
      </div>
    </Page>
  );
}
