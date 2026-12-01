import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { PageLoader } from "@phpanel/core-shared/components/ui/page-loader";

describe("PageLoader", () => {
  it("announces loading as a status, with or without a visible label", () => {
    const { unmount } = render(<PageLoader />);
    expect(screen.getByRole("status")).toHaveTextContent("Loading...");
    unmount();

    render(<PageLoader label="Loading plans" />);
    expect(screen.getByRole("status")).toHaveTextContent("Loading plans");
  });
});
