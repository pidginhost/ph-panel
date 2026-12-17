/**
 * ProviderLaunchPage: provider API failures, option parsing, and the
 * provisioning state shown after launch.
 */
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, Route, Routes } from "react-router";

const { installer, mockList, mockImages, mockSizes, mockRegions, mockLaunch, mockNodeGet, mockPreflight } = vi.hoisted(() => ({
  installer: vi.fn(async () => ({ data: { static: false } })),
  mockList: vi.fn(),
  mockImages: vi.fn(),
  mockSizes: vi.fn(),
  mockRegions: vi.fn(),
  mockLaunch: vi.fn(),
  mockNodeGet: vi.fn(),
  mockPreflight: vi.fn(),
}));

vi.mock("../../lib/api/admin", () => ({
  providers: {
    list: mockList,
    listImages: mockImages,
    listSizes: mockSizes,
    listRegions: mockRegions,
    launchNode: mockLaunch,
  },
  nodes: {
    installer,
    get: mockNodeGet,
    preflight: mockPreflight,
  },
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
import { ProviderLaunchPage } from "./ProviderLaunchPage";

// Radix Select drives its listbox with pointer capture and scrollIntoView,
// which jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

function renderPage() {
  return render(
    <MemoryRouter initialEntries={["/providers/p-1/launch"]}>
      <Routes>
        <Route path="/providers/:id/launch" element={<ProviderLaunchPage />} />
      </Routes>
    </MemoryRouter>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
  for (const m of [mockList, mockImages, mockSizes, mockRegions, mockLaunch, mockNodeGet, mockPreflight]) m.mockReset();
  mockList.mockResolvedValue({ data: [{ id: "p-1", type: "pidginhost", name: "main", enabled: true }] });
  mockImages.mockResolvedValue({ data: [{ id: "ubuntu-24-04", label: "Ubuntu 24.04" }, { id: "debian-13", label: "Debian 13" }] });
  mockSizes.mockResolvedValue({ data: [{ id: "cloud-vps-1", label: "VPS 1" }] });
  mockRegions.mockResolvedValue({ data: [{ id: "ro-1", label: "Bucharest" }] });
  mockLaunch.mockResolvedValue({ data: { node_id: "n-1", install_command: "curl install | sh", install_url: "https://panel/install" } });
  mockNodeGet.mockResolvedValue({ data: { node: { provision_state: "creating" } } });
  mockPreflight.mockResolvedValue({ data: [] });
});

async function fillAndSubmit(extras = "") {
  const user = userEvent.setup();
  await user.type(await screen.findByLabelText(/^node name$/i), "node-1");
  await user.type(screen.getByLabelText(/hostname/i), "node1.example.com");
  if (extras) await user.type(screen.getByLabelText(/provider-specific options/i), extras);
  await user.click(screen.getByRole("button", { name: /^launch node$/i }));
}

describe("ProviderLaunchPage loading", () => {
  it("reports a failed provider lookup with a retry, not as a missing provider", async () => {
    mockList.mockRejectedValueOnce(new Error("boom"));
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("boom");
    expect(screen.queryByText(/provider not found/i)).not.toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: /retry/i }));
    expect(await screen.findByLabelText(/^node name$/i)).toBeInTheDocument();
  });

  it("says the provider was not found only after a successful lookup", async () => {
    mockList.mockResolvedValue({ data: [] });
    renderPage();
    expect(await screen.findByText(/provider not found/i)).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("says why the image and plan lists are missing", async () => {
    mockImages.mockRejectedValue(new Error("401 token expired"));
    mockSizes.mockRejectedValue(new Error("401 token expired"));
    renderPage();

    expect(await screen.findByText(/could not load images from main: 401 token expired/i)).toBeInTheDocument();
    expect(screen.getByText(/could not load plans from main: 401 token expired/i)).toBeInTheDocument();
    expect(screen.getByLabelText(/os image/i)).toHaveAttribute("placeholder", "ubuntu-24-04");
  });

  it("says when the region list could not be loaded", async () => {
    mockRegions.mockRejectedValue(new Error("502 upstream"));
    renderPage();
    expect(await screen.findByText(/could not load regions from main: 502 upstream/i)).toBeInTheDocument();
  });
});

describe("ProviderLaunchPage form", () => {
  it("explains the manual install step and uses plain field names", async () => {
    renderPage();
    expect(await screen.findByLabelText(/^node name$/i)).toBeInTheDocument();
    expect(screen.getByLabelText(/^hostname \(fqdn\)$/i)).toBeInTheDocument();
    expect(screen.getByText(/you run one install command/i)).toBeInTheDocument();
    expect(screen.queryByText(/automatically/i)).not.toBeInTheDocument();
  });

  it("offers the option lists through the shared select", async () => {
    renderPage();
    const image = await screen.findByRole("combobox", { name: /os image/i });
    expect(image.tagName).toBe("BUTTON");
    expect(screen.getByRole("combobox", { name: /plan/i }).tagName).toBe("BUTTON");
    expect(screen.getByRole("combobox", { name: /region/i }).tagName).toBe("BUTTON");

    await userEvent.click(image);
    await userEvent.click(await screen.findByRole("option", { name: /debian 13/i }));
    await fillAndSubmit();

    await waitFor(() => expect(mockLaunch).toHaveBeenCalledTimes(1));
    expect(mockLaunch.mock.calls[0][1].spec).toMatchObject({ image: "debian-13", size: "cloud-vps-1" });
    expect(mockLaunch.mock.calls[0][1].spec.region).toBeUndefined();
  });

  it("refuses an option line without = instead of dropping it", async () => {
    renderPage();
    await fillAndSubmit("project my-project");

    expect(await screen.findByRole("alert")).toHaveTextContent("project my-project");
    expect(mockLaunch).not.toHaveBeenCalled();
  });

  it("sends every key=value option", async () => {
    renderPage();
    await fillAndSubmit("project=my-project{Enter}fw_rules_set=default-vps");

    await waitFor(() => expect(mockLaunch).toHaveBeenCalledTimes(1));
    expect(mockLaunch.mock.calls[0][1]).toMatchObject({
      name: "node-1",
      spec: {
        hostname: "node1.example.com",
        image: "ubuntu-24-04",
        size: "cloud-vps-1",
        extras: { project: "my-project", fw_rules_set: "default-vps" },
      },
    });
  });
});

describe("ProviderLaunchPage after launch", () => {
  it("names the provisioning step", async () => {
    renderPage();
    await fillAndSubmit();
    expect(await screen.findByText("Creating server")).toBeInTheDocument();
  });

  it("asks for the status once per interval, and stops once provisioning has ended", async () => {
    renderPage();
    await fillAndSubmit();
    await screen.findByText("Creating server");
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(mockNodeGet).toHaveBeenCalledTimes(1);
  });

  it("does not ask again after provisioning has failed", async () => {
    mockNodeGet.mockResolvedValue({ data: { node: { provision_state: "error", provision_error: "quota exceeded" } } });
    renderPage();
    await fillAndSubmit();
    await screen.findByText("quota exceeded");
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(mockNodeGet).toHaveBeenCalledTimes(1);
  });

  it("keeps asking every interval while provisioning runs and stops when the node is ready", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      renderPage();
      await fillAndSubmit();
      await screen.findByText("Creating server");
      expect(mockNodeGet).toHaveBeenCalledTimes(1);

      mockNodeGet.mockResolvedValue({ data: { node: { provision_state: "ready" } } });
      await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
      expect(mockNodeGet).toHaveBeenCalledTimes(2);

      await act(async () => { await vi.advanceTimersByTimeAsync(15000); });
      expect(mockNodeGet).toHaveBeenCalledTimes(2);
    } finally {
      vi.useRealTimers();
    }
  });

  it("shows why provisioning failed and where to retry", async () => {
    mockNodeGet.mockResolvedValue({ data: { node: { provision_state: "error", provision_error: "quota exceeded" } } });
    renderPage();
    await fillAndSubmit();

    expect(await screen.findByText("quota exceeded")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /open node to retry/i })).toHaveAttribute("href", "/nodes/n-1");
    expect(screen.queryByText(/node launched/i)).not.toBeInTheDocument();
  });
});

