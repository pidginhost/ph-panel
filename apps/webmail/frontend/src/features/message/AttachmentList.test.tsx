import { render, screen, within } from "@testing-library/react";
import { axe } from "vitest-axe";
import { describe, expect, it } from "vitest";

import type { EmailAttachment } from "@/lib/types";
import { AttachmentList } from "./AttachmentList";

// Shaped exactly like an Email/get "attachments" entry.
function attachment(overrides: Partial<EmailAttachment> = {}): EmailAttachment {
  return {
    part_id: "2",
    name: "report.pdf",
    type: "application/pdf",
    size: 20480,
    download_url: "/api/attachment/mbox-AbCdEf012_-9/42/7/2",
    ...overrides,
  };
}

describe("AttachmentList", () => {
  it("links each attachment to the download_url the backend issued", () => {
    render(
      <AttachmentList
        items={[
          attachment(),
          attachment({
            part_id: "3",
            name: "photo.png",
            type: "image/png",
            size: 4096,
            download_url: "/api/attachment/mbox-AbCdEf012_-9/42/7/3",
          }),
        ]}
      />,
    );

    const list = screen.getByRole("list", { name: "Attachments" });
    const links = within(list).getAllByRole("link");
    expect(links).toHaveLength(2);
    expect(links[0]).toHaveAttribute(
      "href",
      "/api/attachment/mbox-AbCdEf012_-9/42/7/2",
    );
    expect(links[0]).toHaveAttribute("download", "report.pdf");
    expect(links[0]).toHaveTextContent("report.pdf");
    expect(links[0]).toHaveTextContent("20 KB");
    expect(links[1]).toHaveAttribute(
      "href",
      "/api/attachment/mbox-AbCdEf012_-9/42/7/3",
    );
    expect(links[1]).toHaveAttribute("download", "photo.png");
  });

  it("renders the sender-supplied name as text, never as markup", () => {
    const hostile = '<img src=x onerror="alert(1)">.html';
    const { container } = render(
      <AttachmentList items={[attachment({ name: hostile })]} />,
    );

    expect(screen.getByRole("link")).toHaveTextContent(hostile);
    expect(container.querySelector("img")).toBeNull();
  });

  it("names an unnamed attachment instead of rendering an empty link", () => {
    render(<AttachmentList items={[attachment({ name: "" })]} />);

    const link = screen.getByRole("link", { name: /attachment/ });
    expect(link).toHaveAttribute(
      "href",
      "/api/attachment/mbox-AbCdEf012_-9/42/7/2",
    );
  });

  it("renders nothing when the message has no attachments", () => {
    const { container } = render(<AttachmentList items={[]} />);

    expect(container).toBeEmptyDOMElement();
  });

  it("has no accessibility violations", async () => {
    const { container } = render(<AttachmentList items={[attachment()]} />);

    expect(await axe(container)).toHaveNoViolations();
  });
});
