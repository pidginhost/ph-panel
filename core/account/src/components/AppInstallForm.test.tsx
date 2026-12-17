import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, fireEvent, waitFor } from "@testing-library/react";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import type { InstallableApp } from "../lib/api/account";

// ---- hoisted mocks -------------------------------------------------------

const apiMocks = vi.hoisted(() => ({
  installApp: vi.fn(),
  installStatus: vi.fn(),
  listInstallableApps: vi.fn(),
  listInstalledApps: vi.fn(),
  databasesList: vi.fn(),
}));

vi.mock("../lib/api/account", () => ({
  apps_installer: {
    installApp: apiMocks.installApp,
    installStatus: apiMocks.installStatus,
    listInstallableApps: apiMocks.listInstallableApps,
    listInstalledApps: apiMocks.listInstalledApps,
  },
  databases: {
    list: apiMocks.databasesList,
  },
}));

const toastMocks = vi.hoisted(() => ({
  success: vi.fn(),
  error: vi.fn(),
  warning: vi.fn(),
}));

vi.mock("sonner", () => ({
  toast: toastMocks,
}));

// ---- import after mocks --------------------------------------------------

import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { AppInstallForm } from "./AppInstallForm";

// ---- fixture -------------------------------------------------------------

const fixtureApp: InstallableApp = {
  slug: "testapp",
  name: "Test App",
  version: "1.0.0",
  inputs: [
    { key: "site_title", label: "Site Title", type: "text", required: true, default: "" },
    { key: "admin_password", label: "Admin Password", type: "password", required: true, default: "" },
    { key: "admin_email", label: "Admin Email", type: "email", required: false, default: "" },
    {
      key: "theme",
      label: "Theme",
      type: "select",
      required: false,
      default: "default",
      options: [
        { value: "default", label: "Default" },
        { value: "dark", label: "Dark" },
      ],
    },
  ],
  sizing: {
    default: "small",
    presets: [
      { level: "small", note: "1 vCPU, 512 MB" },
      { level: "medium", note: "2 vCPU, 1 GB" },
    ],
  },
  needs_db: true,
};

// ---- helpers -------------------------------------------------------------

function renderForm(onInstalled = vi.fn(), onFailed = vi.fn()) {
  return render(
    <TooltipProvider>
      <AppInstallForm app={fixtureApp} domainId="domain-42" onInstalled={onInstalled} onFailed={onFailed} />
    </TooltipProvider>,
  );
}

beforeEach(() => {
  Object.values(apiMocks).forEach((m) => m.mockReset());
  Object.values(toastMocks).forEach((m) => m.mockReset());
  // Return empty list for databases by default so the useEffect settles fast.
  apiMocks.databasesList.mockResolvedValue({ data: [] });
});

afterEach(() => {
  vi.useRealTimers();
});

// ---- tests ---------------------------------------------------------------

describe("AppInstallForm rendering", () => {
  it("renders a text input for the site_title field", () => {
    renderForm();
    // The label is rendered + an input with the matching label
    expect(screen.getByLabelText(/site title/i)).toBeInTheDocument();
  });

  it("renders a password input for the admin_password field", () => {
    renderForm();
    const passwordInput = screen.getByLabelText(/admin password/i);
    expect(passwordInput).toBeInTheDocument();
    expect(passwordInput).toHaveAttribute("type", "password");
  });

  it("renders the select trigger for the theme field", () => {
    renderForm();
    // The Select renders a button trigger labelled by the label element
    expect(screen.getByText("Theme")).toBeInTheDocument();
    // The trigger should show the default value text
    expect(screen.getByRole("combobox", { name: /theme/i })).toBeInTheDocument();
  });

  it("renders the size selector with the level in words when app.sizing is present", () => {
    renderForm();
    expect(screen.getByRole("combobox", { name: "Size" })).toHaveTextContent("Small (1 vCPU, 512 MB)");
  });

  it("keeps a size level it has no word for", () => {
    render(
      <TooltipProvider>
        <AppInstallForm
          app={{ ...fixtureApp, sizing: { default: "xl-2", presets: [{ level: "xl-2", note: "8 vCPU" }] } }}
          domainId="domain-42"
        />
      </TooltipProvider>,
    );
    expect(screen.getByRole("combobox", { name: "Size" })).toHaveTextContent("xl-2 (8 vCPU)");
  });

  it("marks required fields for sighted users and assistive technology", () => {
    renderForm();
    expect(screen.getByLabelText(/site title/i)).toHaveAttribute("aria-required", "true");
    expect(screen.getByText("Site Title").closest("label")).toHaveTextContent(/^Site Title\*$/);
    expect(screen.getByLabelText(/admin email/i)).not.toHaveAttribute("aria-required");
    expect(screen.getByText("Admin Email").closest("label")).toHaveTextContent(/^Admin Email$/);
  });

  it("explains what the install path does", () => {
    renderForm();
    expect(screen.getByLabelText("Install path (optional)")).toHaveAccessibleDescription(
      "Leave empty to install at the top of the site. Enter a folder such as /blog to install there.",
    );
  });

  it("renders the install path input", () => {
    renderForm();
    expect(screen.getByPlaceholderText("/blog")).toBeInTheDocument();
  });
});

