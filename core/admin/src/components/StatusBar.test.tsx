import { render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { StatusBar } from "@phpanel/core-shared/components/layout/StatusBar";

describe("StatusBar", () => {
  afterEach(() => vi.unstubAllGlobals());

  it.each([
    ["v1.0.0", "v1.0.0"],
    ["0.0.0+gitabc1234", "v0.0.0+gitabc1234"],
  ])("shows build version %s as %s", async (stamp, shown) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue({ json: () => Promise.resolve({ version: stamp }) }));
    render(<StatusBar />);
    expect(await screen.findByText(shown)).toBeInTheDocument();
  });
});
