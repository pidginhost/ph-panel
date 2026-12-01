import type { MouseEvent, ReactNode } from "react";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vitest";
import { toast } from "sonner";
import type { EmailForwarder } from "@phpanel/core-shared/lib/types";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";

const api = vi.hoisted(() => ({ delete: vi.fn() }));

vi.mock("../../lib/api/account", () => ({ emailForwarders: api }));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
// The real confirmation animates out after it closes, which jsdom does not
// run. This stand-in stays mounted, so the test sees what a closing one shows.
vi.mock("@phpanel/ui/components/alert-dialog", async () => {
  const { createContext, useContext } = await import("react");
  const Close = createContext<() => void>(() => {});
  function Box({ children }: { children?: ReactNode }) {
    return <div>{children}</div>;
  }
  function AlertDialog({ open, onOpenChange, children }: { open: boolean; onOpenChange: (open: boolean) => void; children?: ReactNode }) {
    return (
      <Close.Provider value={() => onOpenChange(false)}>
        <div data-testid="confirm" data-open={String(open)}>{children}</div>
      </Close.Provider>
    );
  }
  function AlertDialogTitle({ children }: { children?: ReactNode }) {
    return <h2>{children}</h2>;
  }
  // Like the real cancel and action: a click closes unless the handler prevents it.
  function Closer({ children, disabled, onClick }: { children?: ReactNode; disabled?: boolean; onClick?: (event: MouseEvent<HTMLButtonElement>) => void }) {
    const close = useContext(Close);
    return (
      <button type="button" disabled={disabled} onClick={(event) => { onClick?.(event); if (!event.defaultPrevented) close(); }}>
        {children}
      </button>
    );
  }
  return {
    AlertDialog,
    AlertDialogContent: Box,
    AlertDialogHeader: Box,
    AlertDialogFooter: Box,
    AlertDialogDescription: Box,
    AlertDialogTitle,
    AlertDialogCancel: Closer,
    AlertDialogAction: Closer,
  };
});
// The real dialog animates out after it closes, which jsdom does not run.
// This stand-in stays mounted and reports what it was handed.
vi.mock("./ForwarderDialog", () => ({
  ForwarderDialog: ({ open, forwarder, onOpenChange }: { open: boolean; forwarder?: EmailForwarder | null; onOpenChange: (open: boolean) => void }) => (
    <div>
      <output data-testid="edit-dialog" data-open={String(open)}>{forwarder ? forwarder.source : "new forwarder"}</output>
      <button type="button" onClick={() => onOpenChange(false)}>Close dialog</button>
    </div>
  ),
}));

import { ForwarderTable } from "./ForwarderTable";

const forwarders: EmailForwarder[] = [
  { id: "f1", domain_id: "d1", source: "info@first.test", destination: "me@example.test" },
  { id: "f2", domain_id: "d1", source: "sales@first.test", destination: "me@example.test" },
];

const onChanged = vi.fn();

function renderTable() {
  return render(
    <TooltipProvider>
      <ForwarderTable forwarders={forwarders} emptyMessage="None" onChanged={onChanged} />
    </TooltipProvider>,
  );
}

beforeEach(() => {
  vi.clearAllMocks();
});

it("keeps the delete confirmation open until the request ends, then keeps naming the forwarder while it closes", async () => {
  const user = userEvent.setup();
  let finish!: () => void;
  api.delete.mockReturnValue(new Promise<void>((resolve) => { finish = resolve; }));
  renderTable();
  await user.click(screen.getByRole("button", { name: "Delete info@first.test" }));
  const confirm = screen.getByTestId("confirm");
  expect(confirm).toHaveAttribute("data-open", "true");
  expect(within(confirm).getByRole("heading")).toHaveTextContent('Delete "info@first.test"?');

  await user.click(within(confirm).getByRole("button", { name: "Delete" }));
  expect(api.delete).toHaveBeenCalledWith("f1");
  expect(confirm).toHaveAttribute("data-open", "true");
  expect(within(confirm).getByRole("button", { name: "Deleting..." })).toBeDisabled();
  expect(within(confirm).getByRole("button", { name: "Cancel" })).toBeDisabled();
  expect(onChanged).not.toHaveBeenCalled();

  await act(async () => { finish(); });
  expect(confirm).toHaveAttribute("data-open", "false");
  expect(within(confirm).getByRole("heading")).toHaveTextContent('Delete "info@first.test"?');
  expect(toast.success).toHaveBeenCalledWith("Deleted");
  expect(onChanged).toHaveBeenCalledTimes(1);
});

it("leaves the delete confirmation open after a failure so it can be tried again", async () => {
  const user = userEvent.setup();
  api.delete.mockRejectedValueOnce(new Error("Could not reach the mail server")).mockResolvedValueOnce({});
  renderTable();
  await user.click(screen.getByRole("button", { name: "Delete sales@first.test" }));
  const confirm = screen.getByTestId("confirm");
  await user.click(within(confirm).getByRole("button", { name: "Delete" }));
  expect(toast.error).toHaveBeenCalledWith("Could not reach the mail server");
  expect(confirm).toHaveAttribute("data-open", "true");
  expect(onChanged).not.toHaveBeenCalled();

  await user.click(within(confirm).getByRole("button", { name: "Delete" }));
  expect(api.delete).toHaveBeenCalledTimes(2);
  expect(confirm).toHaveAttribute("data-open", "false");
  expect(onChanged).toHaveBeenCalledTimes(1);
});

it("keeps the edited forwarder in the dialog while it closes", async () => {
  const user = userEvent.setup();
  renderTable();
  await user.click(screen.getByRole("button", { name: "Edit info@first.test" }));
  expect(screen.getByTestId("edit-dialog")).toHaveAttribute("data-open", "true");
  expect(screen.getByTestId("edit-dialog")).toHaveTextContent("info@first.test");

  await user.click(screen.getByRole("button", { name: "Close dialog" }));
  expect(screen.getByTestId("edit-dialog")).toHaveAttribute("data-open", "false");
  expect(screen.getByTestId("edit-dialog")).toHaveTextContent("info@first.test");

  await user.click(screen.getByRole("button", { name: "Edit sales@first.test" }));
  expect(screen.getByTestId("edit-dialog")).toHaveAttribute("data-open", "true");
  expect(screen.getByTestId("edit-dialog")).toHaveTextContent("sales@first.test");
});

it("names the forwarder in each row action", () => {
  renderTable();
  for (const source of ["info@first.test", "sales@first.test"]) {
    expect(screen.getByRole("button", { name: `Edit ${source}` })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: `Delete ${source}` })).toBeInTheDocument();
  }
});