describe("ProviderLaunchPage wording", () => {
  it("names the provider type, not its stored value", async () => {
    renderPage();

    expect(await screen.findByText("PidginHost")).toBeInTheDocument();
    expect(screen.queryByText("pidginhost")).not.toBeInTheDocument();
  });

  it("names each check result and shows its hint without decoration", async () => {
    mockPreflight.mockResolvedValue({
      data: [
        { name: "DNS", status: "ok", detail: "node1.example.com" },
        { name: "Firewall", status: "fail", hint: "Open port 9443" },
        { name: "Reverse DNS", status: "warn" },
        { name: "Agent", status: "pending" },
      ],
    });
    renderPage();
    await fillAndSubmit();

    const checks = (await screen.findByText("Checks before install")).closest("[data-slot=card]") as HTMLElement;
    expect(checks).toHaveTextContent("Passed");
    expect(checks).toHaveTextContent("Failed");
    expect(checks).toHaveTextContent("Warning");
    expect(checks).toHaveTextContent("Checking");
    expect(screen.getByText("Open port 9443")).toBeInTheDocument();
  });

  it("says what was copied, and when the copy fails", async () => {
    const writeText = vi.fn().mockResolvedValueOnce(undefined).mockRejectedValueOnce(new Error("denied"));
    renderPage();
    await fillAndSubmit();
    // After userEvent set up its own clipboard stub.
    Object.defineProperty(navigator, "clipboard", { value: { writeText }, configurable: true });

    await userEvent.click(await screen.findByRole("button", { name: "Copy command" }));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Install command copied"));
    expect(writeText).toHaveBeenCalledWith("curl install | sh");

    await userEvent.click(screen.getByRole("button", { name: "Copy command" }));
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not copy to clipboard"));
  });

  it("reads in Romanian with no English or raw keys left", async () => {
    mockPreflight.mockResolvedValue({ data: [{ name: "DNS", status: "ok" }] });
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByRole("heading", { name: "Lansați un nod" })).toBeInTheDocument();
      expect(screen.getByText(/^Creați un server nou la /)).toBeInTheDocument();
      expect(screen.getByLabelText("Imagine de sistem")).toBeInTheDocument();
      expect(screen.getByLabelText("Opțiuni specifice furnizorului")).toBeInTheDocument();
      for (const english of ["Back", "Server spec", "OS image", "Region", "Launch node"]) {
        expect(screen.queryByText(english)).not.toBeInTheDocument();
      }
      expect(rawKeys(["node1.example.com"])).toEqual([]);

      const user = userEvent.setup();
      await user.type(screen.getByLabelText("Numele nodului"), "node-1");
      await user.type(screen.getByLabelText("Hostname (FQDN)"), "node1.example.com");
      await user.click(screen.getByRole("button", { name: "Lansați nodul" }));

      expect(await screen.findByRole("heading", { name: "Nodul a fost lansat" })).toBeInTheDocument();
      expect(await screen.findByText("Verificări înainte de instalare")).toBeInTheDocument();
      for (const english of ["Back", "State", "Install command", "Copy command", "Open node"]) {
        expect(screen.queryByText(english)).not.toBeInTheDocument();
      }
      expect(rawKeys(["node1.example.com"])).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("explains a missing provider in Romanian", async () => {
    mockList.mockResolvedValue({ data: [] });
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      expect(await screen.findByText(/Furnizorul nu a fost găsit/)).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

it("hides static on an older installer", async () => {
  renderPage();
  await userEvent.click(await screen.findByRole("combobox", { name: "Node type" }));
  expect(screen.getByRole("option", { name: "Hosting" })).toBeVisible();
  expect(screen.queryByRole("option", { name: "Static" })).not.toBeInTheDocument();
});

it("passes the selected static profile through the provider spec", async () => {
  installer.mockResolvedValueOnce({ data: { static: true } });
  renderPage();
  await userEvent.click(await screen.findByRole("combobox", { name: "Node type" }));
  await userEvent.click(await screen.findByRole("option", { name: "Static" }));
  await fillAndSubmit();
  expect(mockLaunch).toHaveBeenCalledWith("p-1", expect.objectContaining({
    spec: expect.objectContaining({ node_type: "static" }),
  }));
});
