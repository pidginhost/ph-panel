// The ui package has no test runner and no i18n, so the admin suite covers
// the close label of its dialog and sheet and the translation AppShell supplies.

import { render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { MemoryRouter, Route, Routes } from "react-router";
import { TooltipProvider } from "@phpanel/ui/components/tooltip";
import {
  CloseLabelContext, Dialog, DialogContent, DialogDescription, DialogFooter, DialogTitle,
} from "@phpanel/ui/components/dialog";
import { Sheet, SheetContent, SheetDescription, SheetTitle } from "@phpanel/ui/components/sheet";
import type { User } from "@phpanel/core-shared/lib/types";

vi.mock("@phpanel/core-shared/lib/api/preferences", () => ({ preferences: { get: vi.fn(), set: vi.fn() } }));
vi.mock("@phpanel/core-shared/lib/api/whitelabel", () => ({
  whitelabel: { getEffective: vi.fn().mockResolvedValue({}), getBranding: vi.fn() },
}));

import i18n from "@phpanel/core-shared/i18n";
import { AppShell } from "@phpanel/core-shared/components/layout/AppShell";
import { useAuthStore } from "@phpanel/core-shared/stores/auth.store";

function OpenDialog({ closeLabel }: { closeLabel?: string }) {
  return (
    <Dialog open>
      <DialogContent closeLabel={closeLabel}>
        <DialogTitle>Title</DialogTitle>
        <DialogDescription>Text</DialogDescription>
      </DialogContent>
    </Dialog>
  );
}

function OpenSheet({ closeLabel }: { closeLabel?: string }) {
  return (
    <Sheet open>
      <SheetContent closeLabel={closeLabel}>
        <SheetTitle>Title</SheetTitle>
        <SheetDescription>Text</SheetDescription>
      </SheetContent>
    </Sheet>
  );
}

// Several modal layers are open at once and each hides the others from the accessibility tree.
function button(name: string) {
  return { name, hidden: true };
}

describe("dialog and sheet close label", () => {
  it("is Close without a label", () => {
    render(<><OpenDialog /><OpenSheet /></>);
    expect(screen.getAllByRole("button", button("Close"))).toHaveLength(2);
  });

  it("takes the label from the prop", () => {
    render(<><OpenDialog closeLabel="Shut dialog" /><OpenSheet closeLabel="Shut sheet" /></>);
    expect(screen.getByRole("button", button("Shut dialog"))).toBeInTheDocument();
    expect(screen.getByRole("button", button("Shut sheet"))).toBeInTheDocument();
    expect(screen.queryByRole("button", button("Close"))).not.toBeInTheDocument();
  });

  it("takes the label from the context, and the prop wins over it", () => {
    render(
      <CloseLabelContext value="From context">
        <OpenDialog />
        <OpenSheet closeLabel="From prop" />
        <Dialog open>
          <DialogContent showCloseButton={false}>
            <DialogTitle>Footer</DialogTitle>
            <DialogDescription>Text</DialogDescription>
            <DialogFooter showCloseButton />
          </DialogContent>
        </Dialog>
      </CloseLabelContext>,
    );
    // One icon button in the first dialog, one visible footer button in the third.
    expect(screen.getAllByRole("button", button("From context"))).toHaveLength(2);
    expect(screen.getByRole("button", button("From prop"))).toBeInTheDocument();
    expect(screen.queryByRole("button", button("Close"))).not.toBeInTheDocument();
  });
});

describe("AppShell", () => {
  beforeEach(() => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue({ json: () => Promise.resolve({ version: "v1.0.0" }) }));
    vi.stubGlobal("matchMedia", (query: string) => ({
      matches: true, media: query, addEventListener: () => {}, removeEventListener: () => {},
    }));
    useAuthStore.setState({
      user: { id: "u-1", username: "dana", display_name: "Dana", role: "owner" } as User,
      isAuthenticated: true,
      isImpersonating: false,
    });
  });

  afterEach(async () => {
    vi.unstubAllGlobals();
    await i18n.changeLanguage("en");
  });

  it("gives every dialog and sheet on a page the translated close label", async () => {
    await i18n.changeLanguage("ro");
    render(
      <TooltipProvider>
        <MemoryRouter>
          <Routes>
            <Route element={<AppShell />}>
              <Route path="*" element={<><OpenDialog /><OpenSheet /></>} />
            </Route>
          </Routes>
        </MemoryRouter>
      </TooltipProvider>,
    );
    expect(await screen.findAllByRole("button", button("Închideți"))).toHaveLength(2);
    expect(screen.queryByRole("button", button("Close"))).not.toBeInTheDocument();
  });
});
