// Checks the admin's translations (specs 28 §5): every English key has an
// Arabic one (and no extras), the same {placeholders}, and ICU plural
// messages that parse and include an "other" form. Run: npm run check:i18n
import { registerHooks } from "node:module";

// The locale files import each other without extensions (Vite style).
registerHooks({
  resolve(spec, ctx, next) {
    try {
      return next(spec, ctx);
    } catch (e) {
      if (spec.startsWith(".") && !/\.(ts|tsx|js|mjs)$/.test(spec)) return next(spec + ".ts", ctx);
      throw e;
    }
  },
});
const { formatMessage } = await import("../src/lib/message.ts");
const { default: en } = await import("../src/locales/en.ts");
const { readFileSync, existsSync } = await import("node:fs");

// The platform's languages (one registry for Go and the admin). Required
// languages must be complete; others may be partial (English shows) but may
// not have keys English doesn't, or different {placeholders}.
const registry = JSON.parse(readFileSync(new URL("../../../internal/platform/i18n/languages.json", import.meta.url), "utf8"));

const problems = [];

// One key, one meaning: the module files are spread into one dictionary, so
// a key two files define with different text silently shows one file's text
// on the other's page (the Inventory page once read "Invoices").
{
  const { readdirSync } = await import("node:fs");
  const dir = new URL("../src/locales/", import.meta.url);
  for (const lang of ["en", "ar"]) {
    const seen = new Map();
    for (const file of readdirSync(dir).filter((x) => x.endsWith(`.${lang}.ts`) || x === `${lang}.ts`)) {
      for (const m of readFileSync(new URL(file, dir), "utf8").matchAll(/^\s*"([a-z0-9_.]+)":\s*("(?:[^"\\]|\\.)*")/gm)) {
        const prev = seen.get(m[1]);
        if (prev && prev.value !== m[2]) problems.push(`${lang}: "${m[1]}" means different things in ${prev.file} and ${file}`);
        else seen.set(m[1], { file, value: m[2] });
      }
    }
  }
}
const placeholders = (s) => {
  // Plain {name} placeholders, plus the variable of each plural block.
  const out = new Set();
  for (const m of s.matchAll(/\{(\w+)(?:, plural,|\})/g)) out.add(m[1]);
  return out;
};
const pluralsOK = (key, s, lang) => {
  for (const m of s.matchAll(/\{(\w+), plural,/g)) {
    const rest = s.slice(m.index);
    if (!/\bother\s*\{/.test(rest)) problems.push(`${key}: plural for {${m[1]}} has no "other" form`);
  }
  try {
    formatMessage(s, Object.fromEntries([...placeholders(s)].map((p) => [p, 2])), lang);
  } catch (e) {
    problems.push(`${key}: ${e.message}`);
  }
};
for (const key of Object.keys(en)) pluralsOK(key, en[key], "en");
const summary = [];
for (const lang of registry) {
  if (lang.code === "en") continue;
  const file = new URL(`../src/locales/${lang.code}.ts`, import.meta.url);
  if (!existsSync(file)) {
    if (lang.required) problems.push(`${lang.code}: src/locales/${lang.code}.ts is missing`);
    continue;
  }
  const { default: dict } = await import(file.href);
  let have = 0;
  for (const key of Object.keys(en)) {
    if (!(key in dict)) {
      if (lang.required) problems.push(`${key}: missing in ${lang.name}`);
      continue;
    }
    have++;
    const a = placeholders(en[key]), b = placeholders(dict[key]);
    for (const p of a) if (!b.has(p) && !/\{\{/.test(en[key])) problems.push(`${key}: ${lang.name} lacks {${p}}`);
    for (const p of b) if (!a.has(p) && !/\{\{/.test(dict[key])) problems.push(`${key}: ${lang.name} has unknown {${p}}`);
    pluralsOK(key, dict[key], lang.code);
  }
  for (const key of Object.keys(dict)) if (!(key in en)) problems.push(`${key}: ${lang.name} only`);
  summary.push(`${lang.name} ${Math.round((have / Object.keys(en).length) * 100)}%`);
}
if (problems.length) {
  console.error(`i18n: ${problems.length} problem(s)\n` + problems.map((p) => "  " + p).join("\n"));
  process.exit(1);
}
console.log(`i18n: ${Object.keys(en).length} English keys OK; ${summary.join(", ")}`);
