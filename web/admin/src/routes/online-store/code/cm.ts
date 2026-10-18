// CodeMirror 6 setup for the theme code editor (specs 19 §1): languages by
// file type, Liquid autocomplete from the platform spec plus the theme's own
// files, lint underlines from the theme check, light/dark and word wrap.
import { autocompletion, closeBrackets, closeBracketsKeymap, completionKeymap, type Completion, type CompletionContext, type CompletionResult } from "@codemirror/autocomplete";
import { defaultKeymap, history, historyKeymap, indentWithTab } from "@codemirror/commands";
import { css } from "@codemirror/lang-css";
import { html } from "@codemirror/lang-html";
import { javascript } from "@codemirror/lang-javascript";
import { json } from "@codemirror/lang-json";
import { liquid } from "./vendor/lang-liquid";
import { bracketMatching, foldGutter, foldKeymap, indentOnInput, syntaxHighlighting, defaultHighlightStyle } from "@codemirror/language";
import { lintGutter, setDiagnostics, type Diagnostic } from "@codemirror/lint";
import { highlightSelectionMatches, searchKeymap } from "@codemirror/search";
import { Compartment, EditorState, type Extension } from "@codemirror/state";
import { oneDark } from "@codemirror/theme-one-dark";
import {
  crosshairCursor, drawSelection, dropCursor, EditorView, highlightActiveLine, highlightActiveLineGutter, highlightSpecialChars,
  keymap, lineNumbers, rectangularSelection,
} from "@codemirror/view";
import type { LiquidSpec, Problem } from "./api";

// What autocomplete knows about the open theme (refreshed when files change).
export type ThemeContext = {
  snippets: string[];
  sections: string[];
  settingIds: string[];         // config/settings_schema.json → settings.<id>
  translationKeys: string[];    // locales/*.default.json → 'key' | t
};

// The full reference on sooquna.com/docs (specs 33), generated from the same spec.
const DOCS = "https://sooquna.com/docs/liquid";

const info = (summary: string, syntax?: string, docs?: string, deprecated?: string) => () => {
  const el = document.createElement("div");
  el.className = "cm-doc";
  el.textContent = summary;
  if (deprecated) {
    const d = document.createElement("strong");
    d.textContent = ` Deprecated: use ${deprecated}.`;
    el.appendChild(d);
  }
  if (syntax) {
    const code = document.createElement("code");
    code.textContent = syntax;
    el.appendChild(code);
  }
  if (docs) {
    const a = document.createElement("a");
    a.href = docs;
    a.target = "_blank";
    a.rel = "noopener";
    a.textContent = "Docs ↗";
    el.appendChild(a);
  }
  return el;
};

// Settings declared in a section/block/custom page schema of the open file.
export function schemaSettings(src: string): { section: string[]; blocks: string[] } {
  const m = /\{%-?\s*schema\s*-?%\}([\s\S]*?)\{%-?\s*endschema\s*-?%\}/.exec(src);
  if (!m) return { section: [], blocks: [] };
  try {
    const s = JSON.parse(m[1]) as { settings?: { id?: string }[]; blocks?: { settings?: { id?: string }[] }[] };
    const ids = (xs?: { id?: string }[]) => (xs ?? []).map((x) => x.id).filter((x): x is string => !!x);
    return { section: ids(s.settings), blocks: [...new Set((s.blocks ?? []).flatMap((b) => ids(b.settings)))] };
  } catch {
    return { section: [], blocks: [] };
  }
}

function liquidSupport(spec: LiquidSpec | undefined, ctx: () => ThemeContext) {
  const objects = new Map((spec?.objects ?? []).map((o) => [o.name, o]));
  return liquid({
    base: html({ autoCloseTags: true, matchClosingTags: true }),
    tags: (spec?.tags ?? []).map((t) => ({ label: t.name, type: "keyword", info: info(t.summary, t.syntax, `${DOCS}/tags/${t.name}`, t.deprecated) })),
    filters: (spec?.filters ?? []).map((f) => ({ label: f.name, type: "function", info: info(f.summary, f.syntax, `${DOCS}/filters/${f.name}`, f.deprecated) })),
    variables: (spec?.objects ?? []).map((o) => ({ label: o.name, type: "variable", info: info(o.summary, undefined, `${DOCS}/objects/${o.name}`) })),
    properties: (path, state) => {
      const src = state.doc.toString();
      const prop = (label: string, detail?: string): Completion => ({ label, type: "property", detail });
      const [head, second] = path;
      if (path.length === 2 && second === "settings" && (head === "section" || head === "page")) return schemaSettings(src).section.map((id) => prop(id, "schema"));
      if (path.length === 2 && second === "settings" && head === "block") return schemaSettings(src).blocks.map((id) => prop(id, "schema"));
      if (path.length === 1 && head === "settings") return ctx().settingIds.map((id) => prop(id, "theme setting"));
      if (path.length === 1) return (objects.get(head)?.properties ?? []).map((p) => ({ label: p.name, type: "property", info: info(p.summary) }));
      return [];
    },
  });
}

