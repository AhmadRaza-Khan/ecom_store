import type { APIRoute } from "astro";
import { SITE_URL } from "../lib/env";

// Pages kept out of search (Arabic before its review, /partners/join) say so
// with a noindex tag, which crawlers only see if they may fetch the page.
export const GET: APIRoute = () =>
  new Response(["User-agent: *", "Allow: /", "", `Sitemap: ${SITE_URL}/sitemap-index.xml`, ""].join("\n"), {
    headers: { "Content-Type": "text/plain; charset=utf-8" },
  });
