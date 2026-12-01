import { describe, it, expect, beforeEach, vi } from "vitest";
import { render, screen } from "@testing-library/react";
import { createMemoryRouter, type LoaderFunctionArgs } from "react-router";
import { RouterProvider } from "react-router/dom";

vi.mock("@/lib/rpc", () => ({
  RpcError: class RpcError extends Error {
    public readonly method: string;
    public readonly detail: string;
    public readonly status?: number;
    public readonly problemType?: string;

    constructor(
      method: string,
      detail: string,
      opts: { status?: number; problemType?: string } = {},
    ) {
      super(`${method}: ${detail}`);
      this.name = "RpcError";
      this.method = method;
      this.detail = detail;
      this.status = opts.status;
      this.problemType = opts.problemType;
    }
  },
  call: vi.fn(),
}));

import { useInbox } from "@/features/inbox/inboxStore";
import { useSearch } from "@/features/search/useSearch";
import { call, RpcError } from "@/lib/rpc";
import { requireAuth, routeConfig, savedSearchLoader, searchLoader } from "./router";
import { AppChrome } from "./AppChrome";
import { createElement, isValidElement } from "react";

const callMock = vi.mocked(call);

function loaderArgs(
  params: LoaderFunctionArgs["params"],
  url = "http://localhost/search",
): LoaderFunctionArgs {
  return {
    params,
    request: new Request(url),
    context: {},
  } as LoaderFunctionArgs;
}

async function expectLoginRedirect(promise: Promise<unknown>) {
  try {
    await promise;
  } catch (err) {
    expect(err).toBeInstanceOf(Response);
    expect((err as Response).headers.get("Location")).toBe("/login");
    return;
  }
  throw new Error("loader did not redirect");
}

beforeEach(() => {
  vi.clearAllMocks();
  useInbox.setState({
    currentMailboxId: "mbox-inbox",
    selectedThreadId: null,
    selectedEmailIds: [],
  });
  useSearch.getState().clear();
});

describe("requireAuth", () => {
  it("redirects method-level Session/me unauthenticated problems to login", async () => {
    callMock.mockRejectedValue(
      new RpcError("Session/me", "request has no active webmail session", {
        status: 401,
        problemType: "urn:phpanel:webmail:problem:unauthenticated",
      }),
    );

    await expectLoginRedirect(requireAuth());
    expect(callMock).toHaveBeenCalledWith("Session/me", {});
  });

  it("redirects transport-level 401s to login", async () => {
    callMock.mockRejectedValue(new RpcError("auth", "unauthorized"));

    await expectLoginRedirect(requireAuth());
  });

  it("bubbles non-auth failures to the route error boundary", async () => {
    const outage = new RpcError("Session/me", "could not load preferences", {
      status: 500,
      problemType: "urn:phpanel:webmail:problem:internalError",
    });
    callMock.mockRejectedValue(outage);

    await expect(requireAuth()).rejects.toBe(outage);
  });
});

