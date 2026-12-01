import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

import { ThreadRow } from "./ThreadRow";
import type { ThreadRowData } from "./useInboxQuery";

function row(overrides: Partial<ThreadRowData> = {}): ThreadRowData {
  return {
    thread_id: "t-aa",
    email_id: "m:mbox-inbox:1:1",
    from: "Alice <alice@example.org>",
    subject: "Quarterly report",
    preview: "The numbers are ready.",
    received_at: "2026-05-29T09:30:00Z",
    flags: ["\\Seen"],
    ...overrides,
  };
}

describe("ThreadRow", () => {
  it("opens from the row button by click and keyboard", async () => {
    const user = userEvent.setup();
    const onOpen = vi.fn();

    render(
      <ThreadRow
        data={row()}
        selected={false}
        active={true}
        onToggle={vi.fn()}
        onOpen={onOpen}
      />,
    );

    const opener = screen.getByRole("button", {
      name: "Open thread from Alice <alice@example.org>: Quarterly report",
    });

    expect(opener).toHaveAttribute("aria-current", "true");

    await user.click(opener);
    opener.focus();
    await user.keyboard("{Enter}");

    expect(onOpen).toHaveBeenCalledTimes(2);
  });

  it("does not open the thread when toggling the bulk checkbox", async () => {
    const user = userEvent.setup();
    const onOpen = vi.fn();
    const onToggle = vi.fn();

    render(
      <ThreadRow
        data={row()}
        selected={false}
        active={false}
        onToggle={onToggle}
        onOpen={onOpen}
      />,
    );

    await user.click(
      screen.getByRole("checkbox", {
        name: "Select message from Alice <alice@example.org>",
      }),
    );

    expect(onToggle).toHaveBeenCalledOnce();
    expect(onOpen).not.toHaveBeenCalled();
  });

  it("renders an unknown sender without crashing", () => {
    render(
      <ThreadRow
        data={row({ from: undefined as unknown as string })}
        selected={false}
        active={false}
        onToggle={vi.fn()}
        onOpen={vi.fn()}
      />,
    );

    expect(
      screen.getByRole("button", {
        name: "Open thread from (unknown sender): Quarterly report",
      }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("checkbox", {
        name: "Select message from (unknown sender)",
      }),
    ).toBeInTheDocument();
    expect(screen.getByText("?")).toBeInTheDocument();
  });

  it("keeps the same sender on a deterministic avatar tint", () => {
    const { rerender } = render(
      <ThreadRow
        data={row({ from: "Casey <casey@example.org>" })}
        selected={false}
        active={false}
        onToggle={vi.fn()}
        onOpen={vi.fn()}
      />,
    );
    const firstClass = screen.getByText("CA").className;

    rerender(
      <ThreadRow
        data={row({
          email_id: "m:mbox-inbox:1:2",
          from: "Casey <casey@example.org>",
        })}
        selected={false}
        active={false}
        onToggle={vi.fn()}
        onOpen={vi.fn()}
      />,
    );

    expect(screen.getByText("CA").className).toBe(firstClass);
  });
});
