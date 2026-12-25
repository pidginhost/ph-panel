// Rich-text editor for the composer.
//
// TipTap v3 with a deliberately small extension set:
//   StarterKit   - paragraph, bold, italic, lists, headings, history.
//                  StarterKit v3 bundles its own Link extension, so we
//                  disable it (link: false) and register our own configured
//                  Link below; registering both raises a "Duplicate
//                  extension names" warning and breaks the editor schema.
//   Link         - autolink URLs as the user types; opens in a new tab and
//                  always carries rel=noopener noreferrer.
//   Image        - inline embedded images; remote-image policy is enforced
//                  server-side at send time, not here.
//   Placeholder  - "Write your message..." prompt when the document is empty.
//   Typography   - smart quotes, em dashes, ellipses. Pure typographic
//                  sugar; no DOM additions.
//
// The hosting component owns the HTML state in the compose store. We push
// each onUpdate up via `onChange(html, text)` so the store stays the single
// source of truth and the autosave hook can react.

import {
  EditorContent,
  useEditor,
  type Editor as TipTapEditor,
} from "@tiptap/react";
import StarterKit from "@tiptap/starter-kit";
import Link from "@tiptap/extension-link";
import Image from "@tiptap/extension-image";
import Placeholder from "@tiptap/extension-placeholder";
import Typography from "@tiptap/extension-typography";
import clsx from "clsx";
import { type ReactNode, useEffect, useLayoutEffect, useRef } from "react";
import {
  BoldIcon,
  ItalicIcon,
  StrikethroughIcon,
  HeadingOneIcon,
  HeadingTwoIcon,
  BulletListIcon,
  OrderedListIcon,
  QuoteIcon,
  CodeIcon,
  LinkIcon,
  UndoIcon,
  RedoIcon,
} from "@/components/icons";

interface Props {
  html: string;
  onChange(html: string, text: string): void;
  // When true, the editor takes focus (caret at end) on mount so the
  // user can type immediately. Used by the inline quick-reply, which
  // mounts the editor only once expanded; the full composer leaves it
  // off so focus stays on the recipient/subject fields.
  autoFocus?: boolean;
  // When true, render the formatting toolbar above the editing surface.
  // The full composer turns this on; the inline quick-reply keeps it off
  // so the reply box stays compact.
  toolbar?: boolean;
}

export function Editor({
  html,
  onChange,
  autoFocus = false,
  toolbar = false,
}: Props) {
  // shownHtml is the body the editor holds, as last given or reported.
  const shownHtml = useRef(html);
  const editor = useEditor({
    extensions: [
      StarterKit.configure({ link: false }),
      Link.configure({
        autolink: true,
        openOnClick: false,
        HTMLAttributes: { rel: "noopener noreferrer", target: "_blank" },
      }),
      Image,
      Placeholder.configure({ placeholder: "Write your message..." }),
      Typography,
    ],
    content: html,
    autofocus: autoFocus ? "end" : false,
    onUpdate: ({ editor }) => {
      shownHtml.current = editor.getHTML();
      onChange(shownHtml.current, editor.getText());
    },
  });

  // `content` is read only at mount, but drafts, templates and quoted
  // messages arrive later. A layout effect runs before the next keystroke,
  // so it never puts back an older body.
  useLayoutEffect(() => {
    if (!editor || html === shownHtml.current) return;
    shownHtml.current = html;
    editor.commands.setContent(html, { emitUpdate: false });
  }, [editor, html]);

  // Tear the editor instance down on unmount so we don't leak ProseMirror
  // schemas / event listeners.
  useEffect(() => {
    return () => {
      editor?.destroy();
    };
  }, [editor]);

  return (
    <div className="flex h-full min-h-0 flex-col">
      {toolbar && editor && <Toolbar editor={editor} />}
      <div className="flex min-h-0 flex-1 flex-col overflow-y-auto p-3">
        <EditorContent
          editor={editor}
          className="flex min-h-full flex-1 flex-col"
        />
      </div>
    </div>
  );
}

