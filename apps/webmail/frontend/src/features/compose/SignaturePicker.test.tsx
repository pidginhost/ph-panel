import { describe, it, expect, vi, beforeEach } from "vitest";
import { render, screen, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { useState, type ReactNode } from "react";

const callMock = vi.fn();
vi.mock("@/lib/rpc", () => ({
  call: (...args: unknown[]) => callMock(...args),
}));

import { SignaturePicker } from "./SignaturePicker";

function wrapper() {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={qc}>{children}</QueryClientProvider>
  );
}

const identities = [
  {
    id: "id-1",
    display_name: "First",
    from_email: "first@example.net",
    is_default: false,
  },
  {
    id: "id-default",
    display_name: "Default",
    from_email: "default@example.net",
    is_default: true,
  },
];

describe("SignaturePicker", () => {
  beforeEach(() => {
    callMock.mockReset();
    callMock.mockResolvedValue({ list: identities });
  });

  it("auto-selects the default identity when no identity is selected", async () => {
    const onChange = vi.fn();

    render(<SignaturePicker identityId={null} onChange={onChange} />, {
      wrapper: wrapper(),
    });

    await waitFor(() => expect(onChange).toHaveBeenCalledWith("id-default"));
    expect(onChange).toHaveBeenCalledTimes(1);
  });

  it("sets a missing selection once without looping", async () => {
    const onChange = vi.fn();

    function StatefulPicker() {
      const [identityId, setIdentityId] = useState<string | null>(null);
      return (
        <SignaturePicker
          identityId={identityId}
          onChange={(next) => {
            onChange(next);
            setIdentityId(next);
          }}
        />
      );
    }

    render(<StatefulPicker />, { wrapper: wrapper() });

    await waitFor(() =>
      expect(screen.getByLabelText("From identity")).toHaveValue("id-default"),
    );
    expect(onChange).toHaveBeenCalledTimes(1);
  });

  it("does not clobber a hydrated draft identity", async () => {
    const onChange = vi.fn();

    render(<SignaturePicker identityId="id-1" onChange={onChange} />, {
      wrapper: wrapper(),
    });

    await waitFor(() =>
      expect(screen.getByLabelText("From identity")).toHaveValue("id-1"),
    );
    expect(onChange).not.toHaveBeenCalled();
  });
});
