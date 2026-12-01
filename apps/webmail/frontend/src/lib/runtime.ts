export const isDesktop =
  typeof window !== "undefined" && "go" in window;

export const runtime = {
  isDesktop,
  isWeb: !isDesktop,
} as const;
