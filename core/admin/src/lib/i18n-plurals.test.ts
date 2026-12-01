import { describe, expect, it } from "vitest";
import i18n from "@phpanel/core-shared/i18n";

// Romanian has three forms: 1, then 0 and 2 to 19, then 20 and up with "de".
describe("count strings", () => {
  it.each([
    ["twoFactor.backupCodesLeft", "en", 1, "1 backup code remaining"],
    ["twoFactor.backupCodesLeft", "en", 0, "0 backup codes remaining"],
    ["twoFactor.backupCodesLeft", "en", 8, "8 backup codes remaining"],
    ["twoFactor.backupCodesLeft", "ro", 1, "1 cod de rezervă rămas"],
    ["twoFactor.backupCodesLeft", "ro", 8, "8 coduri de rezervă rămase"],
    ["twoFactor.backupCodesLeft", "ro", 20, "20 de coduri de rezervă rămase"],
    ["reports.days", "en", 1, "1 day"],
    ["reports.days", "en", 30, "30 days"],
    ["reports.days", "ro", 1, "1 zi"],
    ["reports.days", "ro", 7, "7 zile"],
    ["reports.days", "ro", 30, "30 de zile"],
    ["events.pagination", "en", 1, "Page 1 of 2, 1 event"],
    ["events.pagination", "en", 42, "Page 1 of 2, 42 events"],
    ["events.pagination", "ro", 1, "Pagina 1 din 2, 1 eveniment"],
    ["events.pagination", "ro", 5, "Pagina 1 din 2, 5 evenimente"],
    ["events.pagination", "ro", 42, "Pagina 1 din 2, 42 de evenimente"],
  ])("%s in %s for %d", (key, lng, count, text) => {
    expect(i18n.t(key, { lng, count, page: 1, total: 2 })).toBe(text);
  });
});
