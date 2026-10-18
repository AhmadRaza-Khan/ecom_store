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
      // Out: Arabic before its review, the sign-up forwarder, error pages.
      filter: (page) => {
        const path = new URL(page).pathname;
        return (arabic || !/^\/ar(\/|$)/.test(path)) && !/^(\/ar)?\/(partners\/join|404)/.test(path);
      },
      i18n: arabic ? { defaultLocale: "en", locales: { en: "en", ar: "ar" } } : undefined,
    }),
  ],
  image: { responsiveStyles: true },
  // `make marketing-dev`: served at https://sooquna.test:8443 through local
  // Caddy (deploy/caddy/Caddyfile.dev), hot reload over the same host.
  server: { host: "0.0.0.0", port: 4321 },
  vite: {
    build: { assetsInlineLimit: 2048 },
    server: { strictPort: true, allowedHosts: ["sooquna.test", "www.sooquna.test"], hmr: { host: "sooquna.test", clientPort: 8443, protocol: "wss" } },
  },
});
