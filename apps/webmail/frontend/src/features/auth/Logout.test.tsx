import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes } from "react-router";

const callMock = vi.fn();

vi.mock("@/lib/rpc", () => ({
  call: (...args: unknown[]) => callMock(...args),
}));

import {
  BUILTIN_THEME_ID,
  THEME_CATALOGUE_QUERY_KEY,
  THEME_ID_PREF_QUERY_KEY,
} from "@/app/theme";
import { DISPLAY_DENSITY_QUERY_KEY } from "@/app/displayDensity";
import { COLLAPSED_FOLDERS_QUERY_KEY } from "@/features/inbox/collapsedFolders";
import Logout from "./Logout";
import { useAuth } from "./authStore";

function renderLogout(client: QueryClient) {
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/logout"]}>
        <Routes>
          <Route path="/logout" element={<Logout />} />
          <Route path="/login" element={<div>Login page</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

describe("Logout", () => {
  beforeEach(() => {
    callMock.mockReset();
    callMock.mockResolvedValue({ clear_session: true });
    useAuth.setState({ ownerEmail: "user@example.com" });
  });

  it("clears tenant UI preference caches when leaving the session", async () => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });
    client.setQueryData(COLLAPSED_FOLDERS_QUERY_KEY, ["Projects"]);
    client.setQueryData(THEME_ID_PREF_QUERY_KEY, "operator");
    client.setQueryData(THEME_CATALOGUE_QUERY_KEY, [
      {
        id: "operator",
        label: "Operator",
        light: { "--color-primary": "#123456" },
      },
    ]);
    client.setQueryData(DISPLAY_DENSITY_QUERY_KEY, "compact");
    document.body.dataset.density = "compact";

    renderLogout(client);

    expect(await screen.findByText("Login page")).toBeInTheDocument();
    await waitFor(() => expect(useAuth.getState().ownerEmail).toBeNull());
    expect(client.getQueryData(COLLAPSED_FOLDERS_QUERY_KEY)).toEqual([]);
    expect(client.getQueryData(THEME_ID_PREF_QUERY_KEY)).toBe(BUILTIN_THEME_ID);
    expect(client.getQueryData(THEME_CATALOGUE_QUERY_KEY)).toEqual([]);
    expect(client.getQueryData(DISPLAY_DENSITY_QUERY_KEY)).toBe("comfortable");
    expect(document.body.dataset.density).toBe("comfortable");
  });
});
