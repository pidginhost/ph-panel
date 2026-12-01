import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { DisplayDensityProvider } from "./displayDensity";
import { ThemeProvider } from "./theme";

// Wraps the app tree in providers shared by every route. The QueryClient
// is created once per Providers instance (useState lazy initialiser) so
// React Strict Mode's double-invoke does not create two clients and lose
// cache state on the second render. ThemeProvider lives inside the query
// provider because it backs the `display.theme` pref with TanStack Query.
export function Providers({ children }: { children: ReactNode }) {
  const [client] = useState(
    () =>
      new QueryClient({
        defaultOptions: {
          queries: {
            retry: 1,
            refetchOnWindowFocus: false,
            staleTime: 60_000,
          },
        },
      }),
  );
  return (
    <QueryClientProvider client={client}>
      <ThemeProvider>
        <DisplayDensityProvider>{children}</DisplayDensityProvider>
      </ThemeProvider>
    </QueryClientProvider>
  );
}
