// Folder column (second column of the 3-pane mail layout).
//
// Phase 1 design pass: an account header sits at the top (round initials
// avatar + display name + muted email from the auth store), then a small
// uppercase "Folders" section label, then the folder list. Each well-known
// role gets its own tinted icon so the column scans at a glance; the count
// on the right shows "unread / total" when there are unread messages, else
// just the total. The active folder gets a filled accent background plus an
// accent left-edge bar.
//
// Compose and search no longer live here — Compose is a floating action
// button on the message list, and search moved into the message-list
// header. Folder labels prefer the JMAP role over the raw IMAP name.
//
import { type ComponentType, type SVGProps, useState } from "react";
import clsx from "clsx";
import { useFolderList, type MailboxSummary } from "./useInboxQuery";
import { useInbox } from "./inboxStore";
import { buildFolderTree, type FolderNode } from "./folderTree";
import { useCollapsedFolders, type CollapsedFolders } from "./collapsedFolders";
import { useMailboxMutations } from "./useMailboxMutations";
import { FolderManageMenu } from "./FolderManageMenu";
import { NewFolderForm } from "./NewFolderForm";
import { useAuth } from "@/features/auth/authStore";
import {
  ArchiveIcon,
  ChevronRightIcon,
  DraftsIcon,
  FolderIcon,
  InboxIcon,
  JunkIcon,
  SentIcon,
  TrashIcon,
} from "@/components/icons";

// PROTECTED_ROLES are the special-use folders the UI never offers to
// rename, delete, or use as a managed row. The backend independently
// refuses INBOX / Sent / Drafts / Trash / Junk; archive is hidden here
// too so the column never dangles an action the server may reject.
const PROTECTED_ROLES = new Set([
  "inbox",
  "sent",
  "drafts",
  "trash",
  "archive",
  "junk",
]);

// FolderManage bundles the management callbacks threaded down the
// recursive FolderRow tree. A manageable folder (real id, non-special
// role) shows the kebab menu.
interface FolderManage {
  busy: boolean;
  isManageable: (node: FolderNode) => boolean;
  onRename: (id: string, name: string) => Promise<void>;
  onDelete: (id: string) => Promise<void>;
  onNewSubfolder: (parentId: string) => void;
}

interface SidebarProps {
  currentMailboxId?: string;
  onMailboxSelect?: (id: string) => void;
}