describe("AppInstallForm validation", () => {
  it("shows a toast and does NOT call installApp when a required field is empty", async () => {
    apiMocks.installApp.mockResolvedValue({ data: { id: "inst-1", status: "installing" } });
    renderForm();

    // site_title is required and starts empty — submit without filling it
    fireEvent.click(screen.getByRole("button", { name: /install/i }));

    await waitFor(() => expect(toastMocks.error).toHaveBeenCalled());
    expect(apiMocks.installApp).not.toHaveBeenCalled();
  });
});

describe("AppInstallForm submission", () => {
  it("calls installApp with entered values on valid submit", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    apiMocks.installApp.mockResolvedValue({
      data: { id: "inst-1", status: "installing" },
    });
    apiMocks.installStatus.mockResolvedValue({
      data: { id: "inst-1", status: "ready", url: "https://example.com/testapp" },
    });
    const onInstalled = vi.fn();
    renderForm(onInstalled);

    // Fill in required fields
    fireEvent.change(screen.getByLabelText(/site title/i), { target: { value: "My Blog" } });
    fireEvent.change(screen.getByLabelText(/admin password/i), { target: { value: "s3cr3t!" } });

    // Fill in path
    fireEvent.change(screen.getByPlaceholderText("/blog"), { target: { value: "/myblog" } });

    fireEvent.click(screen.getByRole("button", { name: /install/i }));

    await waitFor(() => expect(apiMocks.installApp).toHaveBeenCalledTimes(1));
    expect(apiMocks.installApp).toHaveBeenCalledWith(
      "domain-42",
      "testapp",
      expect.objectContaining({
        inputs: expect.objectContaining({
          site_title: "My Blog",
          admin_password: "s3cr3t!",
        }),
        path: "/myblog",
        sizing_level: "small",
      }),
    );
  });

  it("shows Installing… state after a 202 response and calls onInstalled on ready", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    apiMocks.installApp.mockResolvedValue({
      data: { id: "inst-2", status: "installing" },
    });
    apiMocks.installStatus.mockResolvedValue({
      data: { id: "inst-2", status: "ready", url: "https://example.com/testapp" },
    });
    const onInstalled = vi.fn();
    renderForm(onInstalled);

    fireEvent.change(screen.getByLabelText(/site title/i), { target: { value: "My Blog" } });
    fireEvent.change(screen.getByLabelText(/admin password/i), { target: { value: "s3cr3t!" } });
    fireEvent.click(screen.getByRole("button", { name: /install/i }));

    // After installApp resolves the form should switch to Installing… state
    await waitFor(() => expect(screen.getByRole("status")).toBeInTheDocument());
    expect(screen.getByText(/installing test app/i)).toBeInTheDocument();

    // Advance past the 3s poll interval to trigger installStatus
    await act(async () => {
      vi.advanceTimersByTime(3_100);
    });

    await waitFor(() => expect(onInstalled).toHaveBeenCalledWith(
      expect.objectContaining({ id: "inst-2", status: "ready" }),
    ));
    expect(toastMocks.success).toHaveBeenCalled();
  });

  it("shows an error toast on status=failed", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    apiMocks.installApp.mockResolvedValue({
      data: { id: "inst-3", status: "installing" },
    });
    apiMocks.installStatus.mockResolvedValue({
      data: { id: "inst-3", status: "failed", message: "DB provisioning failed" },
    });
    renderForm();

    fireEvent.change(screen.getByLabelText(/site title/i), { target: { value: "My Blog" } });
    fireEvent.change(screen.getByLabelText(/admin password/i), { target: { value: "s3cr3t!" } });
    fireEvent.click(screen.getByRole("button", { name: /install/i }));

    // Wait for installing state
    await waitFor(() => expect(screen.getByRole("status")).toBeInTheDocument());

    await act(async () => {
      vi.advanceTimersByTime(3_100);
    });

    await waitFor(() => expect(toastMocks.error).toHaveBeenCalledWith("DB provisioning failed"));
    // Form should be restored after failure
    expect(screen.getByRole("button", { name: /install/i })).toBeInTheDocument();
  });

  it("says that files of an earlier installation are in the folder", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    apiMocks.installApp.mockResolvedValue({ data: { id: "inst-5", status: "installing" } });
    apiMocks.installStatus.mockResolvedValue({ data: { id: "inst-5", status: "failed", wrote_nothing: true } });
    renderForm();
    fireEvent.change(screen.getByLabelText(/site title/i), { target: { value: "My Blog" } });
    fireEvent.change(screen.getByLabelText(/admin password/i), { target: { value: "s3cr3t!" } });
    fireEvent.click(screen.getByRole("button", { name: /install/i }));
    await waitFor(() => expect(screen.getByRole("status")).toBeInTheDocument());

    await act(async () => {
      vi.advanceTimersByTime(3_100);
    });

    await waitFor(() => expect(toastMocks.error).toHaveBeenCalledWith(expect.stringMatching(/files of an earlier installation of .+choose another path/i)));
    expect(toastMocks.error).not.toHaveBeenCalledWith(expect.stringMatching(/try again/i));
  });

  it("tells the page about a failed install, whose entry is now in the list", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    apiMocks.installApp.mockResolvedValue({ data: { id: "inst-6", status: "installing" } });
    apiMocks.installStatus.mockResolvedValue({ data: { id: "inst-6", status: "failed" } });
    const onInstalled = vi.fn();
    const onFailed = vi.fn();
    renderForm(onInstalled, onFailed);
    fireEvent.change(screen.getByLabelText(/site title/i), { target: { value: "My Blog" } });
    fireEvent.change(screen.getByLabelText(/admin password/i), { target: { value: "s3cr3t!" } });
    fireEvent.click(screen.getByRole("button", { name: /install/i }));
    await waitFor(() => expect(screen.getByRole("status")).toBeInTheDocument());
    await act(async () => {
      vi.advanceTimersByTime(3_100);
    });
    await waitFor(() => expect(onFailed).toHaveBeenCalledTimes(1));
    expect(onInstalled).not.toHaveBeenCalled();
  });

  it("keeps polling until an install without a job ID can be marked unconfirmed", async () => {
    vi.useFakeTimers();
    const pending = { id: "no-job", status: "installing" };
    apiMocks.installApp.mockResolvedValue({ data: pending });
    apiMocks.installStatus.mockResolvedValueOnce({ data: pending })
      .mockResolvedValueOnce({ data: { ...pending, status: "unconfirmed" } });
    const onFailed = vi.fn();
    render(
      <TooltipProvider>
        <AppInstallForm app={{ ...fixtureApp, inputs: [] }} domainId="domain-42" onFailed={onFailed} />
      </TooltipProvider>,
    );
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: /install/i }));
    });

    await act(async () => {
      await vi.advanceTimersByTimeAsync(3_000);
    });
    expect(apiMocks.installStatus).toHaveBeenCalledTimes(1);
    await act(async () => {
      vi.setSystemTime(Date.now() + 16 * 60_000);
      await vi.advanceTimersByTimeAsync(3_000);
    });
    expect(apiMocks.installStatus).toHaveBeenCalledTimes(2);
    expect(toastMocks.warning).toHaveBeenCalledTimes(1);
    expect(toastMocks.error).not.toHaveBeenCalled();
    expect(onFailed).toHaveBeenCalledTimes(1);
  });

  it.each([
    ["with its own database", true],
    ["without one", false],
  ])("says that an unconfirmed install may work, %s", async (_, owned) => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    apiMocks.installApp.mockResolvedValue({ data: { id: "inst-7", status: "installing" } });
    apiMocks.installStatus.mockResolvedValue({
      data: { id: "inst-7", status: "unconfirmed", database_owned: owned, database_id: owned ? "db-1" : undefined },
    });
    const onFailed = vi.fn();
    renderForm(vi.fn(), onFailed);
    fireEvent.change(screen.getByLabelText(/site title/i), { target: { value: "My Blog" } });
    fireEvent.change(screen.getByLabelText(/admin password/i), { target: { value: "s3cr3t!" } });
    fireEvent.click(screen.getByRole("button", { name: /install/i }));
    await waitFor(() => expect(screen.getByRole("status")).toBeInTheDocument());
    await act(async () => {
      vi.advanceTimersByTime(3_100);
    });

    await waitFor(() => expect(toastMocks.warning).toHaveBeenCalledTimes(1));
    const text = String(toastMocks.warning.mock.calls[0]?.[0]);
    expect(text).toMatch(/could not confirm.+may work.+uninstall/i);
    expect(/deletes the database/i.test(text)).toBe(owned);
    expect(toastMocks.error).not.toHaveBeenCalled();
    expect(onFailed).toHaveBeenCalledTimes(1);
    await act(async () => {
      vi.advanceTimersByTime(10_000);
    });
    expect(apiMocks.installStatus).toHaveBeenCalledTimes(1);
  });

  it("does not say that an app already in the folder was installed", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    apiMocks.installApp.mockResolvedValue({ data: { id: "inst-8", status: "installing" } });
    apiMocks.installStatus.mockResolvedValue({ data: { id: "inst-8", status: "ready", wrote_nothing: true } });
    const onInstalled = vi.fn();
    renderForm(onInstalled);
    fireEvent.change(screen.getByLabelText(/site title/i), { target: { value: "My Blog" } });
    fireEvent.change(screen.getByLabelText(/admin password/i), { target: { value: "s3cr3t!" } });
    fireEvent.click(screen.getByRole("button", { name: /install/i }));
    await waitFor(() => expect(screen.getByRole("status")).toBeInTheDocument());
    await act(async () => {
      vi.advanceTimersByTime(3_100);
    });
    await waitFor(() => expect(onInstalled).toHaveBeenCalledTimes(1));
    expect(toastMocks.success).toHaveBeenCalledWith(expect.stringMatching(/was already in this folder.+now lists it/i));
  });

  it("stops polling and reports the error when the install is gone", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    apiMocks.installApp.mockResolvedValue({ data: { id: "inst-4", status: "installing" } });
    apiMocks.installStatus.mockRejectedValue(
      Object.assign(new Error("gone"), { status: 404, code: "install_not_found" }),
    );
    renderForm();

    fireEvent.change(screen.getByLabelText(/site title/i), { target: { value: "My Blog" } });
    fireEvent.change(screen.getByLabelText(/admin password/i), { target: { value: "s3cr3t!" } });
    fireEvent.click(screen.getByRole("button", { name: /install/i }));
    await waitFor(() => expect(screen.getByRole("status")).toBeInTheDocument());

    await act(async () => {
      vi.advanceTimersByTime(3_100);
    });

    await waitFor(() => expect(toastMocks.error).toHaveBeenCalledWith("gone"));
    // The form unlocks and no further status request is made.
    expect(screen.getByRole("button", { name: /install/i })).toBeEnabled();
    await act(async () => {
      vi.advanceTimersByTime(10_000);
    });
    expect(apiMocks.installStatus).toHaveBeenCalledTimes(1);
  });

  it("keeps polling through a temporary server error", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    apiMocks.installApp.mockResolvedValue({ data: { id: "inst-5", status: "installing" } });
    apiMocks.installStatus
      .mockRejectedValueOnce(Object.assign(new Error("bad gateway"), { status: 502, code: "agent_rpc_error" }))
      .mockResolvedValue({ data: { id: "inst-5", status: "ready" } });
    const onInstalled = vi.fn();
    renderForm(onInstalled);

    fireEvent.change(screen.getByLabelText(/site title/i), { target: { value: "My Blog" } });
    fireEvent.change(screen.getByLabelText(/admin password/i), { target: { value: "s3cr3t!" } });
    fireEvent.click(screen.getByRole("button", { name: /install/i }));
    await waitFor(() => expect(screen.getByRole("status")).toBeInTheDocument());

    await act(async () => {
      vi.advanceTimersByTime(3_100);
    });
    await waitFor(() => expect(apiMocks.installStatus).toHaveBeenCalledTimes(1));
    expect(screen.getByRole("status")).toBeInTheDocument();
    await act(async () => {
      vi.advanceTimersByTime(3_100);
    });

    await waitFor(() => expect(onInstalled).toHaveBeenCalledWith(expect.objectContaining({ status: "ready" })));
    expect(toastMocks.error).not.toHaveBeenCalled();
  });

  it("shows an error toast when installApp throws", async () => {
    apiMocks.installApp.mockRejectedValue(new Error("Already installed at that path"));
    renderForm();

    fireEvent.change(screen.getByLabelText(/site title/i), { target: { value: "My Blog" } });
    fireEvent.change(screen.getByLabelText(/admin password/i), { target: { value: "s3cr3t!" } });

    fireEvent.click(screen.getByRole("button", { name: /install/i }));

    await waitFor(() => expect(toastMocks.error).toHaveBeenCalledWith("Already installed at that path"));
  });
});

