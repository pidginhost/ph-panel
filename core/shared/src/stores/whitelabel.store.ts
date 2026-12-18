import { create } from "zustand";
import { whitelabel, type WhitelabelSettings } from "../lib/api/whitelabel";

interface WhitelabelState {
  settings: WhitelabelSettings | null;
  isLoaded: boolean;
  fetchEffective: () => Promise<void>;
  fetchPublic: () => Promise<void>;
  applyTheme: (settings: WhitelabelSettings) => void;
}

export const useWhitelabelStore = create<WhitelabelState>((set, get) => ({
  settings: null,
  isLoaded: false,

  fetchEffective: async () => {
    try {
      const settings = await whitelabel.getEffective();
      set({ settings, isLoaded: true });
      if (settings.primary_color) {
        document.documentElement.style.setProperty(
          "--whitelabel-primary",
          settings.primary_color,
        );
      }
    } catch {
      set({ isLoaded: true });
    }
  },

  fetchPublic: async () => {
    if (get().settings) return;
    try {
      const branding = await whitelabel.getBranding();
      const settings: WhitelabelSettings = {
        brand_name: branding.name,
        logo_url: branding.logo_url,
        logo_preview: branding.logo_preview,
        primary_color: branding.primary_color,
        contact_email: branding.contact_email,
        contact_phone: branding.contact_phone,
        contact_url: branding.contact_url,
        client_url_path: "",
      };
      set({ settings, isLoaded: true });
      if (settings.primary_color) {
        document.documentElement.style.setProperty(
          "--whitelabel-primary",
          settings.primary_color,
        );
      }
    } catch {
      set({ isLoaded: true });
    }
  },

  applyTheme: (settings) => {
    if (settings.primary_color) {
      document.documentElement.style.setProperty(
        "--whitelabel-primary",
        settings.primary_color,
      );
    }
  },
}));
