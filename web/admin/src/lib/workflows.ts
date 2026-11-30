// Flow automation (specs-v2/55): workflows the store runs on its events, on
// a schedule, or on selected records.

export type Cond = { all?: Cond[]; any?: Cond[]; field?: string; op?: string; value?: unknown; where?: Cond };
export type StepType = "condition" | "action" | "wait" | "foreach";
export type Step = {
  id: string; type: StepType; name?: string;
  if?: Cond; then?: Step[]; else?: Step[];
  action?: string; params?: Record<string, unknown>;
  minutes?: number; until?: string;
  over?: string; do?: Step[];
};
export type Trigger = { type: string; every?: string; at?: string; weekday?: number; resource?: string };
export type Definition = { trigger: Trigger; steps: Step[] };

export type Workflow = {
  id: string; name: string; status: "draft" | "active" | "paused"; template: string; definition: Definition; version_number: number;
  paused_reason: string | null; activated_by: string | null; next_run_at: string | null; runs_30d: number; failed_30d: number;
  last_run_at: string | null; created_at: string; updated_at: string; version: number;
};

export type RunStatus = "running" | "waiting" | "succeeded" | "failed" | "cancelled";
export type RunStep = { seq: number; step_id: string; kind: StepType; name: string; status: "succeeded" | "failed" | "skipped" | "waiting";
  input: Record<string, unknown>; output: Record<string, unknown>; error: string | null; at: string };
export type Run = { id: string; workflow_id: string; version_number: number; trigger: string; resource_type: string; resource_id: string;
  status: RunStatus; test: boolean; depth: number; error: string | null; started_at: string; finished_at: string | null; wake_at: string | null;
  steps?: RunStep[] };

export type Field = { path: string; type: "string" | "number" | "money" | "boolean" | "list" | "date" };
export type TriggerDef = { key: string; events?: string[]; resource: string; fields: Field[] | null };
export type Param = { key: string; type: "text" | "textarea" | "number" | "tags" | "url" | "select" | "boolean" | "id"; required?: boolean; options?: string[] };
export type ActionDef = { key: string; needs?: string; group: string; params: Param[] };
export type Template = { key: string; category: string; definition: Definition };
export type Catalog = { triggers: TriggerDef[]; actions: ActionDef[]; ops: string[]; templates: Template[]; line_fields: Field[] };

// Trigger groups in the picker.
export const triggerGroup = (key: string) =>
  key.startsWith("order") || key.startsWith("refund") || key.startsWith("fulfillment") || key.startsWith("return") ? "orders"
    : key.startsWith("product") || key.startsWith("inventory") ? "products"
      : key.startsWith("customer") ? "customers" : key.startsWith("checkout") ? "checkouts" : "other";

// The record a trigger gives the run ("" when none).
export function runResource(c: Catalog | undefined, t: Trigger): string {
  if (t.type === "manual") return t.resource ?? "";
  const r = c?.triggers.find((x) => x.key === t.type)?.resource ?? "";
  return r === "none" ? "" : r;
}

// What an action needs is there (an inventory change carries its product).
export function hasRecord(resource: string, need?: string) {
  if (!need) return true;
  if (need === "customer") return resource === "customer" || resource === "order";
  if (need === "product") return resource === "product" || resource === "inventory_item";
  return resource === need;
}

const manualFrom: Record<string, string> = { order: "order_created", product: "product_created", customer: "customer_created" };

// The values steps can use: the trigger's, a manual run's record, the shop.
export function fieldsFor(c: Catalog | undefined, t: Trigger): Field[] {
  if (!c) return [];
  const def = c.triggers.find((x) => x.key === (t.type === "manual" ? manualFrom[t.resource ?? ""] : t.type));
  const out = [...(def?.fields ?? [])];
  for (const f of c.triggers.find((x) => x.key === "schedule")?.fields ?? []) if (!out.some((o) => o.path === f.path)) out.push(f);
  return out;
}

// Comparisons that fit a value's type.
export const opsFor = (type: Field["type"] | undefined): string[] => {
  switch (type) {
    case "number": case "money": return ["eq", "neq", "gt", "gte", "lt", "lte", "is_empty", "is_not_empty"];
    case "boolean": return ["eq", "neq"];
    case "list": return ["contains", "not_contains", "is_empty", "is_not_empty", "any", "all", "none"];
    case "date": return ["gt", "lt", "is_empty", "is_not_empty"];
    default: return ["eq", "neq", "contains", "not_contains", "starts_with", "in", "not_in", "is_empty", "is_not_empty"];
  }
};
export const noValue = (op?: string) => op === "is_empty" || op === "is_not_empty";
export const listOp = (op?: string) => op === "any" || op === "all" || op === "none";

// Every step id in a tree.
export function stepIds(steps: Step[], out = new Set<string>()): Set<string> {
  for (const s of steps) {
    out.add(s.id);
    stepIds(s.then ?? [], out);
    stepIds(s.else ?? [], out);
    stepIds(s.do ?? [], out);
  }
  return out;
}

export function newStepId(all: Step[], type: StepType): string {
  const ids = stepIds(all);
  const prefix = { condition: "c", action: "a", wait: "w", foreach: "l" }[type];
  for (let n = 1; ; n++) if (!ids.has(prefix + n)) return prefix + n;
}

export function newStep(all: Step[], type: StepType): Step {
  const id = newStepId(all, type);
  switch (type) {
    case "condition": return { id, type, if: { all: [{ field: "", op: "eq", value: "" }] }, then: [], else: [] };
    case "action": return { id, type, action: "", params: {} };
    case "wait": return { id, type, minutes: 60 };
    case "foreach": return { id, type, over: "", do: [] };
  }
}

// Conditions edit as one group of rules ("all" or "any").
export function asGroup(c?: Cond): { mode: "all" | "any"; rules: Cond[] } {
  if (!c) return { mode: "all", rules: [] };
  if (c.all) return { mode: "all", rules: c.all };
  if (c.any) return { mode: "any", rules: c.any };
  return { mode: "all", rules: [c] };
}
export const fromGroup = (mode: "all" | "any", rules: Cond[]): Cond => (mode === "all" ? { all: rules } : { any: rules });

// A step's errors from a validation problem ("steps.0.then.1.action").
export const stepPath = (parent: string, i: number) => `${parent}.${i}`;
