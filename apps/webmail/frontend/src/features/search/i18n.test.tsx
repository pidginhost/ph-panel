// Reference i18n test for the search feature: the same components render
// English by default and Romanian once the language switches, proving the
// useTranslation wiring + the en/ro bundles line up. This is the pattern
// the remaining features follow.

import { render, screen, act } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it } from "vitest";

import i18n from "@/i18n";
import { resources } from "@/i18n/resources";
import { FilterChips } from "./FilterChips";

const SEARCH_KEYS = [
  "title",
  "close",
  "backToInbox",
  "searchMail",
  "placeholder",
  "from",
  "to",
  "cc",
  "bcc",
  "attachment",
  "attachmentAny",
  "attachmentWith",
  "attachmentWithout",
  "after",
  "before",
  "afterDate",
  "beforeDate",
  "clearDates",
  "saved",
  "savedSearchesLabel",
  "loading",
  "loadError",
  "empty",
  "rename",
  "delete",
  "renamePrompt",
  "deleteConfirm",
  "newNameLabel",
  "savePlaceholder",
  "save",
  "limitReached",
  "saveError",
] as const;

beforeEach(async () => {
  await act(async () => {
    await i18n.changeLanguage("en");
  });
});

afterEach(async () => {
  await act(async () => {
    await i18n.changeLanguage("en");
  });
});

describe("search i18n", () => {
  it("keeps English and Romanian search keys aligned", () => {
    const expected = [...SEARCH_KEYS].sort();
    expect(Object.keys(resources.en.translation.search).sort()).toEqual(
      expected,
    );
    expect(Object.keys(resources.ro.translation.search).sort()).toEqual(
      expected,
    );
  });

  it("interpolates the English delete confirmation exactly", () => {
    expect(
      i18n.t("search.deleteConfirm", { lng: "en", name: "Invoices" }),
    ).toBe('Delete "Invoices"?');
  });

  it("uses Romanian quotation marks in the delete confirmation", () => {
    expect(i18n.t("search.deleteConfirm", { lng: "ro", name: "Facturi" })).toBe(
      "Ștergi „Facturi”?",
    );
  });

  it("renders English strings by default", () => {
    render(<FilterChips />);
    expect(screen.getByText("From")).toBeInTheDocument();
    expect(screen.getByText("Attachment")).toBeInTheDocument();
    expect(screen.getByText("With attachment")).toBeInTheDocument();
  });

  it("renders Romanian strings when the language is ro", async () => {
    await act(async () => {
      await i18n.changeLanguage("ro");
    });
    render(<FilterChips />);
    expect(screen.getByText("De la")).toBeInTheDocument();
    expect(screen.getByText("Către")).toBeInTheDocument();
    expect(screen.getByText("Atașament")).toBeInTheDocument();
    expect(screen.getByText("Oricare")).toBeInTheDocument();
  });
});
