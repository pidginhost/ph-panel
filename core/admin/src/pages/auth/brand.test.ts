import { expect, it } from "vitest";
import html from "../../../index.html?raw";


it("links the portal icon", () => {
  const page = new DOMParser().parseFromString(html, "text/html");
  expect(page.querySelector("link[rel=icon]")?.getAttribute("href")).toBe("/panel.svg");
});
