// Link check over dist/ (CI, after the build): every internal href/src must
// resolve to a built file, and every page must have its other-language twin.
// --external also requests the sign-up and sign-in URLs (the admin's
// /bff/login answers with a redirect to accounts) and the plans API.
import { readFile, readdir, stat } from "node:fs/promises";
import { join, relative } from "node:path";

const dist = new URL("../dist", import.meta.url).pathname;
const problems = [];
const exists = async (p) => stat(p).then((s) => s.isFile(), () => false);

async function* pages(dir) {
  for (const e of await readdir(dir, { withFileTypes: true })) {
    const p = join(dir, e.name);
    if (e.isDirectory()) yield* pages(p);
    else if (p.endsWith(".html")) yield p;
  }
}

async function resolves(path) {
  const clean = decodeURI(path.split(/[?#]/)[0]);
  if (clean === "/" || clean === "") return exists(join(dist, "index.html"));
  const base = join(dist, clean);
  return (await exists(base)) || (await exists(`${base}.html`)) || (await exists(join(base, "index.html")));
}

const external = new Set();
let count = 0;
for await (const file of pages(dist)) {
  const html = await readFile(file, "utf8");
  for (const [, attr, url] of html.matchAll(/\s(href|src|srcset)="([^"]+)"/g)) {
    for (const u of attr === "srcset" ? url.split(",").map((s) => s.trim().split(" ")[0]) : [url]) {
      if (u.startsWith("/") && !u.startsWith("//")) {
        count++;
        if (!(await resolves(u))) problems.push(`${relative(dist, file)}: broken link ${u}`);
      } else if (/\/bff\/login\?/.test(u)) external.add(u.replace(/&amp;/g, "&"));
    }
  }
  const rel = "/" + relative(dist, file).replace(/\.html$/, "").replace(/(^|\/)index$/, "");
  if (rel.endsWith("404")) continue;
  const twin = rel.startsWith("/ar") ? rel.slice(3) || "/" : `/ar${rel === "/" ? "" : rel}`;
  if (!(await resolves(twin))) problems.push(`${rel}: no ${rel.startsWith("/ar") ? "English" : "Arabic"} page at ${twin}`);
}

if (process.argv.includes("--external")) {
  const one = [...external][0];
  const urls = [...new Set([one, one && one.replace(/[?&]signup=1/, ""), process.env.PLANS_URL].filter(Boolean))];
  for (const u of urls) {
    try {
      const res = await fetch(u, { redirect: "manual", signal: AbortSignal.timeout(15_000) });
      if (res.status >= 400) problems.push(`${u} answered ${res.status}`);
    } catch (e) {
      problems.push(`${u}: ${e.message}`);
    }
  }
}

if (problems.length) {
  console.error(problems.map((p) => `✗ ${p}`).join("\n"));
  process.exit(1);
}
console.log(`links: ${count} internal links OK; ${external.size} sign-up/sign-in URLs`);