export function Sidebar({ currentMailboxId, onMailboxSelect }: SidebarProps) {
  const { data: folders, isLoading, isError } = useFolderList();
  const inboxCurrent = useInbox((s) => s.currentMailboxId);
  const setInboxMailbox = useInbox((s) => s.setMailbox);
  const ownerEmail = useAuth((s) => s.ownerEmail);
  const current = currentMailboxId ?? inboxCurrent;
  const setMailbox = onMailboxSelect ?? setInboxMailbox;
  const tree = buildFolderTree(folders);
  const collapsed = useCollapsedFolders();
  const { createFolder, renameFolder, deleteFolder, isPending } =
    useMailboxMutations();

  // New-folder form state. `composing` opens the form; `parentSeed` is
  // the parent slug pre-selected when the form is launched from a row's
  // "New subfolder" action (empty for the top-level "+ New folder").
  const [composing, setComposing] = useState(false);
  const [parentSeed, setParentSeed] = useState("");

  const manage: FolderManage = {
    busy: isPending,
    isManageable: (node) =>
      node.id !== undefined && !PROTECTED_ROLES.has(node.role),
    onRename: (id, name) => renameFolder(id, name).then(() => undefined),
    onDelete: (id) => deleteFolder(id),
    onNewSubfolder: (parentId) => {
      setParentSeed(parentId);
      setComposing(true);
    },
  };

  const displayName = ownerEmail ? accountName(ownerEmail) : "Mailbox";
  const avatar = ownerEmail ? accountInitials(ownerEmail) : "?";

  const manageableParents: MailboxSummary[] = (folders ?? []).filter(
    (f) => !PROTECTED_ROLES.has(f.role),
  );

  return (
    <nav
      aria-label="Folders"
      className="flex min-w-0 w-60 shrink-0 flex-col border-r border-border bg-card"
    >
      <div className="flex items-center gap-3 border-b border-border px-4 py-4">
        <span
          aria-hidden="true"
          className="flex size-9 shrink-0 items-center justify-center rounded-full bg-secondary text-xs font-semibold text-secondary-foreground ring-1 ring-border"
        >
          {avatar}
        </span>
        <div className="min-w-0">
          <p className="truncate text-sm font-semibold text-foreground">
            {displayName}
          </p>
          {ownerEmail && (
            <p className="truncate text-xs text-muted-foreground">
              {ownerEmail}
            </p>
          )}
        </div>
      </div>

      <div className="flex-1 overflow-y-auto px-2 py-3">
        <div className="flex items-center justify-between px-3 pb-2">
          <h2 className="text-[11px] font-semibold uppercase tracking-wider text-muted-foreground">
            Folders
          </h2>
          <button
            type="button"
            onClick={() => {
              setParentSeed("");
              setComposing((c) => !c);
            }}
            aria-label="New folder"
            aria-expanded={composing}
            title="New folder"
            className="flex size-6 items-center justify-center rounded-md text-muted-foreground transition hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <span aria-hidden="true" className="text-base leading-none">
              +
            </span>
          </button>
        </div>
        {composing && (
          <NewFolderForm
            folders={manageableParents}
            initialParentId={parentSeed}
            busy={isPending}
            onCreate={(name, parentId) =>
              createFolder(name, parentId || undefined).then(() => {
                setComposing(false);
              })
            }
            onCancel={() => setComposing(false)}
          />
        )}
        {isLoading && (
          <p className="px-3 text-sm text-muted-foreground">Loading folders…</p>
        )}
        {isError && !isLoading && (
          <p role="alert" className="px-3 text-sm text-destructive">
            Couldn’t load folders.
          </p>
        )}
        <ul className="space-y-0.5">
          {tree.map((node) => (
            <FolderRow
              key={node.id ?? `synthetic:${node.treeKey}`}
              node={node}
              current={current}
              onSelect={setMailbox}
              collapsed={collapsed}
              manage={manage}
            />
          ))}
        </ul>
      </div>
    </nav>
  );
}

// FolderRow renders one tree node and, when expanded, its children.
// Selectable branch nodes get a separate disclosure control so opening a
// branch never blocks selecting the parent mailbox itself.
interface FolderRowProps {
  node: FolderNode;
  current: string | undefined;
  onSelect: (id: string) => void;
  collapsed: CollapsedFolders;
  manage: FolderManage;
}

