// Editing JSON templates locally, mirroring the server's draft ops (specs
// 20 §7): the editor applies an op here at once (instant UI) and sends the
// same op to the draft.
import type { BlockData, Op, Preset, PresetBlock, Schema, SectionData, SettingsData, SettingsGroup, TemplateDoc } from "./api";

export type Docs = Record<string, unknown>;

const esc = (s: string) => s.replace(/~/g, "~0").replace(/\//g, "~1");
export const ptr = (...parts: (string | number)[]) => "/" + parts.map((p) => esc(String(p))).join("/");
const parse = (p: string) => (p === "" ? [] : p.slice(1).split("/").map((s) => s.replace(/~1/g, "/").replace(/~0/g, "~")));

type Obj = Record<string, unknown>;
function walk(doc: unknown, parts: string[], create: boolean): unknown {
  let cur = doc;
  for (const k of parts.slice(0, -1)) {
    if (Array.isArray(cur)) cur = cur[Number(k)];
    else if (cur && typeof cur === "object") {
      const o = cur as Obj;
      if (o[k] === undefined || o[k] === null) {
        if (!create) throw new Error(`${k} doesn't exist`);
        o[k] = {};
      }
      cur = o[k];
    } else throw new Error(`${k} isn't an object`);
  }
  return cur;
}

function apply1(doc: unknown, op: Op): unknown {
  const parts = parse(op.path);
  if (op.op === "move") {
    const from = parse(op.from ?? "");
    const parent = walk(doc, from, false);
    const last = from[from.length - 1];
    let v: unknown;
    if (Array.isArray(parent)) v = parent.splice(Number(last), 1)[0];
    else { v = (parent as Obj)[last]; delete (parent as Obj)[last]; }
    return apply1(doc, { op: "add", file: op.file, path: op.path, value: v });
  }
  if (parts.length === 0) {
    if (op.op === "set") return structuredClone(op.value);
    throw new Error("can't change a whole file this way");
  }
  const parent = walk(doc, parts, op.op !== "remove");
  const last = parts[parts.length - 1];
  if (Array.isArray(parent)) {
    const i = last === "-" ? parent.length : Number(last);
    if (op.op === "remove") parent.splice(i, 1);
    else if (op.op === "add") parent.splice(i, 0, structuredClone(op.value));
    else parent[i] = structuredClone(op.value);
  } else {
    const o = parent as Obj;
    if (op.op === "remove") delete o[last];
    else o[last] = structuredClone(op.value);
  }
  return doc;
}

// applyOps returns new documents with the ops applied (inputs untouched).
export function applyOps(docs: Docs, ops: Op[]): Docs {
  const out: Docs = { ...docs };
  const cloned = new Set<string>();
  for (const op of ops) {
    if (!cloned.has(op.file)) { out[op.file] = structuredClone(out[op.file]); cloned.add(op.file); }
    out[op.file] = apply1(out[op.file], op);
  }
  return out;
}

export const newId = (taken: Iterable<string>, base = "b") => {
  const used = new Set(taken);
  for (;;) {
    const id = `${base}_${Math.random().toString(36).slice(2, 8)}`;
    if (!used.has(id)) return id;
  }
};

function presetBlocks(list: PresetBlock[] | undefined): { blocks: Record<string, BlockData>; order: string[] } {
  const blocks: Record<string, BlockData> = {};
  const order: string[] = [];
  for (const b of list ?? []) {
    const id = b.id ?? newId(Object.keys(blocks), b.type.replace(/[^a-z0-9]/gi, "").slice(0, 10) || "b");
    const child = presetBlocks(b.blocks);
    blocks[id] = { type: b.type, settings: { ...(b.settings ?? {}) }, ...(b.static ? { static: true } : {}),
      ...(child.order.length ? { blocks: child.blocks, block_order: child.order } : {}) };
    if (!b.static) order.push(id);
  }
  return { blocks, order };
}

export function sectionFromPreset(type: string, preset?: Preset): SectionData {
  const { blocks, order } = presetBlocks(preset?.blocks);
  return { type, settings: { ...(preset?.settings ?? {}) }, ...(order.length || Object.keys(blocks).length ? { blocks, block_order: order } : {}) };
}

export function blockFromPreset(type: string, preset?: Preset): BlockData {
  const { blocks, order } = presetBlocks(preset?.blocks);
  return { type, settings: { ...(preset?.settings ?? {}) }, ...(order.length ? { blocks, block_order: order } : {}) };
}

// Where a section may go (schema enabled_on / disabled_on).
export type Place = { kind: "template"; type: string } | { kind: "group"; type: string };
export function allowedIn(s: Schema, place: Place): boolean {
  const key = place.kind === "template" ? "templates" : "groups";
  const en = s.enabled_on?.[key];
  const dis = s.disabled_on?.[key];
  if (s.enabled_on && !en) return false;
  if (en && !en.includes("*") && !en.includes(place.type)) return false;
  if (dis && (dis.includes("*") || dis.includes(place.type))) return false;
  return true;
}

export const templateType = (path: string) => path.replace(/^templates\//, "").replace(/\.(json|liquid)$/, "").split(".")[0];
export const templateSuffix = (path: string) => path.replace(/^templates\//, "").replace(/\.(json|liquid)$/, "").split(".").slice(1).join(".");

// Theme settings values: settings_data.current may name a preset.
export function themeValues(data: SettingsData | undefined, groups: SettingsGroup[] | null): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const g of groups ?? []) for (const s of g.settings ?? []) if (s.id) out[s.id] = s.default;
  const cur = data?.current;
  const vals = typeof cur === "string" ? data?.presets?.[cur] ?? {} : cur ?? {};
  return { ...out, ...vals };
}

// A section's id in the rendered page (data-section-id / section rendering API).
export const domSectionId = (file: string, key: string) =>
  file.startsWith("templates/") ? `template--${key}` : `sections--${file.replace(/^sections\//, "").replace(/\.json$/, "")}__${key}`;

// Walk a block path inside a section.
export function blockAt(sec: SectionData | undefined, path: string[]): BlockData | undefined {
  let cur: { blocks?: Record<string, BlockData> } | undefined = sec;
  let b: BlockData | undefined;
  for (const id of path) {
    b = cur?.blocks?.[id];
    cur = b;
  }
  return b;
}

// Find a block anywhere in a section by id (ids are unique per section).
export function findBlockPath(sec: SectionData | undefined, id: string): string[] | null {
  const walkB = (blocks: Record<string, BlockData> | undefined, trail: string[]): string[] | null => {
    for (const [k, b] of Object.entries(blocks ?? {})) {
      if (k === id) return [...trail, k];
      const deeper = walkB(b.blocks, [...trail, k]);
      if (deeper) return deeper;
    }
    return null;
  };
  return walkB(sec?.blocks, []);
}

// Blocks in display order: block_order, or (without one) by id, as the
// storefront renders them.
export const orderOf = (parent: { blocks?: Record<string, BlockData>; block_order?: string[] }) =>
  parent.block_order ?? Object.keys(parent.blocks ?? {}).sort();

export const blocksPtr = (key: string, path: string[]) => ptr("sections", key, ...path.flatMap((id) => ["blocks", id]));

export const asTemplate = (v: unknown) => (v ?? { sections: {}, order: [] }) as TemplateDoc;

// capOn: a section, block or settings group tagged with a store feature
// (specs 39) is offered only while that feature is on.
export function capOn(s: { features?: Record<string, boolean> }, capability?: string): boolean {
  return !capability || !!s.features?.[capability];
}
