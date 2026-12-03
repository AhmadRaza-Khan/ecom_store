// @ts-check
import { defineConfig } from "astro/config";
import preact from "@astrojs/preact";
import sitemap from "@astrojs/sitemap";
import starlight from "@astrojs/starlight";
import { loadEnv } from "vite";
import { generate } from "./scripts/docs-reference.mjs";
import docsCleanURLs from "./scripts/docs-clean-urls.mjs";
import { helpSidebar } from "./src/help-nav.mjs";

const env = loadEnv(process.env.NODE_ENV ?? "production", process.cwd(), "");
const site = env.PUBLIC_SITE_URL || "https://sooquna.com";
const arabic = env.PUBLIC_ENABLE_AR === "true";
// "Edit on GitHub" stays hidden while the repository is private (specs 33 §1).
const editBase = env.PUBLIC_DOCS_EDIT_URL || "";

// The Liquid and settings reference is generated from internal/theme/spec
// before anything reads the docs collection (scripts/docs-reference.mjs).
const { sidebar: ref } = await generate();

/** @param {string} slug @param {string} label @param {string} ar */
const page = (slug, label, ar) => ({ slug: `docs/${slug}`, label, translations: { ar } });
/** @param {string} label @param {string} ar @param {any[]} items */
const group = (label, ar, items, collapsed = false) => ({ label, translations: { ar }, collapsed, items });
const sidebar = [
  group("Getting started", "البدء", [
    { slug: "docs", label: "Overview of themes", translations: { ar: "نظرة عامة على الثيمات" } },
    page("getting-started/how-rendering-works", "How rendering works", "كيف تُعرض الصفحات"),
    page("getting-started/quick-start", "Quick start: edit Sahil", "بداية سريعة: تعديل ثيم ساحل"),
    page("getting-started/first-section", "Create your first section", "أنشئ أول قسم"),
    page("getting-started/custom-page", "Create a custom page", "أنشئ صفحة مخصصة"),
    page("getting-started/workflow", "Development workflow", "سير عمل التطوير"),
  ]),
  group("Architecture", "البنية", [
    page("architecture/directory-structure", "Directory structure", "بنية المجلدات"),
    page("architecture/layouts", "Layouts", "التخطيطات"),
    page("architecture/templates", "Templates", "القوالب"),
    page("architecture/sections", "Sections", "الأقسام"),
    page("architecture/blocks", "Blocks", "الكتل"),
    page("architecture/snippets", "Snippets and render", "المقتطفات و render"),
    page("architecture/custom-pages", "Custom pages", "الصفحات المخصصة"),
    page("architecture/assets", "Assets", "الملفات الثابتة"),
    page("architecture/config", "Config", "الإعدادات"),
    page("architecture/locales", "Locales", "ملفات اللغات"),
  ], true),
  group("Settings", "الإعدادات", [
    ref.settings,
    page("settings/dynamic-sources", "Dynamic sources and metafields", "المصادر الديناميكية والحقول المخصصة"),
    page("settings/color-schemes", "Color schemes", "أنظمة الألوان"),
    page("settings/fonts", "Fonts", "الخطوط"),
  ], true),
  group("Liquid reference", "مرجع Liquid", [
    page("liquid/basics", "Basics", "الأساسيات"),
    page("liquid/autoescape", "Auto-escaping", "الترميز التلقائي"),
    ref.tags,
    ref.filters,
    ref.objects,
    page("liquid/pagination", "Pagination", "تقسيم الصفحات"),
    page("liquid/limits", "Limits", "الحدود"),
  ], true),
  group("Storefront features", "ميزات المتجر", [
    page("storefront/cart-api", "Cart AJAX API", "واجهة السلة"),
    page("storefront/section-rendering", "Section rendering API", "واجهة عرض الأقسام"),
    page("storefront/predictive-search", "Predictive search", "البحث التنبؤي"),
    page("storefront/filters", "Collection filters", "مرشحات المجموعات"),
    page("storefront/product-forms", "Product forms and variants", "نماذج المنتج والخيارات"),
    page("storefront/localization", "Languages and RTL", "اللغات والاتجاه من اليمين لليسار"),
    page("storefront/customer-accounts", "Customer accounts", "حسابات العملاء"),
    page("storefront/forms", "Contact and newsletter forms", "نماذج التواصل والنشرة"),
    page("storefront/store-features", "Store features", "ميزات المتجر المدمجة"),
    page("storefront/password-page", "Password page", "صفحة كلمة المرور"),
    page("storefront/metaobject-pages", "Metaobject pages", "صفحات الكائنات المخصصة"),
    page("storefront/customer-events", "Customer events", "أحداث العملاء"),
  ], true),
  group("Best practices", "أفضل الممارسات", [
    page("best-practices/performance", "Performance", "الأداء"),
    page("best-practices/accessibility", "Accessibility", "سهولة الوصول"),
    page("best-practices/rtl-arabic", "RTL and Arabic typography", "العربية والاتجاه من اليمين لليسار"),
    page("best-practices/seo", "SEO", "تحسين محركات البحث"),
    page("best-practices/security", "Security", "الأمان"),
    page("best-practices/theme-check", "Theme check", "فحص الثيم"),
  ], true),
  group("Porting a Liquid theme", "نقل ثيم Liquid", [
    page("migrating", "Porting checklist", "قائمة النقل"),
    page("migrating/differences", "Differences", "الاختلافات"),
    page("migrating/compatibility", "Compatibility matrix", "جدول التوافق"),
    page("migrating/porting-a-dawn-section", "Example: port a Dawn section", "مثال: نقل قسم من Dawn"),
  ], true),
  group("Themes", "الثيمات", [
    page("themes/sahil", "Sahil", "ساحل"),
    page("themes/sufra", "Sufra", "سفرة"),
    page("themes/anbar", "Anbar", "عنبر"),
    page("themes/dukkan", "Dukkan", "دكان"),
    page("themes/cli", "Theme CLI", "أداة القوالب (CLI)"),
    page("themes/github", "GitHub sync", "المزامنة مع GitHub"),
    page("themes/publishing", "Publishing themes", "نشر الثيمات"),
    page("themes/theme-store", "Selling in the theme store", "البيع في متجر القوالب"),
  ], true),
  group("Apps", "التطبيقات", [
    page("apps/building-apps", "Building apps", "بناء التطبيقات"),
    page("apps/extensions", "App extensions", "إضافات التطبيقات"),
    page("apps/functions", "Functions", "الدوال"),
    page("apps/checkout-extensions", "Checkout extensions", "إضافات الدفع"),
    page("apps/pixels", "Pixels", "البكسلات"),
    page("apps/app-store", "The App Store", "متجر التطبيقات"),
    page("apps/billing", "Billing API", "واجهة الفوترة"),
  ], true),
  group("API", "الواجهة البرمجية", [
    page("api", "API overview", "نظرة عامة على الواجهة"),
    ref.api,
    ref.graphql,
  ], true),
  page("changelog", "Changelog", "سجل التغييرات"),
  page("deprecations", "Deprecations", "الميزات المتقادمة"),
];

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
    // The theme docs (specs 33) at /docs and /ar/docs, and the merchant help
    // center (specs-v2/59) at /help and /ar/help: one Starlight site, two
    // areas (src/docs-route.ts shows each area its own sidebar and title).
    // Languages come from the i18n block above. Starlight's own 404 is off:
    // the site has one.
    starlight({
      title: { en: "Sooquna Docs", ar: "وثائق سوقنا" },
      description: "Build and customise Sooquna themes: Liquid reference, sections, blocks, settings and storefront APIs.",
      logo: { light: "./src/assets/brand/docs-logo.png", dark: "./src/assets/brand/docs-logo-on-dark.png", alt: "Sooquna", replacesTitle: true },
      favicon: "/favicon-32.png",
      disable404Route: true,
      pagefind: true,
      lastUpdated: false,
      editLink: editBase ? { baseUrl: editBase } : undefined,
      customCss: [
        "@fontsource/dm-sans/latin-400.css",
        "@fontsource/dm-sans/latin-700.css",
        "@fontsource/manrope/latin-800.css",
        "@fontsource/ibm-plex-sans-arabic/arabic-400.css",
        "@fontsource/ibm-plex-sans-arabic/arabic-600.css",
        "./src/styles/tokens.css",
        "./src/styles/docs.css",
      ],
      components: {
        Banner: "./src/components/docs/Banner.astro",
        Footer: "./src/components/docs/Footer.astro",
        SiteTitle: "./src/components/docs/SiteTitle.astro",
        LanguageSelect: "./src/components/docs/LanguageSelect.astro",
      },
      routeMiddleware: "./src/docs-route.ts",
      head: [
        { tag: "link", attrs: { rel: "icon", href: "/favicon.ico", sizes: "48x48" } },
        { tag: "link", attrs: { rel: "apple-touch-icon", href: "/apple-touch-icon.png" } },
        { tag: "meta", attrs: { property: "og:image", content: `${site}/og/en/home.png` } },
        { tag: "meta", attrs: { name: "twitter:card", content: "summary_large_image" } },
      ],
      expressiveCode: { themes: ["github-light", "github-dark"], styleOverrides: { borderRadius: "10px" } },
      sidebar: [...sidebar, ...helpSidebar()],
    }),
    docsCleanURLs(), // after Starlight: Pagefind indexes first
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
