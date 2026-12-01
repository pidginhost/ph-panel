import { expect, it } from "vitest";
import { loginReturnPath, sessionExpired } from "@phpanel/core-shared/guards/login-return";

it("returns to the page AuthGuard bounced the visitor from", () => {
  const from = { pathname: "/domains/abc", search: "?tab=dns" };
  expect(loginReturnPath({ state: { from }, search: "" })).toBe("/domains/abc?tab=dns");
});

it("returns to the page a session expiry left", () => {
  expect(loginReturnPath({ state: null, search: "?reason=expired&next=%2Fdomains%2Fabc%3Ftab%3Ddns" }))
    .toBe("/domains/abc?tab=dns");
});

it("goes to the dashboard when there is nowhere to return to", () => {
  expect(loginReturnPath({ state: null, search: "" })).toBe("/");
});

// A link to the login page must not be able to send the user to another site.
// Browsers drop tabs and newlines from a URL, so "/<tab>/host" is "//host" to them.
it.each(["//evil.example", "/\\evil.example", "/\t/evil.example", "/\n/evil.example", "https://evil.example", "evil.example"])(
  "ignores next=%s",
  (next) => {
    expect(loginReturnPath({ state: null, search: `?next=${encodeURIComponent(next)}` })).toBe("/");
  },
);

// Dot segments are removed by the parser, and what is left would start with "//".
it.each([
  "//evil.example/steal",
  "/.//evil.example/steal",
  "/..//evil.example/steal",
  "/.\\/evil.example/steal",
  "/a/..//evil.example/steal",
  "/%2e//evil.example/steal",
])("ignores next=%s, which leads to another site", (next) => {
  expect(loginReturnPath({ state: null, search: `?next=${encodeURIComponent(next)}` })).toBe("/");
  expect(loginReturnPath({ state: { from: { pathname: next, search: "" } }, search: "" })).toBe("/");
});

// Returning to the login page would only bounce the user once more.
it.each(["/login", "/login?next=%2Flogin", "/login/", "/Login", "/%6Cogin/"])("goes to the dashboard instead of back to %s", (next) => {
  expect(loginReturnPath({ state: null, search: `?next=${encodeURIComponent(next)}` })).toBe("/");
  expect(loginReturnPath({ state: { from: { pathname: "/login", search: "" } }, search: "" })).toBe("/");
});

it("keeps the hash of the page to return to", () => {
  expect(loginReturnPath({ state: null, search: `?next=${encodeURIComponent("/dns?zone=a.ro#records")}` }))
    .toBe("/dns?zone=a.ro#records");
  const from = { pathname: "/dns", search: "?zone=a.ro", hash: "#records" };
  expect(loginReturnPath({ state: { from }, search: "" })).toBe("/dns?zone=a.ro#records");
});

it("knows when the visitor is on the login page because the session expired", () => {
  expect(sessionExpired({ search: "?reason=expired&next=%2Fdomains" })).toBe(true);
  expect(sessionExpired({ search: "?next=%2Fdomains" })).toBe(false);
  expect(sessionExpired({ search: "" })).toBe(false);
});
