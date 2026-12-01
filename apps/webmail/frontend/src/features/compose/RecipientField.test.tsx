import { type KeyboardEventHandler, useState } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";

// RecipientField pulls the cached contact list for autocomplete; stub the
// RPC layer. Default resolves to an empty book (no suggestions); tests that
// exercise autocomplete seed a contact via callMock.
const callMock = vi.hoisted(() =>
  vi.fn(async (): Promise<{ list: unknown[] }> => ({ list: [] })),
);
vi.mock("@/lib/rpc", () => ({ call: callMock }));

import { RecipientField } from "./RecipientField";

interface RenderOptions {
  initialValues?: string[];
  onValues?: (values: string[]) => void;
  onParentKeyDown?: KeyboardEventHandler<HTMLDivElement>;
  client?: QueryClient;
}

function testQueryClient() {
  return new QueryClient({ defaultOptions: { queries: { retry: false } } });
}

beforeEach(() => {
  callMock.mockReset();
  callMock.mockResolvedValue({ list: [] });
});

function renderRecipientField(options: RenderOptions = {}) {
  const {
    initialValues = [],
    onValues = vi.fn(),
    onParentKeyDown,
    client = testQueryClient(),
  } = options;
  function Harness() {
    const [values, setValues] = useState<string[]>(initialValues);
    const field = (
      <RecipientField
        label="To"
        values={values}
        onChange={(next) => {
          onValues(next);
          setValues(next);
        }}
      />
    );
    if (onParentKeyDown) {
      return <div onKeyDown={onParentKeyDown}>{field}</div>;
    }
    return field;
  }
  return render(
    <QueryClientProvider client={client}>
      <Harness />
    </QueryClientProvider>,
  );
}

function renderThreeRecipientFields() {
  const client = testQueryClient();
  function Harness() {
    const [to, setTo] = useState<string[]>([]);
    const [cc, setCc] = useState<string[]>([]);
    const [bcc, setBcc] = useState<string[]>([]);
    return (
      <>
        <RecipientField label="To" values={to} onChange={setTo} />
        <RecipientField label="Cc" values={cc} onChange={setCc} />
        <RecipientField label="Bcc" values={bcc} onChange={setBcc} />
      </>
    );
  }
  return render(
    <QueryClientProvider client={client}>
      <Harness />
    </QueryClientProvider>,
  );
}

