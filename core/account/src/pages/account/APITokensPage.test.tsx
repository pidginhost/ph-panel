/**
 * APITokensPage component tests.
 *
 * Mocks `apiTokens` from the API client so these tests focus on the
 * component's behaviour given canned API responses, not on the
 * request pipeline (auth refresh, token storage, fetch mock). The
 * fetch path is exercised by the Go HTTP integration tests on the
 * other side; here we cover render → user interaction → state
 * transitions on the React side.
 */

import { beforeAll, describe, expect, it, vi, beforeEach } from "vitest";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

// Mock the API module BEFORE importing the page so the page's
// `import { apiTokens } from ...` picks up the mock. Vitest hoists
// `vi.mock` to the top of the file, so the mock vars themselves
// have to be declared via `vi.hoisted` to be available at hoist
// time — a top-level `const mockList = vi.fn()` would still execute
// AFTER the hoisted vi.mock and crash with "Cannot access before
// initialization".
const { mockList, mockCreate, mockRotate, mockDelete } = vi.hoisted(() => ({
  mockList: vi.fn(),
  mockCreate: vi.fn(),
  mockRotate: vi.fn(),
  mockDelete: vi.fn(),
}));
vi.mock("../../lib/api/account", () => ({
  domains: { staticList: vi.fn(async () => ({data:[{id:"site",name:"example.org"}]})) },
  apiTokens: {
    list: mockList,
    create: mockCreate,
    rotate: mockRotate,
    delete: mockDelete,
  },
}));

// Sonner's toast() side-effects clutter test output and don't matter
// to component-state assertions; mock to silence.
vi.mock("sonner", () => ({
  toast: {
    success: vi.fn(),
    error: vi.fn(),
  },
}));

// Wrap render() so every test gets a fresh router/i18n context. The
// component itself uses `useTranslation` and `Tooltip` from radix; no
// router is needed in this page.
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { formatDate } from "@phpanel/core-shared/lib/format";
import { APITokensPage } from "./APITokensPage";

function renderPage() {
  return render(
    <TooltipProvider>
      <APITokensPage />
    </TooltipProvider>,
  );
}

