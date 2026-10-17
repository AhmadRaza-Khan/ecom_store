import { ADMIN_URL } from "./env";
import type { Locale } from "./i18n";

// Sign-up and sign-in are the platform's own flow (no screens here): the
// admin's BFF starts OAuth on accounts.sooquna.com (?signup=1 opens sign-up,
// ?lang picks its language); after it, the admin keeps plan, type and the
// utm_* parameters from return_to (web/admin src/main.tsx) for onboarding
// and the first store. Visitors' UTM tags are added in the browser
// (scripts in Layout.astro rewrite [data-signup] links).

export type SignupType = "merchant" | "partner";

export function signupUrl(opts: { lang: Locale; plan?: string; type?: SignupType }): string {
  const back = new URLSearchParams({ type: opts.type ?? "merchant", lang: opts.lang });
  if (opts.plan) back.set("plan", opts.plan);
  const q = new URLSearchParams({ signup: "1", lang: opts.lang, return_to: `/?${back}` });
  return `${ADMIN_URL}/bff/login?${q}`;
}

export function loginUrl(opts: { lang: Locale }): string {
  return `${ADMIN_URL}/bff/login?${new URLSearchParams({ lang: opts.lang })}`;
}
