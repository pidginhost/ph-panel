import type { FileManagerAPI, PreferencesAPI, ConnectionsAPI } from "./api";
import { callService } from "./runtime";

export const desktopFileAPI: FileManagerAPI = {
  isConnected: () => callService("FileService.IsConnected"),
  getCapabilities: () => Promise.resolve({ directory_usage: false }),
  connectLocal: (rootPath) => callService("FileService.ConnectLocal", rootPath),
  connectFTP: (host, port, username, password, rootPath, useTLS) =>
    callService("FileService.ConnectFTP", host, port, username, password, rootPath, useTLS),
  connectWebDAV: (url, username, password, rootPath) =>
    callService("FileService.ConnectWebDAV", url, username, password, rootPath),
  connectCPanel: (host, port, username, token, rootPath) =>
    callService("FileService.ConnectCPanel", host, port, username, token, rootPath),
  disconnect: () => callService("FileService.Disconnect"),
  importFiles: (srcPaths, destDir) =>
    callService("FileService.ImportFiles", srcPaths, destDir),
  directoryUsage: () => Promise.reject(new Error("Directory usage not available in desktop mode")),
  listDirectory: (path, showHidden) =>
    callService("FileService.ListDirectory", path, showHidden),
  getFileInfo: (path) => callService("FileService.GetFileInfo", path),
  readFile: (path) => callService("FileService.ReadFile", path),
  writeFile: (path, content) =>
    callService("FileService.WriteFile", path, content),
  createFile: (path) => callService("FileService.CreateFile", path),
  createDirectory: (path) => callService("FileService.CreateDirectory", path),
  delete: (path) => callService("FileService.Delete", path),
  deleteBulk: (paths) => callService("FileService.DeleteBulk", paths),
  move: (src, dst) => callService("FileService.Move", src, dst),
  moveFiles: (srcPaths, destDir) =>
    callService("FileService.MoveFiles", srcPaths, destDir),
  copy: (src, dst) => callService("FileService.Copy", src, dst),
  rename: (path, newName) => callService("FileService.Rename", path, newName),
  chmod: (path, mode) => callService("FileService.Chmod", path, mode),
  compress: (paths, destPath, format) =>
    callService("FileService.Compress", paths, destPath, format),
  extract: (archivePath, destDir) =>
    callService("FileService.Extract", archivePath, destDir),
  search: (basePath, pattern) =>
    callService("FileService.Search", basePath, pattern),
};

export const desktopPreferencesAPI: PreferencesAPI = {
  getPreferences: () => callService("PreferenceService.GetPreferences"),
  setPreferences: (prefs) =>
    callService("PreferenceService.SetPreferences", prefs),
};

export const desktopConnectionsAPI: ConnectionsAPI = {
  listConnections: () => callService("ConnectionService.ListConnections"),
  getConnection: (id) => callService("ConnectionService.GetConnection", id),
  saveConnection: (conn) => callService("ConnectionService.SaveConnection", conn),
  deleteConnection: (id) => callService("ConnectionService.DeleteConnection", id),
  testConnection: (conn) => callService("ConnectionService.TestConnection", conn),
  browseDirectory: () => callService("ConnectionService.BrowseDirectory"),
};
