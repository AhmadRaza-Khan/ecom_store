import { defineConfig, devices } from "@playwright/test";
import { env } from "./lib/env";

// The help center's screenshots (help/capture.spec.ts): one long run, not a test suite.
export default defineConfig({
  testDir: "help",
  timeout: 15 * 60_000,
  workers: 1,
  reporter: [["list"]],
  use: {
    ...devices["Desktop Chrome"],
    ignoreHTTPSErrors: env.insecureTLS,
    channel: process.env.E2E_CHANNEL || undefined,
    launchOptions: env.resolveLocal ? { args: [`--host-resolver-rules=MAP *.${env.domain} 127.0.0.1, MAP ${env.domain} 127.0.0.1`] } : {},
  },
});
