// Content checks (npm run typecheck; CI). Fails the build when:
//  - the reference design's leftovers appear (marketing_site.md §1, §15);
//  - a colour is written outside the token files (§4);
//  - an Arabic copy file lost its "NEEDS NATIVE REVIEW" marker (§10);
//  - facts the copy states drift from the platform's code (CLAIMS.md);
//  - tokens.ts disagrees with tokens.css;
//  - with --dist and MARKETING_ENV=production: a TODO(ahmad) placeholder
//    reached the built site.
import { readFile, readdir } from "node:fs/promises";
import { join, relative } from "node:path";

const root = new URL("..", import.meta.url).pathname;
const repo = join(root, "../..");
const problems = [];
const fail = (msg) => problems.push(msg);

async function* walk(dir) {
  for (const e of await readdir(dir, { withFileTypes: true })) {
    const p = join(dir, e.name);
    if (e.isDirectory()) yield* walk(p);
    else yield p;
  }
}

// 1. Words that must not appear anywhere in the site's source.
const banned = /velora|fictional|illustrative|\bconcept\b|\bdemo\b|lorem ipsum/i;
for await (const f of walk(join(root, "src"))) {
  if (!/\.(astro|tsx?|css|md|mjs)$/.test(f)) continue;
  const text = await readFile(f, "utf8");
  text.split("\n").forEach((line, i) => {
    if (banned.test(line)) fail(`${relative(root, f)}:${i + 1}: banned word: ${line.trim().slice(0, 80)}`);
  });
}

