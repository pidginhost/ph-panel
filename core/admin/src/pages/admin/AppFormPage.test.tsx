/**
 * AppFormPage component tests.
 *
 * Covers: create (valid JSON → apps.create called with parsed manifest),
 * invalid JSON (error shown, apps.create NOT called), and edit (existing
 * manifest pre-loaded into textarea).
 */

import { describe, expect, it, vi, beforeEach } from "vitest";
import { render, screen, waitFor, fireEvent } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router";

const { mockList, mockCreate, mockUpdate } = vi.hoisted(() => ({
  mockList: vi.fn(),
  mockCreate: vi.fn(),
  mockUpdate: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  apps: {
    list: mockList,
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
import { AppFormPage } from "./AppFormPage";

function renderCreate() {
  return render(
    <MemoryRouter initialEntries={["/apps/new"]}>
      <TooltipProvider>
        <Routes>
          <Route path="/apps/new" element={<AppFormPage />} />
          <Route path="/apps" element={<div>Apps list</div>} />
        </Routes>
      </TooltipProvider>
    </MemoryRouter>,
  );
}

function renderEdit(id: string) {
  return render(
    <MemoryRouter initialEntries={[`/apps/${id}`]}>
      <TooltipProvider>
        <Routes>
          <Route path="/apps/:id" element={<AppFormPage />} />
          <Route path="/apps" element={<div>Apps list</div>} />
        </Routes>
      </TooltipProvider>
    </MemoryRouter>,
  );
}

const sampleApp = {
  id: "app-1",
  slug: "my-app",
  name: "My App",
  version: "1.0.0",
  enabled: true,
  manifest: { slug: "my-app", name: "My App", version: "1.0.0", fetch: { url: "https://example.com/app.tar.gz", sha256: "abc" }, setup: "install.sh" },
};

beforeEach(() => {
  mockList.mockReset();
  mockCreate.mockReset();
  mockUpdate.mockReset();
});

describe("AppFormPage — create", () => {
  it("calls apps.create with the parsed manifest object on valid JSON submit", async () => {
    const validManifest = {
      slug: "new-app",
      name: "New App",
      version: "0.1.0",
      fetch: { url: "https://example.com/new-app.tar.gz", sha256: "deadbeef" },
      setup: "setup.sh",
    };
    mockCreate.mockResolvedValueOnce({ data: { ...validManifest, id: "new-id", enabled: true } });

    const user = userEvent.setup();
    renderCreate();

    // Wait for the form to render (no loading in create mode)
    const textarea = await screen.findByLabelText(/manifest/i);

    // Use fireEvent.change to set JSON content (user.type interprets { } as key modifiers)
    fireEvent.change(textarea, { target: { value: JSON.stringify(validManifest) } });

    const submitBtn = screen.getByRole("button", { name: /^create$/i });
    await user.click(submitBtn);

    await waitFor(() => expect(mockCreate).toHaveBeenCalledTimes(1));
    expect(mockCreate).toHaveBeenCalledWith(
      expect.objectContaining({
        manifest: validManifest,
        enabled: true,
      }),
    );
  });

  it("shows a JSON parse error and does NOT call apps.create when JSON is invalid", async () => {
    renderCreate();

    const textarea = await screen.findByLabelText(/manifest/i);
    fireEvent.change(textarea, { target: { value: "{ this is not valid json }" } });

    // The inline error should appear (could be "Unexpected token" or similar SyntaxError message)
    // We verify the submit button is disabled as the primary assertion, and also check
    // that some error text appeared in the p.text-destructive element
    await waitFor(() => {
      const submitBtn = screen.getByRole("button", { name: /^create$/i });
      expect(submitBtn).toBeDisabled();
    });

    // apps.create should never have been called
    expect(mockCreate).not.toHaveBeenCalled();
  });
});

describe("AppFormPage — create, empty form", () => {
  it("starts empty so the example manifest shows as the placeholder", async () => {
    renderCreate();

    const textarea = await screen.findByLabelText(/manifest/i);
    expect(textarea).toHaveValue("");
    expect(textarea.getAttribute("placeholder")).toContain('"slug"');
    expect(textarea).toBeRequired();
  });

  it("states the manifest rules the server enforces", async () => {
    renderCreate();

    expect(await screen.findByText(/fetch\.url must start with https:\/\//)).toBeInTheDocument();
  });
});

describe("AppFormPage — edit", () => {
  it("loads the existing manifest into the textarea", async () => {
    mockList.mockResolvedValueOnce({ data: [sampleApp] });

    renderEdit("app-1");

    // Wait for loading to finish (the list call resolves)
    const textarea = await screen.findByLabelText(/manifest/i);

    // The textarea should contain the manifest serialised as JSON
    await waitFor(() => {
      expect((textarea as HTMLTextAreaElement).value).toContain("my-app");
    });
    expect((textarea as HTMLTextAreaElement).value).toContain("My App");
  });

  it("calls apps.update with the modified manifest on save", async () => {
    mockList.mockResolvedValueOnce({ data: [sampleApp] });
    mockUpdate.mockResolvedValueOnce({ data: { ...sampleApp, version: "2.0.0" } });

    const user = userEvent.setup();
    renderEdit("app-1");

    const textarea = await screen.findByLabelText(/manifest/i);

    // Wait for the existing manifest to load
    await waitFor(() => {
      expect((textarea as HTMLTextAreaElement).value).toContain("my-app");
    });

    // Replace with updated manifest using fireEvent.change (avoids { } key-modifier parsing)
    const updatedManifest = { ...sampleApp.manifest, version: "2.0.0" };
    fireEvent.change(textarea, { target: { value: JSON.stringify(updatedManifest) } });

    const saveBtn = screen.getByRole("button", { name: /^save$/i });
    await user.click(saveBtn);

    await waitFor(() => expect(mockUpdate).toHaveBeenCalledTimes(1));
    expect(mockUpdate).toHaveBeenCalledWith(
      "app-1",
      expect.objectContaining({
        manifest: updatedManifest,
      }),
    );
  });

  it("refuses a changed slug instead of reporting a save that keeps the old one", async () => {
    mockList.mockResolvedValueOnce({ data: [sampleApp] });

    const user = userEvent.setup();
    renderEdit("app-1");

    const textarea = await screen.findByLabelText(/manifest/i);
    await waitFor(() => {
      expect((textarea as HTMLTextAreaElement).value).toContain("my-app");
    });

    fireEvent.change(textarea, { target: { value: JSON.stringify({ ...sampleApp.manifest, slug: "renamed" }) } });
    await user.click(screen.getByRole("button", { name: /^save$/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      'The slug cannot be changed after the app is created. Set it back to "my-app".',
    );
    expect(mockUpdate).not.toHaveBeenCalled();
    expect(screen.queryByText("Apps list")).not.toBeInTheDocument();
  });
});

describe("AppFormPage load failure", () => {
  it("shows the error with a retry instead of loading forever", async () => {
    mockList.mockRejectedValueOnce(new Error("boom"));
    mockList.mockResolvedValueOnce({ data: [sampleApp] });

    const user = userEvent.setup();
    renderEdit("app-1");

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(/could not load the app catalog/i);
    expect(alert).toHaveTextContent("boom");
    expect(screen.queryByLabelText(/manifest/i)).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: /retry/i }));
    const textarea = await screen.findByLabelText(/manifest/i);
    expect((textarea as HTMLTextAreaElement).value).toContain("my-app");
  });
});

describe("AppFormPage accessible names", () => {
  it("names the back button and goes back to the list", async () => {
    const user = userEvent.setup();
    renderCreate();

    await user.click(screen.getByRole("button", { name: "Back to apps" }));

    expect(await screen.findByText("Apps list")).toBeInTheDocument();
  });

  it("shows the page loader, not bare text, while an app loads", () => {
    mockList.mockReturnValue(new Promise(() => {}));
    renderEdit("app-1");

    expect(screen.getByText("Loading...")).toHaveClass("sr-only");
  });
});

describe("AppFormPage wording", () => {
  it("says so when the app is no longer in the catalog", async () => {
    mockList.mockResolvedValueOnce({ data: [] });
    renderEdit("gone");

    expect(await screen.findByRole("alert")).toHaveTextContent("This app is no longer in the catalog.");
  });

  it("offers the way back, not an empty form, for an app that is gone", async () => {
    mockList.mockResolvedValueOnce({ data: [] });
    renderEdit("gone");

    await screen.findByRole("alert");
    expect(screen.queryByRole("textbox")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("link", { name: "Back to apps" }));
    expect(screen.getByText("Apps list")).toBeInTheDocument();
  });

  it("says in the panel language that the manifest is not valid JSON", async () => {
    renderCreate();
    fireEvent.change(await screen.findByLabelText(/manifest/i), { target: { value: "{ nope" } });
    expect(await screen.findByText(/^The manifest is not valid JSON: ./)).toBeInTheDocument();

    await i18n.changeLanguage("ro");
    try {
      fireEvent.change(screen.getByLabelText("Manifest"), { target: { value: "{ nope }" } });
      expect(await screen.findByText(/^Manifestul nu este JSON valid: ./)).toBeInTheDocument();
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("reads in Romanian with no English or raw keys left", async () => {
    await i18n.changeLanguage("ro");
    try {
      renderCreate();

      expect(await screen.findByRole("heading", { name: "Creați aplicația" })).toBeInTheDocument();
      expect(screen.getByLabelText("Manifest")).toBeInTheDocument();
      expect(screen.getByLabelText("Activat")).toBeInTheDocument();
      for (const english of ["Create app", "App manifest (JSON)", "Enabled", "Create", "Cancel"]) {
        expect(screen.queryByText(english)).not.toBeInTheDocument();
      }
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
