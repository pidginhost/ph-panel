import "@phpanel/core-shared/i18n";
import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { ThemeProvider } from "@phpanel/ui/theme";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import "./index.css";
import { AccountRouter } from "./router";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import { usePreferencesStore } from "@phpanel/core-shared/stores/preferences.store";

if (useAuthStore.getState().isAuthenticated) {
  usePreferencesStore.getState().load();
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <ThemeProvider>
      <TooltipProvider delayDuration={400}>
        <AccountRouter />
      </TooltipProvider>
    </ThemeProvider>
  </StrictMode>,
);
