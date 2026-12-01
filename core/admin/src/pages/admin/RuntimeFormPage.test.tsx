/**
 * RuntimeFormPage component tests.
 *
 * The agent owns where a runtime's socket lives, so the form has no socket
 * path field and never sends socket_path, on create or on edit of a row that
 * still carries a value from an older panel.
 */

import { describe, expect, it, vi, beforeEach } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router";

const { mockList, mockListLabels, mockCreate, mockUpdate } = vi.hoisted(() => ({
  mockList: vi.fn(),
  mockListLabels: vi.fn(),
  mockCreate: vi.fn(),
  mockUpdate: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  runtimes: {
    list: mockList,
    listLabels: mockListLabels,
    create: mockCreate,
    update: mockUpdate,
  },
}));

vi.mock("sonner", () => ({
  toast: {
    success: vi.fn(),
    error: vi.fn(),
  },
}));

import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { RuntimeFormPage } from "./RuntimeFormPage";

function renderAt(path: string) {
  return render(
    <MemoryRouter initialEntries={[path]}>
      <TooltipProvider>
        <Routes>
          <Route path="/runtimes/new" element={<RuntimeFormPage />} />
          <Route path="/runtimes/:id" element={<RuntimeFormPage />} />
          <Route path="/runtimes" element={<div>Runtimes list</div>} />
        </Routes>
      </TooltipProvider>
    </MemoryRouter>,
  );
}

const legacyRuntime = {
  id: "rt-1",
  name: "php",
  version: "8.4",
  binary: "/usr/sbin/php-fpm8.4",
  args: ["--nodaemonize"],
  socket_type: "unix",
  socket_path: "/run/phpanel/{tenant}/php-fpm.sock",
  packages: {},
  config_template: "php-fpm-pool.conf.tmpl",
  nsjail_profile: "php.cfg",
  env: {},
  health_check: { type: "", timeout: "", path: "" },
  scope: [],
};

beforeEach(() => {
  mockList.mockReset();
  mockListLabels.mockReset();
  mockCreate.mockReset();
  mockUpdate.mockReset();
  mockListLabels.mockResolvedValue({ data: [] });
  mockCreate.mockResolvedValue({ data: legacyRuntime });
  mockUpdate.mockResolvedValue({ data: legacyRuntime });
});

describe("RuntimeFormPage socket path", () => {
  it("has no socket path field and does not send socket_path on create", async () => {
    const user = userEvent.setup();
    renderAt("/runtimes/new");

    expect(screen.queryByLabelText(/socket path/i)).not.toBeInTheDocument();

    await user.type(screen.getByLabelText(/^name$/i), "php");
    await user.type(screen.getByLabelText(/^version$/i), "8.5");
    await user.click(screen.getByRole("button", { name: /create/i }));

    await waitFor(() => expect(mockCreate).toHaveBeenCalledTimes(1));
    const payload = mockCreate.mock.calls[0][0] as Record<string, unknown>;
    expect(payload).not.toHaveProperty("socket_path");
    expect(payload.socket_type).toBe("unix");
  });

  it("drops a stored socket path when an existing runtime is saved", async () => {
    const user = userEvent.setup();
    mockList.mockResolvedValue({ data: [legacyRuntime] });
    renderAt("/runtimes/rt-1");

    await waitFor(() => expect(screen.getByLabelText(/^name$/i)).toHaveValue("php"));
    expect(screen.queryByLabelText(/socket path/i)).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: /save/i }));

    await waitFor(() => expect(mockUpdate).toHaveBeenCalledTimes(1));
    const [id, payload] = mockUpdate.mock.calls[0] as [string, Record<string, unknown>];
    expect(id).toBe("rt-1");
    expect(payload).not.toHaveProperty("socket_path");
  });
});

describe("RuntimeFormPage load failure", () => {
  it("shows the error with a retry instead of loading forever", async () => {
    mockList.mockRejectedValueOnce(new Error("boom"));
    mockList.mockResolvedValueOnce({ data: [legacyRuntime] });

    const user = userEvent.setup();
    renderAt("/runtimes/rt-1");

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(/could not load runtimes/i);
    expect(alert).toHaveTextContent("boom");
    expect(screen.queryByLabelText(/^name$/i)).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: /retry/i }));
    await waitFor(() => expect(screen.getByLabelText(/^name$/i)).toHaveValue("php"));
  });

  it("still opens the form when the label suggestions cannot be loaded", async () => {
    mockListLabels.mockRejectedValue(new Error("boom"));
    renderAt("/runtimes/new");
    expect(await screen.findByLabelText(/^name$/i)).toBeInTheDocument();
  });
});

