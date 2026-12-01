import type {
  FileInfo,
  FileContent,
  Preferences,
  Connection,
  DirUsageEntry,
  FileCapabilities,
} from "./types";

export interface FileManagerAPI {
  isConnected(): Promise<boolean>;
  getCapabilities(): Promise<FileCapabilities>;
  connectLocal(rootPath: string): Promise<void>;
  connectFTP(
    host: string,
    port: number,
    username: string,
    password: string,
    rootPath: string,
    useTLS: boolean,
  ): Promise<void>;
  connectWebDAV(
    url: string,
    username: string,
    password: string,
    rootPath: string,
  ): Promise<void>;
  connectCPanel(
    host: string,
    port: number,
    username: string,
    token: string,
    rootPath: string,
  ): Promise<void>;
  disconnect(): Promise<void>;
  importFiles(srcPaths: string[], destDir: string): Promise<void>;
  listDirectory(path: string, showHidden: boolean): Promise<FileInfo[]>;
  directoryUsage(path: string, signal?: AbortSignal): Promise<DirUsageEntry[]>;
  getFileInfo(path: string): Promise<FileInfo>;
  readFile(path: string): Promise<FileContent>;
  writeFile(path: string, content: string): Promise<void>;
  createFile(path: string): Promise<void>;
  createDirectory(path: string): Promise<void>;
  delete(path: string): Promise<void>;
  deleteBulk(paths: string[]): Promise<void>;
  move(src: string, dst: string): Promise<void>;
  moveFiles(srcPaths: string[], destDir: string): Promise<void>;
  copy(src: string, dst: string): Promise<void>;
  rename(path: string, newName: string): Promise<void>;
  chmod(path: string, mode: number): Promise<void>;
  compress(
    paths: string[],
    destPath: string,
    format: string,
  ): Promise<void>;
  extract(archivePath: string, destDir: string): Promise<void>;
  search(basePath: string, pattern: string): Promise<FileInfo[]>;
}

export interface PreferencesAPI {
  getPreferences(): Promise<Preferences>;
  setPreferences(prefs: Preferences): Promise<void>;
}

export interface ConnectionsAPI {
  listConnections(): Promise<Connection[]>;
  getConnection(id: string): Promise<Connection>;
  saveConnection(conn: Connection): Promise<Connection>;
  deleteConnection(id: string): Promise<void>;
  testConnection(conn: Connection): Promise<void>;
  browseDirectory?(): Promise<string>;
}
