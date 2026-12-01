/**
 * UploadSource tests.
 *
 * The uploader exists so an operator can migrate from a cPanel host the panel
 * cannot reach. Its whole value is surviving a dropped connection on a
 * multi-gigabyte archive, so the assertions are about slicing, resuming from
 * what the node actually holds, and never claiming a completion it did not get.
 */

import { describe, expect, it, vi, beforeEach, afterEach } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { UploadSource } from "@phpanel/core-shared/components/cpanel/UploadSource";
import { ApiError } from "@phpanel/core-shared/lib/api/client";

const archiveOffset = vi.fn();
const uploadArchiveRange = vi.fn();
const onUploaded = vi.fn();

function archive(bytes: number): File {
  return new File([new Uint8Array(bytes)], "cpmove-bob.tar.gz", { type: "application/gzip" });
}

async function choose(user: ReturnType<typeof userEvent.setup>, file: File) {
  await user.upload(screen.getByLabelText(/archive/i), file);
}

beforeEach(() => {
  archiveOffset.mockReset().mockResolvedValue({ offset: 0, total: 0 });
  uploadArchiveRange.mockReset();
  onUploaded.mockReset();
});

afterEach(() => {
  vi.useRealTimers();
});

const accept = async (_id: string, _slice: Blob, range: { end: number; total: number }) => ({
  offset: range.end,
  total: range.total,
});

function rateLimited(retryAfter?: number) {
  return new ApiError("rate limit exceeded", "rate limit exceeded", 429, retryAfter);
}

async function elapse(ms: number) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

function renderUploader(sliceBytes = 100) {
  return render(
    <UploadSource
      jobId="88888888-0000-4000-8000-000000000001"
      api={{ archiveOffset, uploadArchiveRange }}
      sliceBytes={sliceBytes}
      onUploaded={onUploaded}
    />,
  );
}

