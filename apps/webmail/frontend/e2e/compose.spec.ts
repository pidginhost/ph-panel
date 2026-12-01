import { test, expect } from "@playwright/test";

test("user can send a message to themselves", async ({ page }) => {
  await page.goto("/login");
  await page.getByLabel("Email").fill(process.env.WM_TEST_EMAIL!);
  await page.getByLabel("Password").fill(process.env.WM_TEST_PASSWORD!);
  await page.getByRole("button", { name: /sign in/i }).click();

  await page.getByRole("link", { name: /compose/i }).click();
  await page.getByPlaceholder("user@example.com").first().fill(process.env.WM_TEST_EMAIL!);
  await page.keyboard.press("Enter");
  await page.getByPlaceholder("Subject").fill("Playwright test");
  await page.locator(".ProseMirror").click();
  await page.keyboard.type("Body sent from Playwright.");
  await page.getByRole("button", { name: /^send$/i }).click();
  await expect(page).toHaveURL(/\/inbox/);
});
