import { lazy, Suspense, type ReactNode } from "react";
import {
  createBrowserRouter,
  Outlet,
  redirect,
  type LoaderFunctionArgs,
} from "react-router";
import { RouterProvider } from "react-router/dom";

import { call, RpcError } from "@/lib/rpc";
import type { SavedSearchGetOut } from "@/lib/types";

import { KeyboardLayer } from "./keyboard";
import { AppChrome } from "./AppChrome";

const unauthenticatedProblem = "urn:phpanel:webmail:problem:unauthenticated";

// requireAuth runs as a React Router loader before a protected route
// renders. It probes Session/me; any unauthenticated transport or
// method-level problem redirects to /login. Other failures bubble to
// the route error boundary so a real outage does not get masked as a
// logged-out state. Returning null is fine for routes that do not
// consume loader data -- the route components read live session state
// from the auth store, not from the loader payload.
export async function requireAuth() {
  try {
    await call("Session/me", {});
    return null;
  } catch (err) {
    if (
      err instanceof RpcError &&
      (err.method === "auth" ||
        err.status === 401 ||
        err.problemType === unauthenticatedProblem)
    ) {
      throw redirect("/login");
    }
    throw err;
  }
}

// Route table for the webmail SPA. Each feature is code-split via
// React.lazy so the initial bundle stays small; the feature module is
// fetched only on first navigation to its route.
//
// A root layout route renders the KeyboardLayer beside the matched child
// via <Outlet />. KeyboardLayer calls `useLocation()` and therefore must
// live inside the router context; a sibling <KeyboardLayer /> beside
// <RouterProvider /> would throw at mount.
//
// Path scheme:
//   /                         -> redirect to /inbox
//   /login, /logout           -> auth screens (Task 24)
//   /inbox                    -> default mailbox list (Task 25)
//   /inbox/:mailbox           -> a specific mailbox (route-safe id)
//   /inbox/:mailbox/:threadId -> thread view (route-safe ids)
//   /compose, /compose/:id    -> composer (Task 27)
//   /settings/*               -> settings hub (Task 28)
//   /calendar                  -> calendar grid
//   /contacts                  -> contacts list
const Inbox = lazy(() => import("@/features/inbox/Inbox"));
const Settings = lazy(() => import("@/features/settings/Settings"));
const Login = lazy(() => import("@/features/auth/Login"));
const Logout = lazy(() => import("@/features/auth/Logout"));
const Search = lazy(() => import("@/features/search/Search"));
const Calendar = lazy(() => import("@/features/calendar/Calendar"));
const Contacts = lazy(() => import("@/features/contacts/Contacts"));

// /search starts a fresh search scoped to the currently selected
// mailbox. This keeps direct navigation from reusing a stale saved
// search that was left in the Zustand store.
export async function searchLoader(args?: LoaderFunctionArgs) {
  const [{ useInbox }, { useSearch }] = await Promise.all([
    import("@/features/inbox/inboxStore"),
    import("@/features/search/useSearch"),
  ]);
  const mailboxId = useInbox.getState().currentMailboxId;
  const text = args
    ? new URL(args.request.url).searchParams.get("q")?.trim() ?? ""
    : "";
  useSearch.getState().clear();
  useSearch.getState().setMailbox(mailboxId);
  if (text) useSearch.getState().setText(text);
  return null;
}

// savedSearchLoader fetches SavedSearch/get and hydrates useSearch
// when the route opens at /search/:savedId. The loader writes to the
// store rather than returning loader data because the Search
// component subscribes to useSearch directly. Missing ids redirect
// to the blank /search surface so the user sees the search UI
// rather than a 404.
export async function savedSearchLoader({ params }: LoaderFunctionArgs) {
  const id = params.savedId;
  if (!id) return null;
  try {
    const { useSearch } = await import("@/features/search/useSearch");
    const body = await call<SavedSearchGetOut>("SavedSearch/get", { ids: [id] });
    const entry = body?.list?.find((e) => e.id === id);
    if (!entry) {
      return redirect("/search");
    }
    useSearch.getState().hydrateFromFilter(entry.filter, entry.id);
    return null;
  } catch {
    return redirect("/search");
  }
}

