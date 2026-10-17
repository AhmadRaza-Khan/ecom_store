import en, { type Dict } from "../i18n/en";
import ar from "../i18n/ar";

export const locales = ["en", "ar"] as const;
export type Locale = (typeof locales)[number];

const dicts: Record<Locale, Dict> = { en, ar };

/** The page text in a language (src/i18n/{en,ar}.ts). */
export const t = (locale: Locale): Dict => dicts[locale];

export const dir = (locale: Locale) => (locale === "ar" ? "rtl" : "ltr");

/** A site path in a language: "/pricing" -> "/ar/pricing". */
export function href(locale: Locale, path: string): string {
  const p = path === "" ? "/" : path;
  if (locale === "en") return p;
  return p === "/" ? "/ar" : `/ar${p}`;
}

/** The path without its language prefix. */
export function unprefixed(pathname: string): string {
  const p = pathname.replace(/\/+$/, "") || "/";
  if (p === "/ar") return "/";
  return p.startsWith("/ar/") ? p.slice(3) : p;
}

/** Fills {name} placeholders. */
export function fill(text: string, vars: Record<string, string | number>): string {
  return text.replace(/\{(\w+)\}/g, (m, k: string) => (k in vars ? String(vars[k]) : m));
}

/** getStaticPaths for a page that exists in both languages ([...lang]). */
export function localePaths() {
  return locales.map((locale) => ({ params: { lang: locale === "en" ? undefined : locale }, props: { locale } }));
}

/** getStaticPaths for /<lang>/<section>/<slug> pages. */
export function localeSlugPaths(slugs: readonly string[]) {
  return locales.flatMap((locale) =>
    slugs.map((slug) => ({ params: { lang: locale === "en" ? undefined : locale, slug }, props: { locale, slug } })),
  );
}
