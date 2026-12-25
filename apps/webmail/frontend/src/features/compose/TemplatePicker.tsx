// Template picker.
//
// Lists the mailbox's saved templates (Template/get) in a small dropdown
// and applies the chosen one into the composer: applying replaces the
// subject and body so the user starts from the template's text. A "Save
// as template" action prompts for a name and persists the current draft
// via Template/set, then refreshes the list.
//
// Templates are panel-local; the store and RPC live entirely in the panel
// (no agent round-trip), so this is a plain useQuery + call component.

import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { call } from "@/lib/rpc";
import { useAuth } from "@/features/auth/authStore";
import { useCompose } from "./composeStore";
import { textToHtml } from "./textToHtml";

interface TemplateWire {
  id: string;
  name: string;
  subject: string;
  body_text: string;
  body_html?: string;
  attachment_hashes: string[];
  created_at: string;
  updated_at: string;
}

interface TemplateGetBody {
  list?: TemplateWire[];
}

interface TemplateSetBody {
  created?: Record<string, TemplateWire>;
  updated?: string[];
  destroyed?: string[];
  not_created?: Record<string, string>;
  not_updated?: Record<string, string>;
  not_destroyed?: Record<string, string>;
}

const TEMPLATE_QUERY_KEY = ["templates"] as const;
const TEMPLATE_CREATE_ID = "new";

// draftHasContent reports whether the composer holds work that a template or
// a reply would overwrite, so they only prompt when there is something to
// lose.
export function draftHasContent(): boolean {
  const s = useCompose.getState();
  return (
    s.subject.trim() !== "" ||
    s.bodyText.trim() !== "" ||
    htmlHasContent(s.bodyHtml)
  );
}

function htmlHasContent(html: string): boolean {
  if (html.trim() === "") {
    return false;
  }
  const doc = new DOMParser().parseFromString(html, "text/html");
  if ((doc.body.textContent ?? "").trim() !== "") {
    return true;
  }
  return doc.body.querySelector("img") !== null;
}

function includesID(ids: string[] | undefined, id: string): boolean {
  return ids?.includes(id) ?? false;
}