describe("RuntimeFormPage environment", () => {
  it("refuses a line that is not KEY=VALUE instead of dropping it", async () => {
    const user = userEvent.setup();
    renderAt("/runtimes/new");

    await user.type(screen.getByLabelText(/^name$/i), "php");
    await user.type(screen.getByLabelText(/^version$/i), "8.5");
    await user.type(screen.getByLabelText(/environment/i), "LANG=C.UTF-8{Enter}PATH /usr/bin");
    await user.click(screen.getByRole("button", { name: /create/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent("PATH /usr/bin");
    expect(mockCreate).not.toHaveBeenCalled();
  });

  it("sends every KEY=VALUE line", async () => {
    const user = userEvent.setup();
    renderAt("/runtimes/new");

    await user.type(screen.getByLabelText(/^name$/i), "php");
    await user.type(screen.getByLabelText(/^version$/i), "8.5");
    await user.type(screen.getByLabelText(/environment/i), "LANG=C.UTF-8{Enter}OPTS=a=b");
    await user.click(screen.getByRole("button", { name: /create/i }));

    await waitFor(() => expect(mockCreate).toHaveBeenCalledTimes(1));
    expect((mockCreate.mock.calls[0][0] as { env: unknown }).env).toEqual({ LANG: "C.UTF-8", OPTS: "a=b" });
  });
});

describe("RuntimeFormPage accessible names", () => {
  it("names the back button and goes back to the list", async () => {
    const user = userEvent.setup();
    renderAt("/runtimes/new");

    await user.click(screen.getByRole("button", { name: "Back to runtimes" }));

    expect(await screen.findByText("Runtimes list")).toBeInTheDocument();
  });

  it("ties every field to its label", async () => {
    const user = userEvent.setup();
    renderAt("/runtimes/new");

    expect(screen.getByLabelText("Socket type")).toHaveRole("combobox");
    await user.type(screen.getByLabelText("Type"), "fcgi-status");
    await user.type(screen.getByLabelText("Timeout"), "2s");
    await user.type(screen.getByLabelText("Path"), "/status");
    await user.type(screen.getByLabelText("Scope (labels)"), "web{Enter}");
    expect(screen.getByRole("button", { name: "Remove label web" })).toBeInTheDocument();

    await user.type(screen.getByLabelText(/^name$/i), "php");
    await user.type(screen.getByLabelText(/^version$/i), "8.5");
    await user.click(screen.getByRole("button", { name: /create/i }));

    await waitFor(() => expect(mockCreate).toHaveBeenCalledTimes(1));
    const payload = mockCreate.mock.calls[0][0] as { health_check: unknown; scope: unknown };
    expect(payload.health_check).toEqual({ type: "fcgi-status", timeout: "2s", path: "/status" });
    expect(payload.scope).toEqual(["web"]);
  });

  it("shows the page loader, not bare text, while a runtime loads", () => {
    mockList.mockReturnValue(new Promise(() => {}));
    renderAt("/runtimes/rt-1");

    expect(screen.getByText("Loading...")).toHaveClass("sr-only");
  });
});

describe("RuntimeFormPage wording", () => {
  it("says so when the runtime is no longer in the catalog", async () => {
    mockList.mockResolvedValue({ data: [] });
    renderAt("/runtimes/gone");

    expect(await screen.findByRole("alert")).toHaveTextContent("This runtime is no longer in the catalog.");
  });

  it("offers the way back, not an empty form, for a runtime that is gone", async () => {
    mockList.mockResolvedValue({ data: [] });
    renderAt("/runtimes/gone");

    await screen.findByRole("alert");
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("link", { name: "Back to runtimes" }));
    expect(screen.getByText("Runtimes list")).toBeInTheDocument();
  });

  it("explains a duplicate name and version in plain words", async () => {
    mockCreate.mockRejectedValue(
      Object.assign(new Error("Runtime exists"), { code: "runtime_already_exists", status: 409 }),
    );
    const user = userEvent.setup();
    renderAt("/runtimes/new");

    await user.type(await screen.findByLabelText(/^name$/i), "php");
    await user.type(screen.getByLabelText(/^version$/i), "8.5");
    await user.click(screen.getByRole("button", { name: /create/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent("A runtime with this name and version already exists.");
  });

  it("shows any other save error as sent", async () => {
    mockCreate.mockRejectedValue(
      Object.assign(new Error("The node label is not valid"), { code: "invalid_label", status: 400 }),
    );
    const user = userEvent.setup();
    renderAt("/runtimes/new");

    await user.type(await screen.findByLabelText(/^name$/i), "php");
    await user.type(screen.getByLabelText(/^version$/i), "8.5");
    await user.click(screen.getByRole("button", { name: /create/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent("The node label is not valid");
  });

  it("reads in Romanian with no English or raw keys left", async () => {
    mockListLabels.mockResolvedValue({ data: ["web"] });
    await i18n.changeLanguage("ro");
    try {
      renderAt("/runtimes/new");

      expect(await screen.findByRole("heading", { name: "Creați runtime-ul" })).toBeInTheDocument();
      expect(screen.getByLabelText("Tip de socket")).toHaveRole("combobox");
      expect(screen.getByLabelText("Arie de aplicare (etichete)")).toHaveAttribute("placeholder", "Scrieți o etichetă și apăsați Enter");
      expect(await screen.findByText("Cunoscute:")).toBeInTheDocument();
      expect(screen.getByText("Verificarea stării")).toBeInTheDocument();
      for (const english of ["Runtime details", "Binary", "Health check", "Timeout", "Path", "Known:", "Cancel"]) {
        expect(screen.queryByText(english)).not.toBeInTheDocument();
      }
      expect(rawKeys(["php-fpm", "php8.4-fpm"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
