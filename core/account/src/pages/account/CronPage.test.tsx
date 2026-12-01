/**
 * CronPage tests: a failed load is not an empty list, presets read as
 * words, and deleting or pausing a job says what it does.
 */

import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { toast } from "sonner";

const api = vi.hoisted(() => ({
  list: vi.fn(),
  create: vi.fn(),
  update: vi.fn(),
  remove: vi.fn(),
}));

vi.mock("../../lib/api/account", () => ({ cronJobs: api }));

vi.mock("sonner", () => ({
  toast: { success: vi.fn(), error: vi.fn() },
}));

import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { CronPage } from "./CronPage";

function renderPage() {
  return render(
    <TooltipProvider>
      <CronPage />
    </TooltipProvider>,
  );
}

const job = {
  id: "j1", account_id: "a1", schedule: "@daily", command: "php /home/alice/cron.php", comment: "Nightly",
  enabled: true, created_at: "2026-10-01T00:00:00Z", updated_at: "2026-10-01T00:00:00Z",
};

beforeEach(() => {
  vi.clearAllMocks();
  api.list.mockResolvedValue({ data: [job] });
});

describe("CronPage loading", () => {
  it("shows the error with a retry instead of an empty list", async () => {
    api.list.mockRejectedValueOnce(new Error("boom"));
    const user = userEvent.setup();
    renderPage();

    expect(await screen.findByRole("alert")).toHaveTextContent("boom");
    expect(screen.queryByText("No cron jobs yet")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Retry" }));
    expect(await screen.findByText("php /home/alice/cron.php")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("shows the empty state only once an empty list has loaded", async () => {
    let finish: (value: { data: never[] }) => void = () => {};
    api.list.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    renderPage();

    expect(screen.queryByText("No cron jobs yet")).not.toBeInTheDocument();
    finish({ data: [] });
    expect(await screen.findByText("No cron jobs yet")).toBeInTheDocument();
  });
});

describe("CronPage refresh", () => {
  it("keeps the jobs on screen under the error when a refresh fails", async () => {
    api.remove.mockResolvedValue({});
    api.list.mockResolvedValueOnce({ data: [job] }).mockRejectedValueOnce(new Error("Refresh failed"));
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("php /home/alice/cron.php")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Delete" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("Refresh failed");
    expect(screen.getByText("php /home/alice/cron.php")).toBeInTheDocument();
  });
});

describe("CronPage form", () => {
  it("names the presets and ties the labels to their fields", async () => {
    const user = userEvent.setup();
    renderPage();

    await user.click(screen.getByRole("button", { name: "Every 5 minutes" }));
    expect(screen.getByLabelText("Schedule")).toHaveValue("*/5 * * * *");
    await user.click(screen.getByRole("button", { name: "Hourly" }));
    expect(screen.getByLabelText("Schedule")).toHaveValue("@hourly");
    expect(screen.getByLabelText("Command")).toHaveAttribute("placeholder", "php /home/youruser/public_html/cron.php");
    expect(screen.getByLabelText("Description (optional)")).toBeInTheDocument();
  });

  it("explains a failed create in words", async () => {
    api.create.mockRejectedValue("nope");
    const user = userEvent.setup();
    renderPage();

    await user.type(screen.getByLabelText("Command"), "true");
    await user.click(screen.getByRole("button", { name: "Add cron job" }));
    await waitFor(() =>
      expect(toast.error).toHaveBeenCalledWith("Could not create the cron job. Try again in a moment."),
    );
  });
});

describe("CronPage refusals", () => {
  it("has a translated message for every refusal the cron API can answer", () => {
    const codes = [
      "schedule_required", "invalid_cron_field_count", "invalid_cron_field", "command_required",
      "command_too_long", "invalid_control_chars", "invalid_job_id", "invalid_request_body",
      "cron_job_not_found", "cron_list_failed", "cron_create_failed", "cron_update_failed", "cron_delete_failed",
    ];
    for (const lng of ["en", "ro"]) {
      const bundle = i18n.getResourceBundle(lng, "translation") as Record<string, string>;
      for (const code of codes) {
        expect(bundle[`errors.${code}`], `${lng} errors.${code}`).toBeTruthy();
      }
    }
  });
});

describe("CronPage jobs", () => {
  it("deletes a job only after a confirmation that names it", async () => {
    api.remove.mockResolvedValue({});
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("php /home/alice/cron.php")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("php /home/alice/cron.php");
    expect(api.remove).not.toHaveBeenCalled();

    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(api.remove).not.toHaveBeenCalled();

    await user.click(within(row).getByRole("button", { name: "Delete" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(api.remove).toHaveBeenCalledExactlyOnceWith("j1"));
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Cron job deleted"));
    expect(api.list).toHaveBeenCalledTimes(2);
  });

  it("pauses a job from a labelled switch and confirms it", async () => {
    api.update.mockResolvedValue({ data: { ...job, enabled: false } });
    const user = userEvent.setup();
    renderPage();

    const toggle = await screen.findByRole("switch", { name: "Job enabled" });
    expect(toggle).toBeChecked();
    await user.click(toggle);
    await waitFor(() =>
      expect(api.update).toHaveBeenCalledWith("j1", {
        schedule: "@daily", command: "php /home/alice/cron.php", comment: "Nightly", enabled: false,
      }),
    );
    await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Cron job paused"));
    expect(api.list).toHaveBeenCalledTimes(2);
  });
});

describe("CronPage delete dialog", () => {
  it("stays open and busy until the job is deleted", async () => {
    let finish: (value: object) => void = () => {};
    api.remove.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("php /home/alice/cron.php")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    expect(await within(dialog).findByRole("button", { name: "Deleting..." })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    finish({});
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
  });

  it("stays open for another try when the delete fails", async () => {
    api.remove.mockRejectedValueOnce(new Error("delete down"));
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("php /home/alice/cron.php")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Delete" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Delete" }));

    await waitFor(() => expect(toast.error).toHaveBeenCalledWith("delete down"));
    expect(within(screen.getByRole("alertdialog")).getByRole("button", { name: "Delete" })).toBeEnabled();
    expect(screen.getByRole("alertdialog")).toHaveTextContent("php /home/alice/cron.php");
  });
});

describe("CronPage wording", () => {
  it("heads the description column without the form's optional hint", async () => {
    renderPage();

    await screen.findByText("php /home/alice/cron.php");
    expect(screen.getByRole("columnheader", { name: "Description" })).toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 2, name: "Cron jobs" })).toBeInTheDocument();
  });

  it("calls a cron job by one name", async () => {
    renderPage();

    await screen.findByText("php /home/alice/cron.php");
    expect(screen.getByText("Add a cron job")).toBeInTheDocument();
    expect(screen.getByText("Your cron jobs")).toBeInTheDocument();
    expect(screen.queryByText(/scheduled task/i)).not.toBeInTheDocument();
  });

  it("reads in Romanian", async () => {
    await i18n.changeLanguage("ro");
    try {
      renderPage();

      await screen.findByText("php /home/alice/cron.php");
      expect(screen.getByRole("heading", { level: 2, name: "Sarcini cron" })).toBeInTheDocument();
      expect(screen.getByLabelText("Programare")).toBeInTheDocument();
      expect(screen.getByLabelText("Descriere (opțional)")).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Comandă" })).toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Adăugați sarcina cron" })).toBeInTheDocument();
      expect(screen.getByText("Adăugați o sarcină cron")).toBeInTheDocument();
      expect(screen.getByText("Sarcinile cron ale contului")).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
