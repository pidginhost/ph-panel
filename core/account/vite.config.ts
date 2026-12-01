import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: {
      "@shared": "@phpanel/core-shared/src",
    },
  },
  server: {
    port: 5178,
    proxy: {
      "/api": {
        target: "http://localhost:7979",
        changeOrigin: true,
      },
    },
  },
});
