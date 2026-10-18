// Starlight route middleware (specs 33): until the Arabic docs pass their
// native review (PUBLIC_ENABLE_AR, as for the rest of the site), Arabic pages
// are noindex and English pages don't point search engines at them.
import { defineRouteMiddleware } from "@astrojs/starlight/route-data";
import { ARABIC_PUBLIC } from "./lib/env";

export const onRequest = defineRouteMiddleware((context) => {
  if (ARABIC_PUBLIC) return;
  const route = context.locals.starlightRoute;
  route.head = route.head.filter((h) => !(h.tag === "link" && h.attrs?.rel === "alternate" && h.attrs?.hreflang === "ar"));
  if (route.locale === "ar") route.head.push({ tag: "meta", attrs: { name: "robots", content: "noindex" } });
});
