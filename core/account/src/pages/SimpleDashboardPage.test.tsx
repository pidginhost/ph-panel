import { beforeEach, expect, it, vi } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router";

const usageGet = vi.hoisted(() => vi.fn());
const nameserversList = vi.hoisted(() => vi.fn());
const launchAppWindow = vi.hoisted(() => vi.fn());
const toastError = vi.hoisted(() => vi.fn());

vi.mock("../lib/api/account", () => ({
  usage: { get: usageGet },
  nameservers: { list: nameserversList },
}));

vi.mock("../lib/launch-app", () => ({ launchAppWindow }));
vi.mock("sonner", () => ({ toast: { error: toastError } }));

import { SimpleDashboardPage } from "./SimpleDashboardPage";
import i18n from "@phpanel/core-shared/i18n";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";
import type { User } from "@phpanel/core-shared/lib/types";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

beforeEach(() => {
  usageGet.mockReset();
  nameserversList.mockReset();
  launchAppWindow.mockReset().mockResolvedValue({ ok: true });
  toastError.mockReset();
  usageGet.mockResolvedValue({ data: { quota_warnings: [] } });
  nameserversList.mockResolvedValue({ data: { configured: false, nameservers: [], domains: [] } });
});

it("shows runtime usage on the account user's default dashboard", async () => {
  usageGet.mockResolvedValueOnce({
    data: {
      account: {
        cpu_pct_5min: 42.5,
        concurrent_procs: 8,
        memory_used_mb: 256,
        memory_limit_mb: 512,
      },
      quota_warnings: [],
    },
  });

  render(
    <MemoryRouter>
      <SimpleDashboardPage />
    </MemoryRouter>,
  );

  expect(await screen.findByText("256 MB / 512 MB")).toBeInTheDocument();
  expect(screen.getByText("Live usage")).toBeInTheDocument();
});

it("shows the nameservers to set at the registrar", async () => {
  nameserversList.mockResolvedValue({
    data: {
      configured: true,
      nameservers: ["ns1.fleet.example.net", "ns2.fleet.example.net"],
      domains: [
        { domain_id: "d1", name: "a.test", status: "pointed", observed_ns: [], sole_parent: false, checked_at: null, stale: true, error: "" },
        { domain_id: "d2", name: "b.test", status: "not_pointed", observed_ns: [], sole_parent: false, checked_at: null, stale: true, error: "" },
      ],
    },
  });

  render(
    <MemoryRouter>
      <SimpleDashboardPage />
    </MemoryRouter>,
  );

  expect(await screen.findByText("Your nameservers")).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Copy ns1.fleet.example.net" })).toBeInTheDocument();
  expect(screen.getByText("1 of 2 domains point here")).toBeInTheDocument();
});

it("hides the nameserver card until nameservers are configured", async () => {
  render(
    <MemoryRouter>
      <SimpleDashboardPage />
    </MemoryRouter>,
  );

  await waitFor(() => expect(nameserversList).toHaveBeenCalled());
  await act(() => Promise.resolve());
  expect(screen.queryByText("Your nameservers")).not.toBeInTheDocument();
});

it("refreshes pending delegation checks and stops once they are fresh", async () => {
  vi.useFakeTimers();
  const domain = { domain_id: "d1", name: "example.test", status: "unknown", observed_ns: [], sole_parent: false, checked_at: null, stale: true, error: "" };
  const data = { configured: true, nameservers: ["ns1.example.test"], domains: [domain] };
  nameserversList.mockResolvedValueOnce({ data }).mockResolvedValue({
    data: { ...data, domains: [{ ...domain, status: "pointed", stale: false }] },
  });
  const page = render(<MemoryRouter><SimpleDashboardPage /></MemoryRouter>);
  try {
    await act(() => Promise.resolve());
    expect(screen.getByText("0 of 1 domain points here")).toBeInTheDocument();
    await act(() => vi.advanceTimersByTimeAsync(5000));
    expect(screen.getByText("1 of 1 domain points here")).toBeInTheDocument();
    await act(() => vi.advanceTimersByTimeAsync(15000));
    expect(nameserversList).toHaveBeenCalledTimes(2);
  } finally {
    page.unmount();
    vi.useRealTimers();
  }
});

it("shows a failed usage load with a retry", async () => {
  usageGet.mockReset().mockRejectedValueOnce(new Error("boom"));
  const user = userEvent.setup();
  render(<MemoryRouter><SimpleDashboardPage /></MemoryRouter>);

  expect(await screen.findByRole("alert")).toHaveTextContent("Could not load dashboard statistics");
  usageGet.mockResolvedValue({
    data: { account: { cpu_pct_5min: 1, concurrent_procs: 1, memory_used_mb: 256, memory_limit_mb: 512 }, quota_warnings: [] },
  });
  await user.click(screen.getByRole("button", { name: "Retry" }));

  expect(await screen.findByText("256 MB / 512 MB")).toBeInTheDocument();
  expect(screen.queryByRole("alert")).not.toBeInTheDocument();
});

it("opens the file manager from the keyboard", async () => {
  const user = userEvent.setup();
  render(<MemoryRouter><SimpleDashboardPage /></MemoryRouter>);

  const card = screen.getByRole("button", { name: "Manage files" });
  card.focus();
  expect(card).toHaveFocus();
  await user.keyboard("{Enter}");
  await user.keyboard(" ");

  expect(launchAppWindow).toHaveBeenCalledTimes(2);
  expect(launchAppWindow).toHaveBeenCalledWith("file-manager");
});

it("says to allow pop-ups when the browser blocks the file manager tab", async () => {
  launchAppWindow.mockResolvedValue({ ok: false, reason: "popup_blocked" });
  const user = userEvent.setup();
  render(<MemoryRouter><SimpleDashboardPage /></MemoryRouter>);

  await user.click(screen.getByRole("button", { name: "Manage files" }));

  await waitFor(() => expect(toastError).toHaveBeenCalledWith(
    "Your browser blocked the new tab. Allow pop-ups for this site and try again.",
  ));
});

it("shows that usage is loading", async () => {
  usageGet.mockReset().mockReturnValue(new Promise(() => {}));
  render(<MemoryRouter><SimpleDashboardPage /></MemoryRouter>);

  expect(await screen.findByText("Loading...")).toBeInTheDocument();
});

it("is translated to Romanian", async () => {
  useAuthStore.setState({ user: { id: "u1", username: "pat", display_name: "Pat", role: "account" } as User });
  usageGet.mockResolvedValue({
    data: {
      account: { cpu_pct_5min: 1, concurrent_procs: 1, memory_used_mb: 256, memory_limit_mb: 512 },
      quota_warnings: [],
    },
  });
  await i18n.changeLanguage("ro");
  try {
    render(<MemoryRouter><SimpleDashboardPage /></MemoryRouter>);

    expect(await screen.findByText("Utilizare în timp real")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Bine ați venit, Pat!" })).toBeInTheDocument();
    expect(screen.getByText("Ce doriți să faceți astăzi?")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: "Acțiuni rapide" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Adăugați un site" })).toHaveAttribute("href", "/domains/new");
    expect(screen.getByRole("link", { name: "Creați o cutie poștală" })).toHaveAttribute("href", "/email");
    expect(screen.getByRole("button", { name: "Gestionați fișierele" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Aplicațiile mele" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Setări" })).toBeInTheDocument();
    expect(rawKeys()).toEqual([]);
  } finally {
    await i18n.changeLanguage("en");
    useAuthStore.setState({ user: null });
  }
});
