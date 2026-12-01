import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vitest";
import { toast } from "sonner";
import i18n from "@phpanel/core-shared/i18n";

const api = vi.hoisted(() => ({
  getSpamPolicy: vi.fn(),
  updateSpamPolicy: vi.fn(),
}));

vi.mock("../../lib/api/account", () => ({
  mailSettings: {
    getSpamPolicy: api.getSpamPolicy,
    updateSpamPolicy: api.updateSpamPolicy,
  },
}));
vi.mock("sonner", () => ({ toast: { success: vi.fn(), error: vi.fn() } }));

import { SpamPolicyForm } from "./SpamPolicyForm";

const policy = {
  spam_filter_mode: "strict",
  spam_subject_prefix: "[JUNK]",
  spam_allowlist: ["trusted@example.com"],
  spam_blocklist: [],
  spam_score_threshold: 8.55,
};

beforeEach(() => {
  api.getSpamPolicy.mockReset();
  api.updateSpamPolicy.mockReset();
});

it("shows a failed spam-policy load in place of the form until it is retried", async () => {
  api.getSpamPolicy
    .mockRejectedValueOnce(new Error("network error"))
    .mockResolvedValueOnce({ data: policy });

  const user = userEvent.setup();
  render(<SpamPolicyForm />);

  const banner = await screen.findByRole("alert");
  expect(banner).toHaveTextContent("Could not load the spam filter");
  // The fields would hold defaults, not the stored policy, so they are not shown.
  expect(screen.queryByRole("button", { name: "Save spam filter" })).not.toBeInTheDocument();
  expect(screen.queryByLabelText("Subject prefix")).not.toBeInTheDocument();

  await user.click(within(banner).getByRole("button", { name: "Retry" }));

  expect(await screen.findByDisplayValue("trusted@example.com")).toBeInTheDocument();
  expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  expect(screen.getByLabelText("Spam score threshold")).toBeValid();
  expect(screen.getByRole("button", { name: "Save spam filter" })).toBeEnabled();
  expect(api.updateSpamPolicy).not.toHaveBeenCalled();
});

it("says that the policy is loading", async () => {
  api.getSpamPolicy.mockReturnValue(new Promise(() => {}));
  render(<SpamPolicyForm />);
  expect(await screen.findByRole("status")).toHaveTextContent("Loading...");
  expect(screen.queryByRole("button", { name: "Save spam filter" })).not.toBeInTheDocument();
  expect(screen.queryByLabelText("Subject prefix")).not.toBeInTheDocument();
});

it("announces a failed save and keeps what was typed", async () => {
  api.getSpamPolicy.mockResolvedValue({ data: policy });
  api.updateSpamPolicy.mockRejectedValue(new Error("Invalid sender in the blocklist"));

  const user = userEvent.setup();
  render(<SpamPolicyForm />);
  const blocklist = await screen.findByLabelText("Blocked senders (one address or domain per line)");
  await user.type(blocklist, "not a sender");
  await user.click(screen.getByRole("button", { name: "Save spam filter" }));

  const banner = await screen.findByRole("alert");
  expect(banner).toHaveTextContent("Invalid sender in the blocklist");
  // Retry reloads the stored policy, which would drop the edit.
  expect(within(banner).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
  expect(blocklist).toHaveValue("not a sender");
  expect(screen.getByRole("button", { name: "Save spam filter" })).toBeEnabled();
});

it("explains the score and the subject prefix", async () => {
  api.getSpamPolicy.mockResolvedValue({ data: policy });
  render(<SpamPolicyForm />);
  await screen.findByDisplayValue("trusted@example.com");
  expect(screen.getByLabelText("Spam score threshold")).toHaveAccessibleDescription(/A lower number is stricter/);
  expect(screen.getByLabelText("Subject prefix")).toHaveAccessibleDescription(/If you leave it empty, \[SPAM\] is used/);
});

it("saves the edited lists one entry per line", async () => {
  api.getSpamPolicy.mockResolvedValue({ data: policy });
  api.updateSpamPolicy.mockResolvedValue({ data: { ...policy, spam_blocklist: ["bad.example"] } });

  const user = userEvent.setup();
  render(<SpamPolicyForm />);
  const blocklist = await screen.findByLabelText("Blocked senders (one address or domain per line)");
  await user.type(blocklist, "  bad.example  {enter}{enter}");
  await user.click(screen.getByRole("button", { name: "Save spam filter" }));

  await waitFor(() => expect(api.updateSpamPolicy).toHaveBeenCalledWith({
    spam_filter_mode: "strict",
    spam_subject_prefix: "[JUNK]",
    spam_allowlist: ["trusted@example.com"],
    spam_blocklist: ["bad.example"],
    spam_score_threshold: 8.55,
  }));
  await waitFor(() => expect(toast.success).toHaveBeenCalledWith("Spam filter saved"));
});

it("keeps an unsaved draft when the panel language changes", async () => {
  api.getSpamPolicy.mockResolvedValue({ data: policy });
  const user = userEvent.setup();
  render(<SpamPolicyForm />);
  const prefix = await screen.findByDisplayValue("[JUNK]");
  await user.clear(prefix);
  await user.type(prefix, "DRAFT");

  try {
    await act(() => i18n.changeLanguage("ro"));
    expect(screen.getByDisplayValue("DRAFT")).toBeInTheDocument();
    expect(api.getSpamPolicy).toHaveBeenCalledTimes(1);
  } finally {
    await act(() => i18n.changeLanguage("en"));
  }
});
