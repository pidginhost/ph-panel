import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";

import { LogoIcon, MailIcon } from "./icons";

describe("icon set", () => {
  it("keeps the brand mark distinct from the mail glyph", () => {
    const logo = render(<LogoIcon />);
    const mail = render(<MailIcon />);

    expect(logo.container.innerHTML).not.toBe(mail.container.innerHTML);
    expect(logo.container.querySelector("rect")?.getAttribute("fill")).toBe(
      "currentColor",
    );
    expect(logo.container.querySelector("path")?.getAttribute("stroke")).toBe(
      "var(--logo-mark, hsl(var(--primary)))",
    );
  });
});
