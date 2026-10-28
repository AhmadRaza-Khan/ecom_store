// Where the stack runs. Defaults: the local compose stack (deploy/caddy/Caddyfile.dev).
const domain = process.env.E2E_DOMAIN || "sooquna.test";
const port = process.env.E2E_PORT ?? "8443";
const host = (sub: string) => `https://${sub ? sub + "." : ""}${domain}${port ? ":" + port : ""}`;

export const env = {
  domain,
  admin: process.env.E2E_ADMIN_URL || host("admin"),
  accounts: process.env.E2E_ACCOUNTS_URL || host("accounts"),
  store: (handle: string) => host(handle),
  mailpit: process.env.E2E_MAILPIT_URL || "http://localhost:58025",
  // Local and CI use Caddy's internal CA and resolve *.sooquna.test to 127.0.0.1.
  insecureTLS: process.env.E2E_INSECURE_TLS !== "0",
  resolveLocal: process.env.E2E_RESOLVE_LOCAL !== "0",
  password: "velvet-otter-sings-at-dawn",
};
