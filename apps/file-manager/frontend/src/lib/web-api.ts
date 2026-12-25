import { toast } from "sonner";
import i18n from "../i18n";
import type { FileManagerAPI, PreferencesAPI } from "./api";
import type { FileCapabilities, FileContent, FileInfo, Preferences, DirUsageEntry } from "./types";
import { redirectToPanel } from "./web-session";
import { sessionRequest } from "./csrf";
import { apiPath } from "./api-path";

function translateError(code: string): string {
  const key = `errors.${code}`;
  const translated = i18n.t(key);
  return translated === key ? code : translated;
}

async function fetchJSON<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, sessionRequest(init?.method || "GET", init));
  if (res.status === 401) {
    redirectToPanel();
    throw new Error(translateError("session_expired"));
  }
  if (!res.ok) {
    const text = await res.text();
    try {
      const json = JSON.parse(text);
      if (json.error === "account_changed") {
        // The page stays open so that unsaved work can still be copied.
        toast.error(translateError(json.error), { id: "account-changed", duration: Infinity });
      }
      if (json.error) throw new Error(translateError(json.error));
    } catch (e) {
      if (e instanceof Error && e.message !== text) throw e;
    }
    throw new Error(text || res.statusText);
  }
  return res.json();
}

function encodeFileContent(content: string): string {
  const bytes = new TextEncoder().encode(content);
  const chunks: string[] = [];
  // Avoid the argument limit when converting files near the preview cap.
  for (let offset = 0; offset < bytes.length; offset += 0x8000) {
    chunks.push(String.fromCharCode(...bytes.subarray(offset, offset + 0x8000)));
  }
  return btoa(chunks.join(""));
}

// Web API implementation. Session identity rides in the httpOnly
// cookie; API routes are always cookie-scoped.
export function createWebFileAPI(): FileManagerAPI {
  const base = apiPath("/api/files");

  return {
    isConnected: () => Promise.resolve(true),
    getCapabilities: () =>
      fetchJSON<FileCapabilities>(`${base}/capabilities`),
    connectLocal: () => Promise.resolve(),
    connectFTP: () => Promise.resolve(),
    connectWebDAV: () => Promise.resolve(),
    connectCPanel: () => Promise.resolve(),
    disconnect: async () => {
      await fetchJSON(apiPath("/api/session/logout"), { method: "POST" });
      redirectToPanel();
    },
    importFiles: () => Promise.reject(new Error("Not available in web mode")),
    listDirectory: (path, showHidden) =>
      fetchJSON<FileInfo[]>(
        `${base}/list?path=${encodeURIComponent(path)}&hidden=${showHidden}`,
      ),
    directoryUsage: async (path, signal) => {
      const resp = await fetchJSON<{ entries: DirUsageEntry[] }>(
        `${base}/directory-usage?path=${encodeURIComponent(path)}`,
        { signal },
      );
      return resp.entries ?? [];
    },
    getFileInfo: (path) =>
      fetchJSON<FileInfo>(
        `${base}/stat?path=${encodeURIComponent(path)}`,
      ),
    readFile: (path) =>
      fetchJSON<FileContent>(
        `${base}/read?path=${encodeURIComponent(path)}`,
      ),
    writeFile: (path, content) =>
      fetchJSON(`${base}/write`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ path, content: encodeFileContent(content), encoding: "base64" }),
      }),
    createFile: (path) =>
      fetchJSON(`${base}/write`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ path, content: "", create: true }),
      }),
    createDirectory: (path) =>
      fetchJSON(`${base}/mkdir`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ path }),
      }),
    delete: (path) =>
      fetchJSON(`${base}/delete`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ path }),
      }),
    deleteBulk: (paths) =>
      fetchJSON(`${base}/delete`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ paths }),
      }),
    move: (src, dst) =>
      fetchJSON(`${base}/move`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ from: src, to: dst }),
      }),
    // The move endpoint takes one {from, to} pair, so each file moves into
    // destDir under its own name, one request at a time, as on desktop.
    moveFiles: async (srcPaths, destDir) => {
      const dir = destDir.replace(/\/+$/, "");
      for (const src of srcPaths) {
        const name = src.replace(/\/+$/, "").split("/").pop() ?? src;
        await fetchJSON(`${base}/move`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({ from: src, to: `${dir}/${name}` }),
        });
      }
    },
    copy: (src, dst) =>
      fetchJSON(`${base}/copy`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ from: src, to: dst }),
      }),
    rename: (path, newName) =>
      fetchJSON(`${base}/rename`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ path, name: newName }),
      }),
    chmod: (path, mode) =>
      fetchJSON(`${base}/chmod`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ path, mode: mode.toString(8) }),
      }),
    compress: (paths, destPath, format) =>
      fetchJSON(`${base}/compress`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ paths, dest: destPath, format }),
      }),
    extract: (archivePath, destDir) =>
      fetchJSON(`${base}/extract`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ path: archivePath, dest: destDir }),
      }),
    search: (basePath, pattern) =>
      fetchJSON<FileInfo[]>(
        `${base}/search?path=${encodeURIComponent(basePath)}&q=${encodeURIComponent(pattern)}`,
      ),
  };
}

export function createWebPreferencesAPI(): PreferencesAPI {
  const base = apiPath("/api");

  return {
    getPreferences: () => fetchJSON<Preferences>(`${base}/preferences`),
    setPreferences: (prefs) =>
      fetchJSON(`${base}/preferences`, {
        method: "PUT",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(prefs),
      }),
  };
}
