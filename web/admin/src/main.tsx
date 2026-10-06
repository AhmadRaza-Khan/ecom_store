import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { RouterProvider } from "@tanstack/react-router";
import { router } from "./router";
import { I18nProvider } from "./lib/i18n";
import { ApiError } from "./lib/api";
import { ToastProvider } from "./components/ui";
import "./index.css";

// Keep marketing attribution (utm_*, ref) from the first landing URL for onboarding.
try {
  const p = new URLSearchParams(location.search);
  const utm = Object.fromEntries([...p].filter(([k]) => k.startsWith("utm_")));
  if (Object.keys(utm).length || p.get("ref"))
    sessionStorage.setItem("ecom.attribution", JSON.stringify({ utm, ref: p.get("ref") ?? "", landing_url: location.href }));
} catch { /* storage unavailable */ }

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      staleTime: 30_000,
      retry: (n, err) => !(err instanceof ApiError && err.status < 500) && n < 2,
      refetchOnWindowFocus: true,
    },
  },
});

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <I18nProvider>
      <QueryClientProvider client={queryClient}>
        <ToastProvider>
          <RouterProvider router={router} />
        </ToastProvider>
      </QueryClientProvider>
    </I18nProvider>
  </StrictMode>,
);
