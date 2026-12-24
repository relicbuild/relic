import type { Ref } from 'vue'

export interface FolderNode {
  path: string
  key?: string
  folder: boolean
  loaded?: boolean
  children?: FolderNode[]
}

export function findFolderNode<T extends FolderNode>(nodes: T[] | undefined, key: string): T | undefined {
  for (const n of nodes ?? []) {
    const nodeKey = n.key ?? n.path
    if (nodeKey === key) {
      return n
    }
    if (key.startsWith(`${nodeKey}/`)) {
      return findFolderNode(n.children as T[] | undefined, key)
    }
  }
}

export interface FolderFailure {
  key: string
  error: unknown
}

export async function openExpandedFolders<T extends FolderNode>(
  currentRoots: () => T[] | undefined,
  expanded: Ref<string[]>,
  load: (node: T) => Promise<T[]>
): Promise<FolderFailure[]> {
  const failures: FolderFailure[] = []

  for (const key of expanded.value) {
    if (!expanded.value.includes(key)) {
      continue
    }
    const node = findFolderNode(currentRoots(), key)
    if (!node?.folder || node.loaded) {
      continue
    }
    node.loaded = true
    try {
      node.children = await load(node)
    } catch (error) {
      if (findFolderNode(currentRoots(), key) !== node) {
        continue
      }
      expanded.value = expanded.value.filter(k => k !== key && !k.startsWith(`${key}/`))
      node.loaded = false
      failures.push({ key, error })
    }
  }

  return failures
}