function FolderRow({
  node,
  current,
  onSelect,
  collapsed,
  manage,
}: FolderRowProps) {
  const hasChildren = node.children.length > 0;
  const expanded = !collapsed.isCollapsed(node.treeKey);
  const selectable = node.id !== undefined;
  const active = selectable && node.id === current;
  const Icon = folderIcon(node.role);
  const showUnread = node.unread > 0;
  const count = showUnread ? `${node.unread} / ${node.total}` : `${node.total}`;

  const toggle = () => collapsed.toggle(node.treeKey);
  const handleClick = () => {
    if (selectable) onSelect(node.id!);
    else if (hasChildren) toggle();
  };
  const branchLabel = `${expanded ? "Collapse" : "Expand"} ${node.label}`;

  return (
    <li>
      <div
        style={{ paddingLeft: `${0.75 + node.depth * 0.875}rem` }}
        className={clsx(
          "group relative flex w-full items-center rounded-lg text-sm transition",
          active
            ? "bg-primary/10 font-semibold text-primary"
            : "text-foreground/80 hover:bg-muted hover:text-foreground",
        )}
      >
        {active && (
          <span
            aria-hidden="true"
            className="absolute inset-y-1 left-0 w-1 rounded-r-full bg-primary"
          />
        )}
        {hasChildren ? (
          <button
            type="button"
            onClick={toggle}
            aria-label={branchLabel}
            aria-expanded={expanded}
            title={branchLabel}
            className="z-10 flex size-7 shrink-0 items-center justify-center rounded-md text-muted-foreground transition hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
          >
            <ChevronRightIcon
              aria-hidden="true"
              className={clsx(
                "size-3 transition-transform",
                expanded ? "rotate-90" : "",
              )}
            />
          </button>
        ) : (
          <span aria-hidden="true" className="size-7 shrink-0" />
        )}
        <button
          type="button"
          onClick={handleClick}
          aria-current={active ? "true" : undefined}
          aria-expanded={!selectable && hasChildren ? expanded : undefined}
          aria-label={node.label}
          className={clsx(
            "relative flex min-w-0 flex-1 items-center gap-2 py-2 pr-3 text-left",
            "text-inherit focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring",
          )}
        >
          <Icon
            className={clsx(
              "size-4 shrink-0",
              active ? "text-primary" : folderTint(node.role),
            )}
          />
          <span className="min-w-0 flex-1 truncate">{node.label}</span>
          <span
            aria-hidden="true"
            className={clsx(
              "ml-auto shrink-0 text-xs tabular-nums",
              showUnread
                ? "font-semibold text-primary"
                : "text-muted-foreground",
            )}
          >
            {count}
          </span>
        </button>
        {manage.isManageable(node) && (
          <div className="pr-1.5">
            <FolderManageMenu
              folderLabel={node.label}
              busy={manage.busy}
              onRename={(name) => manage.onRename(node.id!, name)}
              onDelete={() => manage.onDelete(node.id!)}
              onNewSubfolder={() => manage.onNewSubfolder(node.id!)}
            />
          </div>
        )}
      </div>
      {hasChildren && expanded && (
        <ul className="space-y-0.5">
          {node.children.map((child) => (
            <FolderRow
              key={child.id ?? `synthetic:${child.treeKey}`}
              node={child}
              current={current}
              onSelect={onSelect}
              collapsed={collapsed}
              manage={manage}
            />
          ))}
        </ul>
      )}
    </li>
  );
}

type IconComponent = ComponentType<SVGProps<SVGSVGElement>>;

// folderIcon picks the glyph for a mailbox role; unknown roles use the
// generic folder.
function folderIcon(role: string): IconComponent {
  switch (role) {
    case "inbox":
      return InboxIcon;
    case "drafts":
      return DraftsIcon;
    case "sent":
      return SentIcon;
    case "junk":
      return JunkIcon;
    case "trash":
      return TrashIcon;
    case "archive":
      return ArchiveIcon;
    default:
      return FolderIcon;
  }
}

// folderTint colours each role's icon so the column scans at a glance;
// the tint stays constant whether or not the row is active.
function folderTint(role: string): string {
  switch (role) {
    case "inbox":
      return "text-blue-500";
    case "drafts":
      return "text-amber-500";
    case "sent":
      return "text-emerald-500";
    case "junk":
      return "text-orange-500";
    case "trash":
      return "text-rose-500";
    case "archive":
      return "text-violet-500";
    default:
      return "text-muted-foreground";
  }
}

// accountName / accountInitials derive the header display name and avatar
// label from the signed-in owner email (local-part based).
function accountName(email: string): string {
  const local = email.split("@")[0]?.trim() ?? "";
  return local || email;
}

function accountInitials(email: string): string {
  const local = email.split("@")[0]?.trim() ?? "";
  const parts = local.split(/[.\s_-]+/).filter(Boolean);
  const first = parts[0];
  if (!first) return email.slice(0, 2).toUpperCase() || "?";
  const second = parts[1];
  if (!second) return first.slice(0, 2).toUpperCase();
  return (first.charAt(0) + second.charAt(0)).toUpperCase();
}
