import type { LucideIcon } from "lucide-react";
import {
  File,
  FileText,
  FileCode,
  FileJson,
  FileImage,
  FileVideo,
  FileAudio,
  FileArchive,
  FileSpreadsheet,
  FileTerminal,
  FileType,
  FileCog,
  FileKey,
  FileLock,
  FileSignature,
  Folder,
  FolderOpen,
  Database,
  Globe,
} from "lucide-react";

export interface FileIconInfo {
  icon: LucideIcon;
  color: string;
}

const extensionMap: Record<string, FileIconInfo> = {
  // JavaScript / TypeScript
  ".js":   { icon: FileCode, color: "text-yellow-500" },
  ".mjs":  { icon: FileCode, color: "text-yellow-500" },
  ".cjs":  { icon: FileCode, color: "text-yellow-500" },
  ".jsx":  { icon: FileCode, color: "text-cyan-500" },
  ".ts":   { icon: FileCode, color: "text-blue-500" },
  ".mts":  { icon: FileCode, color: "text-blue-500" },
  ".cts":  { icon: FileCode, color: "text-blue-500" },
  ".tsx":  { icon: FileCode, color: "text-blue-400" },

  // Web
  ".html": { icon: Globe, color: "text-orange-500" },
  ".htm":  { icon: Globe, color: "text-orange-500" },
  ".css":  { icon: FileType, color: "text-blue-500" },
  ".scss": { icon: FileType, color: "text-pink-500" },
  ".less": { icon: FileType, color: "text-indigo-400" },
  ".vue":  { icon: FileCode, color: "text-green-500" },
  ".svelte": { icon: FileCode, color: "text-orange-600" },

  // Languages
  ".go":     { icon: FileCode, color: "text-cyan-600" },
  ".py":     { icon: FileCode, color: "text-yellow-600" },
  ".pyw":    { icon: FileCode, color: "text-yellow-600" },
  ".rb":     { icon: FileCode, color: "text-red-500" },
  ".rs":     { icon: FileCode, color: "text-orange-700" },
  ".java":   { icon: FileCode, color: "text-red-600" },
  ".kt":     { icon: FileCode, color: "text-purple-500" },
  ".kts":    { icon: FileCode, color: "text-purple-500" },
  ".c":      { icon: FileCode, color: "text-blue-600" },
  ".h":      { icon: FileCode, color: "text-blue-400" },
  ".cpp":    { icon: FileCode, color: "text-blue-700" },
  ".hpp":    { icon: FileCode, color: "text-blue-500" },
  ".cc":     { icon: FileCode, color: "text-blue-700" },
  ".cxx":    { icon: FileCode, color: "text-blue-700" },
  ".cs":     { icon: FileCode, color: "text-green-700" },
  ".swift":  { icon: FileCode, color: "text-orange-500" },
  ".php":    { icon: FileCode, color: "text-indigo-500" },
  ".lua":    { icon: FileCode, color: "text-blue-800" },
  ".r":      { icon: FileCode, color: "text-blue-500" },
  ".dart":   { icon: FileCode, color: "text-cyan-500" },
  ".scala":  { icon: FileCode, color: "text-red-500" },
  ".ex":     { icon: FileCode, color: "text-purple-600" },
  ".exs":    { icon: FileCode, color: "text-purple-600" },
  ".erl":    { icon: FileCode, color: "text-red-700" },
  ".zig":    { icon: FileCode, color: "text-amber-500" },

  // Shell / scripts
  ".sh":   { icon: FileTerminal, color: "text-green-500" },
  ".bash": { icon: FileTerminal, color: "text-green-500" },
  ".zsh":  { icon: FileTerminal, color: "text-green-500" },
  ".fish": { icon: FileTerminal, color: "text-green-600" },
  ".ps1":  { icon: FileTerminal, color: "text-blue-500" },
  ".bat":  { icon: FileTerminal, color: "text-gray-500" },
  ".cmd":  { icon: FileTerminal, color: "text-gray-500" },

  // Data / config
  ".json":  { icon: FileJson, color: "text-yellow-600" },
  ".jsonc": { icon: FileJson, color: "text-yellow-600" },
  ".json5": { icon: FileJson, color: "text-yellow-600" },
  ".yaml":  { icon: FileCog, color: "text-red-400" },
  ".yml":   { icon: FileCog, color: "text-red-400" },
  ".toml":  { icon: FileCog, color: "text-gray-500" },
  ".xml":   { icon: FileCode, color: "text-orange-400" },
  ".env":   { icon: FileKey, color: "text-yellow-500" },
  ".ini":   { icon: FileCog, color: "text-gray-500" },
  ".conf":  { icon: FileCog, color: "text-gray-500" },
  ".cfg":   { icon: FileCog, color: "text-gray-500" },
  ".properties": { icon: FileCog, color: "text-gray-500" },

  // SQL / Database
  ".sql":    { icon: Database, color: "text-blue-500" },
  ".sqlite": { icon: Database, color: "text-blue-400" },
  ".db":     { icon: Database, color: "text-blue-400" },

  // Documents
  ".md":       { icon: FileText, color: "text-blue-400" },
  ".mdx":      { icon: FileText, color: "text-blue-400" },
  ".txt":      { icon: FileText, color: "text-gray-500" },
  ".log":      { icon: FileText, color: "text-gray-400" },
  ".csv":      { icon: FileSpreadsheet, color: "text-green-600" },
  ".pdf":      { icon: FileText, color: "text-red-500" },
  ".doc":      { icon: FileText, color: "text-blue-600" },
  ".docx":     { icon: FileText, color: "text-blue-600" },
  ".xls":      { icon: FileSpreadsheet, color: "text-green-600" },
  ".xlsx":     { icon: FileSpreadsheet, color: "text-green-600" },
  ".ppt":      { icon: FileText, color: "text-orange-500" },
  ".pptx":     { icon: FileText, color: "text-orange-500" },
  ".odt":      { icon: FileText, color: "text-blue-500" },
  ".ods":      { icon: FileSpreadsheet, color: "text-green-500" },
  ".odp":      { icon: FileText, color: "text-orange-400" },
  ".rtf":      { icon: FileText, color: "text-blue-400" },

  // Images
  ".png":  { icon: FileImage, color: "text-purple-500" },
  ".jpg":  { icon: FileImage, color: "text-green-500" },
  ".jpeg": { icon: FileImage, color: "text-green-500" },
  ".gif":  { icon: FileImage, color: "text-teal-500" },
  ".svg":  { icon: FileImage, color: "text-orange-400" },
  ".webp": { icon: FileImage, color: "text-blue-500" },
  ".ico":  { icon: FileImage, color: "text-yellow-500" },
  ".bmp":  { icon: FileImage, color: "text-pink-400" },
  ".avif": { icon: FileImage, color: "text-indigo-500" },

  // Video
  ".mp4":  { icon: FileVideo, color: "text-red-500" },
  ".webm": { icon: FileVideo, color: "text-blue-500" },
  ".avi":  { icon: FileVideo, color: "text-orange-500" },
  ".mov":  { icon: FileVideo, color: "text-gray-500" },
  ".mkv":  { icon: FileVideo, color: "text-purple-500" },
  ".flv":  { icon: FileVideo, color: "text-red-400" },

  // Audio
  ".mp3":  { icon: FileAudio, color: "text-green-500" },
  ".wav":  { icon: FileAudio, color: "text-blue-500" },
  ".ogg":  { icon: FileAudio, color: "text-orange-500" },
  ".flac": { icon: FileAudio, color: "text-yellow-500" },
  ".aac":  { icon: FileAudio, color: "text-purple-500" },
  ".m4a":  { icon: FileAudio, color: "text-pink-500" },

  // Archives
  ".zip":  { icon: FileArchive, color: "text-yellow-600" },
  ".tar":  { icon: FileArchive, color: "text-orange-600" },
  ".gz":   { icon: FileArchive, color: "text-red-500" },
  ".tgz":  { icon: FileArchive, color: "text-red-500" },
  ".bz2":  { icon: FileArchive, color: "text-purple-500" },
  ".xz":   { icon: FileArchive, color: "text-blue-500" },
  ".rar":  { icon: FileArchive, color: "text-green-600" },
  ".7z":   { icon: FileArchive, color: "text-gray-600" },

  // Security / keys
  ".pem":  { icon: FileLock, color: "text-red-500" },
  ".crt":  { icon: FileLock, color: "text-green-500" },
  ".key":  { icon: FileKey, color: "text-yellow-500" },
  ".pub":  { icon: FileKey, color: "text-green-500" },
  ".gpg":  { icon: FileLock, color: "text-gray-500" },

  // Build / project
  ".dockerfile": { icon: FileCode, color: "text-blue-500" },
  ".dockerignore": { icon: FileCog, color: "text-gray-400" },
  ".gitignore":  { icon: FileCog, color: "text-orange-400" },
  ".editorconfig": { icon: FileCog, color: "text-gray-400" },
  ".prettierrc": { icon: FileCog, color: "text-pink-400" },
  ".eslintrc":   { icon: FileCog, color: "text-purple-500" },

  // Fonts
  ".woff":  { icon: FileSignature, color: "text-red-400" },
  ".woff2": { icon: FileSignature, color: "text-red-400" },
  ".ttf":   { icon: FileSignature, color: "text-blue-400" },
  ".otf":   { icon: FileSignature, color: "text-blue-400" },
  ".eot":   { icon: FileSignature, color: "text-gray-400" },

  // Binary / executables
  ".exe":   { icon: File, color: "text-gray-500" },
  ".dll":   { icon: File, color: "text-gray-500" },
  ".so":    { icon: File, color: "text-gray-500" },
  ".dylib": { icon: File, color: "text-gray-500" },
  ".bin":   { icon: File, color: "text-gray-500" },
  ".dmg":   { icon: File, color: "text-gray-400" },
  ".iso":   { icon: File, color: "text-gray-400" },
  ".wasm":  { icon: FileCode, color: "text-purple-600" },
};