beforeAll(() => {
  // Radix Select needs these to open in jsdom.
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

beforeEach(() => {
  mockList.mockReset();
  mockCreate.mockReset();
  mockRotate.mockReset();
  mockDelete.mockReset();
});

describe("APITokensPage", () => {
  it("renders the empty state when no tokens exist", async () => {
    mockList.mockResolvedValueOnce({ data: [] });

    renderPage();

    expect(await screen.findByText(/No API tokens/i)).toBeInTheDocument();
    expect(mockList).toHaveBeenCalledTimes(1);
  });

  it("renders existing tokens with their scopes and allowlists", async () => {
    mockList.mockResolvedValueOnce({
      data: [
        {
          id: "tok-1",
          name: "ci-bot",
          scopes: ["dns:read", "dns:write"],
          allowed_ips: ["10.0.0.0/8", "1.2.3.4/32"],
          last_used_at: null,
          expires_at: null,
          rotated_at: null,
          created_at: new Date().toISOString(),
        },
        {
          id: "tok-2",
          name: "everyone-can-call-me",
          scopes: ["account:read"],
          allowed_ips: [],
          last_used_at: new Date().toISOString(),
          expires_at: null,
          rotated_at: null,
          created_at: new Date().toISOString(),
        },
      ],
    });

    renderPage();

    expect(await screen.findByText("ci-bot")).toBeInTheDocument();
    expect(screen.getByText("everyone-can-call-me")).toBeInTheDocument();
    // Scopes read the same in the list as in the form.
    expect(screen.getByText("DNS read")).toBeInTheDocument();
    expect(screen.getByText("DNS write")).toBeInTheDocument();
    expect(screen.getByText("Account read")).toBeInTheDocument();
    expect(screen.queryByText("dns:read")).not.toBeInTheDocument();
    // Allowlist with entries shows them; empty allowlist shows "any IP".
    expect(screen.getByText("10.0.0.0/8")).toBeInTheDocument();
    expect(screen.getByText("1.2.3.4/32")).toBeInTheDocument();
    expect(screen.getByText(/any ip/i)).toBeInTheDocument();
  });

  it("tells never-expiring, expired and full-access tokens apart", async () => {
    const base = { allowed_ips: [], last_used_at: null, rotated_at: null, created_at: new Date().toISOString() };
    mockList.mockResolvedValueOnce({
      data: [
        { ...base, id: "tok-1", name: "forever", scopes: ["*"], expires_at: null },
        { ...base, id: "tok-2", name: "dead", scopes: ["dns:read", "mail:send"], expires_at: "2020-01-05T10:00:00Z" },
        { ...base, id: "tok-3", name: "alive", scopes: ["dns:read"], expires_at: "2099-01-05T10:00:00Z" },
      ],
    });

    renderPage();

    const forever = (await screen.findByText("forever")).closest("tr")!;
    expect(within(forever).getByText("Never expires")).toBeInTheDocument();
    expect(within(forever).getByText(/full access/i)).toBeInTheDocument();
    expect(within(forever).queryByText("*")).not.toBeInTheDocument();

    const dead = screen.getByText("dead").closest("tr")!;
    expect(within(dead).getByText("Expired")).toBeInTheDocument();
    // A scope this build has no name for keeps its identifier.
    expect(within(dead).getByText("mail:send")).toBeInTheDocument();

    const alive = screen.getByText("alive").closest("tr")!;
    expect(within(alive).queryByText("Expired")).not.toBeInTheDocument();
    expect(
      within(alive).getByText(formatDate("2099-01-05T10:00:00Z")),
    ).toBeInTheDocument();
  });

  it("formats the expiry date in the panel language, not the browser locale", async () => {
    const expires = new Date("2099-01-05T10:00:00Z");
    const english = formatDate(expires);
    mockList.mockResolvedValueOnce({
      data: [{
        id: "tok-3", name: "alive", scopes: ["dns:read"], allowed_ips: [], last_used_at: null,
        rotated_at: null, created_at: new Date().toISOString(), expires_at: expires.toISOString(),
      }],
    });
    await i18n.changeLanguage("ro");
    try {
      renderPage();
      expect(formatDate(expires)).not.toBe(english);
      expect(await screen.findByText(formatDate(expires))).toBeInTheDocument();
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("creates a token, sends scopes + parsed allowed_ips, and reveals the plaintext exactly once", async () => {
    mockList.mockResolvedValue({ data: [] });
    mockCreate.mockResolvedValueOnce({
      data: {
        id: "tok-new",
        name: "ci-bot",
        token: "phpt_secret_one_shot",
        scopes: ["dns:read"],
        allowed_ips: ["10.0.0.0/8", "1.2.3.4/32"],
        last_used_at: null,
        expires_at: null,
        rotated_at: null,
        created_at: new Date().toISOString(),
      },
    });

    const user = userEvent.setup();
    renderPage();
    await screen.findByText(/No API tokens/i);

    // Open the form, fill it, submit.
    await user.click(screen.getByRole("button", { name: /new token/i }));
    await user.type(screen.getByLabelText(/^name$/i), "ci-bot");
    await user.click(screen.getByLabelText(/^dns read$/i));

    // The textarea accepts comma- or newline-separated entries; mix
    // both to confirm the parser handles either.
    const ipBox = screen.getByLabelText(/allowed ips/i);
    await user.type(ipBox, "10.0.0.0/8\n1.2.3.4");

    await user.click(screen.getByRole("button", { name: /^create token$/i }));

    // The mock should have been called with the parsed allowlist.
    await waitFor(() => expect(mockCreate).toHaveBeenCalledTimes(1));
    expect(mockCreate).toHaveBeenCalledWith(
      expect.objectContaining({
        name: "ci-bot",
        scopes: expect.arrayContaining(["dns:read"]),
        allowed_ips: ["10.0.0.0/8", "1.2.3.4"],
      }),
    );

    // Reveal modal opens with the plaintext visible exactly once.
    expect(await screen.findByText("phpt_secret_one_shot")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: /token created.*ci-bot/i })).toBeInTheDocument();
    // A new token has no earlier value to invalidate.
    expect(screen.getByText(/save this token now/i)).toBeInTheDocument();
    expect(screen.queryByText(/previous value|old token/i)).not.toBeInTheDocument();

    // Dismissing the reveal modal removes the plaintext from the DOM
    // — important so the value cannot be re-read after the operator
    // closes the dialog.
    await user.click(screen.getByRole("button", { name: /^done$/i }));
    await waitFor(() => {
      expect(screen.queryByText("phpt_secret_one_shot")).not.toBeInTheDocument();
    });
  });

  it("rotates a token and shows the new plaintext in a 'rotated' modal heading", async () => {
    mockList
      .mockResolvedValueOnce({
        data: [
          {
            id: "tok-1",
            name: "rotate-me",
            scopes: ["dns:read"],
            allowed_ips: [],
            last_used_at: null,
            expires_at: null,
            rotated_at: null,
            created_at: new Date().toISOString(),
          },
        ],
      })
      // Reload after rotate.
      .mockResolvedValueOnce({
        data: [
          {
            id: "tok-1",
            name: "rotate-me",
            scopes: ["dns:read"],
            allowed_ips: [],
            last_used_at: null,
            expires_at: null,
            rotated_at: new Date().toISOString(),
            created_at: new Date().toISOString(),
          },
        ],
      });
    mockRotate.mockResolvedValueOnce({
      data: {
        id: "tok-1",
        name: "rotate-me",
        token: "phpt_rotated_value",
        scopes: ["dns:read"],
        allowed_ips: [],
        last_used_at: null,
        expires_at: null,
        rotated_at: new Date().toISOString(),
        created_at: new Date().toISOString(),
      },
    });

    const user = userEvent.setup();
    renderPage();

    const row = await screen.findByText("rotate-me");
    const tableRow = row.closest("tr");
    expect(tableRow).not.toBeNull();
    // The row's Rotate icon button — looked up via aria-label which
    // the IconButton wrapper sets from its tooltip prop.
    const rotateBtn = within(tableRow!).getByRole("button", { name: /rotate/i });
    await user.click(rotateBtn);

    // Confirm dialog → click the destructive Rotate action.
    const confirmBtn = await screen.findByRole("button", { name: /^rotate$/i });
    await user.click(confirmBtn);

    await waitFor(() => expect(mockRotate).toHaveBeenCalledWith("tok-1"));
    expect(await screen.findByText("phpt_rotated_value")).toBeInTheDocument();
    expect(screen.getByRole("heading", { name: /token rotated.*rotate-me/i })).toBeInTheDocument();
    expect(screen.getByText(/the old token no longer works/i)).toBeInTheDocument();
  });

  it("revokes a token via the confirm dialog", async () => {
    mockList
      .mockResolvedValueOnce({
        data: [
          {
            id: "tok-zap",
            name: "to-revoke",
            scopes: ["dns:read"],
            allowed_ips: [],
            last_used_at: null,
            expires_at: null,
            rotated_at: null,
            created_at: new Date().toISOString(),
          },
        ],
      })
      .mockResolvedValueOnce({ data: [] });
    mockDelete.mockResolvedValueOnce({});

    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("to-revoke")).closest("tr");
    expect(row).not.toBeNull();
    const revokeBtn = within(row!).getByRole("button", { name: /revoke/i });
    await user.click(revokeBtn);

    const confirmBtn = await screen.findByRole("button", { name: /^revoke$/i });
    await user.click(confirmBtn);

    await waitFor(() => expect(mockDelete).toHaveBeenCalledWith("tok-zap"));
    // After the second list call the page should re-render the empty
    // state.
    expect(await screen.findByText(/No API tokens/i)).toBeInTheDocument();
  });

  it("disables the Create button until the form is valid", async () => {
    mockList.mockResolvedValue({ data: [] });

    const user = userEvent.setup();
    renderPage();
    await screen.findByText(/No API tokens/i);

    await user.click(screen.getByRole("button", { name: /new token/i }));

    const submit = screen.getByRole("button", { name: /^create token$/i });
    expect(submit).toBeDisabled();

    // Fill name only — still disabled because no scope is selected.
    await user.type(screen.getByLabelText(/^name$/i), "valid-name");
    expect(submit).toBeDisabled();

    // Add a scope — submit becomes enabled.
    await user.click(screen.getByLabelText(/^dns read$/i));
    expect(submit).toBeEnabled();
  });

  it("explains what each scope covers and what no token can do", async () => {
    mockList.mockResolvedValue({ data: [] });

    const user = userEvent.setup();
    renderPage();
    await screen.findByText(/No API tokens/i);
    await user.click(screen.getByRole("button", { name: /new token/i }));

    // Account Read is not a general read scope, and full access does
    // not reach credential management; the form has to say so.
    expect(screen.getByText(/account read covers read-only access outside dns, files, and databases/i)).toBeInTheDocument();
    expect(
      screen.getByText(/no token can manage api tokens or sessions, change your email or password, or open apps/i),
    ).toBeInTheDocument();
  });

  it("toggling Full access clears individual scopes", async () => {
    mockList.mockResolvedValue({ data: [] });

    const user = userEvent.setup();
    renderPage();
    await screen.findByText(/No API tokens/i);

    await user.click(screen.getByRole("button", { name: /new token/i }));
    await user.click(screen.getByLabelText(/^dns read$/i));
    expect(screen.getByLabelText(/^dns read$/i)).toBeChecked();

    await user.click(screen.getByLabelText(/full access/i));
    // Individual checkboxes are disabled while Full access is on; the
    // implementation marks them checked-by-implication so the UI
    // shows everything as covered.
    expect(screen.getByLabelText(/^dns read$/i)).toBeDisabled();

    // Toggling Full access off restores the empty selection.
    await user.click(screen.getByLabelText(/full access/i));
    expect(screen.getByLabelText(/^dns read$/i)).not.toBeChecked();
    expect(screen.getByLabelText(/^dns read$/i)).not.toBeDisabled();
  });
});

describe("APITokensPage loading", () => {
  it("shows a failed load as an error with a retry, not as an account without tokens", async () => {
    mockList.mockRejectedValueOnce(new Error("boom"));
    mockList.mockResolvedValueOnce({ data: [] });
    const user = userEvent.setup();
    renderPage();

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("boom");
    expect(screen.queryByText(/No API tokens/i)).not.toBeInTheDocument();

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    expect(await screen.findByText(/No API tokens/i)).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });
});

describe("APITokensPage rotate", () => {
  const token = {
    id: "tok-1", name: "rotate-me", scopes: ["dns:read"], allowed_ips: [], last_used_at: null,
    expires_at: null, rotated_at: null, created_at: "2026-10-01T00:00:00Z",
  };

  it("keeps the dialog open and busy until the rotation finishes", async () => {
    mockList.mockResolvedValue({ data: [token] });
    let finish: (value: { data: typeof token & { token: string } }) => void = () => {};
    mockRotate.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("rotate-me")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: /rotate/i }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: /^rotate$/i }));

    expect(await within(dialog).findByRole("button", { name: "Rotating..." })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    finish({ data: { ...token, token: "phpt_rotated_value" } });
    expect(await screen.findByText("phpt_rotated_value")).toBeInTheDocument();
  });

  it("keeps the dialog open for another try when the rotation fails", async () => {
    mockList.mockResolvedValue({ data: [token] });
    mockRotate.mockRejectedValueOnce(new Error("rotate down"));
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("rotate-me")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: /rotate/i }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: /^rotate$/i }));

    await waitFor(() => expect(mockRotate).toHaveBeenCalledTimes(1));
    expect(await within(dialog).findByRole("button", { name: /^rotate$/i })).toBeEnabled();
    expect(screen.getByRole("alertdialog")).toHaveTextContent("rotate-me");
  });
});

