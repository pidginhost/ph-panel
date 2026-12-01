import { useFileStore } from "../../stores/file.store";
import { useConnectionStore } from "../../stores/connection.store";
import { useNavigation } from "../../hooks/useNavigation";
import {
  Breadcrumb as BreadcrumbRoot,
  BreadcrumbList,
  BreadcrumbItem,
  BreadcrumbLink,
  BreadcrumbSeparator,
} from "@phpanel/ui/components/breadcrumb";
import { Home } from "lucide-react";

export function PathBreadcrumb() {
  const currentPath = useFileStore((s) => s.currentPath);
  const activeConnection = useConnectionStore((s) => s.activeConnection);
  const { navigate } = useNavigation();

  // Make breadcrumb relative to connection root
  const rootPath = activeConnection?.root_path || "/";
  let relativePath = currentPath;
  if (relativePath.startsWith(rootPath)) {
    relativePath = relativePath.slice(rootPath.length);
  }
  const parts = relativePath.split("/").filter(Boolean);

  function navigateToSegment(index: number) {
    const absPath =
      rootPath +
      (rootPath.endsWith("/") ? "" : "/") +
      parts.slice(0, index + 1).join("/");
    navigate(absPath);
  }

  return (
    <BreadcrumbRoot>
      <BreadcrumbList>
        <BreadcrumbItem>
          <BreadcrumbLink
            className="cursor-pointer flex items-center gap-1"
            onClick={() => navigate(rootPath)}
          >
            <Home className="h-3.5 w-3.5" />
            {activeConnection && (
              <span className="text-xs">{activeConnection.name}</span>
            )}
          </BreadcrumbLink>
        </BreadcrumbItem>
        {parts.map((part, i) => {
          const isLast = i === parts.length - 1;
          return (
            <span key={i} className="flex items-center gap-1">
              <BreadcrumbSeparator />
              <BreadcrumbItem>
                {isLast ? (
                  <span className="font-medium text-foreground">{part}</span>
                ) : (
                  <BreadcrumbLink
                    className="cursor-pointer"
                    onClick={() => navigateToSegment(i)}
                  >
                    {part}
                  </BreadcrumbLink>
                )}
              </BreadcrumbItem>
            </span>
          );
        })}
      </BreadcrumbList>
    </BreadcrumbRoot>
  );
}