describe("AppInstallForm refusals", () => {
  async function submitFilled() {
    renderForm();
    fireEvent.change(screen.getByLabelText(/site title/i), { target: { value: "My Blog" } });
    fireEvent.change(screen.getByLabelText(/admin password/i), { target: { value: "s3cr3t!" } });
    fireEvent.click(screen.getByRole("button", { name: /install/i }));
  }

  it("says in words why the server refused the install", async () => {
    apiMocks.installApp.mockRejectedValue(
      Object.assign(new Error("invalid_path"), { status: 400, code: "invalid_path" }),
    );
    await submitFilled();

    await waitFor(() =>
      expect(toastMocks.error).toHaveBeenCalledWith("The install path is not valid. Use a folder name such as /blog."),
    );
  });

  it("never shows a bare error code", async () => {
    apiMocks.installApp.mockRejectedValue(
      Object.assign(new Error("install_failed"), { status: 502, code: "install_failed" }),
    );
    await submitFilled();

    await waitFor(() => expect(toastMocks.error).toHaveBeenCalledWith("The installation failed. Try again."));
  });

  it("has Romanian wording for every refusal the form words itself", () => {
    const codes = [
      "app_not_found", "unsupported_database_engine", "app_does_not_support_existing_database",
      "database_password_required", "invalid_path",
    ];
    for (const lng of ["en", "ro"]) {
      const bundle = i18n.getResourceBundle(lng, "translation") as Record<string, string>;
      for (const code of codes) {
        expect(bundle[`appInstallForm.error.${code}`], `${lng} ${code}`).toBeTruthy();
      }
    }
  });
});

