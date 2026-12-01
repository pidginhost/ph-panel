import { beforeEach, describe, expect, it, vi } from "vitest";
import { render, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";

vi.mock("@/lib/rpc", () => {
  class RpcError extends Error {
    method: string;
    detail: string;
    status?: number;
    problemType?: string;

    constructor(
      method: string,
      detail: string,
      opts: { status?: number; problemType?: string } = {},
    ) {
      super(`${method}: ${detail}`);
      this.method = method;
      this.detail = detail;
      this.status = opts.status;
      this.problemType = opts.problemType;
    }
  }

  let density = "comfortable";
  let getError: Error | null = null;
  const call = vi.fn(async (name: string) => {
    if (name === "Pref/get") {
      if (getError) throw getError;
      return { values: { "display.density": JSON.stringify(density) } };
    }
    return {};
  });
  const __reset = () => {
    density = "comfortable";
    getError = null;
    call.mockClear();
  };
  const __setDensity = (next: string) => {
    density = next;
  };
  const __failGetAuth = () => {
    getError = new RpcError(
      "Pref/get",
      "request has no active webmail session",
      {
        status: 401,
        problemType: "urn:phpanel:webmail:problem:unauthenticated",
      },
    );
  };

  return {
    call,
    RpcError,
    __reset,
    __setDensity,
    __failGetAuth,
  };
});

import {
  clearDisplayDensityQuery,
  DISPLAY_DENSITY_QUERY_KEY,
  DisplayDensityProvider,
  parseDisplayDensity,
  type DisplayDensity,
} from "./displayDensity";

interface RpcMock {
  __reset: () => void;
  __setDensity: (next: string) => void;
  __failGetAuth: () => void;
}

async function rpcMock(): Promise<RpcMock> {
  return (await import("@/lib/rpc")) as unknown as RpcMock;
}

function renderProvider(client = new QueryClient()) {
  return render(
    <QueryClientProvider client={client}>
      <DisplayDensityProvider>
        <div>ready</div>
      </DisplayDensityProvider>
    </QueryClientProvider>,
  );
}

beforeEach(async () => {
  document.body.removeAttribute("data-density");
  const rpc = await rpcMock();
  rpc.__reset();
});

describe("parseDisplayDensity", () => {
  it("accepts JSON-encoded and raw values", () => {
    expect(parseDisplayDensity(JSON.stringify("compact"))).toBe("compact");
    expect(parseDisplayDensity("spacious")).toBe("spacious");
  });

  it("falls back to comfortable for unknown values", () => {
    expect(parseDisplayDensity("dense")).toBe("comfortable");
    expect(parseDisplayDensity(undefined)).toBe("comfortable");
  });
});

describe("DisplayDensityProvider", () => {
  it("applies the saved density to the app body", async () => {
    const rpc = await rpcMock();
    rpc.__setDensity("compact");

    renderProvider();

    await waitFor(() =>
      expect(document.body.dataset.density).toBe("compact"),
    );
  });

  it("falls back to comfortable before a session exists", async () => {
    const rpc = await rpcMock();
    rpc.__failGetAuth();
    document.body.dataset.density = "spacious";

    renderProvider();

    await waitFor(() =>
      expect(document.body.dataset.density).toBe("comfortable"),
    );
  });

  it("clears cached tenant density on logout", () => {
    const client = new QueryClient();
    client.setQueryData<DisplayDensity>(DISPLAY_DENSITY_QUERY_KEY, "compact");
    document.body.dataset.density = "compact";

    clearDisplayDensityQuery(client);

    expect(client.getQueryData(DISPLAY_DENSITY_QUERY_KEY)).toBe("comfortable");
    expect(document.body.dataset.density).toBe("comfortable");
  });
});
