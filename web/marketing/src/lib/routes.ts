import type { Dict } from "../i18n/en";
import { audienceSlugs, featureSlugs, legalSlugs } from "../content/pages";

// Every page, for share images (pages/og) and the link check. Both
// languages have each page (/ar + path).
export type Route = { path: string; title: (d: Dict) => string };

const join = (a: string, b: string) => `${a} ${b}`;

export const routes: Route[] = [
  { path: "/", title: (d) => join(d.home.hero.title, d.home.hero.titleEm) },
  { path: "/features", title: (d) => join(d.features.overview.title, d.features.overview.titleEm) },
  ...featureSlugs.map((s) => ({ path: `/features/${s}`, title: (d: Dict) => join(d.features.pages[s].title, d.features.pages[s].titleEm) })),
  ...audienceSlugs.map((s) => ({ path: `/for/${s}`, title: (d: Dict) => join(d.audiences.pages[s].title, d.audiences.pages[s].titleEm) })),
  { path: "/pricing", title: (d) => join(d.pricing.title, d.pricing.titleEm) },
  { path: "/partners", title: (d) => join(d.partners.title, d.partners.titleEm) },
  { path: "/themes", title: (d) => join(d.themes.title, d.themes.titleEm) },
  { path: "/apps", title: (d) => join(d.apps.title, d.apps.titleEm) },
  { path: "/faq", title: (d) => join(d.help.title, d.help.titleEm) },
  { path: "/contact", title: (d) => join(d.contact.title, d.contact.titleEm) },
  { path: "/about", title: (d) => join(d.about.title, d.about.titleEm) },
  ...legalSlugs.map((s) => ({ path: `/legal/${s}`, title: (d: Dict) => d.legal.pages[s].title })),
];

/** The share image of a page: /og/<locale>/<path>.png. */
export const ogPath = (locale: string, path: string) => `/og/${locale}/${path === "/" ? "home" : path.slice(1)}.png`;
