import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";

const api = vi.hoisted(() => ({ list: vi.fn() }));

vi.mock("../../lib/api/admin", () => ({ emails: api }));

import { EmailsPage } from "./EmailsPage";

// Radix Select needs browser methods that jsdom does not implement.
beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

beforeEach(() => {
  api.list.mockReset().mockResolvedValue({
    data: [
      { id: "e1", local_part: "info", domain_name: "example.com", quota_mb: 100, used_mb: 0, status: "active" },
      { id: "e2", local_part: "info", domain_name: "other.test", quota_mb: 100, used_mb: 0, status: "active" },
    ],
  });
});

describe("EmailsPage search", () => {
  it.each(["example.com", "info@example.com"])("finds a mailbox by %s", async (query) => {
    const user = userEvent.setup();
    render(<EmailsPage />);
    await screen.findByText("info@other.test");

    await user.type(screen.getByPlaceholderText("Search addresses"), query);

    await waitFor(() => expect(screen.queryByText("info@other.test")).not.toBeInTheDocument());
    expect(screen.getByText("info@example.com")).toBeInTheDocument();
  });

  it("sorts addresses by domain when the part before @ is the same", async () => {
    const user = userEvent.setup();
    render(<EmailsPage />);
    await screen.findByText("info@other.test");

    await user.click(screen.getByRole("button", { name: /Address/ }));
    await user.click(screen.getByRole("button", { name: /Address/ }));

    await waitFor(() => expect(screen.getAllByText(/^info@/).map((cell) => cell.textContent)).toEqual(["info@other.test", "info@example.com"]));
  });
});

describe("EmailsPage filters", () => {
  it("labels the unfiltered status choice in plain words", async () => {
    api.list.mockResolvedValue({
      data: [
        { id: "e1", local_part: "info", domain_name: "example.com", quota_mb: 100, used_mb: 0, status: "active" },
        { id: "e2", local_part: "old", domain_name: "example.com", quota_mb: 100, used_mb: 0, status: "suspended" },
      ],
    });
    render(<EmailsPage />);

    await screen.findByText("old@example.com");
    expect(screen.getByRole("combobox")).toHaveTextContent("All statuses");
  });
});

describe("EmailsPage in Romanian", () => {
  it("translates the list", async () => {
    api.list.mockResolvedValue({
      data: [
        { id: "e1", local_part: "info", domain_name: "example.com", quota_mb: 2048, used_mb: 512, status: "active" },
        { id: "e2", local_part: "old", domain_name: "example.com", quota_mb: 100, used_mb: 0, status: "suspended" },
      ],
    });
    await i18n.changeLanguage("ro");
    try {
      render(<EmailsPage />);

      const row = (await screen.findByText("info@example.com")).closest("tr")!;
      expect(within(row).getByText("Activ")).toBeInTheDocument();
      expect(screen.getByRole("heading", { name: "Administrare email" })).toBeInTheDocument();
      expect(screen.getByRole("combobox")).toHaveTextContent("Toate stările");
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });

  it("translates the empty list", async () => {
    api.list.mockResolvedValue({ data: [] });
    await i18n.changeLanguage("ro");
    try {
      render(<EmailsPage />);

      expect(await screen.findByRole("heading", { name: "Nicio cutie poștală încă" })).toBeInTheDocument();
      expect(screen.getByText("Cutiile poștale apar aici când un cont creează una.")).toBeInTheDocument();
      expect(rawKeys()).toEqual([]);
    } finally {
      await i18n.changeLanguage("en");
    }
  });
});

describe("EmailsPage wording", () => {
  it("calls an empty list a list of mailboxes", async () => {
    api.list.mockResolvedValue({ data: [] });
    render(<EmailsPage />);

    expect(await screen.findByRole("heading", { name: "No mailboxes yet" })).toBeInTheDocument();
  });

  it("shows sizes in the largest fitting unit and the status in words", async () => {
    api.list.mockResolvedValue({
      data: [
        { id: "e1", local_part: "info", domain_name: "example.com", quota_mb: 2048, used_mb: 512, status: "active" },
        { id: "e2", local_part: "old", domain_name: "example.com", quota_mb: 100, used_mb: 0, status: "suspended" },
      ],
    });
    const user = userEvent.setup();
    render(<EmailsPage />);

    const row = (await screen.findByText("info@example.com")).closest("tr")!;
    expect(within(row).getByText("2 GB")).toBeInTheDocument();
    expect(within(row).getByText("512 MB")).toBeInTheDocument();
    expect(within(row).getByText("Active")).toHaveAttribute("data-variant", "default");
    expect(screen.getByText("Suspended")).toHaveAttribute("data-variant", "destructive");

    await user.click(screen.getByRole("combobox"));
    await user.click(await screen.findByRole("option", { name: "Suspended" }));
    await waitFor(() => expect(screen.queryByText("info@example.com")).not.toBeInTheDocument());
    expect(screen.getByText("old@example.com")).toBeInTheDocument();
  });
});
