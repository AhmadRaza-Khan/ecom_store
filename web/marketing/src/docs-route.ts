// Starlight route middleware. One Starlight site holds two areas: the theme
// docs (specs 33, /docs) and the merchant help center (specs-v2/59, /help).
// Each page gets its own area's sidebar, title and home link.
//
// Until the Arabic pages pass their native review (PUBLIC_ENABLE_AR, as for
// the rest of the site), Arabic pages are noindex and English pages don't
// point search engines at them.
import { defineRouteMiddleware } from "@astrojs/starlight/route-data";
import { ARABIC_PUBLIC } from "./lib/env";

type Entry = { type: "link"; href: string } | { type: "group"; entries: Entry[] };

/** isHelp: the path is in the help center (/help, /ar/help/…). */
export const isHelp = (path: string) => /^\/(ar\/)?help(\/|\.html$|$)/.test(path);

const inArea = (e: Entry, help: boolean): boolean =>
  e.type === "link" ? isHelp(new URL(e.href, "https://x").pathname) === help : e.entries.some((c) => inArea(c, help));

export const onRequest = defineRouteMiddleware((context) => {
  const route = context.locals.starlightRoute;
  const help = isHelp(context.url.pathname);
  const ar = route.locale === "ar";

  route.sidebar = (route.sidebar as Entry[]).filter((e) => inArea(e, help)) as typeof route.sidebar;
  if (help) {
    const docsTitle = ar ? "وثائق سوقنا" : "Sooquna Docs";
    const helpTitle = ar ? "مساعدة سوقنا" : "Sooquna Help";
    route.siteTitle = helpTitle;
    route.siteTitleHref = ar ? "/ar/help" : "/help";
    for (const h of route.head) {
      if (h.tag === "title" && typeof h.content === "string") h.content = h.content.replace(docsTitle, helpTitle);
      if (h.tag === "meta" && h.attrs?.property === "og:site_name") h.attrs.content = helpTitle;
    }
  }

  if (ARABIC_PUBLIC) return;
  route.head = route.head.filter((h) => !(h.tag === "link" && h.attrs?.rel === "alternate" && h.attrs?.hreflang === "ar"));
  if (ar) route.head.push({ tag: "meta", attrs: { name: "robots", content: "noindex" } });
});
