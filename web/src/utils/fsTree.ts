import type { FileItem } from '../types';

/**
 * Computes recursive size and file count for a directory or volume.
 */
export function computeDirectoryStats(
  allFiles: FileItem[],
  volumeId: string,
  rootFolderId: string | null = null
): { fileCount: number; folderCount: number; totalBytes: number } {
  const volumeItems = allFiles.filter((f) => f.volumeId === volumeId);

  if (rootFolderId === null) {
    let fileCount = 0;
    let folderCount = 0;
    let totalBytes = 0;
    for (const item of volumeItems) {
      if (item.isDir) {
        folderCount++;
      } else {
        fileCount++;
        totalBytes += item.size;
      }
    }
    return { fileCount, folderCount, totalBytes };
  }

  // BFS/DFS from rootFolderId
  const childrenMap = new Map<string | null, FileItem[]>();
  for (const item of volumeItems) {
    const list = childrenMap.get(item.parentId) || [];
    list.push(item);
    childrenMap.set(item.parentId, list);
  }

  let fileCount = 0;
  let folderCount = 0;
  let totalBytes = 0;
  const stack: string[] = [rootFolderId];

  while (stack.length > 0) {
    const currentId = stack.pop()!;
    const children = childrenMap.get(currentId) || [];
    for (const child of children) {
      if (child.isDir) {
        folderCount++;
        stack.push(child.id);
      } else {
        fileCount++;
        totalBytes += child.size;
      }
    }
  }

  return { fileCount, folderCount, totalBytes };
}

/**
 * computeDirectorySizes aggregates total descendant file bytes for each directory in O(N) time.
 */
export function computeDirectorySizes(allFiles: FileItem[], vol?: string): Map<string, number> {
  const dirsById = new Map<string, FileItem>();
  const subtree = new Map<string, number>();
  for (const item of allFiles) {
    if (vol !== undefined && item.volumeId !== vol) continue;
    if (item.isDir) {
      dirsById.set(item.id, item);
      subtree.set(item.id, 0);
    }
  }
  if (dirsById.size === 0) return subtree;

  // Build directory-only adjacency list and accumulate direct leaf file sizes into parent directories.
  const dirChildren = new Map<string, FileItem[]>();
  const roots: FileItem[] = [];
  for (const item of allFiles) {
    if (vol !== undefined && item.volumeId !== vol) continue;
    const parent = item.parentId ? dirsById.get(item.parentId) : undefined;
    const sameVolParent = parent && parent.volumeId === item.volumeId ? parent : undefined;
    if (item.isDir) {
      if (sameVolParent) {
        const list = dirChildren.get(sameVolParent.id);
        if (list) list.push(item);
        else dirChildren.set(sameVolParent.id, [item]);
      } else {
        roots.push(item);
      }
    } else if (sameVolParent) {
      subtree.set(sameVolParent.id, (subtree.get(sameVolParent.id) ?? 0) + item.size);
    }
  }

  const VISITING = 1;
  const DONE = 2;
  const state = new Map<string, number>();
  const broken = new Set<string>();
  const order: FileItem[] = [];

  const visit = (start: FileItem): void => {
    const stack: { item: FileItem; index: number }[] = [{ item: start, index: 0 }];
    state.set(start.id, VISITING);
    while (stack.length > 0) {
      const frame = stack[stack.length - 1]!;
      const kids = dirChildren.get(frame.item.id);
      if (kids && frame.index < kids.length) {
        const child = kids[frame.index++]!;
        const s = state.get(child.id) ?? 0;
        if (s === DONE) continue;
        if (s === VISITING) {
          broken.add(child.id);
          continue;
        }
        state.set(child.id, VISITING);
        stack.push({ item: child, index: 0 });
      } else {
        state.set(frame.item.id, DONE);
        order.push(frame.item);
        stack.pop();
      }
    }
  };

  for (const root of roots) {
    if ((state.get(root.id) ?? 0) !== DONE) visit(root);
  }
  for (const dir of dirsById.values()) {
    if ((state.get(dir.id) ?? 0) !== DONE) visit(dir);
  }

  for (let i = 0; i < order.length; i += 1) {
    const dir = order[i]!;
    if (broken.has(dir.id)) continue;
    const parent = dir.parentId ? dirsById.get(dir.parentId) : undefined;
    if (parent && parent.volumeId === dir.volumeId) {
      subtree.set(parent.id, (subtree.get(parent.id) ?? 0) + (subtree.get(dir.id) ?? 0));
    }
  }

  return subtree;
}

/**
 * buildPathById constructs an id -> full path map in linear time with cycle protection.
 */
