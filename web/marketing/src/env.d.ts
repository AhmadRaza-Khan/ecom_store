/// <reference types="astro/client" />

interface ImportMetaEnv {
  readonly PUBLIC_SITE_URL?: string;
  readonly PUBLIC_ADMIN_URL?: string;
  readonly PUBLIC_API_URL?: string;
  readonly PUBLIC_ENABLE_AR?: string;
  readonly PUBLIC_TURNSTILE_SITE_KEY?: string;
  readonly PUBLIC_CF_ANALYTICS_TOKEN?: string;
  readonly PUBLIC_GA4_ID?: string;
  readonly PUBLIC_STATUS_URL?: string;
  readonly MARKETING_ENV?: string;
  readonly PLANS_SOURCE?: string;
}

interface ImportMeta {
  readonly env: ImportMetaEnv;
}
