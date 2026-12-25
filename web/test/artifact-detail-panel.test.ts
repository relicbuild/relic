import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mountSuspended } from '@nuxt/test-utils/runtime'
import { create } from '@bufbuild/protobuf'
import { DeleteItemResponseSchema, DeletePropertiesResponseSchema, GetItemDetailsResponseSchema, type GetItemDetailsResponse } from '~/gen/relic/v1/artifact_pb'
import { PrincipalSchema } from '~/gen/relic/v1/session_pb'
import { UDropdownMenu } from '#components'
import ArtifactDetailPanel from '~/components/artifact/ArtifactDetailPanel.vue'
import ArtifactPropertiesTab from '~/components/artifact/ArtifactPropertiesTab.vue'

function details(path: string): GetItemDetailsResponse {
  return create(GetItemDetailsResponseSchema, {
    item: { repository: 'files', path, name: path },
    canDelete: true
  })
}

async function openDialog() {
  return await vi.waitFor(() => {
    const dialog = useOverlay().overlays.find(o => o.isOpen)
    expect(dialog).toBeDefined()
    return dialog!
  })
}

describe('artifact actions while another item is selected', () => {
  beforeEach(() => {
    useSession().me.value = create(PrincipalSchema, { username: 'dev' })
  })

  afterEach(() => {
    useOverlay().closeAll()
    vi.restoreAllMocks()
    clearNuxtData()
    useSession().me.value = null
  })

  async function mountPanel(second: Promise<GetItemDetailsResponse>) {
    const { artifacts } = useRelic()
    const getItemDetails = vi.spyOn(artifacts, 'getItemDetails')
      .mockImplementation(({ path }) => path === 'second.bin' ? second : Promise.resolve(details('first.bin')))
    const deleteItem = vi.spyOn(artifacts, 'deleteItem').mockResolvedValue(create(DeleteItemResponseSchema))
    const panel = await mountSuspended(ArtifactDetailPanel, { props: { repo: 'files', path: 'first.bin' } })
    const startDelete = () => {
      const actions = panel.findComponent(UDropdownMenu).props('items').flat()
      actions.find((action: { label: string }) => action.label === 'Delete').onSelect()
    }
    const selectSecond = async () => {
      await panel.setProps({ path: 'second.bin' })
      await vi.waitFor(() => expect(getItemDetails.mock.lastCall?.[0].path).toBe('second.bin'))
    }
    return { panel, deleteItem, startDelete, selectSecond }
  }

  it('deletes the item it shows while the next one loads', async () => {
    const { panel, deleteItem, startDelete, selectSecond } = await mountPanel(new Promise(() => {}))
    await selectSecond()
    startDelete()

    const dialog = await openDialog()
    expect(dialog.props).toMatchObject({ title: 'Delete first.bin?' })
    useOverlay().close(dialog.id, true)

    await vi.waitFor(() => expect(panel.emitted('deleted')).toEqual([['first.bin']]))
    expect(deleteItem).toHaveBeenCalledExactlyOnceWith({ repository: 'files', path: 'first.bin' })
  })

  it('deletes the item the dialog names after another one loaded', async () => {
    const { panel, deleteItem, startDelete, selectSecond } = await mountPanel(Promise.resolve(details('second.bin')))
    startDelete()
    const dialog = await openDialog()
    await selectSecond()
    await vi.waitFor(() => expect(panel.text()).toContain('second.bin'))
    useOverlay().close(dialog.id, true)

    await vi.waitFor(() => expect(panel.emitted('deleted')).toEqual([['first.bin']]))
    expect(deleteItem).toHaveBeenCalledExactlyOnceWith({ repository: 'files', path: 'first.bin' })
  })

  it('removes a property from the item the dialog was opened for', async () => {
    const deleteProperties = vi.spyOn(useRelic().artifacts, 'deleteProperties').mockResolvedValue(create(DeletePropertiesResponseSchema))
    const tab = await mountSuspended(ArtifactPropertiesTab, {
      props: { repo: 'files', path: 'first.bin', folder: false, properties: { stage: ['test'] }, canEdit: true }
    })
    await tab.find('[aria-label="Remove"]').trigger('click')
    const dialog = await openDialog()
    await tab.setProps({ path: 'second.bin' })
    useOverlay().close(dialog.id, true)

    await vi.waitFor(() => expect(deleteProperties).toHaveBeenCalledExactlyOnceWith({ repository: 'files', path: 'first.bin', keys: ['stage'] }))
  })
})
