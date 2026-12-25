// Client state belongs to one mailbox. Sign-out and login both drop it, so
// a second mailbox used in the same tab never sees or saves the first one's
// mail.

import type { QueryClient } from "@tanstack/react-query";
import { clearDisplayDensityQuery } from "@/app/displayDensity";
import { clearThemeManifestQueries } from "@/app/theme";
import { useCompose } from "@/features/compose/composeStore";
import { clearCollapsedFoldersQuery } from "@/features/inbox/collapsedFolders";
import { useInbox } from "@/features/inbox/inboxStore";
import { useSearch } from "@/features/search/useSearch";
import { useSettings } from "@/features/settings/settingsStore";
import { useAuth } from "./authStore";

// Call it from a screen outside the mailbox shell: queries that are still
// mounted keep their data, apart from the preferences reset below.
export function clearAccountState(queryClient: QueryClient): void {
  useAuth.getState().setOwnerEmail(null);
  useCompose.getState().reset();
  useInbox.setState(useInbox.getInitialState(), true);
  useSearch.getState().clear();
  useSettings.setState(useSettings.getInitialState(), true);
  queryClient.getMutationCache().clear();
  queryClient.removeQueries({ type: "inactive" });
  clearCollapsedFoldersQuery(queryClient);
  clearThemeManifestQueries(queryClient);
  clearDisplayDensityQuery(queryClient);
}
