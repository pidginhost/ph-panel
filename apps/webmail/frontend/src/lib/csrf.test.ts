import { afterEach, describe, expect, it } from "vitest";
import { readCsrfToken } from "./csrf";

function clearAllCookies(): void {
  const cookies = document.cookie.split(";");
  for (const c of cookies) {
    const eq = c.indexOf("=");
    const name = (eq > -1 ? c.slice(0, eq) : c).trim();
    if (name) {
      document.cookie = `${name}=; expires=Thu, 01 Jan 1970 00:00:00 GMT; path=/`;
    }
  }
}

afterEach(() => {
  clearAllCookies();
});

describe("readCsrfToken", () => {
  it("returns the cookie value when present", () => {
    document.cookie = "phpanel_webmail_csrf=tok-123; Path=/";
    expect(readCsrfToken()).toBe("tok-123");
  });

  it("returns empty string when the cookie is missing", () => {
    document.cookie = "other_cookie=foo; Path=/";
    expect(readCsrfToken()).toBe("");
  });

  it("decodes percent-encoded values", () => {
    document.cookie = "phpanel_webmail_csrf=a%2Bb%2Fc%3D; Path=/";
    expect(readCsrfToken()).toBe("a+b/c=");
  });

  it("picks the right cookie when several share a prefix", () => {
    document.cookie = "phpanel_webmail_csrf_x=wrong; Path=/";
    document.cookie = "phpanel_webmail_csrf=right; Path=/";
    expect(readCsrfToken()).toBe("right");
  });
});
