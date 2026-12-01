import { Providers } from "./providers";
import { ErrorBoundary } from "./error-boundary";
import { AppRouter } from "./router";
import { InstallPrompt } from "@/features/pwa/InstallPrompt";
import { UpdatePrompt } from "@/features/pwa/UpdatePrompt";

// App composition root. The order is intentional:
//   ErrorBoundary  - catches everything inside, including provider faults.
//   Providers      - shared React contexts (TanStack Query today).
//   AppRouter      - browser router; the KeyboardLayer lives inside the
//                    router's layout route so its useLocation() call has
//                    a router context to read from.
//   InstallPrompt /
//   UpdatePrompt   - PWA affordances. They listen to window-level events
//                    (beforeinstallprompt) and the active ServiceWorker
//                    registration, so they intentionally live outside the
//                    router; their lifetime is the whole SPA session and
//                    they must keep working across route changes.
export function Root() {
  return (
    <ErrorBoundary>
      <Providers>
        <AppRouter />
        <InstallPrompt />
        <UpdatePrompt />
      </Providers>
    </ErrorBoundary>
  );
}
