import type { MouseEvent, ReactNode } from "react";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeAll, beforeEach, expect, it, vi } from "vitest";
import type { Domain } from "@phpanel/core-shared/lib/types";

const api = vi.hoisted(() => ({ updateMailRouting: vi.fn(), updateMTASTSMode: vi.fn() }));

vi.mock("../../lib/api/account", () => ({ domains: api }));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));
vi.mock("../DeliverabilityPanel", () => ({ DeliverabilityPanel: () => null }));
vi.mock("./MailClientSettingsCard", () => ({ MailClientSettingsCard: () => null }));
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
    AlertDialogTitle: Box,
    AlertDialogDescription: Box,
    AlertDialogCancel: Closer,
    AlertDialogAction: Closer,
  };
});

import { DomainMailSettings } from "./DomainMailSettings";

const WARNING = "MTA-STS is turned off too and stays off if you switch back to Local.";

beforeAll(() => {
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};
  Element.prototype.scrollIntoView ??= () => {};
});

beforeEach(() => {
  vi.clearAllMocks();
});

async function askForRemote(domain: Domain) {
  const user = userEvent.setup();
  render(<DomainMailSettings domain={domain} onChanged={vi.fn()} />);
  await user.click(screen.getByRole("combobox", { name: "Mail routing" }));
  await user.click(await screen.findByRole("option", { name: "Remote" }));
  return { user, confirm: screen.getByTestId("confirm") };
}

it("keeps the MTA-STS warning in the routing confirmation while it closes", async () => {
  const domain = { id: "d1", name: "first.test", mail_routing: "local", mta_sts_mode: "enforce" } as Domain;
  // The server turns MTA-STS off together with the switch.
  api.updateMailRouting.mockResolvedValue({ data: { ...domain, mail_routing: "remote", mta_sts_mode: "none" } });
  const { user, confirm } = await askForRemote(domain);
  expect(confirm).toHaveAttribute("data-open", "true");
  expect(confirm).toHaveTextContent(WARNING);

  await user.click(within(confirm).getByRole("button", { name: "Switch to Remote" }));
  await waitFor(() => expect(confirm).toHaveAttribute("data-open", "false"));
  expect(screen.getByRole("combobox", { name: "MTA-STS" })).toHaveTextContent("Off");
  expect(confirm).toHaveTextContent(WARNING);
});

it("leaves the MTA-STS warning out when MTA-STS is already off", async () => {
  const { confirm } = await askForRemote({ id: "d1", name: "first.test", mail_routing: "local", mta_sts_mode: "none" } as Domain);
  expect(confirm).toHaveAttribute("data-open", "true");
  expect(confirm).not.toHaveTextContent(WARNING);
});