export function TemplatePicker() {
  const qc = useQueryClient();
  const ownerEmail = useAuth((s) => s.ownerEmail);
  const [open, setOpen] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const { data: templates } = useQuery({
    queryKey: [...TEMPLATE_QUERY_KEY, ownerEmail],
    queryFn: async () => {
      const body = await call<TemplateGetBody>("Template/get");
      return body?.list ?? [];
    },
    staleTime: 5 * 60_000,
  });

  const saveMutation = useMutation({
    mutationFn: async (name: string) => {
      const s = useCompose.getState();
      const body = await call<TemplateSetBody>("Template/set", {
        create: {
          [TEMPLATE_CREATE_ID]: {
            name,
            subject: s.subject,
            body_text: s.bodyText,
            body_html: s.bodyHtml,
            attachment_hashes: [],
          },
        },
      });
      const rejected = body.not_created?.[TEMPLATE_CREATE_ID];
      if (rejected) {
        throw new Error(rejected);
      }
      if (!body.created?.[TEMPLATE_CREATE_ID]) {
        throw new Error("Template was not saved.");
      }
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: TEMPLATE_QUERY_KEY });
    },
    onError: (err) =>
      setError(err instanceof Error ? err.message : "Couldn't save template."),
  });

  const deleteMutation = useMutation({
    mutationFn: async (id: string) => {
      const body = await call<TemplateSetBody>("Template/set", {
        destroy: [id],
      });
      const rejected = body.not_destroyed?.[id];
      if (rejected) {
        throw new Error(rejected);
      }
      if (!includesID(body.destroyed, id)) {
        throw new Error("Template was not deleted.");
      }
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: TEMPLATE_QUERY_KEY });
    },
    onError: (err) =>
      setError(
        err instanceof Error ? err.message : "Couldn't delete template.",
      ),
  });

  const renameMutation = useMutation({
    mutationFn: async ({ id, name }: { id: string; name: string }) => {
      const body = await call<TemplateSetBody>("Template/set", {
        update: { [id]: { name } },
      });
      const rejected = body.not_updated?.[id];
      if (rejected) {
        throw new Error(rejected);
      }
      if (!includesID(body.updated, id)) {
        throw new Error("Template was not renamed.");
      }
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: TEMPLATE_QUERY_KEY });
    },
    onError: (err) =>
      setError(
        err instanceof Error ? err.message : "Couldn't rename template.",
      ),
  });

  function apply(t: TemplateWire) {
    if (
      draftHasContent() &&
      !window.confirm(
        "Replace the current subject and message with this template?",
      )
    ) {
      return;
    }
    const store = useCompose.getState();
    store.setSubject(t.subject);
    store.setBody(t.body_html || textToHtml(t.body_text), t.body_text);
    setOpen(false);
  }

  function deleteTemplate(t: TemplateWire) {
    setError(null);
    if (!window.confirm(`Delete the template "${t.name}"?`)) return;
    deleteMutation.mutate(t.id);
  }

  function renameTemplate(t: TemplateWire) {
    setError(null);
    const name = window.prompt("Rename template:", t.name);
    if (name === null) return; // cancelled
    const trimmed = name.trim();
    if (trimmed === "") {
      setError("Template name cannot be empty.");
      return;
    }
    if (trimmed === t.name) return; // no change
    renameMutation.mutate({ id: t.id, name: trimmed });
  }

  function saveAsTemplate() {
    setError(null);
    const name = window.prompt("Name this template:");
    if (name === null) return; // cancelled
    const trimmed = name.trim();
    if (trimmed === "") {
      setError("Template name cannot be empty.");
      return;
    }
    saveMutation.mutate(trimmed);
  }

  const list = templates ?? [];

  return (
    <div className="relative flex items-center gap-2">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        aria-haspopup="true"
        aria-expanded={open}
        className="rounded-lg border border-border px-3 py-1.5 text-xs font-medium text-foreground/80 transition hover:bg-muted hover:text-foreground"
      >
        Templates
      </button>
      <button
        type="button"
        onClick={saveAsTemplate}
        disabled={saveMutation.isPending}
        className="rounded-lg border border-border px-3 py-1.5 text-xs font-medium text-foreground/80 transition hover:bg-muted hover:text-foreground disabled:opacity-50"
      >
        Save as template
      </button>
      {error && (
        <span role="alert" className="text-xs text-destructive">
          {error}
        </span>
      )}
      {open && (
        <ul
          aria-label="Saved templates"
          className="absolute top-full left-0 z-20 mt-1 max-h-64 w-56 overflow-y-auto rounded-lg border border-border bg-card py-1 shadow-lg"
        >
          {list.length === 0 && (
            <li className="px-3 py-1.5 text-sm text-muted-foreground">
              No saved templates
            </li>
          )}
          {list.map((t) => (
            <li key={t.id} className="group flex items-center">
              <button
                type="button"
                onClick={() => apply(t)}
                className="min-w-0 flex-1 truncate px-3 py-1.5 text-left text-sm text-foreground/90 transition hover:bg-muted"
              >
                {t.name}
              </button>
              <button
                type="button"
                onClick={() => renameTemplate(t)}
                aria-label={`Rename ${t.name}`}
                title="Rename"
                className="shrink-0 px-2 py-1.5 text-xs text-muted-foreground transition hover:text-foreground"
              >
                Edit
              </button>
              <button
                type="button"
                onClick={() => deleteTemplate(t)}
                aria-label={`Delete ${t.name}`}
                title="Delete"
                className="shrink-0 px-2 py-1.5 text-xs text-muted-foreground transition hover:text-destructive"
              >
                Delete
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