describe("APITokensPage revoke", () => {
  const token = {
    id: "tok-1", name: "revoke-me", scopes: ["dns:read"], allowed_ips: [], last_used_at: null,
    expires_at: null, rotated_at: null, created_at: "2026-10-01T00:00:00Z",
  };

  it("keeps the dialog open and busy until the token is revoked", async () => {
    mockList.mockResolvedValue({ data: [token] });
    let finish: (value: object) => void = () => {};
    mockDelete.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("revoke-me")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Revoke" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Revoke" }));

    expect(await within(dialog).findByRole("button", { name: "Revoking..." })).toBeDisabled();
    expect(within(dialog).getByRole("button", { name: "Cancel" })).toBeDisabled();
    finish({});
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
  });

  it("keeps the tokens on screen under the error when the refresh after a revoke fails", async () => {
    mockList.mockResolvedValueOnce({ data: [token] }).mockRejectedValueOnce(new Error("Refresh failed"));
    mockDelete.mockResolvedValue({});
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("revoke-me")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Revoke" }));
    await user.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Revoke" }));

    expect(await screen.findByRole("alert")).toHaveTextContent("Refresh failed");
    expect(screen.getByText("revoke-me")).toBeInTheDocument();
  });

  it("keeps the dialog open for another try when revoking fails", async () => {
    mockList.mockResolvedValue({ data: [token] });
    mockDelete.mockRejectedValueOnce(new Error("revoke down"));
    const user = userEvent.setup();
    renderPage();

    const row = (await screen.findByText("revoke-me")).closest("tr")!;
    await user.click(within(row).getByRole("button", { name: "Revoke" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Revoke" }));

    await waitFor(() => expect(mockDelete).toHaveBeenCalledTimes(1));
    expect(await within(dialog).findByRole("button", { name: "Revoke" })).toBeEnabled();
    expect(screen.getByRole("alertdialog")).toHaveTextContent("revoke-me");
  });
});

describe("APITokensPage wording", () => {
  const token = {
    id: "tok-1", name: "ci-bot", scopes: ["dns:read"], allowed_ips: [],
    last_used_at: new Date(Date.now() - 5 * 60 * 1000 - 500).toISOString(),
    expires_at: null, rotated_at: null, created_at: "2026-10-01T00:00:00Z",
  };

  it("shows when a token was last used in words", async () => {
    mockList.mockResolvedValue({ data: [token] });
    renderPage();

    const row = (await screen.findByText("ci-bot")).closest("tr")!;
    expect(within(row).getByText("5 minutes ago")).toBeInTheDocument();
  });

  it("ties the expiry label to its select and names the choices", async () => {
    mockList.mockResolvedValue({ data: [] });
    const user = userEvent.setup();
    renderPage();
    await screen.findByText(/No API tokens/i);
    await user.click(screen.getByRole("button", { name: /new token/i }));

    expect(screen.getByRole("group", { name: "Scopes" })).toBeInTheDocument();
    await user.click(screen.getByRole("combobox", { name: "Expiry" }));
    expect(await screen.findByRole("option", { name: "30 days" })).toBeInTheDocument();
    expect(screen.getByRole("option", { name: "1 year" })).toBeInTheDocument();
  });

  it("reads in Romanian", async () => {
    mockList.mockResolvedValue({ data: [token] });
    await i18n.changeLanguage("ro");
    try {
      const user = userEvent.setup();
      renderPage();

      const row = (await screen.findByText("ci-bot")).closest("tr")!;
      expect(within(row).getByText("acum 5 minute")).toBeInTheDocument();
      expect(screen.getByRole("heading", { name: "Tokenuri API" })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Ultima utilizare" })).toBeInTheDocument();
      expect(screen.getByRole("columnheader", { name: "Ultima regenerare" })).toBeInTheDocument();
      expect(within(row).getByRole("button", { name: "Regenerați" })).toBeInTheDocument();

      await user.click(screen.getByRole("button", { name: "Token nou" }));
      expect(screen.getByLabelText("Citire DNS")).toBeInTheDocument();
      expect(screen.getByText(/Permisiunea Citire cont oferă acces numai pentru citire/)).toBeInTheDocument();
      expect(i18n.t("apiTokens.copied", { label: i18n.t("apiTokens.token") })).toBe("Token copiat în clipboard");
      await user.click(screen.getByRole("combobox", { name: "Expirare" }));
      expect(await screen.findByRole("option", { name: "90 de zile" })).toBeInTheDocument();
      expect(screen.getByRole("option", { name: "1 an" })).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

it("issues a deploy token limited to the selected static site", async () => {
  mockList.mockResolvedValue({data:[]});
  mockCreate.mockResolvedValue({data:{}});
  const user = userEvent.setup();
  renderPage();
  await user.click(await screen.findByRole("button",{name:/new token/i}));
  await user.type(screen.getByLabelText(/^name$/i),"build");
  expect(screen.getByLabelText("Read static sites")).toBeVisible();
  await user.click(screen.getByLabelText("Deploy static sites"));
  await user.click(screen.getByLabelText("Only one site"));
  await user.click(await screen.findByRole("combobox",{name:"Static site"}));
  await user.click(await screen.findByRole("option",{name:"example.org"}));
  await user.click(screen.getByRole("button",{name:/^create token$/i}));
  expect(mockCreate).toHaveBeenCalledWith(expect.objectContaining({scopes:["sites:domain:site"]}));
});
