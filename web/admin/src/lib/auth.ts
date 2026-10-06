// Access tokens live in memory only; the refresh token is an httpOnly cookie
// on this host managed by the BFF (/bff/*). Concurrent callers share one
// refresh request.

let token: string | null = null;
let expiresAt = 0;
let inflight: Promise<string> | null = null;

const bffHeaders = { "X-Requested-With": "ecom-admin" };

export class SignedOut extends Error {}

export function loginURL(returnTo = location.pathname + location.search, opts: { signup?: boolean; stepUp?: boolean } = {}) {
  const q = new URLSearchParams({ return_to: returnTo });
  if (opts.signup) q.set("signup", "1");
  if (opts.stepUp) q.set("step_up", "1");
  return "/bff/login?" + q.toString();
}

export function redirectToLogin(opts: { signup?: boolean; stepUp?: boolean } = {}): never {
  location.assign(loginURL(undefined, opts));
  throw new SignedOut();
}

async function refresh(): Promise<string> {
  const res = await fetch("/bff/token", { method: "POST", headers: bffHeaders, credentials: "same-origin" });
  if (res.status === 401) throw new SignedOut();
  if (!res.ok) throw new Error(`token refresh failed (${res.status})`);
  const body = (await res.json()) as { access_token: string; expires_in: number };
  token = body.access_token;
  expiresAt = Date.now() + (body.expires_in - 30) * 1000;
  return token;
}

export async function accessToken(force = false): Promise<string> {
  if (!force && token && Date.now() < expiresAt) return token;
  inflight ??= refresh().finally(() => (inflight = null));
  return inflight;
}

export async function logout() {
  const res = await fetch("/bff/logout", { method: "POST", headers: bffHeaders, credentials: "same-origin" });
  token = null;
  const body = res.ok ? ((await res.json()) as { logout_url?: string }) : {};
  location.assign(body.logout_url ?? "/");
}
