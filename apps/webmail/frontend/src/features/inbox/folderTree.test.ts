// folderTree builds the nested folder structure the sidebar renders.
//
// Mailbox names from Mailbox/get may carry an IMAP hierarchy delimiter
// ("Projects/2026"). buildFolderTree turns the flat list into a tree:
// well-known roles stay at the top in conventional order, custom folders
// nest under synthetic parents for path segments that have no mailbox of
// their own, and counts roll up into those synthetic parents.

import { describe, expect, it } from "vitest";
import { buildFolderTree } from "./folderTree";

interface Box {
  id: string;
  name: string;
  role: string;
  unread: number;
  total: number;
}

function box(p: Partial<Box> & { id: string; name: string }): Box {
  return { role: "", unread: 0, total: 0, ...p };
}

describe("buildFolderTree", () => {
  it("keeps role folders flat in conventional order", () => {
    const tree = buildFolderTree([
      box({ id: "s", name: "Sent", role: "sent" }),
      box({ id: "i", name: "INBOX", role: "inbox", unread: 3, total: 10 }),
      box({ id: "t", name: "Trash", role: "trash" }),
    ]);
    expect(tree.map((n) => n.id)).toEqual(["i", "s", "t"]);
    expect(tree.every((n) => n.children.length === 0)).toBe(true);
    expect(tree[0]!.depth).toBe(0);
  });

  it("nests a custom folder under a synthetic parent", () => {
    const tree = buildFolderTree([
      box({ id: "i", name: "INBOX", role: "inbox" }),
      box({ id: "p2026", name: "Projects/2026", unread: 1, total: 5 }),
    ]);
    const projects = tree.find((n) => n.label === "Projects")!;
    expect(projects.id).toBeUndefined(); // synthetic, not selectable
    expect(projects.depth).toBe(0);
    expect(projects.children.map((c) => c.label)).toEqual(["2026"]);
    const child = projects.children[0]!;
    expect(child.id).toBe("p2026");
    expect(child.depth).toBe(1);
    expect(child.total).toBe(5);
  });

  it("uses the real mailbox when an intermediate segment exists", () => {
    const tree = buildFolderTree([
      box({ id: "proj", name: "Projects", unread: 2, total: 4 }),
      box({ id: "p2026", name: "Projects/2026", unread: 1, total: 5 }),
    ]);
    const projects = tree.find((n) => n.label === "Projects")!;
    expect(projects.id).toBe("proj");
    expect(projects.total).toBe(4); // own count, not rolled up
    expect(projects.children.map((c) => c.id)).toEqual(["p2026"]);
  });

  it("nests children under a prettified special-use parent", () => {
    const tree = buildFolderTree([
      box({ id: "i", name: "INBOX", role: "inbox", total: 3 }),
      box({ id: "child", name: "INBOX/Projects", unread: 1, total: 2 }),
    ]);
    expect(tree.map((n) => n.label)).toEqual(["Inbox"]);
    expect(tree[0]!.id).toBe("i");
    expect(tree[0]!.children.map((c) => c.label)).toEqual(["Projects"]);
    expect(tree[0]!.children[0]!.id).toBe("child");
  });

  it("rolls descendant counts into synthetic parents", () => {
    const tree = buildFolderTree([
      box({ id: "a", name: "Work/A", unread: 2, total: 3 }),
      box({ id: "b", name: "Work/B", unread: 1, total: 4 }),
    ]);
    const work = tree.find((n) => n.label === "Work")!;
    expect(work.id).toBeUndefined();
    expect(work.unread).toBe(3);
    expect(work.total).toBe(7);
  });

  it("sorts custom folders alphabetically after role folders", () => {
    const tree = buildFolderTree([
      box({ id: "z", name: "Zebra" }),
      box({ id: "i", name: "INBOX", role: "inbox" }),
      box({ id: "a", name: "Apple" }),
    ]);
    expect(tree.map((n) => n.label)).toEqual(["Inbox", "Apple", "Zebra"]);
  });
});