// Toolbar exposes the StarterKit marks/nodes the composer supports as
// icon buttons. Active marks light up so the user sees the caret state.
function Toolbar({ editor }: { editor: TipTapEditor }) {
  function promptLink() {
    const prev = editor.getAttributes("link").href as string | undefined;
    const url = window.prompt("Link URL", prev ?? "https://");
    if (url === null) return;
    if (url.trim() === "") {
      editor.chain().focus().extendMarkRange("link").unsetLink().run();
      return;
    }
    editor
      .chain()
      .focus()
      .extendMarkRange("link")
      .setLink({ href: url.trim() })
      .run();
  }

  return (
    <div className="flex flex-wrap items-center gap-0.5 border-b border-border bg-muted/30 px-2 py-1.5">
      <Btn
        label="Bold"
        active={editor.isActive("bold")}
        onClick={() => editor.chain().focus().toggleBold().run()}
      >
        <BoldIcon className="size-4" />
      </Btn>
      <Btn
        label="Italic"
        active={editor.isActive("italic")}
        onClick={() => editor.chain().focus().toggleItalic().run()}
      >
        <ItalicIcon className="size-4" />
      </Btn>
      <Btn
        label="Strikethrough"
        active={editor.isActive("strike")}
        onClick={() => editor.chain().focus().toggleStrike().run()}
      >
        <StrikethroughIcon className="size-4" />
      </Btn>
      <Divider />
      <Btn
        label="Heading 1"
        active={editor.isActive("heading", { level: 1 })}
        onClick={() => editor.chain().focus().toggleHeading({ level: 1 }).run()}
      >
        <HeadingOneIcon className="size-4" />
      </Btn>
      <Btn
        label="Heading 2"
        active={editor.isActive("heading", { level: 2 })}
        onClick={() => editor.chain().focus().toggleHeading({ level: 2 }).run()}
      >
        <HeadingTwoIcon className="size-4" />
      </Btn>
      <Divider />
      <Btn
        label="Bullet list"
        active={editor.isActive("bulletList")}
        onClick={() => editor.chain().focus().toggleBulletList().run()}
      >
        <BulletListIcon className="size-4" />
      </Btn>
      <Btn
        label="Numbered list"
        active={editor.isActive("orderedList")}
        onClick={() => editor.chain().focus().toggleOrderedList().run()}
      >
        <OrderedListIcon className="size-4" />
      </Btn>
      <Btn
        label="Quote"
        active={editor.isActive("blockquote")}
        onClick={() => editor.chain().focus().toggleBlockquote().run()}
      >
        <QuoteIcon className="size-4" />
      </Btn>
      <Btn
        label="Code block"
        active={editor.isActive("codeBlock")}
        onClick={() => editor.chain().focus().toggleCodeBlock().run()}
      >
        <CodeIcon className="size-4" />
      </Btn>
      <Divider />
      <Btn label="Link" active={editor.isActive("link")} onClick={promptLink}>
        <LinkIcon className="size-4" />
      </Btn>
      <Divider />
      <Btn
        label="Undo"
        active={false}
        onClick={() => editor.chain().focus().undo().run()}
      >
        <UndoIcon className="size-4" />
      </Btn>
      <Btn
        label="Redo"
        active={false}
        onClick={() => editor.chain().focus().redo().run()}
      >
        <RedoIcon className="size-4" />
      </Btn>
    </div>
  );
}

function Btn({
  label,
  active,
  onClick,
  children,
}: {
  label: string;
  active: boolean;
  onClick: () => void;
  children: ReactNode;
}) {
  return (
    <button
      type="button"
      title={label}
      aria-label={label}
      aria-pressed={active}
      onClick={onClick}
      className={clsx(
        "flex size-8 items-center justify-center rounded-md transition focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
        active
          ? "bg-primary/15 text-primary"
          : "text-muted-foreground hover:bg-muted hover:text-foreground",
      )}
    >
      {children}
    </button>
  );
}

function Divider() {
  return <span aria-hidden="true" className="mx-1 h-5 w-px bg-border" />;
}
