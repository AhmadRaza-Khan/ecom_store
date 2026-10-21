import type { APIRoute } from "astro";
import { SITE_URL } from "../../lib/env";
import { site } from "../../content/site";

// RFC 9116. Expires a year after the build: the site is rebuilt daily.
export const GET: APIRoute = () => {
  const expires = new Date(Date.now() + 365 * 24 * 3600 * 1000).toISOString().replace(/\.\d+Z$/, "Z");
  const lines = [
    `Contact: mailto:${site.contact.email}`,
    `Expires: ${expires}`,
    "Preferred-Languages: en, ar",
    `Canonical: ${SITE_URL}/.well-known/security.txt`,
    `Policy: ${SITE_URL}/legal/security`,
    "",
  ];
  return new Response(lines.join("\n"), { headers: { "Content-Type": "text/plain; charset=utf-8" } });
};
