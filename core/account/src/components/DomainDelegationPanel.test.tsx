import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { act, fireEvent, render, screen } from "@testing-library/react";
import type { DelegationView } from "../lib/api/account";

const api = vi.hoisted(() => ({ list: vi.fn(), get: vi.fn(), checkNow: vi.fn() }));
vi.mock("../lib/api/account", () => ({ nameservers: api }));

import i18n from "@phpanel/core-shared/i18n";
import { DomainDelegationPanel } from "./DomainDelegationPanel";

const pending: DelegationView = {
  domain_id: "d1", name: "example.test", status: "unknown", observed_ns: [],
  sole_parent: false, checked_at: null, stale: true, error: "",
};
const fresh: DelegationView = { ...pending, status: "pointed", stale: false };

beforeEach(() => {
  vi.useFakeTimers();
  vi.resetAllMocks();
  api.list.mockResolvedValue({ data: { configured: true, nameservers: ["ns1.example.test"], domains: [pending] } });
  api.get.mockResolvedValueOnce({ data: pending }).mockResolvedValue({ data: fresh });
});

afterEach(() => vi.useRealTimers());

it("replaces a pending check with its background result without reloading", async () => {
  const panel = render(<DomainDelegationPanel domainId="d1" />);
  await act(() => Promise.resolve());
  expect(screen.getByText("Unknown")).toBeInTheDocument();
  await act(() => vi.advanceTimersByTimeAsync(5000));
  expect(screen.getByText("Pointed here")).toBeInTheDocument();
  expect(screen.queryByText("Checking...")).not.toBeInTheDocument();
  await act(() => vi.advanceTimersByTimeAsync(15000));
  expect(api.get).toHaveBeenCalledTimes(2);
  panel.unmount();
});

it("does not let an older poll overwrite a manual check", async () => {
  let finishPoll!: (value: { data: DelegationView }) => void;
  api.get.mockReset().mockResolvedValueOnce({ data: pending }).mockImplementationOnce(() => new Promise((resolve) => { finishPoll = resolve; }));
  api.checkNow.mockResolvedValue({ data: fresh });
  const panel = render(<DomainDelegationPanel domainId="d1" />);
  await act(() => Promise.resolve());
  await act(() => vi.advanceTimersByTimeAsync(5000));
  expect(api.get).toHaveBeenCalledTimes(2);
  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Check now" })); });
  expect(screen.getByText("Pointed here")).toBeInTheDocument();
  await act(async () => { finishPoll({ data: { ...fresh, status: "not_pointed" } }); });
  expect(screen.getByText("Pointed here")).toBeInTheDocument();
  panel.unmount();
});

it("shows that a manual check is running", async () => {
  api.get.mockReset().mockResolvedValue({ data: { ...fresh, status: "not_pointed" } });
  api.checkNow.mockImplementation(() => new Promise(() => {}));
  const panel = render(<DomainDelegationPanel domainId="d1" />);
  await act(() => Promise.resolve());
  expect(screen.queryByText("Checking...")).not.toBeInTheDocument();

  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Check now" })); });

  expect(screen.getByText("Checking...")).toBeInTheDocument();
  expect(screen.getByRole("button", { name: "Check now" })).toBeDisabled();
  panel.unmount();
});

it.each([
  ["partial", /Replace them with the ones listed above/],
  ["not_pointed", /Set the ones listed above at your registrar/],
  ["not_delegated", /Check that the domain is registered/],
  ["unknown", /We could not check this domain yet/],
] as const)("says what to do next for a %s domain", async (status, hint) => {
  api.get.mockReset().mockResolvedValue({ data: { ...fresh, status } });
  const panel = render(<DomainDelegationPanel domainId="d1" />);
  await act(() => Promise.resolve());

  expect(screen.getByText(hint)).toBeInTheDocument();
  panel.unmount();
});

it("gives no next step for a pointed domain or while the first check runs", async () => {
  const panel = render(<DomainDelegationPanel domainId="d1" />);
  await act(() => Promise.resolve());
  expect(screen.getByText("Unknown")).toBeInTheDocument();
  expect(screen.queryByText(/We could not check this domain yet/)).not.toBeInTheDocument();

  await act(() => vi.advanceTimersByTimeAsync(5000));
  expect(screen.getByText("Pointed here")).toBeInTheDocument();
  expect(screen.queryByText(/listed above/)).not.toBeInTheDocument();
  panel.unmount();
});