// Special filenames (case-insensitive)
const filenameMap: Record<string, FileIconInfo> = {
  "dockerfile":     { icon: FileCode, color: "text-blue-500" },
  "docker-compose.yml": { icon: FileCog, color: "text-blue-500" },
  "docker-compose.yaml": { icon: FileCog, color: "text-blue-500" },
  "makefile":       { icon: FileTerminal, color: "text-orange-500" },
  "cmakelists.txt": { icon: FileCog, color: "text-blue-600" },
  "license":        { icon: FileText, color: "text-yellow-500" },
  "readme.md":      { icon: FileText, color: "text-blue-500" },
  ".gitignore":     { icon: FileCog, color: "text-orange-400" },
  ".dockerignore":  { icon: FileCog, color: "text-blue-400" },
  ".env":           { icon: FileKey, color: "text-yellow-500" },
  ".env.local":     { icon: FileKey, color: "text-yellow-500" },
  ".env.production": { icon: FileKey, color: "text-yellow-500" },
  "go.mod":         { icon: FileCog, color: "text-cyan-600" },
  "go.sum":         { icon: FileLock, color: "text-cyan-500" },
  "package.json":   { icon: FileJson, color: "text-green-500" },
  "tsconfig.json":  { icon: FileJson, color: "text-blue-500" },
  "cargo.toml":     { icon: FileCog, color: "text-orange-700" },
  "cargo.lock":     { icon: FileLock, color: "text-orange-600" },
  "gemfile":        { icon: FileCog, color: "text-red-500" },
  "requirements.txt": { icon: FileText, color: "text-yellow-600" },
};

const defaultInfo: FileIconInfo = { icon: File, color: "text-muted-foreground" };

export function getFileIcon(
  name: string,
  isDir: boolean,
  isOpen?: boolean,
): LucideIcon {
  return getFileIconInfo(name, isDir, isOpen).icon;
}

export function getFileIconInfo(
  name: string,
  isDir: boolean,
  isOpen?: boolean,
): FileIconInfo {
  if (isDir) {
    return { icon: isOpen ? FolderOpen : Folder, color: "text-blue-500" };
  }

  // Check special filenames first
  const lower = name.toLowerCase();
  const byName = filenameMap[lower];
  if (byName) return byName;

  // Check extension
  const dotIdx = name.lastIndexOf(".");
  if (dotIdx >= 0) {
    const ext = name.slice(dotIdx).toLowerCase();
    const byExt = extensionMap[ext];
    if (byExt) return byExt;
  }

  return defaultInfo;
}
