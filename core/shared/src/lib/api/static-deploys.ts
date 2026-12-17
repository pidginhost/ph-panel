import { sha256 } from "@noble/hashes/sha2.js";
import { bytesToHex } from "@noble/hashes/utils.js";
import { ApiError, retryAfterSeconds, translateError } from "./client";

export interface SiteLimits {
  archive_bytes: number;
  slice_bytes: number;
  extracted_bytes: number;
  entries: number;
}

export interface DeployTicket {
  id: string;
  ticket: string;
  upload_url: string;
  expires_at: string;
  limits: SiteLimits;
}

export interface DeployFailure {
  code: string;
  message: string;
  line: number;
}

export interface DeployState {
  id: string;
  state: "pending" | "uploading" | "applying" | "active" | "failed" | "expired" | "kept" | "removed";
  received_bytes: number;
  notices: string[];
  skipped: number;
  error: DeployFailure | null;
}

function wait(seconds: number, signal?: AbortSignal) {
  return new Promise<void>((resolve, reject) => {
    signal?.throwIfAborted();
    function cancel() {
      clearTimeout(timer);
      reject(signal?.reason);
    }
    const timer = setTimeout(() => {
      signal?.removeEventListener("abort", cancel);
      resolve();
    }, seconds * 1000);
    signal?.addEventListener("abort", cancel, { once: true });
  });
}

function failure(code: string, status = 0) {
  return new ApiError(translateError(code), code, status);
}

// The ticket replaces the browser session. Never send cookies or follow redirects.
export async function uploadStaticDeploy(
  deploy: DeployTicket,
  file: File,
  { onProgress, signal }: { onProgress?: (bytes: number) => void; signal?: AbortSignal } = {},
): Promise<DeployState> {
  const size = Math.min(8 * 2 ** 20, deploy.limits.slice_bytes);
  if (!file.size || !Number.isSafeInteger(size) || size <= 0) throw failure("invalid_content_range");
  if (file.size > deploy.limits.archive_bytes) throw failure("archive_too_large");
  const base = "/api/static-deploys/" + encodeURIComponent(deploy.id);
  if (deploy.upload_url !== base) throw failure("invalid_ticket");

  async function send<T>(
    suffix: string,
    method: string,
    body?: BodyInit,
    headers?: Record<string, string>,
  ): Promise<T> {
    for (let attempt = 0; ; attempt++) {
      signal?.throwIfAborted();
      const response = await fetch(base + suffix, {
        method,
        body,
        signal,
        credentials: "omit",
        redirect: "error",
        cache: "no-store",
        headers: { Authorization: "Bearer " + deploy.ticket, ...headers },
      });
      if (response.status === 429 && attempt < 4) {
        await wait(retryAfterSeconds(response.headers.get("Retry-After")) ?? 2, signal);
        continue;
      }
      const result = await response.json();
      if (!response.ok || !result.data) throw failure(result.error || "archive_upload_failed", response.status);
      return result.data;
    }
  }

  const digest = sha256.create();
  let stalled = 0;
  for (let start = 0; start < file.size;) {
    signal?.throwIfAborted();
    const end = Math.min(start + size, file.size);
    const part = new Uint8Array(await file.slice(start, end).arrayBuffer());
    let received: number;
    try {
      const result = await send<{ received_bytes: number }>("/archive", "PUT", part, {
        "Content-Type": "application/octet-stream",
        "Content-Range": `bytes ${start}-${end - 1}/${file.size}`,
      });
      received = result.received_bytes;
    } catch (error) {
      signal?.throwIfAborted();
      if (error instanceof ApiError && error.status < 500 && error.code !== "archive_range_gap") throw error;
      // The reply may have been lost after the server stored part or all of this slice.
      received = (await send<DeployState>("", "GET")).received_bytes;
    }
    if (!Number.isSafeInteger(received) || received < start || received > end) throw failure("archive_range_gap");
    if (received === start) {
      if (++stalled > 3) throw failure("archive_upload_failed");
      await wait(stalled, signal);
      continue;
    }
    stalled = 0;
    digest.update(part.subarray(0, received - start));
    start = received;
    onProgress?.(start);
  }
  const body = JSON.stringify({ sha256: bytesToHex(digest.digest()) });
  const finish = () => send<DeployState>("/finish", "POST", body, { "Content-Type": "application/json" });
  try {
    return await finish();
  } catch (error) {
    signal?.throwIfAborted();
    if (error instanceof ApiError && error.status < 500) throw error;
    return finish(); // idempotent for the same checksum
  }
}
