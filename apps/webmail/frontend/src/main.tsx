import React from "react";
import { createRoot } from "react-dom/client";
import { Root } from "./app/root";
import { registerServiceWorker } from "./features/pwa/swRegistration";
import "./i18n";
import "./styles/index.css";

// Bootstraps the SPA. The #root element is created by index.html. Throwing
// when it is missing makes container-stripping mistakes loud instead of
// silently rendering nothing.
const container = document.getElementById("root");
if (!container) throw new Error("missing #root");

createRoot(container).render(
  <React.StrictMode>
    <Root />
  </React.StrictMode>,
);

// Service worker registration. The helper handles the PROD-only gate and
// the feature-detection so this entry stays focused on bootstrapping.
void registerServiceWorker();
