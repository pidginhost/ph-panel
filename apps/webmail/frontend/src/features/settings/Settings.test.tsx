// Settings feature test.
//
// Mocks `@/lib/rpc` so neither `Identity/get` nor `Pref/get` touches
// fetch. The mocked `call` returns shape-shaped empty responses so the
// nested panels render their empty states without throwing. We mount
// Settings under a MemoryRouter that mirrors the production route shape
// (`/settings/*`); the component owns its own inner <Routes>.
//
// React Router ships everything from the `react-router` package; there
// is no `react-router-dom` peer in this project.

import { describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router";

// openpgp + hash-wasm rely on WebStream / WASM features that jsdom
// does not implement. The OpenpgpKeys panel imports them eagerly, so
// stub both modules at the import surface this test cares about.
vi.mock("openpgp", () => ({}));
vi.mock("hash-wasm", () => ({ argon2id: vi.fn() }));

vi.mock("@/lib/rpc", () => ({
  call: vi.fn(async (name: string) => {
    if (name === "Identity/get") {
      return { list: [], not_found: [] };
    }
    if (name === "Pref/get") {
      return { values: {} };
    }
    if (name === "Filter/get") {
      return { filters: [] };
    }
    if (name === "Pref/set" || name === "Identity/set") {
      return { ok: true };
    }
    return {};
  }),
  ref: (n: string, ...p: string[]) =>
    `#${n}${p.length > 0 ? "/" + p.join("/") : ""}`,
}));

import Settings from "./Settings";
import { ThemeProvider } from "@/app/theme";

function renderSettings(initial = "/settings") {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return render(
    <QueryClientProvider client={qc}>
      <ThemeProvider>
        <MemoryRouter initialEntries={[initial]}>
          <Routes>
            <Route path="/settings/*" element={<Settings />} />
          </Routes>
        </MemoryRouter>
      </ThemeProvider>
    </QueryClientProvider>,
  );
}

describe("Settings", () => {
  it("renders the section sidebar", () => {
    renderSettings();
    const nav = screen.getByRole("navigation", { name: /settings sections/i });
    expect(nav).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Identities" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Filters" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Display" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Shortcuts" })).toBeInTheDocument();
  });

  it("shows the Identities panel by default", async () => {
    renderSettings();
    await waitFor(() =>
      expect(
        screen.getByRole("heading", { name: "Identities", level: 2 }),
      ).toBeInTheDocument(),
    );
    // The add-identity form fields are present.
    expect(screen.getByPlaceholderText("Display name")).toBeInTheDocument();
    expect(screen.getByPlaceholderText("From email")).toBeInTheDocument();
  });

  it("navigates to Display when the user clicks the section link", async () => {
    const user = userEvent.setup();
    renderSettings();
    await user.click(screen.getByRole("link", { name: "Display" }));
    await waitFor(() =>
      expect(
        screen.getByRole("heading", { name: "Display", level: 2 }),
      ).toBeInTheDocument(),
    );
  });

  it("renders the Shortcuts panel when routed there", async () => {
    renderSettings("/settings/shortcuts");
    expect(
      await screen.findByRole("heading", {
        name: "Keyboard shortcuts",
        level: 2,
      }),
    ).toBeInTheDocument();
  });

  it("renders the Filters panel when routed there", async () => {
    renderSettings("/settings/filters");
    expect(
      await screen.findByRole("heading", { name: "Mail filters", level: 2 }),
    ).toBeInTheDocument();
    expect(await screen.findByText(/no filters yet/i)).toBeInTheDocument();
  });
});