export function buildPathById(allFiles: FileItem[]): Map<string, string> {
  const dirsById = new Map<string, FileItem>();
  for (const item of allFiles) {
    if (item.isDir) dirsById.set(item.id, item);
  }

  const keyOf = (item: FileItem): string => `${item.volumeId}\u0000${item.id}`;
  const dirPathMemo = new Map<string, string>();
  const tainted = new Set<string>();
  const result = new Map<string, string>();

  // Direct ancestor walk identical to getItemFullPath: same-volume dirs only, visited breaks cycles.
  const directPath = (item: FileItem): string => {
    const names: string[] = [];
    let cursor: string | null = item.parentId;
    const visited = new Set<string>();
    while (cursor && !visited.has(cursor)) {
      visited.add(cursor);
      const folder = dirsById.get(cursor);
      if (!folder || folder.volumeId !== item.volumeId) break;
      names.push(folder.name);
      cursor = folder.parentId;
    }
    if (names.length === 0) return `/${item.name}`;
    names.reverse();
    return `/${names.join('/')}/${item.name}`;
  };

  for (const item of allFiles) {
    if (!item.parentId) {
      const path = `/${item.name}`;
      if (item.isDir) dirPathMemo.set(keyOf(item), path);
      result.set(item.id, path);
      continue;
    }

    if (item.isDir) {
      const memo = dirPathMemo.get(keyOf(item));
      if (memo !== undefined) {
        result.set(item.id, memo);
        continue;
      }
    }

    // Fast path: parent directory is already memoized (avoids allocating up[] and visited Set).
    const directParent = dirsById.get(item.parentId);
    if (!directParent || directParent.volumeId !== item.volumeId) {
      const path = `/${item.name}`;
      if (item.isDir) dirPathMemo.set(keyOf(item), path);
      result.set(item.id, path);
      continue;
    }
    const parentMemo = dirPathMemo.get(keyOf(directParent));
    if (parentMemo !== undefined) {
      const path = `${parentMemo}/${item.name}`;
      if (item.isDir) dirPathMemo.set(keyOf(item), path);
      result.set(item.id, path);
      continue;
    }

    const up: FileItem[] = [];
    const visited = new Set<string>();
    let cursor: string | null = item.parentId;
    let base = '';
    let hitCycle = false;
    while (cursor) {
      if (visited.has(cursor)) {
        hitCycle = true;
        break;
      }
      visited.add(cursor);
      const anc = dirsById.get(cursor);
      if (!anc || anc.volumeId !== item.volumeId) break;
      const ancKey = keyOf(anc);
      if (tainted.has(ancKey)) {
        hitCycle = true;
        break;
      }
      const memo = dirPathMemo.get(ancKey);
      if (memo !== undefined) {
        base = memo;
        break;
      }
      up.push(anc);
      cursor = anc.parentId;
    }

    let path: string;
    if (hitCycle) {
      path = directPath(item);
      if (item.isDir) tainted.add(keyOf(item));
      for (const anc of up) tainted.add(keyOf(anc));
    } else {
      let prefix = base;
      for (let i = up.length - 1; i >= 0; i -= 1) {
        const anc = up[i]!;
        prefix = prefix ? `${prefix}/${anc.name}` : `/${anc.name}`;
        dirPathMemo.set(keyOf(anc), prefix);
      }
      path = prefix ? `${prefix}/${item.name}` : `/${item.name}`;
      if (item.isDir) dirPathMemo.set(keyOf(item), path);
    }
    result.set(item.id, path);
  }
  return result;
}

/**
 * Returns all descendant IDs (including the target IDs themselves) for recursive deletion in O(N) time.
 */
export function collectRecursiveDeleteIds(allFiles: FileItem[], targetIds: string[]): Set<string> {
  const toDelete = new Set<string>(targetIds);
  if (toDelete.size === 0 || allFiles.length === 0) return toDelete;

  const childrenByParent = new Map<string, string[]>();
  for (const item of allFiles) {
    if (!item.parentId) continue;
    const list = childrenByParent.get(item.parentId);
    if (list) list.push(item.id);
    else childrenByParent.set(item.parentId, [item.id]);
  }

  const stack = Array.from(toDelete);
  while (stack.length > 0) {
    const id = stack.pop()!;
    const children = childrenByParent.get(id);
    if (!children) continue;
    for (let i = 0; i < children.length; i += 1) {
      const childId = children[i]!;
      if (!toDelete.has(childId)) {
        toDelete.add(childId);
        stack.push(childId);
      }
    }
  }
  return toDelete;
}

/**
 * Checks if moving a folder into targetParentId would create a cycle (moving into itself or its own descendant).
 */
export function canMoveItemsToFolder(
  allFiles: FileItem[],
  movingIds: string[],
  targetParentId: string | null
): boolean {
  if (targetParentId === null) return true;
  const forbiddenTargets = collectRecursiveDeleteIds(allFiles, movingIds);
  return !forbiddenTargets.has(targetParentId);
}

/**
 * Builds the breadcrumb trail from root to the given folder ID in O(N) time.
 */
export function buildBreadcrumbs(
  allFiles: FileItem[],
  volumeId: string,
  currentFolderId: string | null
): FileItem[] {
  const trail: FileItem[] = [];
  if (!currentFolderId) return trail;

  const byId = new Map<string, FileItem>();
  for (const item of allFiles) {
    if (item.volumeId === volumeId && item.isDir) {
      byId.set(item.id, item);
    }
  }

  let cursor: string | null = currentFolderId;
  const visited = new Set<string>();
  while (cursor && !visited.has(cursor)) {
    visited.add(cursor);
    const folder = byId.get(cursor);
    if (!folder) break;
    trail.push(folder);
    cursor = folder.parentId;
  }
  trail.reverse();
  return trail;
}

/**
 * Builds human-readable full path for an item inside its volume.
 */
export function getItemFullPath(allFiles: FileItem[], item: FileItem): string {
  const crumbs = buildBreadcrumbs(allFiles, item.volumeId, item.parentId);
  const prefix = crumbs.map((c) => c.name).join('/');
  return prefix ? `/${prefix}/${item.name}` : `/${item.name}`;
}