describe("UploadSource", () => {
  it("confirms the final slice when an interrupted request left all bytes on the node", async () => {
    const user = userEvent.setup();
    archiveOffset.mockResolvedValue({ offset: 250, total: 250 });
    uploadArchiveRange.mockImplementation(async (_id, _slice, range) => ({ offset: range.end, total: range.total }));
    renderUploader();
    await choose(user, archive(250));
    await user.click(screen.getByRole("button", { name: /upload/i }));
    await waitFor(() => expect(onUploaded).toHaveBeenCalled());
    expect(uploadArchiveRange.mock.calls.map(([, , r]) => [r.start, r.end])).toEqual([[150, 250]]);
  });

  it("stops sending further slices after unmount", async () => {
    const user = userEvent.setup();
    let finish!: (value: { offset: number; total: number }) => void;
    uploadArchiveRange.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    const { unmount } = renderUploader();
    await choose(user, archive(250));
    await user.click(screen.getByRole("button", { name: /upload/i }));
    unmount();
    finish({ offset: 100, total: 250 });
    await Promise.resolve();
    expect(uploadArchiveRange).toHaveBeenCalledTimes(1);
    expect(onUploaded).not.toHaveBeenCalled();
  });
  it.each([
    { offset: 300, total: 300 },
    { offset: 100, total: 300 },
    { offset: -1, total: 250 },
    { offset: 251, total: 250 },
  ])("rejects incompatible staged state %j", async (staged) => {
    const user = userEvent.setup();
    archiveOffset.mockResolvedValue(staged);
    renderUploader();
    await choose(user, archive(250));
    await user.click(screen.getByRole("button", { name: /upload/i }));
    expect(await screen.findByRole("alert")).toBeInTheDocument();
    expect(uploadArchiveRange).not.toHaveBeenCalled();
    expect(onUploaded).not.toHaveBeenCalled();
  });

  it.each([
    { offset: 0, total: 250 },
    { offset: 300, total: 250 },
    { offset: 100, total: 300 },
  ])("rejects invalid acknowledgement %j", async (progress) => {
    const user = userEvent.setup();
    uploadArchiveRange.mockResolvedValue(progress);
    renderUploader();
    await choose(user, archive(250));
    await user.click(screen.getByRole("button", { name: /upload/i }));
    expect(await screen.findByRole("alert")).toBeInTheDocument();
    expect(uploadArchiveRange).toHaveBeenCalledTimes(1);
    expect(onUploaded).not.toHaveBeenCalled();
  });

  it("keeps the chosen file fixed while uploading", async () => {
    const user = userEvent.setup();
    uploadArchiveRange.mockReturnValue(new Promise(() => {}));
    renderUploader();
    await choose(user, archive(250));
    await user.click(screen.getByRole("button", { name: /upload/i }));
    expect(screen.getByLabelText(/archive/i)).toBeDisabled();
  });

  it("slices the archive rather than sending it in one request", async () => {
    const user = userEvent.setup();
    uploadArchiveRange.mockImplementation(async (_id, _slice, range) => ({
      offset: range.end,
      total: range.total,
    }));
    renderUploader(100);

    await choose(user, archive(250));
    await user.click(screen.getByRole("button", { name: /upload/i }));

    await waitFor(() => expect(onUploaded).toHaveBeenCalled());
    const ranges = uploadArchiveRange.mock.calls.map(([, , r]) => [r.start, r.end]);
    expect(ranges).toEqual([
      [0, 100],
      [100, 200],
      [200, 250],
    ]);
    for (const [, slice] of uploadArchiveRange.mock.calls) {
      expect(slice.size).toBeLessThanOrEqual(100);
    }
  });

  it("refuses a file that is not the archive already partly uploaded", async () => {
    const user = userEvent.setup();
    archiveOffset.mockResolvedValue({ offset: 100, total: 999 });
    renderUploader(100);

    await choose(user, archive(250));
    await user.click(screen.getByRole("button", { name: /upload/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "The selected file does not match the staged archive. Select the original archive.",
    );
    expect(uploadArchiveRange).not.toHaveBeenCalled();
  });

  it("resumes from the offset the node reports rather than from zero", async () => {
    // The node is the only thing that knows what it actually holds. Starting
    // over would re-send gigabytes an operator already paid for once.
    const user = userEvent.setup();
    archiveOffset.mockResolvedValue({ offset: 200, total: 250 });
    uploadArchiveRange.mockImplementation(async (_id, _slice, range) => ({
      offset: range.end,
      total: range.total,
    }));
    renderUploader(100);

    await choose(user, archive(250));
    await user.click(screen.getByRole("button", { name: /upload/i }));

    await waitFor(() => expect(onUploaded).toHaveBeenCalled());
    expect(uploadArchiveRange.mock.calls.map(([, , r]) => [r.start, r.end])).toEqual([[200, 250]]);
  });

  it("retries from the node's offset after a failed slice", async () => {
    const user = userEvent.setup();
    archiveOffset.mockResolvedValueOnce({ offset: 0, total: 0 });
    uploadArchiveRange
      .mockImplementationOnce(async (_id, _slice, range) => ({ offset: range.end, total: range.total }))
      .mockImplementationOnce(async () => {
        throw new Error("connection reset");
      });
    renderUploader(100);

    await choose(user, archive(250));
    await user.click(screen.getByRole("button", { name: /upload/i }));

    await waitFor(() => {
      expect(screen.getByRole("alert")).toHaveTextContent(/connection reset/i);
    });
    expect(onUploaded).not.toHaveBeenCalled();

    // Resuming asks the node where it got to instead of trusting the counter
    // the failed attempt left behind.
    archiveOffset.mockResolvedValue({ offset: 100, total: 250 });
    uploadArchiveRange.mockImplementation(async (_id, _slice, range) => ({
      offset: range.end,
      total: range.total,
    }));
    await user.click(screen.getByRole("button", { name: /resume/i }));

    await waitFor(() => expect(onUploaded).toHaveBeenCalled());
    const resumed = uploadArchiveRange.mock.calls.slice(2).map(([, , r]) => [r.start, r.end]);
    expect(resumed).toEqual([
      [100, 200],
      [200, 250],
    ]);
  });

  it("reports progress as it goes", async () => {
    const user = userEvent.setup();
    uploadArchiveRange.mockImplementation(async (_id, _slice, range) => ({
      offset: range.end,
      total: range.total,
    }));
    renderUploader(100);

    await choose(user, archive(200));
    await user.click(screen.getByRole("button", { name: /upload/i }));

    // Asserted on the counter an operator reads rather than on the progress
    // element's internals, which Radix owns and does not expose as aria-valuenow.
    await waitFor(() => {
      expect(screen.getByText("200 B of 200 B (100%)")).toBeInTheDocument();
    });
    expect(screen.getByRole("progressbar", { name: "Upload progress" })).toBeInTheDocument();
    expect(await screen.findByRole("status")).toHaveTextContent(/has the archive/i);
  });

  it("waits out a rate limit and resumes from the node's offset", async () => {
    // A multi-gigabyte archive is thousands of slices, so a refusal partway
    // through is ordinary. Stopping there would leave the operator clicking
    // Resume for every minute of the upload.
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    archiveOffset
      .mockResolvedValueOnce({ offset: 0, total: 0 })
      .mockResolvedValue({ offset: 100, total: 250 });
    uploadArchiveRange.mockRejectedValueOnce(rateLimited(7)).mockImplementation(accept);
    renderUploader(100);

    await choose(user, archive(250));
    await user.click(screen.getByRole("button", { name: /upload/i }));
    await waitFor(() => expect(uploadArchiveRange).toHaveBeenCalledTimes(1));

    await elapse(6_000);
    expect(uploadArchiveRange).toHaveBeenCalledTimes(1);
    expect(archiveOffset).toHaveBeenCalledTimes(1);

    await elapse(2_000);
    await waitFor(() => expect(onUploaded).toHaveBeenCalled());
    // The restart point is what the node reports after the wait, not where
    // the refused slice began.
    expect(uploadArchiveRange.mock.calls.map(([, , r]) => [r.start, r.end])).toEqual([
      [0, 100],
      [100, 200],
      [200, 250],
    ]);
    expect(archiveOffset).toHaveBeenCalledTimes(2);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("retries a slice the job runner had locked", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    uploadArchiveRange
      .mockRejectedValueOnce(new ApiError("busy", "archive_upload_busy", 409))
      .mockImplementation(accept);
    renderUploader(100);

    await choose(user, archive(150));
    await user.click(screen.getByRole("button", { name: /upload/i }));
    await waitFor(() => expect(uploadArchiveRange).toHaveBeenCalledTimes(1));
    await elapse(1_500);

    await waitFor(() => expect(onUploaded).toHaveBeenCalled());
    expect(uploadArchiveRange.mock.calls.map(([, , r]) => [r.start, r.end])).toEqual([
      [0, 100],
      [0, 100],
      [100, 150],
    ]);
  });

  it.each([false, true])("waits out a refused offset read (after slice refusal: %s)", async (afterSlice) => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    if (afterSlice) {
      archiveOffset.mockResolvedValueOnce({ offset: 0, total: 0 });
      uploadArchiveRange.mockRejectedValueOnce(rateLimited(1));
    }
    archiveOffset.mockRejectedValueOnce(rateLimited(2)).mockResolvedValue({ offset: 100, total: 150 });
    uploadArchiveRange.mockImplementation(accept);
    renderUploader(100);

    await choose(user, archive(150));
    await user.click(screen.getByRole("button", { name: /upload/i }));
    if (afterSlice) await elapse(1_000);
    await elapse(1_000);
    expect(uploadArchiveRange).toHaveBeenCalledTimes(afterSlice ? 1 : 0);
    expect(onUploaded).not.toHaveBeenCalled();
    await elapse(1_500);

    await waitFor(() => expect(onUploaded).toHaveBeenCalledTimes(1));
    expect(uploadArchiveRange.mock.lastCall?.[2]).toEqual({ start: 100, end: 150, total: 150 });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("bounds refusals across offset reads and slice writes", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    archiveOffset.mockResolvedValueOnce({ offset: 0, total: 0 }).mockRejectedValue(rateLimited(1));
    uploadArchiveRange.mockRejectedValue(rateLimited(1));
    renderUploader(100);

    await choose(user, archive(150));
    await user.click(screen.getByRole("button", { name: /upload/i }));
    for (let i = 0; i < 10; i++) await elapse(1_000);

    expect(await screen.findByRole("alert")).toHaveTextContent(/rate limit/i);
    expect(archiveOffset).toHaveBeenCalledTimes(6);
    expect(uploadArchiveRange).toHaveBeenCalledTimes(1);
    expect(onUploaded).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: /resume/i })).toBeEnabled();
  });

  it("stops retrying offset reads after leaving the upload page", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    archiveOffset.mockRejectedValue(rateLimited(1));
    const view = renderUploader(100);

    await choose(user, archive(150));
    await user.click(screen.getByRole("button", { name: /upload/i }));
    expect(archiveOffset).toHaveBeenCalledTimes(1);
    view.unmount();
    await elapse(2_000);

    expect(archiveOffset).toHaveBeenCalledTimes(1);
    expect(uploadArchiveRange).not.toHaveBeenCalled();
    expect(onUploaded).not.toHaveBeenCalled();
  });

  it("stops retrying a slice that keeps being refused", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    uploadArchiveRange.mockRejectedValue(rateLimited(1));
    renderUploader(100);

    await choose(user, archive(250));
    await user.click(screen.getByRole("button", { name: /upload/i }));
    for (let i = 0; i < 10; i++) await elapse(1_000);

    expect(await screen.findByRole("alert")).toHaveTextContent(/rate limit/i);
    expect(uploadArchiveRange).toHaveBeenCalledTimes(6);
    expect(onUploaded).not.toHaveBeenCalled();
    expect(screen.getByRole("button", { name: /resume/i })).toBeEnabled();
  });

  it("does not wait on errors that are not refusals", async () => {
    uploadArchiveRange.mockRejectedValue(new ApiError("bad range", "invalid_content_range", 400));
    const user = userEvent.setup();
    renderUploader(100);

    await choose(user, archive(250));
    await user.click(screen.getByRole("button", { name: /upload/i }));

    expect(await screen.findByRole("alert")).toHaveTextContent(/bad range/i);
    expect(uploadArchiveRange).toHaveBeenCalledTimes(1);
  });

  it("shows sizes in units an operator can read", async () => {
    const user = userEvent.setup();
    uploadArchiveRange.mockReturnValue(new Promise(() => {}));
    renderUploader(1 << 20);

    await choose(user, archive(3 << 20));
    await user.click(screen.getByRole("button", { name: /upload/i }));

    expect(await screen.findByText("0 B of 3 MB (0%)")).toBeInTheDocument();
  });

  // A multi-gigabyte archive is thousands of requests, so one of them failing
  // on the way is ordinary and must not stop an unattended upload.
  it.each([
    ["a dropped connection", () => new TypeError("Failed to fetch")],
    ["a gateway error", () => new ApiError("Bad Gateway", "", 502)],
    ["a range gap", () => new ApiError("archive_range_gap", "archive_range_gap", 409)],
  ])("carries on by itself after %s", async (_name, failure) => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
    archiveOffset
      .mockResolvedValueOnce({ offset: 0, total: 0 })
      .mockResolvedValue({ offset: 100, total: 250 });
    uploadArchiveRange
      .mockImplementationOnce(accept)
      .mockRejectedValueOnce(failure())
      .mockImplementation(accept);
    renderUploader(100);

    await choose(user, archive(250));
    await user.click(screen.getByRole("button", { name: /upload/i }));
    await waitFor(() => expect(uploadArchiveRange).toHaveBeenCalledTimes(2));
    await elapse(1_500);

    await waitFor(() => expect(onUploaded).toHaveBeenCalled());
    expect(uploadArchiveRange.mock.calls.map(([, , r]) => [r.start, r.end])).toEqual([
      [0, 100],
      [100, 200],
      [100, 200],
      [200, 250],
    ]);
    expect(archiveOffset).toHaveBeenCalledTimes(2);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("asks before a reload while the archive is uploading", async () => {
    const user = userEvent.setup();
    let finish!: () => void;
    uploadArchiveRange.mockImplementationOnce(
      () => new Promise((resolve) => { finish = () => resolve({ offset: 100, total: 100 }); }),
    );
    renderUploader(100);

    await choose(user, archive(100));
    await user.click(screen.getByRole("button", { name: /upload/i }));
    await waitFor(() => expect(uploadArchiveRange).toHaveBeenCalledTimes(1));

    const during = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(during);
    expect(during.defaultPrevented).toBe(true);

    await act(async () => { finish(); });
    expect(await screen.findByText(/has the archive/i)).toBeInTheDocument();

    const after = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(after);
    expect(after.defaultPrevented).toBe(false);
  });

  it("refuses an empty file instead of opening a zero byte upload", async () => {
    const user = userEvent.setup();
    renderUploader(100);

    await choose(user, archive(0));

    expect(screen.getByRole("button", { name: /upload/i })).toBeDisabled();
    expect(uploadArchiveRange).not.toHaveBeenCalled();
  });
});
