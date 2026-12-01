import { cn } from "@phpanel/ui";
import { FileIcon as ReactFileIcon, defaultStyles } from "react-file-icon";
import { Folder, FolderOpen } from "lucide-react";

interface FileIconProps {
  name: string;
  isDir: boolean;
  isOpen?: boolean;
  /** Size in pixels. Defaults to 16 for list, pass larger for grid. */
  size?: number;
  className?: string;
}

function getExtension(name: string): string {
  const dot = name.lastIndexOf(".");
  if (dot <= 0) return "";
  return name.slice(dot + 1).toLowerCase();
}

export function FileIcon({ name, isDir, isOpen, size = 16, className }: FileIconProps) {
  if (isDir) {
    const Icon = isOpen ? FolderOpen : Folder;
    return <Icon className={cn("text-blue-500 shrink-0", className)} style={{ width: size, height: size }} />;
  }

  const ext = getExtension(name);
  const styles = (defaultStyles as Record<string, object>)[ext];

  return (
    <div className={cn("shrink-0", className)} style={{ width: size, height: size }}>
      <ReactFileIcon
        extension={ext}
        {...(styles || {})}
      />
    </div>
  );
}
