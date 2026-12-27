import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import { mountSuspended } from '@nuxt/test-utils/runtime'
import { create } from '@bufbuild/protobuf'
import { Code, ConnectError } from '@connectrpc/connect'
import { ItemSchema, StatItemResponseSchema, CopyItemResponseSchema, MoveItemResponseSchema } from '~/gen/relic/v1/artifact_pb'
import { ListRepositoriesResponseSchema } from '~/gen/relic/v1/repository_pb'
import ArtifactCopyModal from '~/components/artifact/ArtifactCopyModal.vue'
import ArtifactUploadModal from '~/components/artifact/ArtifactUploadModal.vue'

const { artifacts, repositories } = useRelic()

function button(label: string): HTMLButtonElement | undefined {
  return [...document.body.querySelectorAll('button')].find(b => b.textContent?.trim() === label)
}

async function press(label: string) {
  await vi.waitFor(() => expect(button(label)?.disabled).toBe(false))
  button(label)!.click()
  await flushPromises()
}

afterEach(() => {
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  clearNuxtData()
})

describe.each([
  { move: false, verb: 'Copy' },
  { move: true, verb: 'Move' }
])('$verb onto an existing file', ({ move, verb }) => {
  it('asks before it replaces the file', async () => {
    vi.spyOn(repositories, 'listRepositories').mockResolvedValue(create(ListRepositoriesResponseSchema, {}))
    const createOnly: boolean[] = []
    const refuseFirst = (req: { createOnly?: boolean }) => {
      createOnly.push(!!req.createOnly)
      if (req.createOnly) {
        throw new ConnectError('libs/README.md already exists', Code.AlreadyExists)
      }
    }
    vi.spyOn(artifacts, 'copyItem').mockImplementation(async (req) => {
      refuseFirst(req)
      return create(CopyItemResponseSchema, {})
    })
    vi.spyOn(artifacts, 'moveItem').mockImplementation(async (req) => {
      refuseFirst(req)
      return create(MoveItemResponseSchema, {})
    })

    const closed = vi.fn()
    const modal = await mountSuspended(ArtifactCopyModal, {
      props: { repo: 'libs', path: 'a.txt', name: 'a.txt', move, onClose: closed },
      attrs: { open: true }
    })
    const form = modal.findComponent({ name: 'UForm' })
    form.props('state').toRepository = 'libs'
    form.props('state').toPath = 'README.md'
    await flushPromises()

    await press(verb)
    await vi.waitFor(() => expect(document.body.textContent).toContain('libs/README.md already exists'))
    expect(closed).not.toHaveBeenCalled()

    form.props('state').toPath = 'other.md'
    await flushPromises()
    expect(document.body.textContent).not.toContain('already exists')
    expect(button('Replace')).toBeUndefined()

    await press(verb)
    await press('Replace')
    await vi.waitFor(() => expect(closed).toHaveBeenCalledWith(true))
    expect(createOnly).toEqual([true, true, false])
    modal.unmount()
  }, 60000)
})

describe('upload of an existing file', () => {
  const requests: { url: string, createOnly: boolean }[] = []
  let refused: string[] = []

  beforeEach(() => {
    requests.length = 0
    refused = []
    vi.stubGlobal('XMLHttpRequest', class {
      upload = {}
      status = 0
      statusText = ''
      responseText = '{}'
      onload = () => {}
      url = ''
      createOnly = false
      open(_: string, url: string) {
        this.url = url
      }

      setRequestHeader(name: string, value: string) {
        this.createOnly ||= name === 'If-None-Match' && value === '*'
      }

      send() {
        requests.push({ url: this.url, createOnly: this.createOnly })
        this.status = this.createOnly && refused.some(name => this.url.endsWith(name)) ? 412 : 201
        this.onload()
      }
    })
  })

  it.each([
    { name: 'before sending it', stored: ['docs/old.txt'], late: [], sent: ['new.txt', 'old.txt'] },
    { name: 'when it appears meanwhile', stored: [], late: ['old.txt'], sent: ['new.txt', 'old.txt', 'old.txt'] }
  ])('asks $name', async ({ stored, late, sent }) => {
    refused = late
    vi.spyOn(artifacts, 'statItem').mockImplementation(async (req) => {
      if (!(stored as string[]).includes(req.path ?? '')) {
        throw new ConnectError('not found', Code.NotFound)
      }
      return create(StatItemResponseSchema, { item: create(ItemSchema, { path: req.path }) })
    })
    const closed = vi.fn()
    const modal = await mountSuspended(ArtifactUploadModal, {
      props: {
        repo: 'libs',
        deployRepository: 'libs',
        folder: 'docs',
        files: [new File(['1'], 'new.txt'), new File(['2'], 'old.txt')],
        onClose: closed
      },
      attrs: { open: true }
    })

    await vi.waitFor(() => expect(button('Upload 2 files')?.disabled).toBe(false))
    const upload = button('Upload 2 files')!
    upload.click()
    upload.click()
    await vi.waitFor(() => expect(document.body.textContent).toContain('Already exists'))
    expect(closed).not.toHaveBeenCalled()

    await press('Replace 1 file')
    await vi.waitFor(() => expect(closed).toHaveBeenCalledWith('docs'))
    expect(requests.map(r => r.url.split('/').pop())).toEqual(sent)
    expect(requests.map(r => r.createOnly)).toEqual(sent.map((_, i) => i < sent.length - 1))
    modal.unmount()
  }, 60000)
})
