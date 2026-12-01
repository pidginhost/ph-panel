// apiPath prefixes a root-relative API path with the base the SPA is served
// under. deploy/combined builds each app with --base=/<app>/ and mounts it
// there, and the app's session cookie is scoped to that prefix; a root build
// has BASE_URL "/", which leaves the path unchanged.
export function apiPath(path: string): string {
  return import.meta.env.BASE_URL.replace(/\/+$/, "") + path;
}
