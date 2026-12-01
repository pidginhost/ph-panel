import { Navigate, Outlet } from "react-router";
import { useAuthStore } from "../stores/auth.store";
import type { UserRole } from "../lib/types";

interface RoleGuardProps {
  allowed: UserRole[];
}

export function RoleGuard({ allowed }: RoleGuardProps) {
  const user = useAuthStore((s) => s.user);

  if (!user || !allowed.includes(user.role)) {
    return <Navigate to="/" replace />;
  }

  return <Outlet />;
}