describe("AppInstallForm existing database", () => {
  const sharedDbApp: InstallableApp = { ...fixtureApp, sizing: undefined, db_engine: "mysql", db_shareable: true };

  function renderShared() {
    return render(
      <TooltipProvider>
        <AppInstallForm app={sharedDbApp} domainId="domain-42" />
      </TooltipProvider>,
    );
  }

  it("shows a failed database load with a retry, not the empty hint", async () => {
    apiMocks.databasesList.mockRejectedValueOnce(new Error("boom"));
    renderShared();
    fireEvent.click(screen.getByRole("radio", { name: "Use an existing database" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("boom");
    expect(screen.queryByText(/databases found/)).not.toBeInTheDocument();

    apiMocks.databasesList.mockResolvedValue({
      data: [{ id: "db1", name: "alice_blog", username: "alice_blog", engine: "mariadb" }],
    });
    fireEvent.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("option", { name: "alice_blog (alice_blog)" })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("does not say that no databases were found before the list has loaded", async () => {
    let finish: (value: object) => void = () => {};
    apiMocks.databasesList.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    renderShared();
    fireEvent.click(screen.getByRole("radio", { name: "Use an existing database" }));

    expect(screen.getByRole("status")).toBeInTheDocument();
    expect(screen.queryByText(/databases found/)).not.toBeInTheDocument();
    await act(async () => { finish({ data: [] }); });
    expect(await screen.findByText(/databases found/)).toBeInTheDocument();
  });

  it("names the engine in words once an empty list has loaded", async () => {
    renderShared();
    fireEvent.click(screen.getByRole("radio", { name: "Use an existing database" }));

    expect(
      await screen.findByText("No MySQL / MariaDB databases found. Create one under Databases first."),
    ).toBeInTheDocument();
  });
});

describe("AppInstallForm language", () => {
  afterEach(async () => {
    await i18n.changeLanguage("en");
  });

  it("renders in Romanian", async () => {
    await i18n.changeLanguage("ro");
    renderForm();

    expect(screen.getByText("Instalați Test App")).toBeInTheDocument();
    expect(screen.getByLabelText("Cale de instalare (opțional)")).toBeInTheDocument();
    expect(screen.getByText(/Lăsați gol pentru a instala în folderul principal al site-ului\./)).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: "Dimensiune" })).toHaveTextContent("Mică (1 vCPU, 512 MB)");
    expect(rawKeys()).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Instalați" }));
    await waitFor(() => expect(toastMocks.error).toHaveBeenCalledWith("Completați câmpul Site Title."));
  });
});
