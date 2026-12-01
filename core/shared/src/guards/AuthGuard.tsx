import { useState } from "react";
import { Navigate, Outlet, useLocation } from "react-router";
import { useAuthStore } from "../stores/auth.store";

export function AuthGuard() {
  const isAuthenticated = useAuthStore((s) => s.isAuthenticated);
  const userID = useAuthStore((s) => s.user?.id);
  const location = useLocation();
  const [wasSignedIn] = useState(isAuthenticated);

  if (!isAuthenticated) {
    // The login page sends a visitor back to the page they asked for. After a
    // sign-out here nobody asked: the next sign-in may be a different user.
    return <Navigate to="/login" replace state={wasSignedIn ? null : { from: location }} />;
  }

  // Cross-tab login and impersonation can replace the user without a
  // navigation. Do not retain the previous account's forms or loaded data.
  return <Outlet key={userID} />;
}
