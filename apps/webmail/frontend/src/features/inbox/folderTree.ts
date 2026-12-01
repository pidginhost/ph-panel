// folderTree turns the flat Mailbox/get list into the nested structure the
// sidebar renders.
//
// IMAP mailbox names may carry a hierarchy delimiter ("Projects/2026"). We
// keep the well-known roles (inbox, drafts, sent, …) flat at the top in
// conventional order, then nest custom folders by their path segments. A
// path segment that has no mailbox of its own becomes a synthetic parent
// (no id, not selectable) whose counts roll up from its descendants.

const DELIM = "/";

// ROLE_ORDER ranks the standard mailbox roles; anything else sorts after
// these, alphabetically by label.
const ROLE_ORDER: Record<string, number> = {
  inbox: 0,
  drafts: 1,
  sent: 2,
  junk: 3,
  trash: 4,
  archive: 5,
};

export interface FolderLike {
  id: string;
  name: string;
  role: string;
  unread: number;
  total: number;
}

export interface FolderNode {
  id?: string; // undefined for synthetic path parents
  treeKey: string;
  label: string;
  role: string;
  unread: number;
  total: number;
  depth: number;
  children: FolderNode[];
}

interface MutableNode extends FolderNode {
  children: MutableNode[];
  byChild: Map<string, MutableNode>;
}

function newNode(treeKey: string, label: string, depth: number): MutableNode {
  return {
    treeKey,
    label,
    role: "",
    unread: 0,
    total: 0,
    depth,
    children: [],
    byChild: new Map(),
  };
}

function roleLabel(role: string, name: string): string {
  switch (role) {
    case "inbox":
      return "Inbox";
    case "sent":
      return "Sent";
    case "drafts":
      return "Drafts";
    case "trash":
      return "Trash";
    case "archive":
      return "Archive";
    case "junk":
      return "Junk";
    default:
      return name;
  }
}

export function buildFolderTree(folders: FolderLike[] | undefined): FolderNode[] {
  if (!folders || folders.length === 0) return [];

  const roots: MutableNode[] = [];
  const rootBySegment = new Map<string, MutableNode>();

  for (const f of folders) {
    const isRole = f.role in ROLE_ORDER;
    const segments = isRole ? [f.name] : f.name.split(DELIM);

    let parentChildren = roots;
    let parentMap = rootBySegment;
    let parentKey = "";
    let depth = 0;
    let node: MutableNode | undefined;

    for (const [index, segment] of segments.entries()) {
      const treeKey = parentKey ? `${parentKey}${DELIM}${segment}` : segment;
      const isLeaf = index === segments.length - 1;
      const label = isRole && isLeaf ? roleLabel(f.role, f.name) : segment;

      node = parentMap.get(segment);
      if (!node) {
        node = newNode(treeKey, label, depth);
        parentChildren.push(node);
        parentMap.set(segment, node);
      } else if (isRole && isLeaf) {
        node.label = label;
      }
      parentChildren = node.children;
      parentMap = node.byChild;
      parentKey = treeKey;
      depth += 1;
    }

    if (node) {
      node.id = f.id;
      node.role = f.role;
      node.unread = f.unread;
      node.total = f.total;
    }
  }

  rollUpSynthetic(roots);
  sortTree(roots);
  return roots;
}

// rollUpSynthetic gives synthetic parents (no id) the sum of their
// descendant counts so collapsed branches still show a meaningful total.
function rollUpSynthetic(nodes: MutableNode[]): { unread: number; total: number } {
  let unread = 0;
  let total = 0;
  for (const node of nodes) {
    const child = rollUpSynthetic(node.children);
    if (node.id === undefined) {
      node.unread = child.unread;
      node.total = child.total;
    }
    unread += node.unread + (node.id === undefined ? 0 : child.unread);
    total += node.total + (node.id === undefined ? 0 : child.total);
  }
  return { unread, total };
}

function rank(node: MutableNode): number {
  return node.role in ROLE_ORDER ? ROLE_ORDER[node.role]! : 100;
}

function sortTree(nodes: MutableNode[]): void {
  nodes.sort((a, b) => {
    const ra = rank(a);
    const rb = rank(b);
    if (ra !== rb) return ra - rb;
    return a.label.localeCompare(b.label);
  });
  for (const node of nodes) sortTree(node.children);
}
