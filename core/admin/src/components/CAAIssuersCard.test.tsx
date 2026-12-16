import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vitest";
import { ApiError } from "@phpanel/core-shared/lib/api/client";

const api = vi.hoisted(() => ({ caaIssuers: vi.fn(), saveCAAIssuers: vi.fn() }));
const toast = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn() }));

vi.mock("../lib/api/admin", () => ({ dns: api }));
vi.mock("sonner", () => ({ toast }));

import { CAAIssuersCard } from "./CAAIssuersCard";

const defaults = ["letsencrypt.org", "sectigo.com"];

beforeEach(() => {
  vi.clearAllMocks();
});

it("shows the built-in issuers and saves the extra ones, one per line", async () => {
  api.caaIssuers.mockResolvedValue({ data: { issuers: ["ca.example.net"], defaults } });
  api.saveCAAIssuers.mockResolvedValue({ data: { issuers: ["ca.example.net", "ca2.example.net"], defaults } });
  const user = userEvent.setup();
  render(<CAAIssuersCard />);

  const field = await screen.findByRole("textbox", { name: "Extra certificate issuers" });
  await waitFor(() => expect(field).toHaveValue("ca.example.net"));
  expect(screen.getByText(/letsencrypt\.org, sectigo\.com/)).toBeInTheDocument();

  await user.type(field, "\n CA2.example.net \n\n");
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect(api.saveCAAIssuers).toHaveBeenCalledWith(["ca.example.net", "CA2.example.net"]);
  await waitFor(() => expect(field).toHaveValue("ca.example.net\nca2.example.net"));
  expect(toast.success).toHaveBeenCalled();
});

it("shows a refused list under the field and keeps the edit", async () => {
  api.caaIssuers.mockResolvedValue({ data: { issuers: [], defaults } });
  api.saveCAAIssuers.mockRejectedValue(new ApiError("Enter certificate authority domain names: \"not a domain\"", "invalid_caa_issuers", 400));
  const user = userEvent.setup();
  render(<CAAIssuersCard />);

  const field = await screen.findByRole("textbox", { name: "Extra certificate issuers" });
  await user.type(field, "not a domain");
  await user.click(screen.getByRole("button", { name: "Save" }));

  expect(await screen.findByText(/Enter certificate authority domain names/)).toBeInTheDocument();
  expect(field).toHaveAttribute("aria-invalid", "true");
  expect(field).toHaveValue("not a domain");
  expect(toast.error).not.toHaveBeenCalled();
});

it("offers a retry when the list cannot be read", async () => {
  api.caaIssuers.mockRejectedValueOnce(new Error("The server did not answer")).mockResolvedValue({ data: { issuers: [], defaults } });
  const user = userEvent.setup();
  render(<CAAIssuersCard />);

  await user.click(await screen.findByRole("button", { name: /retry/i }));
  expect(await screen.findByRole("textbox", { name: "Extra certificate issuers" })).toBeInTheDocument();
});

it("protects the submitted list while the save is pending", async () => {
  api.caaIssuers.mockResolvedValue({ data: { issuers: [], defaults } });
  let finish!: () => void;
  api.saveCAAIssuers.mockReturnValue(new Promise((resolve) => {
    finish = () => resolve({ data: { issuers: ["ca.example.net"], defaults } });
  }));
  const user = userEvent.setup();
  render(<CAAIssuersCard />);
  const field = await screen.findByRole("textbox", { name: "Extra certificate issuers" });
  await user.type(field, "ca.example.net");
  await user.click(screen.getByRole("button", { name: "Save" }));
  expect(field).toBeDisabled();
  finish();
  await waitFor(() => expect(field).toBeEnabled());
});
