/**
 * SourceStep tests.
 *
 * The step exists to stop a migration before it costs anything. Every
 * assertion here is about a job that must not be created: a source that was
 * never reached, one whose Backup feature is off, or one whose token would
 * still be sitting in the DOM after it was used.
 */

import { describe, expect, it, vi, beforeAll, beforeEach } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import i18n from "@phpanel/core-shared/i18n";
import { SourceStep } from "@phpanel/core-shared/components/cpanel/SourceStep";
import type { CpanelProbeResult } from "@phpanel/core-shared/lib/api/cpanel-migrations";

const probe = vi.fn();
const onProbed = vi.fn();

function okProbe(over: Partial<CpanelProbeResult> = {}): CpanelProbeResult {
  return {
    main_domain: "example.com",
    backup_feature: "on",
    quota_mb_used: 100,
    quota_mb_limit: 1000,
    quota_unlimited: false,
    ready: true,
    ...over,
  };
}

beforeEach(() => {
  probe.mockReset();
  onProbed.mockReset();
});

// Radix Select needs these in jsdom.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

function renderStep() {
  return render(<SourceStep api={{ probe }} onProbed={onProbed} />);
}

async function fillAndTest(user: ReturnType<typeof userEvent.setup>) {
  await user.type(screen.getByLabelText(/hostname/i), "cpanel.example.test");
  await user.type(screen.getByLabelText(/username/i), "bob");
  await user.type(screen.getByLabelText(/api token/i), "s3cret-token");
  await user.click(screen.getByRole("button", { name: /test connection/i }));
}