describe("RecipientField", () => {
  it("commits the draft on Enter", async () => {
    const user = userEvent.setup();
    const onValues = vi.fn();
    renderRecipientField({ onValues });

    const input = screen.getByLabelText("To");
    await user.click(input);
    await user.type(input, "alice@example.org");
    await user.keyboard("{Enter}");

    expect(onValues).toHaveBeenCalledWith(["alice@example.org"]);
    expect(screen.getByLabelText(/Remove alice@example.org/i)).toBeVisible();
  });

  it("commits on comma + drops duplicates", async () => {
    const user = userEvent.setup();
    const onValues = vi.fn();
    renderRecipientField({ onValues });

    const input = screen.getByLabelText("To");
    await user.click(input);
    await user.type(input, "alice@example.org,");
    await user.type(input, "alice@example.org,");

    expect(onValues).toHaveBeenCalledTimes(1);
    expect(onValues).toHaveBeenCalledWith(["alice@example.org"]);
  });

  it("removes a token via its remove button", async () => {
    const user = userEvent.setup();
    const onValues = vi.fn();
    renderRecipientField({ onValues });

    const input = screen.getByLabelText("To");
    await user.click(input);
    await user.type(input, "alice@example.org,");
    await user.click(
      screen.getByLabelText(/Remove alice@example.org/i),
    );

    expect(onValues).toHaveBeenLastCalledWith([]);
  });

  it("suggests matching contacts and inserts the chosen address", async () => {
    callMock.mockResolvedValue({
      list: [
        { id: "a", full_name: "Alice Adams", emails: ["alice@example.org"] },
        { id: "b", full_name: "Bob Brown", emails: ["bob@example.org"] },
      ],
    });
    const user = userEvent.setup();
    const onValues = vi.fn();
    renderRecipientField({ onValues });

    const input = screen.getByLabelText("To");
    await user.click(input);
    await user.type(input, "ali");

    const option = await screen.findByText("Alice Adams");
    await user.click(option);

    expect(onValues).toHaveBeenCalledTimes(1);
    expect(onValues).toHaveBeenLastCalledWith(["alice@example.org"]);
    expect(screen.queryByText("ali")).not.toBeInTheDocument();
  });

  it("does not add a contact email already present in a display-name chip", async () => {
    const user = userEvent.setup();
    const onValues = vi.fn();
    renderRecipientField({
      initialValues: ["Alice Adams <ALICE@example.org>"],
      onValues,
    });

    const input = screen.getByLabelText("To");
    await user.click(input);
    await user.type(input, "alice@example.org,");

    expect(onValues).not.toHaveBeenCalled();
    expect(
      screen.getByLabelText(/Remove Alice Adams <ALICE@example.org>/i),
    ).toBeVisible();
  });

  it("excludes already-chipped contact suggestions case-insensitively", async () => {
    callMock.mockResolvedValue({
      list: [
        { id: "a", full_name: "Alice Adams", emails: ["alice@example.org"] },
        { id: "b", full_name: "Alicia Brown", emails: ["alicia@example.org"] },
      ],
    });
    const user = userEvent.setup();
    renderRecipientField({
      initialValues: ["Alice Adams <ALICE@example.org>"],
    });

    const input = screen.getByLabelText("To");
    await user.click(input);
    await user.type(input, "ali");

    expect(await screen.findByText("Alicia Brown")).toBeVisible();
    expect(screen.queryByText("Alice Adams")).not.toBeInTheDocument();
  });

  it("wraps suggestion highlight and picks only the highlighted suggestion", async () => {
    callMock.mockResolvedValue({
      list: [
        { id: "a", full_name: "Alice Adams", emails: ["alice@example.org"] },
        { id: "b", full_name: "Alicia Brown", emails: ["alicia@example.org"] },
      ],
    });
    const user = userEvent.setup();
    const onValues = vi.fn();
    renderRecipientField({ onValues });

    const input = screen.getByLabelText("To");
    await user.click(input);
    await user.type(input, "ali");
    await screen.findByText("Alice Adams");
    await user.keyboard("{ArrowUp}{Enter}");

    expect(onValues).toHaveBeenCalledTimes(1);
    expect(onValues).toHaveBeenLastCalledWith(["alicia@example.org"]);
    expect(screen.queryByText("ali")).not.toBeInTheDocument();
  });

  it("resets the suggestion highlight when the draft changes", async () => {
    callMock.mockResolvedValue({
      list: [
        { id: "a", full_name: "Alice Adams", emails: ["alice@example.org"] },
        { id: "b", full_name: "Alicia Brown", emails: ["alicia@example.org"] },
      ],
    });
    const user = userEvent.setup();
    const onValues = vi.fn();
    renderRecipientField({ onValues });

    const input = screen.getByLabelText("To");
    await user.click(input);
    await user.type(input, "ali");
    await screen.findByText("Alice Adams");
    await user.keyboard("{ArrowDown}");
    await user.type(input, "c");
    await user.keyboard("{Enter}");

    expect(onValues).toHaveBeenCalledTimes(1);
    expect(onValues).toHaveBeenLastCalledWith(["alice@example.org"]);
  });

  it("keeps handled autocomplete keys inside the recipient field", async () => {
    callMock.mockResolvedValue({
      list: [
        { id: "a", full_name: "Alice Adams", emails: ["alice@example.org"] },
      ],
    });
    const user = userEvent.setup();
    const onValues = vi.fn();
    const onParentKeyDown = vi.fn();
    renderRecipientField({ onValues, onParentKeyDown });

    const input = screen.getByLabelText("To");
    await user.click(input);
    await user.type(input, "ali");
    expect(await screen.findByText("Alice Adams")).toBeVisible();
    onParentKeyDown.mockClear();

    await user.keyboard("{Escape}");

    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();
    expect(onValues).not.toHaveBeenCalled();
    expect(onParentKeyDown).not.toHaveBeenCalled();

    await user.keyboard("{Enter}");

    expect(onValues).toHaveBeenLastCalledWith(["ali"]);
    expect(onParentKeyDown).not.toHaveBeenCalled();
  });

  it("shares the contacts query across mounted recipient fields", async () => {
    callMock.mockResolvedValue({
      list: [
        { id: "a", full_name: "Alice Adams", emails: ["alice@example.org"] },
      ],
    });

    renderThreeRecipientFields();

    await waitFor(() => expect(callMock).toHaveBeenCalledTimes(1));
  });

  it("keeps cached contacts fresh across recipient field remounts", async () => {
    callMock.mockResolvedValue({
      list: [
        { id: "a", full_name: "Alice Adams", emails: ["alice@example.org"] },
      ],
    });
    const client = testQueryClient();

    const first = renderRecipientField({ client });
    await waitFor(() => expect(callMock).toHaveBeenCalledTimes(1));
    first.unmount();

    renderRecipientField({ client });
    await new Promise((resolve) => setTimeout(resolve, 20));

    expect(callMock).toHaveBeenCalledTimes(1);
  });

  it("falls back to plain entry when contacts fail to load", async () => {
    callMock.mockRejectedValue(new Error("contacts unavailable"));
    const user = userEvent.setup();
    const onValues = vi.fn();
    renderRecipientField({ onValues });

    const input = screen.getByLabelText("To");
    await user.click(input);
    await user.type(input, "alice@example.org");
    await waitFor(() => expect(callMock).toHaveBeenCalledTimes(1));

    expect(screen.queryByRole("listbox")).not.toBeInTheDocument();

    await user.keyboard("{Enter}");

    expect(onValues).toHaveBeenLastCalledWith(["alice@example.org"]);
  });
});
