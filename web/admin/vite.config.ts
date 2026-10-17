import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwind from "@tailwindcss/vite";

// Locally the SPA is reached through Caddy at https://admin.sooquna.test:8443,
// which proxies /bff/* to the api binary and everything else to this server.
export default defineConfig({
  plugins: [react(), tailwind()],
  server: {
    host: "0.0.0.0",
    port: 5173,
    strictPort: true,
    allowedHosts: ["admin.sooquna.test"],
    hmr: { host: "admin.sooquna.test", clientPort: 8443, protocol: "wss" },
    // The language registry is shared with the Go platform (one file).
    fs: { allow: [".", "../../internal/platform/i18n"] },
  },
  build: { target: "es2022", sourcemap: true },
});
