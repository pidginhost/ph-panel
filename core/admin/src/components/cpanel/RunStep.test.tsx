/**
 * RunStep tests.
 *
 * An import runs for hours, so this step is the only thing telling an operator
 * whether it is still moving. Polling that stopped early would look identical
 * to a job that stalled; polling that never stopped would keep hammering the
 * panel long after the job finished.
 */

import { describe, expect, it, vi, beforeEach } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";

import { RunStep } from "@phpanel/core-shared/components/cpanel/RunStep";
import type { CpanelMigration } from "@phpanel/core-shared/lib/api/cpanel-migrations";

const get = vi.fn();
const onTerminal = vi.fn();

function job(over: Partial<CpanelMigration> = {}): CpanelMigration {
  return {
    id: "44444444-0000-4000-8000-000000000001",
    created_by: "c",
    reseller_id: "r",
    source_kind: "remote",
    insecure_skip_tls: false,
    auto_apply: false,
    status: "running",
    phase: "staging",
    created_at: "2026-09-08T10:00:00Z",
    updated_at: "2026-09-08T10:00:00Z",
    ...over,
  };
}

beforeEach(() => {
  get.mockReset();
  onTerminal.mockReset();
});

describe("RunStep", () => {
  it("keeps polling while the job is running", async () => {
    get.mockResolvedValue(job({ phase: "parsing" }));
    render(<RunStep api={{ get }} job={job()} pollMs={5} onTerminal={onTerminal} />);

    await waitFor(() => expect(get.mock.calls.length).toBeGreaterThan(2));
    expect(onTerminal).not.toHaveBeenCalled();
  });

  it("stops polling once the job reaches a terminal status", async () => {
    get.mockResolvedValue(job({ status: "success", phase: "completed" }));
    render(<RunStep api={{ get }} job={job()} pollMs={5} onTerminal={onTerminal} />);

    await waitFor(() => expect(onTerminal).toHaveBeenCalled());
    const settled = get.mock.calls.length;
    await new Promise((resolve) => setTimeout(resolve, 60));
    expect(get.mock.calls.length).toBe(settled);
  });

  it("names the phase the job is in", async () => {
    get.mockResolvedValue(job({ phase: "transferring" }));
    render(<RunStep api={{ get }} job={job()} pollMs={5} onTerminal={onTerminal} />);

    await waitFor(() => {
      expect(screen.getByText(/moving files, databases and mail/i)).toBeInTheDocument();
    });
  });

  it("shows a phase this build does not know as the panel sent it", async () => {
    const unknown = job({ phase: "verifying_dns" as CpanelMigration["phase"] });
    get.mockResolvedValue(unknown);
    render(<RunStep api={{ get }} job={unknown} pollMs={5} onTerminal={onTerminal} />);

    expect((await screen.findAllByText("verifying dns")).length).toBeGreaterThan(0);
    expect(document.body.textContent).not.toContain("cpanelMigrations.phase");
  });

  it("shows why a failed job stopped", async () => {
    get.mockResolvedValue(
      job({ status: "failed", phase: "staging", error: "the node could not fetch the archive" }),
    );
    render(<RunStep api={{ get }} job={job()} pollMs={5} onTerminal={onTerminal} />);

    await waitFor(() => {
      expect(screen.getByText(/the node could not fetch the archive/i)).toBeInTheDocument();
    });
  });

  it("waits for the operator rather than polling a job that is awaiting review", async () => {
    // awaiting_review is left by the operator confirming, not by a tick, so
    // polling it would be asking a question only the operator can answer.
    get.mockResolvedValue(job({ phase: "awaiting_review" }));
    render(
      <RunStep
        api={{ get }}
        job={job({ phase: "awaiting_review" })}
        pollMs={5}
        onTerminal={onTerminal}
      />,
    );

    await waitFor(() => {
      expect(screen.getByText(/waiting for you to review/i)).toBeInTheDocument();
    });
    const settled = get.mock.calls.length;
    await new Promise((resolve) => setTimeout(resolve, 60));
    expect(get.mock.calls.length).toBe(settled);
  });

  it("names the progress bar and announces the phase", async () => {
    get.mockResolvedValue(job({ phase: "transferring" }));
    render(<RunStep api={{ get }} job={job()} pollMs={5} onTerminal={onTerminal} />);

    expect(screen.getByRole("progressbar", { name: "Migration progress" })).toBeInTheDocument();
    await waitFor(() => {
      expect(screen.getByRole("status")).toHaveTextContent(/moving files, databases and mail/i);
    });
  });

  // An upload job sits in staging until the operator sends the archive, so
  // "fetching" would describe work nobody is doing.
  it.each([
    { node_id: "55555555-0000-4000-8000-000000000001", label: "Waiting for you to upload the archive" },
    { node_id: undefined, label: "Choosing a server for the account" },
  ])("says what an upload job in staging waits for: $label", async ({ node_id, label }) => {
    const waiting = job({ source_kind: "upload", phase: "staging", node_id });
    get.mockResolvedValue(waiting);
    render(<RunStep api={{ get }} job={waiting} pollMs={5} onTerminal={onTerminal} />);

    expect(screen.getByRole("status")).toHaveTextContent(label);
    expect(screen.queryByText(/fetching the backup/i)).not.toBeInTheDocument();
  });

  it("survives a poll that fails without ending the watch", async () => {
    // A panel restart or a blip must not strand the page on an error screen
    // when the job behind it is still running.
    get.mockRejectedValueOnce(new Error("network")).mockResolvedValue(job({ phase: "applying" }));
    render(<RunStep api={{ get }} job={job()} pollMs={5} onTerminal={onTerminal} />);

    await waitFor(() => {
      expect(screen.getByText(/creating the account/i)).toBeInTheDocument();
    });
  });
});
