// A second mailbox used in the same tab must start from a clean slate.

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import {
  QueryClient,
  QueryClientProvider,
  useQuery,
} from "@tanstack/react-query";
import { MemoryRouter, Route, Routes, useNavigate } from "react-router";

const callMock = vi.fn();
vi.mock("@/lib/rpc", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@/lib/rpc")>()),
  call: (...args: unknown[]) => callMock(...args),
}));

import { AppChrome } from "@/app/AppChrome";
import { useCompose } from "@/features/compose/composeStore";
import { useInbox } from "@/features/inbox/inboxStore";
import { useSearch } from "@/features/search/useSearch";
import { RpcError } from "@/lib/rpc";
import { useSettings } from "@/features/settings/settingsStore";
import { useAuth } from "./authStore";
import Login from "./Login";
import Logout from "./Logout";

let user = "A";

function Rows() {
  const nav = useNavigate();
  const q = useQuery({
    queryKey: ["threads"],
    queryFn: () => Promise.resolve(`mail of ${user}`),
  });
  return (
    <>
      <div data-testid="rows">{q.data}</div>
      <button onClick={() => nav("/login")}>expire</button>
    </>
  );
}

function renderApp() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 60_000 } },
  });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={["/inbox"]}>
        <Routes>
          <Route element={<AppChrome />}>
            <Route path="/inbox" element={<Rows />} />
          </Route>
          <Route path="/login" element={<Login />} />
          <Route path="/logout" element={<Logout />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

async function fillStoresAsA() {
  await waitFor(() =>
    expect(screen.getByTestId("rows")).toHaveTextContent("mail of A"),
  );
  act(() => {
    useSettings.getState().setLastVisitedSection("display");
    useCompose.setState({ draftId: "draft-of-a" });
    useCompose.getState().setTo(["lawyer@example.net"]);
    useInbox.getState().toggleSelection("m:mbox-inbox:1:1");
    useSearch.getState().setText("secret");
  });
}

function expectCleanStores() {
  expect(useCompose.getState()).toMatchObject({
    draftId: null,
    to: [],
    dirty: false,
  });
  expect(useInbox.getState().selectedEmailIds).toEqual([]);
  expect(useSearch.getState().text).toBe("");
  expect(useSettings.getState().lastVisitedSection).toBe("identities");
}

async function logInAsB() {
  await userEvent.type(
    await screen.findByLabelText(/email/i),
    "b@example.net",
  );
  await userEvent.type(screen.getByLabelText(/password/i), "pw");
  await userEvent.click(screen.getByRole("button", { name: /sign in/i }));
}

describe("switching mailbox in one tab", () => {
  let logoutFails = false;

  beforeEach(() => {
    user = "A";
    logoutFails = false;
    useAuth.setState({ ownerEmail: "a@example.net" });
    callMock.mockImplementation(async (name: string) => {
      if (name === "Session/login") {
        user = "B";
        return { email: "b@example.net" };
      }
      if (name === "Session/logout" && logoutFails) {
        throw new Error("http: 502");
      }
      if (name === "Identity/get") return { list: [{ id: "i" }] };
      return {};
    });
  });
  afterEach(() => {
    useCompose.getState().reset();
  });

  it("drops the first mailbox on sign out", async () => {
    renderApp();
    await fillStoresAsA();
    await userEvent.click(screen.getByRole("button", { name: /sign out/i }));
    await screen.findByLabelText(/email/i);
    expectCleanStores();
    await logInAsB();
    expect(await screen.findByTestId("rows")).not.toHaveTextContent("A");
    expect(await screen.findByText("mail of B")).toBeInTheDocument();
  });

  it("drops the first mailbox on a login without sign out", async () => {
    renderApp();
    await fillStoresAsA();
    await userEvent.click(screen.getByRole("button", { name: "expire" }));
    await logInAsB();
    expect(await screen.findByText("mail of B")).toBeInTheDocument();
    expectCleanStores();
  });

  it("signs out of a session that already expired", async () => {
    renderApp();
    await fillStoresAsA();
    callMock.mockRejectedValue(
      new RpcError("Session/logout", "not authenticated", {
        problemType: "urn:phpanel:webmail:problem:unauthenticated",
      }),
    );
    await userEvent.click(screen.getByRole("button", { name: /sign out/i }));
    expect(await screen.findByLabelText(/email/i)).toBeInTheDocument();
    expectCleanStores();
  });

  it("says so when the server did not end the session", async () => {
    logoutFails = true;
    renderApp();
    await fillStoresAsA();
    await userEvent.click(screen.getByRole("button", { name: /sign out/i }));
    expect(await screen.findByRole("alert")).toHaveTextContent(
      /could not sign out/i,
    );
    expectCleanStores();
    logoutFails = false;
    await userEvent.click(screen.getByRole("button", { name: /try again/i }));
    expect(await screen.findByLabelText(/email/i)).toBeInTheDocument();
  });
});

it("issues only one logout request on a strict mode mount", async () => {
  callMock.mockReset().mockResolvedValue({});
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={["/logout"]}>
        <Routes>
          <Route path="/logout" element={<Logout />} />
          <Route path="/login" element={<div>signed out</div>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
    { reactStrictMode: true },
  );
  await screen.findByText("signed out");
  expect(callMock.mock.calls.filter(([name]) => name === "Session/logout")).toHaveLength(1);
});
