import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";

// Unit and component tests (specs 37 §1): Vitest + Testing Library, the API
// mocked with MSW. `npm test`.
export default defineConfig({
  plugins: [react()],
  define: { "import.meta.env.VITE_API_URL": JSON.stringify("https://api.sooquna.test"), "import.meta.env.VITE_ACCOUNTS_URL": JSON.stringify("https://accounts.sooquna.test") },
  test: {
    environment: "jsdom",
    environmentOptions: { jsdom: { url: "https://admin.sooquna.test/store/demo" } },
    setupFiles: ["src/test/setup.ts"],
    include: ["src/**/*.test.{ts,tsx}"],
    restoreMocks: true,
  },
});
