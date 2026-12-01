// The ui package has no test runner, so the admin suite covers where focus
// goes when a dialog that was opened from page state closes.

import { useRef, useState } from "react";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import {
  AlertDialog, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogTitle,
} from "@phpanel/ui/components/alert-dialog";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@phpanel/ui/components/dialog";

function ConfirmFromState() {
  const [target, setTarget] = useState<string | null>(null);
  return (
    <>
      <button type="button" onClick={() => setTarget("row-1")}>Delete row</button>
      <AlertDialog open={target !== null} onOpenChange={(open) => !open && setTarget(null)}>
        <AlertDialogContent>
          <AlertDialogTitle>Delete?</AlertDialogTitle>
          <AlertDialogDescription>Text</AlertDialogDescription>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </>
  );
}

function FormFromState({ removeOpener = false, focusOther = false }: { removeOpener?: boolean; focusOther?: boolean }) {
  const [open, setOpen] = useState(false);
  const other = useRef<HTMLButtonElement>(null);
  const toOther = (event: Event) => {
    event.preventDefault();
    other.current?.focus();
  };
  return (
    <>
      {!(removeOpener && open) && <button type="button" onClick={() => setOpen(true)}>Edit row</button>}
      <button type="button" ref={other}>Other</button>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent onCloseAutoFocus={focusOther ? toOther : undefined}>
          <DialogTitle>Edit</DialogTitle>
          <DialogDescription>Text</DialogDescription>
        </DialogContent>
      </Dialog>
    </>
  );
}

describe("dialogs opened from page state", () => {
  it("returns focus to the button that opened a confirmation", async () => {
    const user = userEvent.setup();
    render(<ConfirmFromState />);

    await user.click(screen.getByRole("button", { name: "Delete row" }));
    await user.click(await screen.findByRole("button", { name: "Cancel" }));

    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
    expect(screen.getByRole("button", { name: "Delete row" })).toHaveFocus();
  });

  it("returns focus to the button that opened a dialog", async () => {
    const user = userEvent.setup();
    render(<FormFromState />);

    await user.click(screen.getByRole("button", { name: "Edit row" }));
    await screen.findByRole("dialog");
    await user.keyboard("{Escape}");

    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(screen.getByRole("button", { name: "Edit row" })).toHaveFocus();
  });

  it("leaves focus where the caller's own close handler put it", async () => {
    const user = userEvent.setup();
    render(<FormFromState focusOther />);

    await user.click(screen.getByRole("button", { name: "Edit row" }));
    await screen.findByRole("dialog");
    await user.keyboard("{Escape}");

    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(screen.getByRole("button", { name: "Other" })).toHaveFocus();
  });

  it("does not fail when the opener is gone by the time the dialog closes", async () => {
    const user = userEvent.setup();
    render(<FormFromState removeOpener />);

    await user.click(screen.getByRole("button", { name: "Edit row" }));
    await screen.findByRole("dialog");
    await user.keyboard("{Escape}");

    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(screen.getByRole("button", { name: "Other" })).not.toHaveFocus();
  });
});