it("never shows the raw resolver error", async () => {
  api.get.mockReset().mockResolvedValue({ data: { ...fresh, status: "unknown", error: "read udp 10.0.0.1:53: i/o timeout" } });
  const panel = render(<DomainDelegationPanel domainId="d1" />);
  await act(() => Promise.resolve());

  expect(screen.queryByText(/i\/o timeout/)).not.toBeInTheDocument();
  panel.unmount();
});

it("keeps Check now available when the status could not be read", async () => {
  api.get.mockReset().mockRejectedValue(new Error("Service unavailable"));
  api.checkNow.mockResolvedValue({ data: fresh });
  const panel = render(<DomainDelegationPanel domainId="d1" />);
  await act(() => Promise.resolve());
  expect(screen.queryByText("Status")).not.toBeInTheDocument();

  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Check now" })); });

  expect(screen.getByText("Pointed here")).toBeInTheDocument();
  panel.unmount();
});

it("backs off when the status poll keeps failing", async () => {
  api.get.mockReset().mockResolvedValueOnce({ data: pending }).mockRejectedValue(new Error("Service unavailable"));
  const panel = render(<DomainDelegationPanel domainId="d1" />);
  await act(() => Promise.resolve());

  await act(() => vi.advanceTimersByTimeAsync(5000));
  expect(api.get).toHaveBeenCalledTimes(2);
  // Failed polls follow after 10 s and 20 s, not every 5 s.
  await act(() => vi.advanceTimersByTimeAsync(30000));
  expect(api.get).toHaveBeenCalledTimes(4);
  // The wait is capped at 60 s.
  await act(() => vi.advanceTimersByTimeAsync(10 * 60000));
  expect(api.get).toHaveBeenCalledTimes(14);
  panel.unmount();
});

it("says when the nameserver details could not be read and loads them on retry", async () => {
  api.list.mockReset().mockRejectedValueOnce(new Error("Service unavailable")).mockResolvedValue({
    data: { configured: true, nameservers: ["ns1.example.test"], domains: [pending] },
  });
  const panel = render(<DomainDelegationPanel domainId="d1" />);
  await act(() => Promise.resolve());

  expect(screen.getByRole("alert")).toHaveTextContent("Could not load the nameserver details. Try again.");

  await act(async () => { fireEvent.click(screen.getByRole("button", { name: "Retry" })); });

  expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  expect(screen.getByText("ns1.example.test")).toBeInTheDocument();
  panel.unmount();
});

it("shows the status, the hint and the registrar's names in Romanian", async () => {
  api.get.mockReset().mockResolvedValue({ data: { ...fresh, status: "not_pointed", observed_ns: ["ns1.other.test"] } });
  await i18n.changeLanguage("ro");
  try {
    const panel = render(<DomainDelegationPanel domainId="d1" />);
    await act(() => Promise.resolve());

    expect(screen.getByText("Serverele dumneavoastră de nume")).toBeInTheDocument();
    expect(screen.getByText("Nu indică aici")).toBeInTheDocument();
    expect(screen.getByText(/Acest domeniu folosește alte servere de nume\. Setați-le pe cele de mai sus la registrar\./)).toBeInTheDocument();
    expect(screen.getByText("Registrarul indică: ns1.other.test")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Verificați acum" })).toBeEnabled();
    expect(document.body.textContent).not.toMatch(/nameservers\.|Check now|Not pointed here|registrar lists/);
    panel.unmount();
  } finally {
    await i18n.changeLanguage("en");
  }
});

it("says in Romanian that the nameserver details could not be loaded", async () => {
  api.list.mockReset().mockRejectedValue(new Error("down"));
  await i18n.changeLanguage("ro");
  try {
    const panel = render(<DomainDelegationPanel domainId="d1" />);
    await act(() => Promise.resolve());

    expect(screen.getByRole("alert")).toHaveTextContent("Detaliile despre serverele de nume nu au putut fi încărcate. Încercați din nou.");
    panel.unmount();
  } finally {
    await i18n.changeLanguage("en");
  }
});
