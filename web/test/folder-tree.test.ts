import { describe, expect, it, vi } from 'vitest'
import { nextTick, ref, watch } from 'vue'
import { findFolderNode, openExpandedFolders, type FolderNode } from '~/utils/folder-tree'

function tree(): FolderNode[] {
  return [
    { path: 'org', folder: true, children: [{ path: 'org/app', folder: true }] },
    { path: 'readme.txt', folder: false }
  ]
}

describe('findFolderNode', () => {
  it('finds a nested node and nothing outside the tree', () => {
    const roots = tree()
    expect(findFolderNode(roots, 'org/app')?.path).toBe('org/app')
    expect(findFolderNode(roots, 'other')).toBeUndefined()
  })

  it('finds a node by its key when it has one', () => {
    const roots: FolderNode[] = [
      { key: 'first', path: '', folder: true, children: [{ key: 'first/app', path: 'app', folder: true }] },
      { key: 'second', path: '', folder: true, children: [{ key: 'second/app', path: 'app', folder: true }] }
    ]
    expect(findFolderNode(roots, 'second/app')).toBe(roots[1]!.children![0])
    expect(findFolderNode(roots, 'app')).toBeUndefined()
  })
})

describe('openExpandedFolders', () => {
  it('loads every expanded folder once', async () => {
    const roots = tree()
    const expanded = ref(['org'])
    const load = vi.fn(async (node: FolderNode) => [{ path: `${node.path}/x`, folder: false }])

    expect(await openExpandedFolders(() => roots, expanded, load)).toEqual([])

    expect(load).toHaveBeenCalledTimes(1)
    expect(expanded.value).toEqual(['org'])
    expect(findFolderNode(roots, 'org/x')).toBeDefined()
    expect(await openExpandedFolders(() => roots, expanded, load)).toEqual([])
    expect(load).toHaveBeenCalledTimes(1)
  })

  it('closes a folder that does not load, and the folders under it', async () => {
    const roots = tree()
    const expanded = ref(['org', 'org/app'])
    const refused = new Error('permission denied')
    const load = vi.fn(async () => {
      expanded.value = [...expanded.value, 'organic']
      throw refused
    })

    const failures = await openExpandedFolders(() => roots, expanded, load)

    expect(load).toHaveBeenCalledTimes(1)
    expect(expanded.value).toEqual(['organic'])
    expect(failures).toEqual([{ key: 'org', error: refused }])
    expect(findFolderNode(roots, 'org')?.loaded).toBeFalsy()
  })

  it('keeps a folder open when it was replaced before its first load failed', async () => {
    let roots = tree()
    const expanded = ref(['org'])
    const load = vi.fn(async () => {
      roots = tree()
      throw new Error('storage is down')
    })

    expect(await openExpandedFolders(() => roots, expanded, load)).toEqual([])
    expect(expanded.value).toEqual(['org'])
  })

  it('asks once for a folder that does not load when a watcher opens the folders', async () => {
    const roots = ref(tree())
    const expanded = ref<string[]>([])
    const load = vi.fn(async () => {
      throw new Error('permission denied')
    })
    const stop = watch([expanded, roots], () => openExpandedFolders(() => roots.value, expanded, load), { deep: true })

    expanded.value = ['org']
    await vi.waitFor(() => expect(expanded.value).toEqual([]))
    for (let i = 0; i < 10; i++) {
      await nextTick()
    }
    stop()

    expect(load).toHaveBeenCalledTimes(1)
  })
})
