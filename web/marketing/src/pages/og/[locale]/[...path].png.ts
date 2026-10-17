import type { APIRoute } from "astro";
import { readFile } from "node:fs/promises";
import { resolve } from "node:path";
import satori from "satori";
import { Resvg } from "@resvg/resvg-js";
import { locales, t, type Locale } from "../../../lib/i18n";
import { routes } from "../../../lib/routes";
import { colors } from "../../../styles/tokens";
import { accents } from "../../../i18n/accents";

// Share images (Open Graph, 1200×630), one per page and language, drawn at
// build time from the page title.
export function getStaticPaths() {
  return locales.flatMap((locale) =>
    routes.map((r) => ({ params: { locale, path: r.path === "/" ? "home" : r.path.slice(1) }, props: { locale, title: r.title(t(locale)) } })),
  );
}

const font = (pkg: string, file: string) => readFile(resolve(process.cwd(), "node_modules/@fontsource", pkg, "files", file));
let fonts: Promise<{ name: string; data: Buffer; weight: 700 | 800 | 500; style: "normal" }[]> | undefined;
const loadFonts = () =>
  (fonts ??= Promise.all([
    font("manrope", "manrope-latin-800-normal.woff").then((data) => ({ name: "Manrope", data, weight: 800 as const, style: "normal" as const })),
    font("dm-sans", "dm-sans-latin-500-normal.woff").then((data) => ({ name: "DM Sans", data, weight: 500 as const, style: "normal" as const })),
    font("ibm-plex-sans-arabic", "ibm-plex-sans-arabic-arabic-700-normal.woff").then((data) => ({ name: "Plex Arabic", data, weight: 700 as const, style: "normal" as const })),
  ]));

type Node = { type: string; props: Record<string, unknown> & { children?: unknown } };
const h = (type: string, style: Record<string, unknown>, children?: unknown): Node => ({ type, props: { style, children } });

export const GET: APIRoute = async ({ props }) => {
  const { locale, title } = props as { locale: Locale; title: string };
  const ar = locale === "ar";
  const d = t(locale);
  // Satori sizes boxes as content-box: the frame is inset, not padded.
  const tree = h("div", { width: 1200, height: 630, display: "flex", position: "relative", background: colors.brandDeep, color: colors.onBrand, fontFamily: "Manrope" }, [
    h("div", { position: "absolute", right: ar ? undefined : 10, left: ar ? 10 : undefined, bottom: -150, fontSize: 480, fontFamily: "Plex Arabic", color: colors.ghostOnDark, lineHeight: 1 }, "س"),
    h("div", { position: "absolute", top: 64, bottom: 64, left: 72, right: 72, display: "flex", flexDirection: "column", justifyContent: "space-between", alignItems: ar ? "flex-end" : "flex-start" }, [
      h("div", { display: "flex", alignItems: "center", gap: 16 }, [
        h("div", { width: 52, height: 52, borderRadius: "14px 14px 14px 4px", background: colors.brand, display: "flex", alignItems: "center", justifyContent: "center", fontFamily: "Plex Arabic", fontSize: 30, color: colors.onBrand }, "س"),
        h("div", { fontSize: 42, fontWeight: 800, letterSpacing: "-0.06em" }, "sooquna"),
      ]),
      h("div", { display: "flex", fontSize: title.length > 48 ? 62 : 74, fontWeight: 800, lineHeight: ar ? 1.3 : 1.05, letterSpacing: ar ? 0 : "-0.05em",
        fontFamily: ar ? "Plex Arabic" : "Manrope", maxWidth: 1000, textAlign: ar ? "right" : "left" }, title),
      h("div", { display: "flex", alignItems: "center", gap: 14, fontSize: 26, color: colors.onDarkMuted, fontFamily: "DM Sans" }, [
        ...(ar ? [] : [h("span", {}, d.common.origin), h("span", {}, "·")]),
        h("span", { fontFamily: "Plex Arabic", color: colors.brandOnDark }, accents.origin),
      ]),
    ]),
  ]);
  const svg = await satori(tree as never, { width: 1200, height: 630, fonts: await loadFonts() });
  const png = new Resvg(svg, { fitTo: { mode: "width", value: 1200 } }).render().asPng();
  return new Response(new Uint8Array(png), { headers: { "Content-Type": "image/png" } });
};
