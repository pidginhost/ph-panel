// Saved-searches sidebar.
//
// Reads via SavedSearch/get, mutates via SavedSearch/set. Three flows:
//
//   - Save current: snapshots the active useSearch state into a new
//     entry. The server assigns the id + timestamps.
//   - Rename: edits an entry's Name in place; the server enforces
//     uniqueness + length.
//   - Delete: removes an entry by id.
//
// Each row also exposes "Run" which hydrates useSearch from the
// saved filter so the inbox switches into search mode against it.
//
// Successful mutations invalidate the ["savedSearches"] query so the UI
// refetches the canonical list after the server confirms.

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { useNavigate } from "react-router";
import { useTranslation } from "react-i18next";

import { call } from "@/lib/rpc";
import {
  MaxSavedSearches,
  type SavedSearch,
  type SavedSearchGetOut,
  type SavedSearchSetIn,
  type SavedSearchSetOut,
} from "@/lib/types";

import { buildFilter, useSearch } from "./useSearch";

const QUERY_KEY = ["savedSearches"] as const;

export function SavedSearches() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const nav = useNavigate();
  const hydrate = useSearch((s) => s.hydrateFromFilter);
  const activeID = useSearch((s) => s.savedSearchId);

  const {
    data: list = [],
    isError: isLoadError,
    isLoading,
  } = useQuery({
    queryKey: QUERY_KEY,
    queryFn: async () => {
      const body = await call<SavedSearchGetOut>("SavedSearch/get", {});
      return body?.list ?? [];
    },
    staleTime: 30_000,
  });

  const mutate = useMutation({
    mutationFn: async (args: SavedSearchSetIn) => {
      const body = await call<SavedSearchSetOut>(
        "SavedSearch/set",
        args as unknown as Record<string, unknown>,
      );
      if (hasSetRejections(body)) {
        throw new Error("SavedSearch/set rejected one or more changes");
      }
      return body;
    },
    onSuccess: () => qc.invalidateQueries({ queryKey: QUERY_KEY }),
  });

  const [newName, setNewName] = useState("");
  const handleSave = (e: FormEvent<HTMLFormElement>) => {
    e.preventDefault();
    const name = newName.trim();
    if (!name || list.length >= MaxSavedSearches || mutate.isPending) return;
    const filter = buildFilter(useSearch.getState());
    mutate.mutate(
      { create: { local: { name, filter } } },
      {
        onSuccess: () => setNewName(""),
      },
    );
  };

  const handleRun = (entry: SavedSearch) => {
    hydrate(entry.filter, entry.id);
    nav(`/search/${entry.id}`);
  };

  const handleRename = (entry: SavedSearch) => {
    if (mutate.isPending) return;
    const value = window.prompt(t("search.renamePrompt"), entry.name);
    if (value === null) return;
    const name = value.trim();
    if (!name || name === entry.name) return;
    mutate.mutate({ update: { [entry.id]: { name } } });
  };

  const handleDelete = (entry: SavedSearch) => {
    if (mutate.isPending) return;
    if (!window.confirm(t("search.deleteConfirm", { name: entry.name }))) return;
    mutate.mutate({ destroy: [entry.id] });
  };

  return (
    <aside
      aria-label={t("search.savedSearchesLabel")}
      className="border-t border-border p-3 text-sm"
    >
      <h3 className="mb-2 font-semibold text-foreground">{t("search.saved")}</h3>
      {isLoading && <p className="text-muted-foreground">{t("search.loading")}</p>}
      {isLoadError && (
        <p role="alert" className="text-destructive">
          {t("search.loadError")}
        </p>
      )}
      {!isLoading && !isLoadError && list.length === 0 && (
        <p className="text-muted-foreground">{t("search.empty")}</p>
      )}
      <ul className="space-y-1">
        {list.map((entry) => (
          <li
            key={entry.id}
            className={
              entry.id === activeID
                ? "rounded bg-muted px-2 py-1"
                : "rounded px-2 py-1"
            }
          >
            <div className="flex items-center justify-between gap-2">
              <button
                type="button"
                onClick={() => handleRun(entry)}
                className="flex-1 truncate text-left text-foreground hover:underline"
              >
                {entry.name}
              </button>
              <div className="flex gap-2 text-xs text-muted-foreground">
                <button
                  type="button"
                  onClick={() => handleRename(entry)}
                  disabled={mutate.isPending}
                  className="hover:underline disabled:opacity-50"
                >
                  {t("search.rename")}
                </button>
                <button
                  type="button"
                  onClick={() => handleDelete(entry)}
                  disabled={mutate.isPending}
                  className="hover:underline disabled:opacity-50"
                >
                  {t("search.delete")}
                </button>
              </div>
            </div>
          </li>
        ))}
      </ul>
      <form onSubmit={handleSave} className="mt-3 flex gap-2">
        <input
          type="text"
          aria-label={t("search.newNameLabel")}
          value={newName}
          onChange={(e) => setNewName(e.target.value)}
          placeholder={t("search.savePlaceholder")}
          className="flex-1 rounded border border-input bg-background px-2 py-1 text-xs text-foreground"
        />
        <button
          type="submit"
          disabled={
            list.length >= MaxSavedSearches ||
            !newName.trim() ||
            mutate.isPending
          }
          className="rounded bg-primary px-2 py-1 text-xs text-primary-foreground hover:bg-primary/90 disabled:opacity-50"
        >
          {t("search.save")}
        </button>
      </form>
      {list.length >= MaxSavedSearches && (
        <p className="mt-2 text-xs text-muted-foreground">
          {t("search.limitReached")}
        </p>
      )}
      {mutate.isError && (
        <p role="alert" className="mt-2 text-xs text-destructive">
          {t("search.saveError")}
        </p>
      )}
    </aside>
  );
}

function hasSetRejections(body: SavedSearchSetOut): boolean {
  return (
    hasKeys(body.not_created) ||
    hasKeys(body.not_updated) ||
    hasKeys(body.not_destroyed)
  );
}

function hasKeys(value: Record<string, unknown> | undefined): boolean {
  return value !== undefined && Object.keys(value).length > 0;
}
