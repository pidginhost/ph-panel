import { useRef, useEffect } from "react";
import { EditorView, keymap, placeholder } from "@codemirror/view";
import { EditorState } from "@codemirror/state";
import { defaultKeymap, history, historyKeymap } from "@codemirror/commands";
import { sql, MySQL, PostgreSQL, SQLite } from "@codemirror/lang-sql";
import { autocompletion } from "@codemirror/autocomplete";
import { searchKeymap, highlightSelectionMatches } from "@codemirror/search";
import { oneDark } from "@codemirror/theme-one-dark";
import { useQueryStore } from "../../stores/query.store";
import { useDatabaseStore } from "../../stores/database.store";
import { useConnectionStore } from "../../stores/connection.store";

const dialectMap: Record<string, typeof MySQL> = {
  mysql: MySQL,
  mariadb: MySQL,
  postgresql: PostgreSQL,
  sqlite: SQLite,
};

interface Props {
  tabId: string;
  content: string;
  onChange: (content: string) => void;
}

export function SQLEditorComponent({ tabId, content, onChange }: Props) {
  const containerRef = useRef<HTMLDivElement>(null);
  const viewRef = useRef<EditorView | null>(null);
  const { executeQuery } = useQueryStore();
  const { driverName } = useConnectionStore();
  const { tables } = useDatabaseStore();

  useEffect(() => {
    if (!containerRef.current) return;

    // Build schema for autocomplete
    const schema: Record<string, string[]> = {};
    for (const t of tables) {
      schema[t.name] = []; // Column names could be loaded lazily
    }

    const dialect = dialectMap[driverName] || MySQL;
    const isDark = document.documentElement.classList.contains("dark");

    const extensions = [
      keymap.of([
        ...defaultKeymap,
        ...historyKeymap,
        ...searchKeymap,
        {
          key: "Mod-Enter",
          run: () => {
            executeQuery(tabId);
            return true;
          },
        },
      ]),
      history(),
      sql({ dialect, schema, upperCaseKeywords: true }),
      autocompletion(),
      highlightSelectionMatches(),
      placeholder("Enter SQL query..."),
      EditorView.updateListener.of((update) => {
        if (update.docChanged) {
          onChange(update.state.doc.toString());
        }
      }),
      EditorView.theme({
        "&": { height: "100%", fontSize: "13px" },
        ".cm-scroller": { overflow: "auto" },
        ".cm-content": { fontFamily: "monospace" },
      }),
      ...(isDark ? [oneDark] : []),
    ];

    const state = EditorState.create({
      doc: content,
      extensions,
    });

    const view = new EditorView({
      state,
      parent: containerRef.current,
    });

    viewRef.current = view;

    return () => {
      view.destroy();
      viewRef.current = null;
    };
  }, [tabId, driverName]);

  return <div ref={containerRef} className="flex-1 overflow-hidden" />;
}
