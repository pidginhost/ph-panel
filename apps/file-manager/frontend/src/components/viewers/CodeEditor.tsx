import { useState, useEffect, useRef, useCallback } from "react";
import { useTranslation } from "react-i18next";
import { EditorState } from "@codemirror/state";
import { EditorView, keymap, lineNumbers, highlightActiveLine, highlightActiveLineGutter, drawSelection, rectangularSelection } from "@codemirror/view";
import { defaultKeymap, history, historyKeymap, indentWithTab } from "@codemirror/commands";
import { syntaxHighlighting, defaultHighlightStyle, bracketMatching, foldGutter, indentOnInput } from "@codemirror/language";
import { searchKeymap, highlightSelectionMatches } from "@codemirror/search";
import { autocompletion, closeBrackets, closeBracketsKeymap } from "@codemirror/autocomplete";
import { oneDark } from "@codemirror/theme-one-dark";
import { toast } from "sonner";
import { Button } from "@phpanel/ui/components/button";
import { Save } from "lucide-react";
import { getFileAPI } from "../../lib/client";
import { getLanguageExtension } from "../../lib/file-types";
import type { FileContent } from "../../lib/types";

interface CodeEditorProps {
  path: string;
}

export function CodeEditor({ path }: CodeEditorProps) {
  const { t } = useTranslation();
  const containerRef = useRef<HTMLDivElement>(null);
  const viewRef = useRef<EditorView | null>(null);
  const [content, setContent] = useState<FileContent | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [modified, setModified] = useState(false);
  const [saving, setSaving] = useState(false);

  // Load file content
  useEffect(() => {
    setContent(null);
    setError(null);
    setModified(false);
    getFileAPI()
      .readFile(path)
      .then(setContent)
      .catch((err) => setError(String(err)));
  }, [path]);

  const handleSave = useCallback(async () => {
    if (!viewRef.current) return;
    setSaving(true);
    try {
      const text = viewRef.current.state.doc.toString();
      await getFileAPI().writeFile(path, text);
      setModified(false);
      toast.success(t("fileSaved"));
    } catch (err) {
      toast.error(t("failedToSave", { error: String(err) }));
    } finally {
      setSaving(false);
    }
  }, [path, t]);

  // Initialize CodeMirror
  useEffect(() => {
    if (!content || !containerRef.current) return;
    if (content.is_binary) return;

    const isDark = document.documentElement.classList.contains("dark");

    const setupExtensions = async () => {
      const extensions = [
        lineNumbers(),
        highlightActiveLine(),
        highlightActiveLineGutter(),
        drawSelection(),
        rectangularSelection(),
        indentOnInput(),
        bracketMatching(),
        closeBrackets(),
        foldGutter(),
        history(),
        autocompletion(),
        highlightSelectionMatches(),
        syntaxHighlighting(defaultHighlightStyle, { fallback: true }),
        keymap.of([
          ...defaultKeymap,
          ...historyKeymap,
          ...searchKeymap,
          ...closeBracketsKeymap,
          indentWithTab,
          { key: "Mod-s", run: () => { handleSave(); return true; } },
        ]),
        EditorView.updateListener.of((update) => {
          if (update.docChanged) setModified(true);
        }),
        EditorView.theme({
          "&": { height: "100%", fontSize: "13px" },
          ".cm-scroller": { overflow: "auto" },
          ".cm-content": { fontFamily: "ui-monospace, SFMono-Regular, 'SF Mono', Menlo, Consolas, monospace" },
          ".cm-gutters": { fontFamily: "ui-monospace, SFMono-Regular, 'SF Mono', Menlo, Consolas, monospace" },
        }),
      ];

      if (isDark) {
        extensions.push(oneDark);
      }

      // Load language extension
      const langPromise = getLanguageExtension(path);
      if (langPromise) {
        try {
          const lang = await langPromise;
          extensions.push(lang);
        } catch {
          // Language not available, continue without
        }
      }

      // Destroy previous editor if exists
      if (viewRef.current) {
        viewRef.current.destroy();
      }

      const state = EditorState.create({
        doc: content.content,
        extensions,
      });

      viewRef.current = new EditorView({
        state,
        parent: containerRef.current!,
      });
    };

    setupExtensions();

    return () => {
      if (viewRef.current) {
        viewRef.current.destroy();
        viewRef.current = null;
      }
    };
  }, [content, path, handleSave]);

  if (error) {
    return (
      <div className="flex items-center justify-center h-full text-destructive text-sm">
        {error}
      </div>
    );
  }

  if (!content) {
    return (
      <div className="flex items-center justify-center h-full text-muted-foreground text-sm">
        {t("loading")}
      </div>
    );
  }

  if (content.is_binary) {
    return (
      <div className="flex items-center justify-center h-full text-muted-foreground text-sm">
        {t("binaryFileNotSupported")}
      </div>
    );
  }

  return (
    <div className="flex flex-col h-full">
      <div className="flex items-center justify-between px-3 py-1.5 border-b bg-muted/30">
        <span className="text-xs text-muted-foreground truncate">
          {path.split("/").pop()}
          {modified && <span className="ml-1 text-primary">*</span>}
        </span>
        <Button
          variant="ghost"
          size="sm"
          onClick={handleSave}
          disabled={!modified || saving}
          className="h-7 text-xs gap-1"
        >
          <Save className="h-3.5 w-3.5" />
          {saving ? t("saving") : t("save")}
        </Button>
      </div>
      <div ref={containerRef} className="flex-1 min-h-0 overflow-hidden" />
    </div>
  );
}
