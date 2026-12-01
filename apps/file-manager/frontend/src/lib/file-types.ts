export type FileViewerType = "image" | "pdf" | "code" | "office" | null;

const imageExts = new Set([
  "png", "jpg", "jpeg", "gif", "webp", "svg", "ico", "bmp", "avif",
]);

const pdfExts = new Set(["pdf"]);

const officeExts = new Set([
  "doc", "docx", "xls", "xlsx", "ppt", "pptx", "odt", "ods", "odp",
]);

// Files that should never be opened (binary, media, archives)
const binaryExts = new Set([
  "zip", "tar", "gz", "tgz", "rar", "7z", "bz2", "xz",
  "mp4", "webm", "avi", "mov", "mkv",
  "mp3", "wav", "ogg", "flac", "aac",
  "exe", "dll", "so", "dylib", "bin", "dmg", "iso",
  "woff", "woff2", "ttf", "otf", "eot",
]);

function getExt(name: string): string {
  const dot = name.lastIndexOf(".");
  if (dot < 0) return "";
  return name.slice(dot + 1).toLowerCase();
}

/**
 * Determine which viewer/editor to use for a file.
 * Returns null for unsupported binary files.
 */
export function getFileViewerType(name: string): FileViewerType {
  const ext = getExt(name);
  if (imageExts.has(ext)) return "image";
  if (pdfExts.has(ext)) return "pdf";
  if (officeExts.has(ext)) return "office";
  if (binaryExts.has(ext)) return null;
  // Everything else is treated as text/code
  return "code";
}

/** Map file extension to a CodeMirror language import. */
export function getLanguageExtension(name: string) {
  const ext = getExt(name);
  switch (ext) {
    case "js": case "mjs": case "cjs":
      return import("@codemirror/lang-javascript").then((m) => m.javascript());
    case "ts": case "mts": case "cts":
      return import("@codemirror/lang-javascript").then((m) => m.javascript({ typescript: true }));
    case "jsx":
      return import("@codemirror/lang-javascript").then((m) => m.javascript({ jsx: true }));
    case "tsx":
      return import("@codemirror/lang-javascript").then((m) => m.javascript({ jsx: true, typescript: true }));
    case "html": case "htm": case "svelte": case "vue":
      return import("@codemirror/lang-html").then((m) => m.html());
    case "css": case "scss": case "less":
      return import("@codemirror/lang-css").then((m) => m.css());
    case "json": case "jsonc":
      return import("@codemirror/lang-json").then((m) => m.json());
    case "md": case "mdx": case "markdown":
      return import("@codemirror/lang-markdown").then((m) => m.markdown());
    case "py": case "pyw":
      return import("@codemirror/lang-python").then((m) => m.python());
    case "xml": case "xsl": case "xsd": case "wsdl": case "plist":
      return import("@codemirror/lang-xml").then((m) => m.xml());
    case "sql":
      return import("@codemirror/lang-sql").then((m) => m.sql());
    case "php":
      return import("@codemirror/lang-php").then((m) => m.php());
    case "go":
      return import("@codemirror/lang-go").then((m) => m.go());
    case "rs":
      return import("@codemirror/lang-rust").then((m) => m.rust());
    case "java": case "kt": case "kts":
      return import("@codemirror/lang-java").then((m) => m.java());
    case "c": case "h": case "cpp": case "hpp": case "cc": case "cxx":
      return import("@codemirror/lang-cpp").then((m) => m.cpp());
    default:
      return null;
  }
}
