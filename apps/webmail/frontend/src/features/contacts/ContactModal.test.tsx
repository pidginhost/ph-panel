import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

const mutationMocks = vi.hoisted(() => ({
  create: vi.fn(),
  update: vi.fn(),
  remove: vi.fn(),
}));

vi.mock("./useContacts", async () => {
  const actual =
    await vi.importActual<typeof import("./useContacts")>("./useContacts");
  return {
    ...actual,
    useContactMutations: () => ({
      create: { mutateAsync: mutationMocks.create, isPending: false },
      update: { mutateAsync: mutationMocks.update, isPending: false },
      remove: { mutateAsync: mutationMocks.remove, isPending: false },
    }),
  };
});

import { ContactModal } from "./ContactModal";

function renderContactModal(onClose = vi.fn()) {
  return render(<ContactModal onClose={onClose} onSaved={vi.fn()} />);
}

beforeEach(() => {
  mutationMocks.create.mockReset();
  mutationMocks.update.mockReset();
  mutationMocks.remove.mockReset();
  mutationMocks.create.mockResolvedValue(undefined);
  mutationMocks.update.mockResolvedValue(undefined);
  mutationMocks.remove.mockResolvedValue(undefined);
});

describe("ContactModal focus handling", () => {
  it("traps Tab inside the dialog and restores focus on unmount", () => {
    const opener = document.createElement("button");
    document.body.append(opener);
    opener.focus();

    const { unmount } = renderContactModal();
    const name = screen.getByLabelText("Name");
    const save = screen.getByRole("button", { name: "Save" });

    expect(name).toHaveFocus();
    save.focus();
    fireEvent.keyDown(document, { key: "Tab" });
    expect(name).toHaveFocus();
    fireEvent.keyDown(document, { key: "Tab", shiftKey: true });
    expect(save).toHaveFocus();

    unmount();
    expect(opener).toHaveFocus();
    opener.remove();
  });

  it("uses the latest close handler for Escape and removes the listener", () => {
    const closeA = vi.fn();
    const closeB = vi.fn();
    const { rerender, unmount } = renderContactModal(closeA);

    rerender(<ContactModal onClose={closeB} onSaved={vi.fn()} />);
    fireEvent.keyDown(document, { key: "Escape" });
    expect(closeA).not.toHaveBeenCalled();
    expect(closeB).toHaveBeenCalledTimes(1);

    unmount();
    fireEvent.keyDown(document, { key: "Escape" });
    expect(closeB).toHaveBeenCalledTimes(1);
  });

  it("closes on backdrop mouse down", () => {
    const onClose = vi.fn();
    renderContactModal(onClose);

    fireEvent.mouseDown(screen.getByRole("dialog", { name: "New contact" }));

    expect(onClose).toHaveBeenCalledTimes(1);
  });
});

describe("ContactModal fields", () => {
  it("keeps one empty email input after removing the last row", async () => {
    const user = userEvent.setup();
    renderContactModal();

    await user.type(screen.getByLabelText("Email 1"), "alice@example.org");
    await user.click(screen.getByRole("button", { name: "Remove email 1" }));

    expect(screen.getByLabelText("Email 1")).toHaveValue("");
  });

  it("rejects phone-only contacts with a clear validation message", async () => {
    const user = userEvent.setup();
    renderContactModal();

    await user.type(screen.getByLabelText("Phone 1"), "+15550123");
    await user.click(screen.getByRole("button", { name: "Save" }));

    expect(screen.getByRole("alert")).toHaveTextContent(
      "Add a name or at least one email.",
    );
    expect(mutationMocks.create).not.toHaveBeenCalled();
  });

  it("passes the contact etag when saving an edit", async () => {
    const user = userEvent.setup();
    render(
      <ContactModal
        contact={{
          id: "c1",
          etag: '"v1"',
          full_name: "Alice",
          emails: ["alice@example.org"],
        }}
        onClose={vi.fn()}
        onSaved={vi.fn()}
      />,
    );

    await user.clear(screen.getByLabelText("Name"));
    await user.type(screen.getByLabelText("Name"), "Alice B");
    await user.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() =>
      expect(mutationMocks.update).toHaveBeenCalledWith({
        id: "c1",
        etag: '"v1"',
        draft: expect.objectContaining({ full_name: "Alice B" }),
      }),
    );
  });
});
