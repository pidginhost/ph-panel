import { describe, expect, it, vi } from "vitest";
import { render, screen } from "@testing-library/react";

vi.mock("../../lib/api/account", () => ({
  webhooks: {
    events: vi.fn().mockResolvedValue({ data: [] }),
    list: vi.fn().mockResolvedValue({ data: [] }),
  },
}));

import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { WebhooksPage } from "./WebhooksPage";

describe("WebhooksPage", () => {
  it("shows its title in the panel language", async () => {
    await i18n.changeLanguage("ro");
    try {
      render(
        <TooltipProvider>
          <WebhooksPage />
        </TooltipProvider>,
      );
      expect(await screen.findByRole("heading", { level: 2, name: "Webhook-uri" })).toBeInTheDocument();
      // Event names are data, not keys.
      expect(rawKeys(["account.created", "domain.created", "email.created"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
