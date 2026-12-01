import { StrictMode } from "react";
import { createRoot } from "react-dom/client";
import { ThemeProvider } from "@phpanel/ui/theme";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import "./i18n";
import "./index.css";
import App from "./App";

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <ThemeProvider>
      <TooltipProvider>
        <App />
      </TooltipProvider>
    </ThemeProvider>
  </StrictMode>,
);
