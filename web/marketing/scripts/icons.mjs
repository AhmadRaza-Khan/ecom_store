// Draws the brand mark (rounded square, one sharp corner, the letter س) as
// public/favicon.svg, favicon-32.png and apple-touch-icon.png. The glyph is
// turned into a path, so no font is needed to show it. Run after changing
// the mark: node scripts/icons.mjs
import { readFile, writeFile } from "node:fs/promises";
import satori from "satori";
import { Resvg } from "@resvg/resvg-js";

const brand = "#8A1538"; // tokens.css --brand
const white = "#FFFFFF";
const font = await readFile("node_modules/@fontsource/ibm-plex-sans-arabic/files/ibm-plex-sans-arabic-arabic-700-normal.woff");

const mark = (size, radius) => ({
  type: "div",
  props: {
    style: { width: size, height: size, display: "flex", alignItems: "center", justifyContent: "center", background: brand,
      borderRadius: `${radius}px ${radius}px ${radius}px ${Math.round(radius / 4)}px`, color: white, fontFamily: "Plex", fontSize: size * 0.62, paddingBottom: size * 0.08 },
    children: "س",
  },
});

const svg = await satori(mark(64, 16), { width: 64, height: 64, fonts: [{ name: "Plex", data: font, weight: 700, style: "normal" }] });
await writeFile("public/favicon.svg", svg);
const png = (w) => new Resvg(svg, { fitTo: { mode: "width", value: w } }).render().asPng();
await writeFile("public/favicon-32.png", png(32));
// The touch icon is square with the platform's own rounding.
const touch = await satori({ type: "div", props: { style: { width: 180, height: 180, display: "flex", alignItems: "center", justifyContent: "center", background: brand, color: white, fontFamily: "Plex", fontSize: 112, paddingBottom: 14 }, children: "س" } },
  { width: 180, height: 180, fonts: [{ name: "Plex", data: font, weight: 700, style: "normal" }] });
await writeFile("public/apple-touch-icon.png", new Resvg(touch).render().asPng());
console.log("icons written");
