import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { ContactWire } from "./useContacts";

const contactsMock = vi.hoisted(() => vi.fn());
const removeMock = vi.hoisted(() => vi.fn());
vi.mock("./useContacts", async () => {
  const actual =
    await vi.importActual<typeof import("./useContacts")>("./useContacts");
  return {
    ...actual,
    useContacts: contactsMock,
    useContactMutations: () => ({
      create: { mutateAsync: vi.fn(), isPending: false },
      update: { mutateAsync: vi.fn(), isPending: false },
      remove: { mutateAsync: removeMock, isPending: false },
    }),
  };
});

import Contacts from "./Contacts";

function seed(list: ContactWire[]) {
  contactsMock.mockReturnValue({ data: list, isLoading: false, isError: false });
}

beforeEach(() => {
  contactsMock.mockReset();
  removeMock.mockReset();
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("Contacts", () => {
  it("renders contacts and filters by query", async () => {
    seed([
      { id: "a", full_name: "Alice Adams", emails: ["alice@x.io"] },
      { id: "b", full_name: "Bob Brown", emails: ["bob@y.io"] },
    ]);
    const user = userEvent.setup();
    render(<Contacts />);

    expect(screen.getByText("Alice Adams")).toBeInTheDocument();
    expect(screen.getByText("Bob Brown")).toBeInTheDocument();

    await user.type(
      screen.getByRole("searchbox", { name: "Search contacts" }),
      "bob",
    );
    expect(screen.queryByText("Alice Adams")).not.toBeInTheDocument();
    expect(screen.getByText("Bob Brown")).toBeInTheDocument();
  });

  it("opens the new-contact modal", async () => {
    seed([]);
    const user = userEvent.setup();
    render(<Contacts />);
    expect(screen.getByText("No contacts yet")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "New contact" }));
    expect(
      screen.getByRole("dialog", { name: "New contact" }),
    ).toBeInTheDocument();
  });

  it("shows the contact card in the detail pane on selection", async () => {
    seed([
      {
        id: "a",
        full_name: "Alice Adams",
        organization: "Acme",
        emails: ["alice@x.io", "a@home.io"],
        phones: ["+123456"],
      },
    ]);
    const user = userEvent.setup();
    render(<Contacts />);

    expect(
      screen.getByRole("region", { name: "Contact details" }),
    ).toHaveTextContent("Select a contact");

    await user.click(screen.getByRole("button", { name: /Alice Adams/ }));

    const detail = screen.getByRole("region", { name: "Contact details" });
    expect(detail).toHaveTextContent("Acme");
    expect(screen.getByRole("link", { name: "alice@x.io" })).toHaveAttribute(
      "href",
      "mailto:alice@x.io",
    );
    expect(screen.getByRole("link", { name: "a@home.io" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "+123456" })).toHaveAttribute(
      "href",
      "tel:+123456",
    );
  });

  it("edits and deletes from the detail pane", async () => {
    vi.stubGlobal("confirm", vi.fn(() => true));
    removeMock.mockResolvedValue(undefined);
    seed([{ id: "a", full_name: "Alice Adams", emails: ["alice@x.io"] }]);
    const user = userEvent.setup();
    render(<Contacts />);

    await user.click(screen.getByRole("button", { name: /Alice Adams/ }));

    await user.click(screen.getByRole("button", { name: "Edit" }));
    expect(
      screen.getByRole("dialog", { name: /Alice Adams|Edit contact/ }),
    ).toBeInTheDocument();
    await user.keyboard("{Escape}");

    await user.click(screen.getByRole("button", { name: "Delete" }));
    expect(removeMock).toHaveBeenCalledWith("a");
    await waitFor(() =>
      expect(
        screen.getByRole("region", { name: "Contact details" }),
      ).toHaveTextContent("Select a contact"),
    );
  });

  it("requires confirmation before deleting from the detail pane", async () => {
    const confirm = vi.fn(() => false);
    vi.stubGlobal("confirm", confirm);
    seed([{ id: "a", full_name: "Alice Adams", emails: ["alice@x.io"] }]);
    const user = userEvent.setup();
    render(<Contacts />);

    await user.click(screen.getByRole("button", { name: /Alice Adams/ }));
    await user.click(screen.getByRole("button", { name: "Delete" }));

    expect(confirm).toHaveBeenCalledWith("Delete Alice Adams?");
    expect(removeMock).not.toHaveBeenCalled();
  });

  it("keeps the detail card open when detail deletion fails", async () => {
    vi.stubGlobal("confirm", vi.fn(() => true));
    removeMock.mockRejectedValue(new Error("CardDAV refused delete"));
    seed([{ id: "a", full_name: "Alice Adams", emails: ["alice@x.io"] }]);
    const user = userEvent.setup();
    render(<Contacts />);

    await user.click(screen.getByRole("button", { name: /Alice Adams/ }));
    await user.click(screen.getByRole("button", { name: "Delete" }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "CardDAV refused delete",
    );
    expect(
      screen.getByRole("region", { name: "Contact details" }),
    ).toHaveTextContent("Alice Adams");
  });

  it("shows an error state when the query fails", () => {
    contactsMock.mockReturnValue({
      data: undefined,
      isLoading: false,
      isError: true,
    });
    render(<Contacts />);
    expect(screen.getByText("Couldn’t load contacts.")).toBeInTheDocument();
  });
});
