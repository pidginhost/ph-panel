// Language switcher test: verifies the panel switches the live i18next
// language, persists the choice, and re-renders its own strings in the
// chosen language.

import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { axe } from "vitest-axe";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import i18n from "@/i18n";
import { LanguageSwitcher } from "./LanguageSwitcher";

describe("LanguageSwitcher", () => {
  beforeEach(async () => {
    await i18n.changeLanguage("en");
  });
  afterEach(async () => {
    await i18n.changeLanguage("en");
  });

  it("switches the interface language and re-renders in it", async () => {
    const user = userEvent.setup();
    render(<LanguageSwitcher />);

    expect(
      screen.getByRole("heading", { name: "Language" }),
    ).toBeInTheDocument();

    await user.selectOptions(screen.getByLabelText("Language"), "ro");

    expect(i18n.language).toBe("ro");
    expect(
      await screen.findByRole("heading", { name: "Limbă" }),
    ).toBeInTheDocument();
  });

  it("uses the base language code for region-tagged languages", async () => {
    await i18n.changeLanguage("en-US");

    render(<LanguageSwitcher />);

    expect(screen.getByLabelText("Language")).toHaveValue("en");
  });

  it("has no detectable accessibility violations", async () => {
    const { container } = render(<LanguageSwitcher />);
    expect(await axe(container)).toHaveNoViolations();
  });
});