// 2. Colours only in the token files.
const colour = /#[0-9a-fA-F]{3,8}\b|\brgba?\(\s*\d/;
const tokenFiles = new Set(["src/styles/tokens.css", "src/styles/tokens.ts"]);
for await (const f of walk(join(root, "src"))) {
  const rel = relative(root, f);
  if (!/\.(astro|tsx?|css)$/.test(f) || tokenFiles.has(rel)) continue;
  const text = await readFile(f, "utf8");
  text.split("\n").forEach((line, i) => {
    // "#SQ-2048" order numbers and in-page anchors aren't colours.
    const m = line.replace(/#SQ-\d+/g, "").replace(/href=\{?[`"']#[\w-]+/g, "").match(colour);
    if (m) fail(`${rel}:${i + 1}: colour outside the tokens: ${m[0]}`);
  });
}

// 3. Arabic copy stays marked until a native speaker has reviewed it.
for (const f of ["src/i18n/ar.ts", "src/i18n/accents.ts", "src/i18n/storefront.ts"]) {
  if (!(await readFile(join(root, f), "utf8")).includes("NEEDS NATIVE REVIEW")) fail(`${f}: missing "// NEEDS NATIVE REVIEW"`);
}
// The Arabic docs (specs 33) carry the marker too, and say when they were
// translated (the "translation pending" banner compares it with the English).
for await (const f of walk(join(root, "src/content/docs/ar"))) {
  const rel = relative(root, f);
  const text = await readFile(f, "utf8");
  if (!text.includes("NEEDS NATIVE REVIEW")) fail(`${rel}: missing a NEEDS NATIVE REVIEW comment`);
  if (!/^translated: \d{4}-\d{2}-\d{2}$/m.test(text)) fail(`${rel}: missing "translated: <date>" in the front matter`);
}

// The help center (specs-v2/59): every article in src/help-nav.mjs exists in
// English with an `updated` date, the top ones in Arabic too (§6: the top 50
// at launch); every help page is in the nav; `related` points at articles;
// screenshots an article shows exist in its language.
{
  const { helpArticles } = await import(join(root, "src/help-nav.mjs"));
  const slugs = new Set(helpArticles.map((a) => a.slug));
  const exists = async (p) => readFile(p, "utf8").then((t) => t, () => null);
  for (const a of helpArticles) {
    const en = await exists(join(root, `src/content/docs/help/${a.slug}.mdx`));
    if (en === null) fail(`help: ${a.slug} is in the nav but src/content/docs/help/${a.slug}.mdx is missing`);
    else if (!/^updated: \d{4}-\d{2}-\d{2}$/m.test(en)) fail(`help/${a.slug}.mdx: missing "updated: <date>"`);
    if (a.top && (await exists(join(root, `src/content/docs/ar/help/${a.slug}.mdx`))) === null) fail(`help: ${a.slug} is a top article but has no Arabic copy`);
  }
  for (const lang of ["", "ar/"]) {
    for await (const f of walk(join(root, `src/content/docs/${lang}help`))) {
      const slug = relative(join(root, `src/content/docs/${lang}help`), f).replace(/\.mdx?$/, "");
      const text = await readFile(f, "utf8");
      if (slug !== "index" && !slugs.has(slug)) fail(`${relative(root, f)}: not in src/help-nav.mjs`);
      for (const m of text.matchAll(/^related:\s*\[(.*)\]$/gm)) {
        for (const r of m[1].split(",").map((x) => x.trim().replace(/^["']|["']$/g, "")).filter(Boolean)) {
          if (!slugs.has(r)) fail(`${relative(root, f)}: related article "${r}" doesn't exist`);
        }
      }
      if (lang && /\]\(\/help\//.test(text)) fail(`${relative(root, f)}: links to an English help page (use /ar/help/…)`);
      for (const m of text.matchAll(/assets\/help\/(en|ar)\/([\w-]+\.png)/g)) {
        if (m[1] !== (lang ? "ar" : "en")) fail(`${relative(root, f)}: shows a ${m[1]} screenshot (${m[2]})`);
        if ((await exists(join(root, "src/assets/help", m[1], m[2]))) === null) fail(`${relative(root, f)}: screenshot ${m[1]}/${m[2]} missing (make help-screenshots)`);
      }
    }
  }
}

// 4. Facts the copy states, against the code that makes them true.
const go = (p) => readFile(join(repo, p), "utf8");
const site = await readFile(join(root, "src/content/site.ts"), "utf8");
const partners = await readFile(join(root, "src/content/partners.ts"), "utf8");
const num = (text, re, what) => {
  const m = text.match(re);
  if (!m) fail(`can't find ${what}`);
  return m ? Number(m[1]) : NaN;
};
const billing = await go("internal/billing/service.go");
const partner = await go("internal/partner/service.go");
const facts = [
  ["trial length", num(site, /trialDays:\s*(\d+)/, "trialDays in site.ts"), num(billing, /DefaultTrialDays\s*=\s*(\d+)/, "billing.DefaultTrialDays")],
  ["partner share %", num(partners, /sharePercent:\s*(\d+)/, "sharePercent"), num(partner, /ReferralSharePct\s*=\s*"(\d+)/, "partner.ReferralSharePct")],
  ["partner share months", num(partners, /shareMonths:\s*(\d+)/, "shareMonths"), num(partner, /ReferralShareMonths\s*=\s*(\d+)/, "partner.ReferralShareMonths")],
];
const str = (text, re, what) => {
  const m = text.match(re);
  if (!m) fail(`can't find ${what}`);
  return m ? m[1] : "";
};
facts.push(["trial plan", str(site, /trialPlan:\s*"(\w+)"/, "trialPlan in site.ts"), str(billing, /TrialPlan\s*=\s*"(\w+)"/, "billing.TrialPlan")]);
for (const [what, ours, theirs] of facts) if (ours !== theirs) fail(`${what}: the site says ${ours}, the platform ${theirs}`);

// Integrations marked live must exist in the platform.
const integrations = await readFile(join(root, "src/content/integrations.ts"), "utf8");
const liveIds = [...integrations.matchAll(/id: "(\w+)"[^}]*status: "live"/g)].map((m) => m[1]);
const code = {
  skipcash: "internal/payments/skipcash.go", qnb: "internal/payments/qnb.go", sadad: "internal/payments/sadad.go", myfatoorah: "internal/payments/myfatoorah.go",
  tap: "internal/payments/tap.go", paylater: "internal/payments/paylater.go", tabby: "internal/payments/tabby.go", tamara: "internal/payments/tamara.go",
  aramex: "internal/couriers/aramex.go", dhl: "internal/couriers/dhl.go", nbox: "internal/couriers/nbox.go", whatsapp: "internal/notify/whatsapp.go",
  cod: "internal/payments/service.go", bank: "internal/payments/service.go", local: "internal/shipping/local.go", pickup: "internal/shipping/local.go",
  email: "internal/notify/service.go", google: "internal/marketing/feeds.go", meta: "internal/marketing/feeds.go", tiktok: "internal/marketing/feeds.go", snapchat: "internal/marketing/feeds.go",
};
for (const id of liveIds) {
  if (!code[id]) { fail(`integration "${id}" is live but has no code mapping (scripts/check-content.mjs, CLAIMS.md)`); continue; }
  try { await go(code[id]); } catch { fail(`integration "${id}" is live but ${code[id]} doesn't exist`); }
}

// 5. tokens.ts mirrors tokens.css.
const css = await readFile(join(root, "src/styles/tokens.css"), "utf8");
const ts = await readFile(join(root, "src/styles/tokens.ts"), "utf8");
const cssVar = (name) => css.match(new RegExp(`--${name}:\\s*([^;]+);`))?.[1].trim().toUpperCase();
const pairs = { brand: "brand", brandDeep: "brand-deep", brandOnDark: "brand-on-dark", bg: "bg", onBrand: "on-brand", onDarkMuted: "on-dark-muted" };
for (const [k, v] of Object.entries(pairs)) {
  const tv = ts.match(new RegExp(`${k}:\\s*"([^"]+)"`))?.[1].toUpperCase();
  if (tv !== cssVar(v)) fail(`tokens.ts ${k} (${tv}) differs from tokens.css --${v} (${cssVar(v)})`);
}

// 6. Production builds carry no placeholders.
if (process.argv.includes("--dist")) {
  const production = process.env.MARKETING_ENV === "production";
  let count = 0;
  for await (const f of walk(join(root, "dist"))) {
    if (!f.endsWith(".html")) continue;
    const n = ((await readFile(f, "utf8")).match(/TODO\(ahmad\)/g) || []).length;
    if (n) {
      count += n;
      if (production) fail(`${relative(root, f)}: ${n} TODO(ahmad) placeholder(s) in a production build`);
    }
  }
  if (!production && count) console.log(`content: ${count} TODO(ahmad) placeholders in dist (allowed outside production)`);
}

if (problems.length) {
  console.error(problems.map((p) => `✗ ${p}`).join("\n"));
  process.exit(1);
}
console.log("content: OK");
