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
const { default: ar } = await import("../src/locales/ar.ts");

const problems = [];
const placeholders = (s) => {
  // Plain {name} placeholders, plus the variable of each plural block.
  const out = new Set();
  for (const m of s.matchAll(/\{(\w+)(?:, plural,|\})/g)) out.add(m[1]);
  return out;
};
const pluralsOK = (key, s) => {
  for (const m of s.matchAll(/\{(\w+), plural,/g)) {
    const rest = s.slice(m.index);
    if (!/\bother\s*\{/.test(rest)) problems.push(`${key}: plural for {${m[1]}} has no "other" form`);
  }
  try {
    formatMessage(s, Object.fromEntries([...placeholders(s)].map((p) => [p, 2])), "ar");
  } catch (e) {
    problems.push(`${key}: ${e.message}`);
  }
};
for (const key of Object.keys(en)) {
  if (!(key in ar)) { problems.push(`${key}: missing in Arabic`); continue; }
  const a = placeholders(en[key]), b = placeholders(ar[key]);
  for (const p of a) if (!b.has(p) && !/\{\{/.test(en[key])) problems.push(`${key}: Arabic lacks {${p}}`);
  for (const p of b) if (!a.has(p) && !/\{\{/.test(ar[key])) problems.push(`${key}: Arabic has unknown {${p}}`);
  pluralsOK(key, en[key]);
  pluralsOK(key, ar[key]);
}
for (const key of Object.keys(ar)) if (!(key in en)) problems.push(`${key}: Arabic only`);
if (problems.length) {
  console.error(`i18n: ${problems.length} problem(s)\n` + problems.map((p) => "  " + p).join("\n"));
  process.exit(1);
}
console.log(`i18n: ${Object.keys(en).length} keys OK in English and Arabic`);