describe("search route loaders", () => {
  it("starts /search as a blank search scoped to the current inbox mailbox", async () => {
    useInbox.getState().setMailbox("mbox-sent");
    useSearch.getState().hydrateFromFilter(
      { in_mailbox: "mbox-inbox", from: "alice@example.com" },
      "ss-1",
    );

    await searchLoader();

    expect(useSearch.getState()).toMatchObject({
      mailboxId: "mbox-sent",
      from: "",
      text: "",
      savedSearchId: "",
    });
  });

  it("carries a sidebar search query into /search", async () => {
    useInbox.getState().setMailbox("mbox-sent");
    useSearch.getState().setText("old");

    await searchLoader(loaderArgs({}, "http://localhost/search?q=invoice"));

    expect(useSearch.getState()).toMatchObject({
      mailboxId: "mbox-sent",
      text: "invoice",
      savedSearchId: "",
    });
  });

  it("hydrates /search/:savedId from SavedSearch/get", async () => {
    callMock.mockResolvedValue({
      list: [
        {
          id: "ss-1",
          name: "Alice",
          filter: { in_mailbox: "mbox-sent", from: "alice@example.com" },
          created_at: "2026-05-23T00:00:00Z",
          updated_at: "2026-05-23T00:00:00Z",
        },
      ],
    });

    const result = await savedSearchLoader(loaderArgs({ savedId: "ss-1" }));

    expect(result).toBeNull();
    expect(callMock).toHaveBeenCalledWith("SavedSearch/get", {
      ids: ["ss-1"],
    });
    expect(useSearch.getState()).toMatchObject({
      mailboxId: "mbox-sent",
      from: "alice@example.com",
      savedSearchId: "ss-1",
    });
  });

  it("redirects missing saved searches to the blank /search route", async () => {
    callMock.mockResolvedValue({ list: [], not_found: ["ss-missing"] });

    const result = await savedSearchLoader(
      loaderArgs({ savedId: "ss-missing" }),
    );

    expect(result).toBeInstanceOf(Response);
    expect((result as Response).headers.get("Location")).toBe("/search");
  });
});

describe("route tree shape", () => {
  // Guards the regression where a protected route is hoisted out of the
  // AppChrome layout and renders with no top bar / nav. We assert the
  // authenticated routes are children of a layout route whose element is
  // <AppChrome /> and whose loader is requireAuth.
  interface RouteNode {
    path?: string;
    element?: unknown;
    loader?: unknown;
    hydrateFallbackElement?: unknown;
    children?: RouteNode[];
  }

  function elementType(node: RouteNode): unknown {
    return isValidElement(node.element) ? node.element.type : undefined;
  }

  function findAppChromeLayout(nodes: RouteNode[]): RouteNode | undefined {
    for (const node of nodes) {
      if (elementType(node) === AppChrome) return node;
      const nested = node.children
        ? findAppChromeLayout(node.children)
        : undefined;
      if (nested) return nested;
    }
    return undefined;
  }

  function collectPaths(nodes: RouteNode[]): string[] {
    return nodes.flatMap((n) => [
      ...(n.path ? [n.path] : []),
      ...(n.children ? collectPaths(n.children) : []),
    ]);
  }

  const tree = routeConfig as unknown as RouteNode[];
  const layout = findAppChromeLayout(tree);

  it("nests authenticated routes under the AppChrome shell", () => {
    expect(layout).toBeDefined();
    expect(layout?.loader).toBe(requireAuth);
    const paths = collectPaths(layout?.children ?? []);
    for (const want of [
      "/inbox",
      "/compose",
      "/search",
      "/settings/*",
      "/calendar",
      "/contacts",
    ]) {
      expect(paths).toContain(want);
    }
  });

  it("keeps /login and /logout outside the AppChrome shell", () => {
    const shellPaths = collectPaths(layout?.children ?? []);
    expect(shellPaths).not.toContain("/login");
    expect(shellPaths).not.toContain("/logout");
  });

  // The AppChrome layout route runs requireAuth as its loader, so on a
  // cold load React Router has to wait for that probe before it can
  // render the route. With no hydrate fallback it renders nothing and
  // logs "No HydrateFallback element provided to render during initial
  // hydration" -- the app opened on a blank screen for the length of the
  // session check on every full page load.
  it("renders a hydrate fallback while the initial loader runs", () => {
    const root = tree[0];
    expect(root).toBeDefined();
    expect(isValidElement(root?.hydrateFallbackElement)).toBe(true);
  });

  it("announces the fallback while the initial auth loader runs", () => {
    callMock.mockReturnValue(new Promise(() => {}));
    const router = createMemoryRouter(
      routeConfig as unknown as Parameters<typeof createMemoryRouter>[0],
      { initialEntries: ["/inbox"] },
    );

    const view = render(createElement(RouterProvider, { router }));

    expect(screen.getByRole("status")).toHaveTextContent("Loading webmail");
    view.unmount();
    router.dispose();
  });
});
