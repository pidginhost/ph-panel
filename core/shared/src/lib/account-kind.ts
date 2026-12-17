import { createContext, useContext } from "react";

export type AccountKind = "hosting" | "static";
export const AccountKindContext = createContext<AccountKind>("hosting");

export function useAccountKind() {
  return useContext(AccountKindContext);
}

const staticSections = new Set(["/", "/domains", "/backups", "/webhooks", "/api-tokens", "/files", "/settings"]);

export function hasSection(kind: AccountKind, path: string) {
  return kind === "hosting" || staticSections.has("/" + path.split("/")[1].toLowerCase());
}
