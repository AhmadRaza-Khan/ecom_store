// Build settings (.env.example). PUBLIC_* values end up in the HTML.
const e = import.meta.env;
const trim = (u: string) => u.replace(/\/+$/, "");

export const SITE_URL = trim(e.PUBLIC_SITE_URL || "https://sooquna.com");
export const ADMIN_URL = trim(e.PUBLIC_ADMIN_URL || "https://admin.sooquna.com");
export const API_URL = trim(e.PUBLIC_API_URL || "https://api.sooquna.com");
/** Arabic is public (switch shown, indexed, hreflang) only after the native review. */
export const ARABIC_PUBLIC = e.PUBLIC_ENABLE_AR === "true";
export const TURNSTILE_SITE_KEY = e.PUBLIC_TURNSTILE_SITE_KEY || "";
export const CF_ANALYTICS_TOKEN = e.PUBLIC_CF_ANALYTICS_TOKEN || "";
export const GA4_ID = e.PUBLIC_GA4_ID || "";
export const STATUS_URL = e.PUBLIC_STATUS_URL || "";
/** Production builds refuse placeholder content and non-live prices. */
export const PRODUCTION = e.MARKETING_ENV === "production";
