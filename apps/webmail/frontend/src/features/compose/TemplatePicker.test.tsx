// TemplatePicker tests.
//
// The picker lists the mailbox's saved templates (Template/get) and lets
// the user apply one into the composer or save the current draft as a new
// template (Template/set). Applying a template replaces the subject and
// body; saving prompts for a name and posts a create.

import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const callMock = vi.hoisted(() => vi.fn());
const templateID = "11111111-1111-1111-1111-111111111111";

vi.mock("@/lib/rpc", () => ({
  call: callMock,
  RpcError: class RpcError extends Error {},
}));

import { useAuth } from "@/features/auth/authStore";
import { useCompose } from "./composeStore";
import { TemplatePicker } from "./TemplatePicker";

interface TemplateSetArgs {
  create?: Record<string, unknown>;
  update?: Record<string, unknown>;
  destroy?: string[];
}

function providers(node: ReactNode) {
  const qc = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  return <QueryClientProvider client={qc}>{node}</QueryClientProvider>;
}

function templateListResponse() {
  return {
    list: [
      {
        id: templateID,
        name: "Welcome",
        subject: "Welcome aboard",
        body_text: "Glad you joined.",
        body_html: "<p>Glad you joined.</p>",
        attachment_hashes: [],
        created_at: "2026-01-01T00:00:00Z",
        updated_at: "2026-01-01T00:00:00Z",
      },
    ],
  };
}

function templateSetSuccess(args: TemplateSetArgs = {}) {
  const created = Object.fromEntries(
    Object.keys(args.create ?? {}).map((clientID) => [
      clientID,
      {
        id: "22222222-2222-2222-2222-222222222222",
        name: "Saved",
        subject: "Saved subject",
        body_text: "Saved body",
        attachment_hashes: [],
        created_at: "2026-01-01T00:00:00Z",
        updated_at: "2026-01-01T00:00:00Z",
      },
    ]),
  );

  return {
    created,
    updated: Object.keys(args.update ?? {}),
    destroyed: args.destroy ?? [],
  };
}

beforeEach(() => {
  vi.clearAllMocks();
  useCompose.getState().reset();
  useAuth.getState().setOwnerEmail("owner@example.test");
  callMock.mockImplementation((method: string, args?: TemplateSetArgs) => {
    if (method === "Template/get") {
      return Promise.resolve(templateListResponse());
    }
    if (method === "Template/set") {
      return Promise.resolve(templateSetSuccess(args));
    }
    return Promise.resolve({});
  });
});

afterEach(() => {
  useAuth.getState().setOwnerEmail(null);
  vi.restoreAllMocks();
});