function RootLayout() {
  return (
    <>
      <KeyboardLayer />
      <Outlet />
    </>
  );
}

// AppSkeleton is what the browser paints while the initial navigation's
// loaders run. The AppChrome layout route probes Session/me before it
// can render, and a data router with no hydrate fallback renders null
// for the whole of that round trip -- a blank window on every cold load,
// plus a "No HydrateFallback element provided" console warning.
//
// It deliberately mirrors AppChrome's frame (rail, folder column,
// message column, reading pane) rather than showing a spinner, so the
// layout does not jump when the real chrome replaces it.
function AppSkeleton() {
  return (
    <div
      role="status"
      className="flex h-screen animate-pulse bg-background text-foreground motion-reduce:animate-none"
    >
      <span className="sr-only">Loading webmail</span>
      <div className="w-16 shrink-0 border-r border-border bg-card" />
      <div className="w-60 shrink-0 border-r border-border bg-card" />
      <div className="w-[24rem] shrink-0 border-r border-border" />
      <div className="flex-1" />
    </div>
  );
}

// routeConfig is exported so a structural test can assert the route
// tree's shape (e.g. that every authenticated route is nested under the
// AppChrome shell) without spinning up a full browser render. The
// silent breakage this guards against: a protected route accidentally
// hoisted out of the AppChrome layout renders with no top bar / nav.
export const routeConfig = [
  {
    element: <RootLayout />,
    // Rendered during the initial navigation, before the AppChrome
    // loader resolves. See AppSkeleton.
    hydrateFallbackElement: <AppSkeleton />,
    children: [
      { path: "/", loader: () => redirect("/inbox") },
      { path: "/login", element: wrap(<Login />) },
      { path: "/logout", element: wrap(<Logout />) },
      // Authenticated routes share the AppChrome shell (rail + nav).
      // requireAuth runs as the layout loader so the chrome never flashes
      // before the session check redirects an unauthenticated visitor.
      {
        element: <AppChrome />,
        loader: requireAuth,
        children: [
          { path: "/inbox", element: wrap(<Inbox />) },
          { path: "/inbox/:mailbox", element: wrap(<Inbox />) },
          // The thread route renders Inbox too so the reading pane sits
          // beside the folder list + thread list (3-pane). Inbox reads
          // :threadId to mount the ThreadView pane.
          {
            path: "/inbox/:mailbox/:threadId",
            element: wrap(<Inbox />),
          },
          // Compose mounts Inbox so the composer renders inside the
          // reading pane (region 4) with the folder column and message
          // list still visible; Inbox reads the /compose path and swaps
          // the pane content. See Inbox.tsx.
          { path: "/compose", element: wrap(<Inbox />) },
          {
            path: "/compose/:draftId",
            element: wrap(<Inbox />),
          },
          {
            path: "/search",
            loader: searchLoader,
            element: wrap(<Search />),
          },
          {
            path: "/search/:savedId",
            loader: savedSearchLoader,
            element: wrap(<Search />),
          },
          { path: "/contacts", element: wrap(<Contacts />) },
          { path: "/settings/*", element: wrap(<Settings />) },
          { path: "/calendar", element: wrap(<Calendar />) },
          {
            path: "/calendar/:view",
            element: wrap(<Calendar />),
          },
        ],
      },
    ],
  },
] as const;

const router = createBrowserRouter(
  routeConfig as unknown as Parameters<typeof createBrowserRouter>[0],
);

function wrap(node: ReactNode): ReactNode {
  return <Suspense fallback={<div className="p-6">Loading…</div>}>{node}</Suspense>;
}

export function AppRouter() {
  return <RouterProvider router={router} />;
}
