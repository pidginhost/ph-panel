// Recipient (To / Cc / Bcc) chips field with contact autocomplete.
//
// Tokens commit on Enter, comma, or blur. Each token renders as a chip
// with a remove button. As the user types, matching contacts (from the
// cached Contact/get list) surface in a dropdown; Arrow keys move the
// highlight and Enter/click inserts the chosen address. Validation is
// lenient client-side; the server normalises and rejects malformed
// addresses on send.

import {
  type FocusEvent,
  type KeyboardEvent,
  useId,
  useMemo,
  useRef,
  useState,
} from "react";

import { useContacts } from "@/features/contacts/useContacts";

interface Props {
  label: string;
  values: string[];
  onChange(values: string[]): void;
}

interface Suggestion {
  email: string;
  name: string;
}

const MAX_SUGGESTIONS = 6;

export function RecipientField({ label, values, onChange }: Props) {
  const [draft, setDraft] = useState("");
  const [highlight, setHighlight] = useState(0);
  const [open, setOpen] = useState(false);
  const fieldId = useId();
  const listId = useId();
  const inputRef = useRef<HTMLInputElement | null>(null);
  const { data: contacts = [] } = useContacts();

  const suggestions = useMemo<Suggestion[]>(() => {
    const q = draft.trim().toLowerCase();
    if (q.length < 1) return [];
    const taken = new Set(values.map((v) => extractEmail(v).toLowerCase()));
    const out: Suggestion[] = [];
    for (const c of contacts) {
      const haystack = [c.full_name, c.organization ?? ""]
        .join(" ")
        .toLowerCase();
      for (const email of c.emails ?? []) {
        const e = email.trim();
        if (!e) continue;
        const lower = e.toLowerCase();
        if (taken.has(lower)) continue;
        if (!lower.includes(q) && !haystack.includes(q)) continue;
        if (out.some((s) => s.email.toLowerCase() === lower)) continue;
        out.push({ email: e, name: c.full_name || e });
        if (out.length >= MAX_SUGGESTIONS) return out;
      }
    }
    return out;
  }, [draft, contacts, values]);

  const showList = open && suggestions.length > 0;
  const activeSuggestion = showList
    ? suggestions[Math.min(highlight, suggestions.length - 1)]
    : undefined;

  function add(token: string) {
    const tok = token.trim();
    if (!tok) return;
    const email = extractEmail(tok).toLowerCase();
    if (!values.some((v) => extractEmail(v).toLowerCase() === email)) {
      onChange([...values, tok]);
    }
    setDraft("");
    setHighlight(0);
    setOpen(false);
  }

  function commitDraft() {
    if (draft.trim()) add(draft);
    else setDraft("");
  }

  function removeAt(idx: number) {
    onChange(values.filter((_, i) => i !== idx));
  }

  function onBlur(e: FocusEvent<HTMLInputElement>) {
    if (
      e.relatedTarget instanceof Node &&
      e.currentTarget
        .closest("[data-recipient-field]")
        ?.contains(e.relatedTarget)
    ) {
      return;
    }
    setOpen(false);
    commitDraft();
  }

  function stopHandledKey(e: KeyboardEvent<HTMLInputElement>) {
    e.preventDefault();
    e.stopPropagation();
  }

  function onKeyDown(e: KeyboardEvent<HTMLInputElement>) {
    if (showList && (e.key === "ArrowDown" || e.key === "ArrowUp")) {
      stopHandledKey(e);
      setHighlight((h) => {
        const n = suggestions.length;
        return e.key === "ArrowDown" ? (h + 1) % n : (h - 1 + n) % n;
      });
      return;
    }
    if (e.key === "Enter" || e.key === ",") {
      stopHandledKey(e);
      if (activeSuggestion) {
        add(activeSuggestion.email);
      } else {
        commitDraft();
      }
      return;
    }
    if (e.key === "Escape" && open) {
      stopHandledKey(e);
      setOpen(false);
      return;
    }
    if (e.key === "Backspace" && draft === "" && values.length > 0) {
      stopHandledKey(e);
      removeAt(values.length - 1);
    }
  }

  return (
    <div
      data-recipient-field
      className="relative flex items-center gap-2 border-b border-border px-3 py-2 text-sm"
    >
      <label htmlFor={fieldId} className="w-10 shrink-0 text-muted-foreground">
        {label}
      </label>
      <div className="flex flex-1 flex-wrap items-center gap-1.5">
        {values.map((v, i) => (
          <span
            key={`${v}-${i}`}
            className="inline-flex items-center gap-1 rounded-full bg-accent px-2.5 py-0.5 text-xs text-accent-foreground"
          >
            <span className="truncate">{v}</span>
            <button
              type="button"
              aria-label={`Remove ${v}`}
              className="leading-none text-accent-foreground transition hover:text-foreground"
              onClick={() => removeAt(i)}
            >
              ×
            </button>
          </span>
        ))}
        <input
          id={fieldId}
          ref={inputRef}
          value={draft}
          placeholder={values.length === 0 ? "Add recipient…" : ""}
          role="combobox"
          aria-expanded={showList}
          aria-controls={listId}
          aria-autocomplete="list"
          autoComplete="off"
          onChange={(e) => {
            setDraft(e.target.value);
            setHighlight(0);
            setOpen(true);
          }}
          onKeyDown={onKeyDown}
          onFocus={() => setOpen(true)}
          onBlur={onBlur}
          className="min-w-[8rem] flex-1 bg-transparent text-foreground outline-none placeholder:text-muted-foreground"
        />
      </div>

      {showList && (
        <ul
          id={listId}
          role="listbox"
          className="absolute left-12 top-full z-20 mt-1 max-h-56 w-72 overflow-y-auto rounded-lg border border-border bg-card py-1 shadow-lg"
        >
          {suggestions.map((s, i) => (
            <li key={s.email} role="option" aria-selected={i === highlight}>
              <button
                type="button"
                // mousedown fires before the input blur so the pick lands.
                onMouseDown={(e) => {
                  e.preventDefault();
                  add(s.email);
                }}
                onMouseEnter={() => setHighlight(i)}
                className={
                  "flex w-full flex-col items-start px-3 py-1.5 text-left " +
                  (i === highlight ? "bg-muted" : "hover:bg-muted/60")
                }
              >
                <span className="truncate text-sm text-foreground">
                  {s.name}
                </span>
                {s.name !== s.email && (
                  <span className="truncate text-xs text-muted-foreground">
                    {s.email}
                  </span>
                )}
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

// extractEmail pulls the address out of a "Name <addr>" token, else
// returns the token; used to dedupe suggestions against existing chips.
function extractEmail(token: string): string {
  const lt = token.lastIndexOf("<");
  const gt = token.lastIndexOf(">");
  if (lt >= 0 && gt > lt) return token.slice(lt + 1, gt).trim();
  return token.trim();
}
