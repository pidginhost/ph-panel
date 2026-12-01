// Attachment drop zone + file picker.
//
// Files arrive via drag-and-drop or by clicking "Attach files". For each
// file we POST a multipart body to `/api/upload` (the panel's
// non-envelope endpoint, see Task 17) and call back with the parsed JSON
// response. The parent maps the response into the compose store.
//
// We do not try to upload the same file twice in the same gesture; the
// browser hands us a single FileList per drop/select and we iterate it
// once.

import { useRef } from "react";

interface Props {
  onSelect(file: File): void;
}

export function AttachmentDropZone({ onSelect }: Props) {
  const inputRef = useRef<HTMLInputElement | null>(null);

  function handleFiles(files: FileList | null) {
    if (!files) return;
    for (const file of Array.from(files)) {
      onSelect(file);
    }
  }

  return (
    <div
      className="border-t p-3 text-sm"
      onDragOver={(e) => {
        e.preventDefault();
      }}
      onDrop={(e) => {
        e.preventDefault();
        handleFiles(e.dataTransfer.files);
      }}
    >
      <button
        type="button"
        onClick={() => inputRef.current?.click()}
        className="text-blue-700 hover:underline dark:text-blue-400"
      >
        Attach files
      </button>
      <input
        ref={inputRef}
        type="file"
        multiple
        className="hidden"
        aria-label="Attach files"
        onChange={(e) => handleFiles(e.target.files)}
      />
    </div>
  );
}
