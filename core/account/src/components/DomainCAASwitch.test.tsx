import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, expect, it, vi } from "vitest";
import type { Domain } from "@phpanel/core-shared/lib/types";
import type { DnsRecord } from "../lib/api/account";

const api = vi.hoisted(() => ({ setCAA: vi.fn() }));
const toast = vi.hoisted(() => ({ success: vi.fn(), error: vi.fn() }));

vi.mock("../lib/api/account", () => ({ domains: api }));
vi.mock("sonner", () => ({ toast }));

import { DomainCAASwitch } from "./DomainCAASwitch";

const domain = { id: "d1", name: "shop.test", caa_enabled: true } as Domain;

function caa(name: string, managed: boolean): DnsRecord {
  return {
    id: name + String(managed), zone_id: "z1", type: "CAA", name, content: '0 issue "letsencrypt.org"',
    ttl: 3600, priority: 0, comment: "", managed, created_at: "", updated_at: "",
  };
}

beforeEach(() => {
  vi.clearAllMocks();
});

it("names the issuers and turns the records off", async () => {
  const onChanged = vi.fn();
  api.setCAA.mockResolvedValue({ data: { ...domain, caa_enabled: false } });
  render(<DomainCAASwitch domain={domain} records={[caa("@", true)]} onChanged={onChanged} />);

  const toggle = screen.getByRole("switch", { name: "Restrict certificate issuers (CAA)" });
  expect(toggle).toBeChecked();
  expect(screen.getByText(/Let's Encrypt and ZeroSSL/)).toBeInTheDocument();

  await userEvent.setup().click(toggle);
  expect(api.setCAA).toHaveBeenCalledWith("d1", false);
  await waitFor(() => expect(toggle).not.toBeChecked());
  expect(onChanged).toHaveBeenCalled();
  expect(toast.success).toHaveBeenCalled();
});

it("puts the switch back when the save fails", async () => {
  api.setCAA.mockRejectedValue(new Error("Could not save the certificate issuer setting."));
  render(<DomainCAASwitch domain={domain} records={[]} onChanged={vi.fn()} />);
  const toggle = screen.getByRole("switch", { name: "Restrict certificate issuers (CAA)" });

  await userEvent.setup().click(toggle);
  await waitFor(() => expect(toast.error).toHaveBeenCalledWith("Could not save the certificate issuer setting."));
  expect(toggle).toBeChecked();
  expect(toggle).toBeEnabled();
});

it("says the domain's own CAA records are in use", () => {
  const { rerender } = render(<DomainCAASwitch domain={domain} records={[caa("@", true), caa("shop", false)]} onChanged={vi.fn()} />);
  expect(screen.queryByText(/own CAA records are in use/)).not.toBeInTheDocument();

  rerender(<DomainCAASwitch domain={domain} records={[caa("shop.test.", false)]} onChanged={vi.fn()} />);
  expect(screen.getByText(/own CAA records are in use/)).toBeInTheDocument();
});