// Names inside quotes: {% render '…' %}, {% section '…' %}, '…' | t.
function quotedNames(ctx: () => ThemeContext) {
  return (c: CompletionContext): CompletionResult | null => {
    const line = c.state.doc.lineAt(c.pos);
    const before = line.text.slice(0, c.pos - line.from);
    const after = line.text.slice(c.pos - line.from);
    const word = /['"]([\w.-]*)$/.exec(before);
    if (!word) return null;
    const from = c.pos - word[1].length;
    let options: string[] | null = null;
    if (/\{%-?\s*(render|include)\s+['"][\w-]*$/.test(before) || /^\s*(render|include)\s+['"][\w-]*$/.test(before)) options = ctx().snippets;
    else if (/\{%-?\s*section\s+['"][\w-]*$/.test(before)) options = ctx().sections;
    // Translation keys: '…' | t, or a string opening an output ({{ 'key' | t }} is typed key first).
    else if (/^[\w.]*['"]\s*\|\s*t\b/.test(after) || /\{\{-?\s*['"][\w.-]*$/.test(before)) options = ctx().translationKeys;
    if (!options) return null;
    return { from, options: options.map((label) => ({ label, type: "text" })), validFor: /^[\w.-]*$/ };
  };
}

export function languageFor(path: string, spec: LiquidSpec | undefined, ctx: () => ThemeContext): Extension {
  if (path.endsWith(".liquid")) {
    const support = liquidSupport(spec, ctx);
    return [support, support.language.data.of({ autocomplete: quotedNames(ctx) })];
  }
  if (path.endsWith(".json")) return json();
  if (path.endsWith(".css")) return css();
  if (path.endsWith(".js")) return javascript();
  if (path.endsWith(".svg")) return html({ autoCloseTags: true });
  return [];
}

export const languageSlot = new Compartment();
export const themeSlot = new Compartment();
export const wrapSlot = new Compartment();
export const readOnlySlot = new Compartment();

const lightTheme = EditorView.theme({
  "&": { height: "100%", fontSize: "13px", backgroundColor: "var(--bg)" },
  ".cm-scroller": { fontFamily: "var(--font-mono)", lineHeight: "1.6" },
  ".cm-gutters": { backgroundColor: "var(--surface-subtle)", color: "var(--text-subtle)", borderInlineEnd: "1px solid var(--border)" },
  ".cm-activeLine": { backgroundColor: "color-mix(in srgb, var(--brand-tint) 55%, transparent)" },
  ".cm-activeLineGutter": { backgroundColor: "var(--brand-tint)", color: "var(--text)" },
  "&.cm-focused .cm-selectionBackground, .cm-selectionBackground, ::selection": { backgroundColor: "var(--brand-tint-strong) !important" },
  ".cm-tooltip": { border: "1px solid var(--border)", borderRadius: "10px", boxShadow: "var(--elevation-pop)", overflow: "hidden" },
  ".cm-tooltip-autocomplete ul li[aria-selected]": { backgroundColor: "var(--brand)", color: "white" },
  ".cm-doc": { maxWidth: "360px", padding: "6px 8px", fontFamily: "var(--font-sans)", fontSize: "12px" },
  ".cm-doc code": { display: "block", marginTop: "4px", fontFamily: "var(--font-mono)", color: "var(--text-muted)" },
  ".cm-doc a": { display: "inline-block", marginTop: "4px", color: "var(--brand)" },
  ".cm-panels": { backgroundColor: "var(--surface-subtle)", borderColor: "var(--border)" },
}, { dark: false });
const darkExtras = EditorView.theme({
  "&": { height: "100%", fontSize: "13px" },
  ".cm-scroller": { fontFamily: "var(--font-mono)", lineHeight: "1.6" },
  ".cm-doc": { maxWidth: "360px", padding: "6px 8px", fontFamily: "var(--font-sans)", fontSize: "12px" },
  ".cm-doc code": { display: "block", marginTop: "4px", fontFamily: "var(--font-mono)", opacity: 0.75 },
  ".cm-doc a": { display: "inline-block", marginTop: "4px", color: "inherit", textDecoration: "underline" },
}, { dark: true });

export const themeExt = (dark: boolean): Extension => (dark ? [oneDark, darkExtras] : [lightTheme, syntaxHighlighting(defaultHighlightStyle, { fallback: true })]);

// The shared setup (basicSetup without the parts we configure ourselves).
export function baseExtensions(opts: { onSave: () => void; onChange: () => void; extraKeys?: { key: string; run: () => boolean }[] }): Extension {
  return [
    lineNumbers(), highlightActiveLineGutter(), highlightSpecialChars(), history(), foldGutter(), drawSelection(), dropCursor(),
    EditorState.allowMultipleSelections.of(true), indentOnInput(), bracketMatching(), closeBrackets(), autocompletion({ activateOnTyping: true }),
    rectangularSelection(), crosshairCursor(), highlightActiveLine(), highlightSelectionMatches(), lintGutter(),
    keymap.of([
      { key: "Mod-s", preventDefault: true, run: () => { opts.onSave(); return true; } },
      ...(opts.extraKeys ?? []),
      ...closeBracketsKeymap, ...defaultKeymap, ...searchKeymap, ...historyKeymap, ...foldKeymap, ...completionKeymap, indentWithTab,
    ]),
    EditorView.updateListener.of((u) => { if (u.docChanged) opts.onChange(); }),
  ];
}

// Theme-check problems → underlines (whole line when no column is known).
export function showProblems(view: EditorView, problems: Problem[]) {
  const doc = view.state.doc;
  const diags: Diagnostic[] = problems.map((p) => {
    const line = doc.line(Math.min(Math.max(p.line ?? 1, 1), doc.lines));
    return { from: line.from, to: Math.max(line.to, line.from + 1 > doc.length ? line.from : line.from + 1), severity: p.severity, message: p.message };
  });
  view.dispatch(setDiagnostics(view.state, diags));
}
