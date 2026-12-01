export interface FileInfo {
  name: string;
  path: string;
  size: number;
  mode: number;
  mod_time: string;
  is_dir: boolean;
  mime_type: string;
}

export interface FileContent {
  content: string;
  is_binary: boolean;
  size: number;
}

export interface Preferences {
  default_view: "list" | "grid";
  sort_by: "name" | "size" | "modified" | "type";
  sort_order: "asc" | "desc";
  show_hidden_files: boolean;
  editor_font_size: number;
  editor_word_wrap: boolean;
  editor_theme: "light" | "dark" | "auto";
  confirm_before_delete: boolean;
  default_compress_format: "zip" | "tar.gz";
}

export interface Connection {
  id: string;
  name: string;
  protocol: "local" | "sftp" | "ftp" | "webdav" | "cpanel" | "s3";
  host: string;
  port: number;
  username: string;
  password: string;
  root_path: string;
  use_tls: boolean;
  last_used: string;
}

export type ViewMode = "list" | "grid";
export type SortField = "name" | "size" | "modified" | "type";
export type SortDirection = "asc" | "desc";

export interface ClipboardState {
  action: "copy" | "cut";
  paths: string[];
}

export interface DirUsageEntry {
  name: string;
  path: string;
  is_dir: boolean;
  size: number;
}

export interface FileCapabilities {
  directory_usage: boolean;
}