describe("TemplatePicker", () => {
  it("applies a template's subject and body into the composer", async () => {
    const user = userEvent.setup();
    render(providers(<TemplatePicker />));

    await user.click(await screen.findByRole("button", { name: /templates/i }));
    await user.click(await screen.findByRole("button", { name: "Welcome" }));

    const state = useCompose.getState();
    expect(state.subject).toBe("Welcome aboard");
    expect(state.bodyHtml).toBe("<p>Glad you joined.</p>");
    expect(state.bodyText).toBe("Glad you joined.");
  });

  it("shows a template that has only plain text", async () => {
    const response = templateListResponse();
    response.list[0]!.body_html = "";
    callMock.mockResolvedValue(response);
    const user = userEvent.setup();
    render(providers(<TemplatePicker />));

    await user.click(await screen.findByRole("button", { name: /templates/i }));
    await user.click(await screen.findByRole("button", { name: "Welcome" }));

    expect(useCompose.getState().bodyHtml).toBe("<p>Glad you joined.</p>");
  });

  it("saves the current draft as a new template", async () => {
    const user = userEvent.setup();
    vi.spyOn(window, "prompt").mockReturnValue("My Template");
    useCompose.setState({
      subject: "Quarterly update",
      bodyHtml: "<p>Numbers</p>",
      bodyText: "Numbers",
    });

    render(providers(<TemplatePicker />));
    await user.click(
      await screen.findByRole("button", { name: /save as template/i }),
    );

    expect(callMock).toHaveBeenCalledWith(
      "Template/set",
      expect.objectContaining({
        create: expect.objectContaining({
          new: expect.objectContaining({
            name: "My Template",
            subject: "Quarterly update",
            body_html: "<p>Numbers</p>",
            body_text: "Numbers",
          }),
        }),
      }),
    );
  });

  it("does not save when the name prompt is cancelled", async () => {
    const user = userEvent.setup();
    vi.spyOn(window, "prompt").mockReturnValue(null);

    render(providers(<TemplatePicker />));
    await user.click(
      await screen.findByRole("button", { name: /save as template/i }),
    );

    expect(callMock).not.toHaveBeenCalledWith(
      "Template/set",
      expect.anything(),
    );
  });

  it("confirms before applying over a non-empty draft and aborts on cancel", async () => {
    const user = userEvent.setup();
    const confirmSpy = vi.spyOn(window, "confirm").mockReturnValue(false);
    useCompose.setState({ subject: "Mine", bodyText: "draft text" });

    render(providers(<TemplatePicker />));
    await user.click(await screen.findByRole("button", { name: /templates/i }));
    await user.click(await screen.findByRole("button", { name: "Welcome" }));

    expect(confirmSpy).toHaveBeenCalled();
    // Declined: composer keeps the user's existing draft.
    expect(useCompose.getState().subject).toBe("Mine");
    expect(useCompose.getState().bodyText).toBe("draft text");
  });

  it("applies without confirming when the draft is empty", async () => {
    const user = userEvent.setup();
    const confirmSpy = vi.spyOn(window, "confirm");

    render(providers(<TemplatePicker />));
    await user.click(await screen.findByRole("button", { name: /templates/i }));
    await user.click(await screen.findByRole("button", { name: "Welcome" }));

    expect(confirmSpy).not.toHaveBeenCalled();
    expect(useCompose.getState().subject).toBe("Welcome aboard");
  });

  it("treats empty editor markup as an empty draft", async () => {
    const user = userEvent.setup();
    const confirmSpy = vi.spyOn(window, "confirm");
    useCompose.setState({ bodyHtml: "<p></p><p> </p>", bodyText: "" });

    render(providers(<TemplatePicker />));
    await user.click(await screen.findByRole("button", { name: /templates/i }));
    await user.click(await screen.findByRole("button", { name: "Welcome" }));

    expect(confirmSpy).not.toHaveBeenCalled();
    expect(useCompose.getState().subject).toBe("Welcome aboard");
  });

  it("deletes a template after confirmation", async () => {
    const user = userEvent.setup();
    vi.spyOn(window, "confirm").mockReturnValue(true);

    render(providers(<TemplatePicker />));
    await user.click(await screen.findByRole("button", { name: /templates/i }));
    await user.click(
      await screen.findByRole("button", { name: /delete Welcome/i }),
    );

    expect(callMock).toHaveBeenCalledWith(
      "Template/set",
      expect.objectContaining({
        destroy: [templateID],
      }),
    );
  });

  it("does not delete when confirmation is declined", async () => {
    const user = userEvent.setup();
    vi.spyOn(window, "confirm").mockReturnValue(false);

    render(providers(<TemplatePicker />));
    await user.click(await screen.findByRole("button", { name: /templates/i }));
    await user.click(
      await screen.findByRole("button", { name: /delete Welcome/i }),
    );

    expect(callMock).not.toHaveBeenCalledWith(
      "Template/set",
      expect.objectContaining({ destroy: expect.anything() }),
    );
  });

  it("renames a template via the edit action", async () => {
    const user = userEvent.setup();
    vi.spyOn(window, "prompt").mockReturnValue("Renamed");

    render(providers(<TemplatePicker />));
    await user.click(await screen.findByRole("button", { name: /templates/i }));
    await user.click(
      await screen.findByRole("button", { name: /rename Welcome/i }),
    );

    expect(callMock).toHaveBeenCalledWith(
      "Template/set",
      expect.objectContaining({
        update: {
          [templateID]: { name: "Renamed" },
        },
      }),
    );
  });

  it("surfaces delete responses that omit the destroyed id", async () => {
    const user = userEvent.setup();
    vi.spyOn(window, "confirm").mockReturnValue(true);
    callMock.mockImplementation((method: string) => {
      if (method === "Template/get") {
        return Promise.resolve(templateListResponse());
      }
      if (method === "Template/set") {
        return Promise.resolve({
          created: {},
          updated: [],
          destroyed: [],
        });
      }
      return Promise.resolve({});
    });

    render(providers(<TemplatePicker />));
    await user.click(await screen.findByRole("button", { name: /templates/i }));
    await user.click(
      await screen.findByRole("button", { name: /delete Welcome/i }),
    );

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Template was not deleted.",
    );
  });

  it("surfaces rename responses that omit the updated id", async () => {
    const user = userEvent.setup();
    vi.spyOn(window, "prompt").mockReturnValue("Renamed");
    callMock.mockImplementation((method: string) => {
      if (method === "Template/get") {
        return Promise.resolve(templateListResponse());
      }
      if (method === "Template/set") {
        return Promise.resolve({
          created: {},
          updated: [],
          destroyed: [],
        });
      }
      return Promise.resolve({});
    });

    render(providers(<TemplatePicker />));
    await user.click(await screen.findByRole("button", { name: /templates/i }));
    await user.click(
      await screen.findByRole("button", { name: /rename Welcome/i }),
    );

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Template was not renamed.",
    );
  });

  it("surfaces per-entry create failures", async () => {
    const user = userEvent.setup();
    vi.spyOn(window, "prompt").mockReturnValue("Broken Template");
    callMock.mockImplementation((method: string) => {
      if (method === "Template/get") {
        return Promise.resolve({ list: [] });
      }
      if (method === "Template/set") {
        return Promise.resolve({
          created: {},
          updated: [],
          destroyed: [],
          not_created: { new: "template: body exceeds 1 MiB" },
        });
      }
      return Promise.resolve({});
    });

    render(providers(<TemplatePicker />));
    await user.click(
      await screen.findByRole("button", { name: /save as template/i }),
    );

    expect(await screen.findByRole("alert")).toHaveTextContent(
      "template: body exceeds 1 MiB",
    );
  });
});
