import { useI18n } from "../../lib/i18n";
import type { Definition } from "../../lib/catalog";
import { Card, Field, Input, Select, Textarea } from "../../components/ui";

// Drafts are strings (what inputs hold); toValue converts per type on save.
export type MetaDrafts = Record<string, string>;
export const metaKey = (d: Pick<Definition, "namespace" | "key">) => `${d.namespace}.${d.key}`;

const jsonTypes = (t: string) => t.startsWith("list.") || ["json", "money", "weight", "dimension", "volume", "rating", "rich_text"].includes(t);

export function draftOf(type: string, value: unknown): string {
  if (value === undefined || value === null) return "";
  if (jsonTypes(type)) return JSON.stringify(value, null, 1);
  if (type === "boolean") return value ? "true" : "false";
  if (type === "date_time") return String(value).slice(0, 16);
  return String(value);
}

export function toValue(type: string, draft: string): unknown {
  if (draft.trim() === "") return null;
  if (jsonTypes(type)) return JSON.parse(draft);
  if (type === "number_integer") return Number.parseInt(draft, 10);
  if (type === "boolean") return draft === "true";
  if (type === "date_time") return new Date(draft).toISOString();
  return draft;
}

export function MetafieldsCard({ definitions, drafts, onChange }: { definitions: Definition[]; drafts: MetaDrafts; onChange: (d: MetaDrafts) => void }) {
  const { t } = useI18n();
  if (definitions.length === 0) return <Card title={t("product.metafields")}><p className="text-sm text-stone-500">{t("product.metafields_none")}</p></Card>;
  const set = (k: string, v: string) => onChange({ ...drafts, [k]: v });
  return (
    <Card title={t("product.metafields")}>
      <div className="space-y-3">
        {definitions.map((d) => {
          const k = metaKey(d), v = drafts[k] ?? "";
          const label = <>{d.name} <span className="text-xs font-normal text-stone-400" dir="ltr">{k}</span></>;
          if (d.type === "boolean") {
            return <label key={k} className="flex items-center gap-2 text-sm"><input type="checkbox" checked={v === "true"} onChange={(e) => set(k, e.target.checked ? "true" : "")} />{label}</label>;
          }
          let input;
          if (d.validations.choices?.length) {
            input = <Select value={v} onChange={(e) => set(k, e.target.value)}><option value="">—</option>{d.validations.choices.map((c) => <option key={c}>{c}</option>)}</Select>;
          } else if (d.type === "multi_line_text" || jsonTypes(d.type)) {
            input = <Textarea rows={jsonTypes(d.type) ? 3 : 3} dir={jsonTypes(d.type) ? "ltr" : "auto"} className={jsonTypes(d.type) ? "font-mono text-xs" : ""} value={v} onChange={(e) => set(k, e.target.value)} />;
          } else {
            const type = { number_integer: "number", number_decimal: "text", date: "date", date_time: "datetime-local", url: "url", color: "color" }[d.type] ?? "text";
            input = <Input type={type} dir={["url", "number_decimal"].includes(d.type) || d.type.endsWith("_reference") ? "ltr" : "auto"} value={v} onChange={(e) => set(k, e.target.value)} />;
          }
          return <Field key={k} label={label} hint={d.description || undefined}>{input}</Field>;
        })}
      </div>
    </Card>
  );
}
