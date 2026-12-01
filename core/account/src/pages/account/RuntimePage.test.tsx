/**
 * RuntimePage php.ini override tests.
 *
 * The panel describes date.timezone as a "timezone" directive, validated
 * against the time zone name syntax the agent accepts; the editor shows a
 * time zone example for it.
 */

import { describe, expect, it, vi, beforeEach } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

const { mockRuntimeGet, mockRuntimeUpdate, mockIniGet, mockIniUpdate } = vi.hoisted(() => ({
  mockRuntimeGet: vi.fn(),
  mockRuntimeUpdate: vi.fn(),
  mockIniGet: vi.fn(),
  mockIniUpdate: vi.fn(),
}));

vi.mock("../../lib/api/account", () => ({
  runtime: { get: mockRuntimeGet, update: mockRuntimeUpdate },
  phpIni: { get: mockIniGet, update: mockIniUpdate },
}));

vi.mock("sonner", () => ({
  toast: {
    success: vi.fn(),
    error: vi.fn(),
  },
}));

import { toast } from "sonner";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { RuntimePage } from "./RuntimePage";

beforeEach(() => {
  vi.clearAllMocks();
  mockRuntimeGet.mockResolvedValue({ data: { name: "php", version: "8.4", choices: { php: ["8.4"] } } });
  mockIniGet.mockResolvedValue({
    data: {
      overrides: {},
      allowed: {
        "date.timezone": { kind: "timezone" },
        memory_limit: { kind: "size", max: 2048 },
      },
    },
  });
});

