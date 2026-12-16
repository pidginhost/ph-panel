import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";

vi.mock("./PgpBody", () => ({
  PgpBody: ({ text, senderEmail }: { text: string; senderEmail: string }) => (
    <pre data-testid="pgp-body" data-sender={senderEmail}>
      {text}
    </pre>
  ),
}));

// InviteCard owns its own data fetching (Calendar/invite); the MessageView
// unit tests stub it out and exercise the card separately in InviteCard.test.
vi.mock("./InviteCard", () => ({
  InviteCard: () => null,
}));

vi.mock("./OpenpgpTrustBadge", () => ({
  OpenpgpTrustBadge: ({ senderEmail }: { senderEmail: string }) => (
    <span data-testid="pgp-sender">{senderEmail.trim()}</span>
  ),
}));

vi.mock("./SmimeBadge", () => ({
  SmimeBadge: ({
    mailbox,
    uidvalidity,
    uid,
  }: {
    mailbox: string;
    uidvalidity: number;
    uid: number;
  }) => (
    <span data-testid="smime-badge">
      {mailbox}:{uidvalidity}:{uid}
    </span>
  ),
}));

import { MessageView, type MessageData } from "./MessageView";

function message(overrides: Partial<MessageData> = {}): MessageData {
  return {
    id: "m:mbox-inbox:42:10",
    from: "alice@example.org",
    to: ["bob@example.org"],
    subject: "Hello",
    date: "2026-05-28T12:00:00Z",
    body_text: "Body",
    ...overrides,
  };
}

describe("MessageView", () => {
  it("passes the backend mailbox_id and UID tuple to the S/MIME badge", () => {
    render(
      <MessageView
        message={message({
          mailbox_id: "mbox-inbox",
          uidvalidity: 42,
          uid: 10,
        })}
        allowRemoteImages={false}
      />,
    );

    expect(screen.getByTestId("smime-badge")).toHaveTextContent(
      "mbox-inbox:42:10",
    );
  });

  it("does not mount the S/MIME badge until the UID tuple is present", () => {
    render(
      <MessageView
        message={message({ mailbox_id: "mbox-inbox" })}
        allowRemoteImages={false}
      />,
    );

    expect(screen.queryByTestId("smime-badge")).not.toBeInTheDocument();
  });

  it("formats mixed address shapes before rendering badges", () => {
    render(
      <MessageView
        message={message({
          from: [{ name: "Alice", address: "alice@example.org" }],
          to: [
            { name: "Bob", email: "bob@example.org" },
            null,
            "carol@example.org",
          ],
        })}
        allowRemoteImages={false}
      />,
    );

    expect(screen.getByTestId("pgp-body")).toHaveAttribute(
      "data-sender",
      "Alice <alice@example.org>",
    );
    expect(screen.getAllByText("Alice <alice@example.org>")).toHaveLength(2);
    expect(
      screen.getByText("Bob <bob@example.org>, carol@example.org"),
    ).toBeInTheDocument();
    expect(screen.getByTestId("pgp-sender")).toHaveTextContent(
      "Alice <alice@example.org>",
    );
  });

  it.each([
    { from: { name: "alice@example.org" } },
    { from: { name: "Alice", email: " alice@example.org" } },
    { from: " alice@example.org" },
    { from: [{ name: "Alice" }, { email: "alice@example.org" }] },
    { from: [{ email: "alice@example.org" }, null] },
  ])("requires a single mailbox for PGP with $from", ({ from }) => {
    render(
      <MessageView message={message({ from })} allowRemoteImages={false} />,
    );
    expect(screen.getByTestId("pgp-body")).toHaveAttribute("data-sender", "");
    expect(screen.getByTestId("pgp-sender")).toBeEmptyDOMElement();
  });

  it("does not crash on missing sender or recipients", () => {
    render(
      <MessageView
        message={message({
          from: null,
          to: undefined,
          subject: undefined,
        })}
        allowRemoteImages={false}
      />,
    );

    expect(screen.getByText("(no subject)")).toBeInTheDocument();
    expect(screen.getByTestId("pgp-sender")).toHaveTextContent("");
  });
});