describe("SourceStep", () => {
  it.each([true, false])("clears the used token when the probe succeeds: %s", async (success) => {
    const user = userEvent.setup();
    if (success) probe.mockResolvedValue(okProbe());
    else probe.mockRejectedValue(new Error("source_unreachable"));
    renderStep();
    await fillAndTest(user);
    if (success) await user.click(await screen.findByRole("button", { name: /change source/i }));
    else await screen.findByText(/source_unreachable/i);
    expect(screen.getByLabelText(/api token/i)).toHaveValue("");
  });

  it("blocks the next step until the source probe succeeds", async () => {
    const user = userEvent.setup();
    probe.mockResolvedValue(okProbe());
    renderStep();

    expect(screen.getByRole("button", { name: /continue/i })).toBeDisabled();

    await fillAndTest(user);

    await waitFor(() => {
      expect(screen.getByRole("button", { name: /continue/i })).toBeEnabled();
    });
  });

  it("keeps the next step blocked when the source cannot be reached", async () => {
    const user = userEvent.setup();
    probe.mockRejectedValue(new Error("source_unreachable"));
    renderStep();

    await fillAndTest(user);

    await waitFor(() => {
      expect(screen.getByText(/source_unreachable/i)).toBeInTheDocument();
    });
    expect(screen.getByRole("button", { name: /continue/i })).toBeDisabled();
    expect(onProbed).not.toHaveBeenCalled();
  });

  it("warns when the source account has the backup feature disabled", async () => {
    // Without that feature there is no archive to migrate, so the job would
    // fail on its first phase. The panel says so here instead.
    const user = userEvent.setup();
    probe.mockResolvedValue(
      okProbe({
        backup_feature: "off",
        ready: false,
        reason: "backup_feature_off",
      }),
    );
    renderStep();

    await fillAndTest(user);

    await waitFor(() => {
      expect(screen.getByText(/does not have the Backup feature enabled/i)).toBeInTheDocument();
    });
    expect(screen.getByRole("button", { name: /continue/i })).toBeDisabled();
  });

  it("does not warn when the source quota is unlimited", async () => {
    // A cPanel account with no quota reports megabyte_limit and
    // megabytes_remain both as "0.00". Reading that as no free space would
    // block every unlimited account. Observed live, 2026-09-05.
    const user = userEvent.setup();
    probe.mockResolvedValue(
      okProbe({ quota_unlimited: true, quota_mb_limit: 0, quota_mb_used: 0, ready: true }),
    );
    renderStep();

    await fillAndTest(user);

    await waitFor(() => {
      expect(screen.getByRole("button", { name: /continue/i })).toBeEnabled();
    });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByText(/unlimited/i)).toBeInTheDocument();
  });

  it("never renders the api token after the probe", async () => {
    const user = userEvent.setup();
    probe.mockResolvedValue(okProbe());
    const { container } = renderStep();

    await fillAndTest(user);

    await waitFor(() => {
      expect(screen.getByRole("button", { name: /continue/i })).toBeEnabled();
    });
    expect(screen.queryByLabelText(/api token/i)).not.toBeInTheDocument();
    expect(container.innerHTML).not.toContain("s3cret-token");
  });

  it("hands the probed source upward only once the operator continues", async () => {
    const user = userEvent.setup();
    probe.mockResolvedValue(okProbe());
    renderStep();

    await fillAndTest(user);
    await waitFor(() => expect(screen.getByRole("button", { name: /continue/i })).toBeEnabled());
    await user.click(screen.getByRole("button", { name: /continue/i }));

    expect(onProbed).toHaveBeenCalledTimes(1);
    const [result, source] = onProbed.mock.calls[0];
    expect(result.main_domain).toBe("example.com");
    expect(source).toMatchObject({
      source_host: "cpanel.example.test",
      source_username: "bob",
      source_token: "s3cret-token",
      source_port: 2083,
      insecure_skip_tls: false,
    });
  });

  it("sends the tls opt-out only when the operator asks for it", async () => {
    const user = userEvent.setup();
    probe.mockResolvedValue(okProbe());
    renderStep();

    await user.type(screen.getByLabelText(/hostname/i), "cpanel.example.test");
    await user.type(screen.getByLabelText(/username/i), "bob");
    await user.type(screen.getByLabelText(/api token/i), "s3cret-token");
    await user.click(screen.getByLabelText(/skip tls/i));
    await user.click(screen.getByRole("button", { name: /test connection/i }));

    await waitFor(() => expect(probe).toHaveBeenCalled());
    expect(probe.mock.calls[0][0]).toMatchObject({ insecure_skip_tls: true });
  });

  it("offers only the ports the panel accepts and sends the chosen one", async () => {
    const user = userEvent.setup();
    probe.mockResolvedValue(okProbe());
    renderStep();

    const port = screen.getByRole("combobox", { name: "Port" });
    expect(port).toHaveTextContent("2083");
    await user.click(port);
    const options = await screen.findAllByRole("option");
    expect(options.map((option) => option.textContent)).toEqual(["2083", "2087", "443"]);
    await user.click(screen.getByRole("option", { name: "2087" }));
    await fillAndTest(user);

    await waitFor(() => expect(probe).toHaveBeenCalled());
    expect(probe.mock.calls[0][0]).toMatchObject({ source_port: 2087 });
  });

  it("says the token was cleared after a failed test", async () => {
    const user = userEvent.setup();
    probe.mockRejectedValue(new Error("source_unreachable"));
    renderStep();

    await fillAndTest(user);

    expect(await screen.findByText(/token was cleared/i)).toBeInTheDocument();
    expect(screen.getByLabelText(/api token/i)).toHaveValue("");
  });

  it("explains a disabled backup feature without the server's code", async () => {
    const user = userEvent.setup();
    probe.mockResolvedValue(okProbe({ backup_feature: "off", ready: false, reason: "backup_feature_off" }));
    renderStep();

    await fillAndTest(user);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(
      "The source account does not have the Backup feature enabled. Ask the cPanel host to enable it, then test the connection again.",
    );
    expect(alert).not.toHaveTextContent("backup_feature_off");
  });

  it("says how much quota is free and how much the backup needs", async () => {
    const user = userEvent.setup();
    probe.mockResolvedValue(
      okProbe({ ready: false, reason: "source_quota_too_small", quota_free_mb: 120.4, backup_needed_mb: 899.6 }),
    );
    renderStep();

    await fillAndTest(user);

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(
      "The source account has 120 MB of quota left but its backup needs about 900 MB.",
    );
    expect(alert).not.toHaveTextContent("source_quota_too_small");
    expect(screen.getByRole("button", { name: /continue/i })).toBeDisabled();
  });

  it("never shows a reason code it has no sentence for", async () => {
    const user = userEvent.setup();
    probe.mockResolvedValue(okProbe({ ready: false, reason: "some_future_reason" }));
    renderStep();

    await fillAndTest(user);

    expect(await screen.findByRole("alert")).toHaveTextContent("This source cannot produce a backup.");
  });

  it("gives the quota reason in Romanian", async () => {
    const user = userEvent.setup();
    probe.mockResolvedValue(
      okProbe({ ready: false, reason: "source_quota_too_small", quota_free_mb: 120, backup_needed_mb: 900 }),
    );
    renderStep();
    await fillAndTest(user);
    await i18n.changeLanguage("ro");
    try {
      expect(await screen.findByRole("alert")).toHaveTextContent(
        "Contul sursă mai are 120 MB din cotă, dar backup-ul are nevoie de aproximativ 900 MB.",
      );
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});
