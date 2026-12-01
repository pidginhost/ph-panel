import { expect, test } from "@playwright/test";

test("user can search, save the search, and reopen it", async ({ page }) => {
  await page.goto("/login");
  await page.getByLabel("Email").fill(process.env.WM_TEST_EMAIL!);
  await page.getByLabel("Password").fill(process.env.WM_TEST_PASSWORD!);
  await page.getByRole("button", { name: /sign in/i }).click();
  await expect(page).toHaveURL(/\/inbox/);

  await page.goto("/search");
  await page.getByLabel("Search mail").fill("renewal");
  await page.getByLabel("From").fill("acme.com");

  const saveButton = page.getByRole("button", { name: /^save$/i });
  await page.getByLabel("New saved search name").fill("Acme renewals");
  await expect(saveButton).toBeEnabled();
  await saveButton.click();
  const savedSearch = page.getByRole("button", { name: "Acme renewals" });
  await expect(savedSearch).toBeVisible();

  // Reload through the saved-search route and confirm hydration.
  await savedSearch.click();
  await expect(page).toHaveURL(/\/search\/[^/]+/);
  await expect(page.getByLabel("Search mail")).toHaveValue("renewal");
  await expect(page.getByLabel("From")).toHaveValue("acme.com");
});
