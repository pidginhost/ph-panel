/**
 * ResultStep tests.
 *
 * This step is the only place the generated passwords are ever shown. The
 * server hands them over exactly once and clears them in the same statement,
 * so the interesting cases are the ones after that: an operator who reloads,
 * and an operator who asks before the import has finished provisioning.
 */

import { afterEach, describe, expect, it, vi, beforeEach } from "vitest";
import type { ReactElement } from "react";
import { render as renderBare, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router";
import { toast } from "sonner";

import { ResultStep } from "@phpanel/core-shared/components/cpanel/ResultStep";
import { ApiError } from "@phpanel/core-shared/lib/api/client";
import type { CpanelMigration } from "@phpanel/core-shared/lib/api/cpanel-migrations";
import i18n from "@phpanel/core-shared/i18n";
import { formatDateTime } from "@phpanel/core-shared/lib/format";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const credentials = vi.fn();

function job(over: Partial<CpanelMigration> = {}): CpanelMigration {
  return {
    id: "55555555-0000-4000-8000-000000000001",
    created_by: "c",
    reseller_id: "r",
    source_kind: "remote",
    insecure_skip_tls: false,
    auto_apply: false,
    status: "success",
    phase: "completed",
    created_at: "2026-09-08T10:00:00Z",
    updated_at: "2026-09-08T11:00:00Z",
    result_json: {
      apply: true,
      account_id: "66666666-0000-4000-8000-000000000001",
      summary: { create: 7, skip: 1, error: 0 },
      warnings: ["one mailbox had no Maildir in the archive"],
      actions: [{ kind: "domain", name: "example.com", status: "create" }],
    },
    ...over,
  };
}

beforeEach(() => credentials.mockReset());
afterEach(() => vi.restoreAllMocks());

// The step links to the imported account, so it needs a router around it.
function render(ui: ReactElement) {
  return renderBare(<MemoryRouter>{ui}</MemoryRouter>);
}

function Address() {
  return <output data-testid="address">{useLocation().pathname}</output>;
}

const twoPasswords = [
  { kind: "account", identity: "bob", password: "first-password" },
  { kind: "database_user", identity: "bob_wp", password: "second-password" },
];

describe("ResultStep", () => {
  it("shows the generated passwords once", async () => {
    const user = userEvent.setup();
    credentials.mockResolvedValue([
      { kind: "account", identity: "bob", password: "first-password" },
      { kind: "database", identity: "bob_wp", password: "second-password" },
    ]);
    render(<ResultStep job={job()} api={{ credentials }} />);

    // Not fetched on mount: rendering the page must not consume the one reveal.
    expect(credentials).not.toHaveBeenCalled();

    await user.click(screen.getByRole("button", { name: /show generated passwords/i }));

    await waitFor(() => {
      expect(screen.getByText("first-password")).toBeInTheDocument();
    });
    expect(screen.getByText("second-password")).toBeInTheDocument();
    expect(screen.getByText(/shown once/i)).toBeInTheDocument();
  });

  it("reports credentials as consumed rather than rendering an empty table", async () => {
    const user = userEvent.setup();
    // Once, not a standing implementation: exactly one call is expected, and
    // a second would mean the UI is retrying a reveal that can only fail.
    credentials.mockImplementationOnce(async () => {
      throw new ApiError("already revealed", "credentials_already_revealed", 410);
    });
    render(<ResultStep job={job()} api={{ credentials }} />);

    await user.click(screen.getByRole("button", { name: /show generated passwords/i }));

    await waitFor(() => {
      expect(screen.getByText(/already shown/i)).toBeInTheDocument();
    });
    expect(screen.queryByRole("table")).not.toBeInTheDocument();
    // A consumed reveal is final; offering the button again invites a click
    // that can only fail.
    expect(
      screen.queryByRole("button", { name: /show generated passwords/i }),
    ).not.toBeInTheDocument();
    expect(credentials).toHaveBeenCalledTimes(1);
  });

  it("lets the operator try again when the passwords are not ready yet", async () => {
    // Not-ready is temporary: the import is still provisioning. Treating it
    // like a consumed reveal would tell the operator their passwords are gone
    // when they are moments away.
    const user = userEvent.setup();
    credentials.mockImplementationOnce(async () => {
      throw new ApiError("not ready", "credentials_not_ready", 409);
    });
    render(<ResultStep job={job({ status: "running", phase: "applying" })} api={{ credentials }} />);

    await user.click(screen.getByRole("button", { name: /show generated passwords/i }));

    await waitFor(() => {
      expect(screen.getByText(/not ready/i)).toBeInTheDocument();
    });
    expect(screen.getByRole("button", { name: /show generated passwords/i })).toBeInTheDocument();
  });

  it("renders what the import did and what it warned about", () => {
    render(<ResultStep job={job()} api={{ credentials }} />);
    expect(screen.getByText(/7/)).toBeInTheDocument();
    expect(screen.getByText(/one mailbox had no Maildir in the archive/i)).toBeInTheDocument();
  });

  it("does not offer passwords for a job that failed before creating anything", () => {
    render(
      <ResultStep
        job={job({ status: "failed", phase: "staging", result_json: undefined })}
        api={{ credentials }}
      />,
    );
    expect(
      screen.queryByRole("button", { name: /show generated passwords/i }),
    ).not.toBeInTheDocument();
  });

  it("says how the import ended and links to the new account", () => {
    render(<ResultStep job={job({ account_id: "66666666-0000-4000-8000-000000000001" })} api={{ credentials }} />);

    expect(screen.getByText("Finished")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open the account" })).toHaveAttribute(
      "href",
      "/accounts/66666666-0000-4000-8000-000000000001",
    );
  });

  it("offers no account link when the import created none", () => {
    render(
      <ResultStep job={job({ status: "failed", phase: "staging", result_json: undefined })} api={{ credentials }} />,
    );
    expect(screen.queryByRole("link", { name: "Open the account" })).not.toBeInTheDocument();
  });

  it("does not present the operator's own cancel as an error", () => {
    render(
      <ResultStep
        job={job({ status: "canceled", phase: "staging", result_json: undefined, error: "canceled by the operator" })}
        api={{ credentials }}
      />,
    );

    expect(screen.getByText("Canceled")).toBeInTheDocument();
    expect(screen.getByText("canceled by the operator")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("reports why a failed import stopped as an error", () => {
    render(
      <ResultStep
        job={job({ status: "failed", phase: "staging", result_json: undefined, error: "the source refused the login" })}
        api={{ credentials }}
      />,
    );

    expect(screen.getByText("Failed")).toBeInTheDocument();
    expect(screen.getByRole("alert")).toHaveTextContent("the source refused the login");
  });

  it("does not offer passwords that were already shown", () => {
    render(
      <ResultStep job={job({ credentials_revealed_at: "2026-09-08T11:30:00Z" })} api={{ credentials }} />,
    );

    expect(screen.getByText(/already shown/i)).toHaveTextContent(formatDateTime("2026-09-08T11:30:00Z"));
    expect(screen.queryByRole("button", { name: /show generated passwords/i })).not.toBeInTheDocument();
    // Nothing is left to store, so the page must not ask for it.
    expect(screen.queryByText(/store them before leaving/i)).not.toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(credentials).not.toHaveBeenCalled();
  });

  it("lists what could not be imported apart from what was", () => {
    render(
      <ResultStep
        job={job({
          status: "failed",
          result_json: {
            apply: true,
            account_id: "66666666-0000-4000-8000-000000000001",
            summary: { create: 1, skip: 1, error: 1 },
            actions: [
              { kind: "domain", name: "example.com", status: "create" },
              { kind: "database_user", name: "bob_wp", status: "skip", detail: "already exists" },
              { kind: "domain", name: "shop.example.com", status: "error", detail: "already belongs to another account" },
            ],
          },
        })}
        api={{ credentials }}
      />,
    );

    const failed = screen.getByRole("list", { name: "Could not be imported" });
    expect(within(failed).getByText("Domain shop.example.com (already belongs to another account)")).toBeInTheDocument();
    const created = screen.getByRole("list", { name: "Created" });
    expect(within(created).getByText("Domain example.com")).toBeInTheDocument();
    expect(within(created).queryByText(/shop\.example\.com/)).not.toBeInTheDocument();
    expect(within(screen.getByRole("list", { name: "Skipped" })).getByText("Database user bob_wp (already exists)")).toBeInTheDocument();
    // What failed is read first.
    expect(screen.getAllByRole("list")[0]).toBe(failed);

    expect(screen.getByText("Created: 1")).toBeInTheDocument();
    expect(screen.getByText("Skipped: 1")).toBeInTheDocument();
    expect(screen.getByText("Failed: 1")).toBeInTheDocument();
    expect(screen.queryByText(/error/)).not.toBeInTheDocument();
  });

  it("copies every generated password in one go", async () => {
    const user = userEvent.setup();
    const writeText = vi.spyOn(navigator.clipboard, "writeText");
    const copied = vi.spyOn(toast, "success");
    credentials.mockResolvedValue(twoPasswords);
    render(<ResultStep job={job()} api={{ credentials }} />);

    await user.click(screen.getByRole("button", { name: /show generated passwords/i }));
    expect(await screen.findByText("Database user")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Copy all" }));

    expect(writeText).toHaveBeenCalledExactlyOnceWith(
      "Account\tbob\tfirst-password\nDatabase user\tbob_wp\tsecond-password",
    );
    await waitFor(() => expect(copied).toHaveBeenCalledWith("Passwords copied to the clipboard"));
  });

  it("says so when the passwords could not be copied", async () => {
    const user = userEvent.setup();
    vi.spyOn(navigator.clipboard, "writeText").mockRejectedValue(new Error("denied"));
    const failed = vi.spyOn(toast, "error");
    credentials.mockResolvedValue(twoPasswords);
    render(<ResultStep job={job()} api={{ credentials }} />);

    await user.click(screen.getByRole("button", { name: /show generated passwords/i }));
    await user.click(await screen.findByRole("button", { name: "Copy all" }));

    await waitFor(() => expect(failed).toHaveBeenCalledWith("Could not copy to clipboard"));
  });

  it("asks before leaving while the only copy of the passwords is on screen", async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    credentials.mockResolvedValue(twoPasswords);
    render(<ResultStep job={job()} api={{ credentials }} onClose={onClose} />);

    await user.click(screen.getByRole("button", { name: /show generated passwords/i }));
    expect(await screen.findByText("first-password")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Back to migrations" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Have you saved the passwords?");
    expect(onClose).not.toHaveBeenCalled();

    await user.click(within(dialog).getByRole("button", { name: "Stay on this page" }));
    expect(onClose).not.toHaveBeenCalled();
    expect(screen.getByText("first-password")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Back to migrations" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "I saved them, leave" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  // The account link sits next to Back and leaves the page just the same.
  it("asks before opening the account while the passwords are on screen", async () => {
    const user = userEvent.setup();
    credentials.mockResolvedValue(twoPasswords);
    render(
      <>
        <ResultStep job={job()} api={{ credentials }} />
        <Address />
      </>,
    );

    await user.click(screen.getByRole("button", { name: /show generated passwords/i }));
    expect(await screen.findByText("first-password")).toBeInTheDocument();
    await user.click(screen.getByRole("link", { name: "Open the account" }));

    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Have you saved the passwords?");
    expect(screen.getByTestId("address")).toHaveTextContent(/^\/$/);
    expect(screen.getByText("first-password")).toBeInTheDocument();

    await user.click(within(dialog).getByRole("button", { name: "I saved them, leave" }));
    expect(screen.getByTestId("address")).toHaveTextContent("/accounts/66666666-0000-4000-8000-000000000001");
  });

  it("opens the account at once when no password is on screen", async () => {
    const user = userEvent.setup();
    render(
      <>
        <ResultStep job={job()} api={{ credentials }} />
        <Address />
      </>,
    );

    await user.click(screen.getByRole("link", { name: "Open the account" }));

    expect(screen.getByTestId("address")).toHaveTextContent("/accounts/66666666-0000-4000-8000-000000000001");
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
  });

  it("leaves at once when no password is on screen", async () => {
    const user = userEvent.setup();
    const onClose = vi.fn();
    render(<ResultStep job={job()} api={{ credentials }} onClose={onClose} />);

    await user.click(screen.getByRole("button", { name: "Back to migrations" }));

    expect(onClose).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
  });

  it("warns before a reload only while the passwords are on screen", async () => {
    const user = userEvent.setup();
    credentials.mockResolvedValue(twoPasswords);
    render(<ResultStep job={job()} api={{ credentials }} />);

    const before = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(before);
    expect(before.defaultPrevented).toBe(false);

    await user.click(screen.getByRole("button", { name: /show generated passwords/i }));
    expect(await screen.findByText("first-password")).toBeInTheDocument();

    const after = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(after);
    expect(after.defaultPrevented).toBe(true);
  });
});

it("shows the result, the passwords and the leave question in Romanian", async () => {
  await i18n.changeLanguage("ro");
  try {
    const user = userEvent.setup();
    credentials.mockResolvedValue(twoPasswords);
    render(<ResultStep job={job()} api={{ credentials }} onClose={() => {}} />);

    expect(screen.getByText("Rezultatul migrării")).toBeInTheDocument();
    expect(screen.getByText("Finalizată")).toBeInTheDocument();
    expect(screen.getByText("Omise: 1")).toBeInTheDocument();
    expect(screen.getByText("Eșuate: 0")).toBeInTheDocument();
    expect(screen.getByText("De verificat")).toBeInTheDocument();
    expect(screen.getByText("Parole generate")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Deschideți contul" })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Afișați parolele generate" }));
    expect(await screen.findByRole("columnheader", { name: "Parolă" })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: "Cont" })).toBeInTheDocument();
    expect(screen.getByRole("cell", { name: "Utilizator de baze de date" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Copiați toate" })).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Înapoi la migrări" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Ați salvat parolele?" });
    expect(within(dialog).getByText(/^Nu mai pot fi afișate după ce părăsiți această pagină\./)).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Rămâneți pe pagină" })).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Le-am salvat, părăsesc pagina" })).toBeInTheDocument();
    // The imported domain is data, not a key.
    expect(rawKeys(["example.com"])).toEqual([]);
  } finally {
    await i18n.changeLanguage("en");
  }
});