describe("RuntimePage installed choices", () => {
  it("keeps an unavailable current version visible until an installed version is selected", async () => {
    mockRuntimeGet.mockResolvedValue({ data: { name: "php", version: "8.4", choices: { php: ["8.5"] } } });
    mockRuntimeUpdate.mockResolvedValue({ data: { name: "php", version: "8.5", choices: { php: ["8.5"] } } });
    const user = userEvent.setup();
    render(<RuntimePage />);

    const version = await screen.findByLabelText("Version");
    expect(version).toHaveValue("8.4");
    expect(screen.getByRole("option", { name: "8.4 (unavailable)" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Save runtime" })).toBeDisabled();
    await user.selectOptions(version, "8.5");
    await user.click(screen.getByRole("button", { name: "Save runtime" }));
    await waitFor(() => expect(mockRuntimeUpdate).toHaveBeenCalledWith({ name: "php", version: "8.5" }));
  });

  it("shows the current stack when the node reports only another stack", async () => {
    mockRuntimeGet.mockResolvedValue({ data: { name: "php", version: "8.4", choices: { static: ["1"] } } });
    const user = userEvent.setup();
    render(<RuntimePage />);

    const stack = await screen.findByLabelText("Language");
    expect(stack).toHaveValue("php");
    expect(screen.getByRole("option", { name: "PHP (unavailable)" })).toBeDisabled();
    await user.selectOptions(stack, "static");
    expect(screen.getByLabelText("Version")).toHaveValue("1");
    expect(screen.getByRole("button", { name: "Save runtime" })).toBeEnabled();
  });
});

describe("RuntimePage php.ini overrides", () => {
  it("shows a time zone example for date.timezone", async () => {
    render(<RuntimePage />);

    await waitFor(() => expect(screen.getByLabelText("date.timezone")).toBeInTheDocument());
    expect(screen.getByLabelText("date.timezone")).toHaveAttribute("placeholder", "e.g. Europe/Bucharest");
    expect(screen.getByLabelText("memory_limit")).toHaveAttribute("placeholder", "e.g. 256M (max 2048M)");
  });
});

describe("RuntimePage loading", () => {
  it("shows the error with a retry when the settings cannot be loaded", async () => {
    mockRuntimeGet.mockRejectedValueOnce(new Error("boom"));
    const user = userEvent.setup();
    render(<RuntimePage />);

    expect(await screen.findByRole("alert")).toHaveTextContent("boom");
    expect(screen.queryByText("Loading...")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByLabelText("Version")).toHaveValue("8.4");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("treats an empty answer as a failed load", async () => {
    mockRuntimeGet.mockResolvedValue({});
    render(<RuntimePage />);

    expect(await screen.findByRole("alert")).toHaveTextContent("Could not load your runtime settings. Try again in a moment.");
  });

  it("says when the PHP settings cannot be loaded and retries", async () => {
    mockIniGet.mockRejectedValueOnce(new Error("ini down"));
    const user = userEvent.setup();
    render(<RuntimePage />);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("ini down");
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByLabelText("memory_limit")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });
});

describe("RuntimePage wording", () => {
  it("names the stacks and shows the page title once", async () => {
    mockRuntimeGet.mockResolvedValue({
      data: { name: "php", version: "8.4", choices: { php: ["8.4"], node: ["22"], custom: ["1"] } },
    });
    render(<RuntimePage />);

    await screen.findByLabelText("Language");
    expect(screen.getByRole("option", { name: "PHP" })).toHaveValue("php");
    expect(screen.getByRole("option", { name: "Node.js" })).toHaveValue("node");
    expect(screen.getByRole("option", { name: "custom" })).toHaveValue("custom");
    expect(screen.getAllByText("Runtime")).toHaveLength(1);
  });
});

describe("RuntimePage on/off settings", () => {
  it("offers On and Off instead of free text and sends the choice", async () => {
    mockIniGet.mockResolvedValue({
      data: { overrides: { display_errors: "1" }, allowed: { display_errors: { kind: "bool" } } },
    });
    mockIniUpdate.mockResolvedValue({
      data: { overrides: { display_errors: "Off" }, allowed: { display_errors: { kind: "bool" } } },
    });
    const user = userEvent.setup();
    render(<RuntimePage />);

    const field = await screen.findByLabelText("display_errors");
    expect(field.tagName).toBe("SELECT");
    expect(field).toHaveValue("On");
    expect(within(field).getAllByRole("option").map((o) => o.textContent)).toEqual(["Server default", "On", "Off"]);
    await user.selectOptions(field, "Off");
    await user.click(screen.getByRole("button", { name: "Save PHP settings" }));
    await waitFor(() => expect(mockIniUpdate).toHaveBeenCalledWith({ display_errors: "Off" }));
  });
});

describe("RuntimePage refusals", () => {
  function refusal(code: string) {
    return Object.assign(new Error(code), { code, status: 422 });
  }

  it("explains a refused PHP setting in words instead of a code", async () => {
    mockIniUpdate.mockRejectedValueOnce(refusal("invalid_size:memory_limit"));
    mockIniUpdate.mockRejectedValueOnce(refusal("value_too_long:date.timezone"));
    const user = userEvent.setup();
    render(<RuntimePage />);

    await user.type(await screen.findByLabelText("memory_limit"), "256MB");
    await user.click(screen.getByRole("button", { name: "Save PHP settings" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("memory_limit needs a size such as 256M."));

    await user.click(screen.getByRole("button", { name: "Save PHP settings" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("The value for date.timezone is not valid."));
    expect(toast.error).not.toHaveBeenCalledWith(expect.stringContaining(":"));
  });

  it("has a translated message for every refusal the runtime API can answer", () => {
    const codes = [
      "account_lookup_failed", "account_not_found", "account_busy", "invalid_request_body",
      "runtime_choices_failed", "runtime_validation_failed", "runtime_update_failed",
      "invalid_runtime_name", "invalid_runtime_version", "runtime_not_available_on_node",
      "ini_update_failed",
    ];
    const iniReasons = ["invalid", "invalid_size", "invalid_int", "exceeds_cap", "invalid_timezone"];
    for (const lng of ["en", "ro"]) {
      const bundle = i18n.getResourceBundle(lng, "translation") as Record<string, string>;
      for (const code of codes) {
        expect(bundle[`errors.${code}`], `${lng} errors.${code}`).toBeTruthy();
      }
      for (const reason of iniReasons) {
        expect(bundle[`runtime.iniError.${reason}`], `${lng} runtime.iniError.${reason}`).toContain("{{key}}");
      }
    }
  });
});

describe("RuntimePage language", () => {
  it("reads in Romanian, placeholders and unavailable choices included", async () => {
    mockRuntimeGet.mockResolvedValue({ data: { name: "php", version: "8.4", choices: { php: ["8.5"] } } });
    mockIniGet.mockResolvedValue({
      data: {
        overrides: {},
        allowed: {
          memory_limit: { kind: "size", max: 2048 },
          max_execution_time: { kind: "duration_seconds", max: 300 },
          max_input_vars: { kind: "int" },
          post_max_size: { kind: "size" },
        },
      },
    });
    await i18n.changeLanguage("ro");
    try {
      render(<RuntimePage />);

      expect(await screen.findByLabelText("Limbaj")).toHaveValue("php");
      expect(screen.getByLabelText("Versiune")).toHaveValue("8.4");
      expect(screen.getByRole("option", { name: "8.4 (indisponibil)" })).toBeDisabled();
      expect(screen.getByRole("button", { name: "Salvați setările de runtime" })).toBeDisabled();
      expect(await screen.findByLabelText("memory_limit")).toHaveAttribute("placeholder", "ex. 256M (maxim 2048M)");
      expect(screen.getByLabelText("max_execution_time")).toHaveAttribute("placeholder", "secunde (maxim 300)");
      expect(screen.getByLabelText("max_input_vars")).toHaveAttribute("placeholder", "număr întreg");
      expect(screen.getByLabelText("post_max_size")).toHaveAttribute("placeholder", "ex. 256M");
      expect(screen.getByRole("button", { name: "Salvați setările PHP" })).toBeInTheDocument();
      expect(screen.getByText("Setări PHP")).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("shows a failed save as an alert in the form", async () => {
    mockRuntimeGet.mockResolvedValue({ data: { name: "php", version: "8.4", choices: { php: ["8.4", "8.5"] } } });
    mockRuntimeUpdate.mockRejectedValue(new Error("save down"));
    const user = userEvent.setup();
    render(<RuntimePage />);

    await user.selectOptions(await screen.findByLabelText("Version"), "8.5");
    await user.click(screen.getByRole("button", { name: "Save runtime" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("save down");
  });
});
