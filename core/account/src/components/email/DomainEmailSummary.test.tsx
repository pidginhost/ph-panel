import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router";
import { afterEach, expect, it } from "vitest";
import type { Domain } from "@phpanel/core-shared/lib/types";
import i18n from "@phpanel/core-shared/i18n";
import { rawKeys } from "@phpanel/core-shared/test/raw-keys";
import { DomainEmailSummary } from "./DomainEmailSummary";

const domain = { id: "d1", name: "first.test", mail_routing: "local" } as Domain;

function renderSummary(mailboxCount: number, forwarderCount: number, routing: Domain["mail_routing"] = "local") {
  return render(
    <MemoryRouter>
      <DomainEmailSummary domain={{ ...domain, mail_routing: routing }} mailboxCount={mailboxCount} forwarderCount={forwarderCount} />
    </MemoryRouter>,
  );
}

afterEach(async () => { await i18n.changeLanguage("en"); });

it("counts mailboxes and forwarders in the singular and the plural", () => {
  const { unmount } = renderSummary(1, 1);
  expect(screen.getByText("1 mailbox, 1 forwarder")).toBeInTheDocument();
  expect(screen.getByText("Mail routing: Local")).toBeInTheDocument();
  unmount();
  renderSummary(3, 0, "remote");
  expect(screen.getByText("3 mailboxes, 0 forwarders")).toBeInTheDocument();
  expect(screen.getByText("Mail routing: Remote")).toBeInTheDocument();
});

it.each([
  [1, 1, "1 cutie poștală, 1 redirecționare"],
  [3, 2, "3 cutii poștale, 2 redirecționări"],
  [25, 20, "25 de cutii poștale, 20 de redirecționări"],
])("counts %i mailboxes and %i forwarders in Romanian", async (mailboxes, forwarders, text) => {
  await i18n.changeLanguage("ro");
  renderSummary(mailboxes, forwarders);
  expect(screen.getByText(text)).toBeInTheDocument();
  expect(screen.getByText("Rutare email: Locală")).toBeInTheDocument();
  expect(screen.getByRole("link", { name: "Administrați emailul" })).toHaveAttribute("href", "/email?domain=d1");
  expect(screen.getByRole("link", { name: "Setări de email și livrabilitate" })).toBeInTheDocument();
  expect(rawKeys()).toEqual([]);
});
