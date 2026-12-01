import { test, expect } from "@playwright/test";

test("user can sign in and see the inbox", async ({ page }) => {
  await page.goto("/login");
  await page.getByLabel("Email").fill(process.env.WM_TEST_EMAIL!);
  await page.getByLabel("Password").fill(process.env.WM_TEST_PASSWORD!);
  await page.getByRole("button", { name: /sign in/i }).click();
  await expect(page).toHaveURL(/\/inbox/);
  await expect(page.getByRole("navigation", { name: /folders/i })).toBeVisible();
});
