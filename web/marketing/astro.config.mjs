// @ts-check
import { defineConfig } from "astro/config";
import preact from "@astrojs/preact";
import sitemap from "@astrojs/sitemap";
import { loadEnv } from "vite";

const env = loadEnv(process.env.NODE_ENV ?? "production", process.cwd(), "");
const site = env.PUBLIC_SITE_URL || "https://sooquna.com";
const arabic = env.PUBLIC_ENABLE_AR === "true";

// sooquna.com (specs 04): static HTML, English at /, Arabic at /ar/.
// Arabic pages are built either way; until the native review is done
// (PUBLIC_ENABLE_AR=false) they're noindex and left out of the sitemap.
export default defineConfig({
  site,
  output: "static",
  trailingSlash: "never",
  build: { format: "file", inlineStylesheets: "auto" },
  i18n: { locales: ["en", "ar"], defaultLocale: "en", routing: { prefixDefaultLocale: false } },
  integrations: [
    preact(),
    sitemap({
      filter: (page) => (arabic || !new URL(page).pathname.startsWith("/ar")) && !new URL(page).pathname.startsWith("/partners/join"),
      i18n: arabic ? { defaultLocale: "en", locales: { en: "en", ar: "ar" } } : undefined,
    }),
  ],
  image: { responsiveStyles: true },
  vite: { build: { assetsInlineLimit: 2048 } },
});
