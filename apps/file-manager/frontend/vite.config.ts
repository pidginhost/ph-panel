/// <reference types="vitest/config" />
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: {
      "@": "/src",
    },
  },
  // Shared CI runners starve the PDF viewer and save tests past vitest's
  // 5s default (they ran 5.1 to 8.3s). Matches the other frontends' budget;
  // a hung test still fails, only later.
  test: {
    testTimeout: 30000,
    hookTimeout: 30000,
  },
  server: {
    port: 5174,
    proxy: {
      "/api": {
        target: "http://localhost:8081",
        changeOrigin: true,
      },
    },
  },
});
