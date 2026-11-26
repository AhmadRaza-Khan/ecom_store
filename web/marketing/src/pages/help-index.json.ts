// The help center's index for the admin's help panel (specs-v2/59 §4): every
// help article in both languages with its section, headings and plain text,
// so the panel can search without a server and open the article inline
// (/help-embed/<slug>). Caddy lets the admin's origin read it (CORS,
// scripts/csp.mjs).
import type { APIRoute } from "astro";
import { getCollection } from "astro:content";
import { helpArticles, helpSections } from "../help-nav.mjs";

// plain turns an article's MDX into searchable text.
function plain(md: string) {
  return md
    .replace(/^import .*$/gm, "")
    .replace(/```[\s\S]*?```/g, " ")
    .replace(/<[^>]+>/g, " ")
    .replace(/!\[[^\]]*\]\([^)]*\)/g, " ")
    .replace(/\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/^:::.*$/gm, " ")
    .replace(/[#>*_`|]/g, " ")
    .replace(/\s+/g, " ")
    .trim();
}

export const GET: APIRoute = async () => {
  const entries = await getCollection("docs", (e) => /^(ar\/)?help(\/|$)/.test(e.id));
  const articles = entries.map((e) => {
    const ar = e.id.startsWith("ar/");
    const slug = e.id.replace(/^(ar\/)?help\/?/, "");
    const meta = helpArticles.find((a) => a.slug === slug);
    const body = e.body ?? "";
    return {
      slug,
      locale: ar ? "ar" : "en",
      title: e.data.title,
      description: e.data.description ?? "",
      section: meta?.section ?? "",
      url: `${ar ? "/ar" : ""}/help${slug ? `/${slug}` : ""}`,
      embed: slug ? `${ar ? "/ar" : ""}/help-embed/${slug}` : "",
      headings: [...body.matchAll(/^#{2,3} (.+)$/gm)].map((m) => (m[1] ?? "").trim()),
      text: plain(body).slice(0, 2000),
    };
  }).filter((a) => a.slug !== "").sort((a, b) => a.url.localeCompare(b.url));
  const sections = helpSections.map((s) => ({ id: s.id, label: s.label, ar: s.ar }));
  return new Response(JSON.stringify({ sections, articles }), { headers: { "Content-Type": "application/json; charset=utf-8" } });
};
