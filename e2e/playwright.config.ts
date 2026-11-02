import { defineConfig, devices } from "@playwright/test";
import { env } from "./lib/env";

// End-to-end suites (specs 37 §1) against a running stack: the local
// compose stack (`make dev`), CI's (.github/workflows/e2e.yml) or staging.
// Tags: @smoke runs on every PR; the rest nightly; @visual compares
// screenshots with committed baselines.
export default defineConfig({
  testDir: "tests",
  timeout: 90_000,
  expect: { timeout: 15_000, toHaveScreenshot: { maxDiffPixelRatio: 0.01, animations: "disabled" } },
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  workers: process.env.CI ? 2 : 1,
  reporter: process.env.CI ? [["list"], ["html", { open: "never" }], ["github"]] : [["list"]],
  // Missing baselines are written (and uploaded by CI) rather than failing.
  updateSnapshots: "missing",
  snapshotPathTemplate: "{testDir}/__screenshots__/{testFilePath}/{arg}-{projectName}{ext}",
  use: {
    ignoreHTTPSErrors: env.insecureTLS,
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
    video: "retain-on-failure",
    channel: process.env.E2E_CHANNEL || undefined,
    launchOptions: env.resolveLocal ? { args: [`--host-resolver-rules=MAP *.${env.domain} 127.0.0.1, MAP ${env.domain} 127.0.0.1`] } : {},
  },
  projects: [
    { name: "desktop", use: { ...devices["Desktop Chrome"], viewport: { width: 1440, height: 900 } } },
    { name: "mobile", use: { ...devices["Pixel 7"] }, grep: /@mobile|@visual/ },
  ],
});
