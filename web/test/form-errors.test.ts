import { afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises } from '@vue/test-utils'
import { mountSuspended } from '@nuxt/test-utils/runtime'
import { Code, ConnectError } from '@connectrpc/connect'
import { create } from '@bufbuild/protobuf'
import { defineComponent, h } from 'vue'
import { UTheme } from '#components'
import { ListProjectsResponseSchema } from '~/gen/relic/v1/project_pb'
import RepositoryForm from '~/components/admin/RepositoryForm.vue'

const { projects, repositories } = useRelic()

const nameField = () => document.body.querySelector<HTMLInputElement>('input[name="name"]')!
const errors = () => [...document.body.querySelectorAll('[data-slot="error"]')].map(e => e.textContent?.trim())

async function submit() {
  document.body.querySelector<HTMLButtonElement>('button[type="submit"]')!.click()
  await flushPromises()
}

async function openForm() {
  vi.spyOn(projects, 'listProjects').mockResolvedValue(create(ListProjectsResponseSchema, {}))
  const form = await mountSuspended(defineComponent({
    setup: () => () => h(UTheme, { props: formDefaults }, () => h(RepositoryForm, { repositories: [], open: true }))
  }))
  await vi.waitFor(() => expect(nameField()).toBeTruthy())
  return form
}

afterEach(() => {
  vi.restoreAllMocks()
  clearNuxtData()
})

describe('RepositoryForm', () => {
  it('opens with the focus in a field and shows no error for a field that was only visited', async () => {
    const form = await openForm()
    await vi.waitFor(() => expect(document.activeElement?.closest('form')?.id).toBe('repository-form'))
    nameField().focus()
    nameField().blur()
    await flushPromises()
    expect(errors()).toEqual([])

    await submit()
    await vi.waitFor(() => expect(errors()).toEqual(['Required']))
    form.unmount()
  }, 60000)

  it('shows a taken name under the field', async () => {
    vi.spyOn(repositories, 'createRepository').mockRejectedValue(new ConnectError('case insensitive repository key already exists: npm-local', Code.AlreadyExists))
    const form = await openForm()
    form.findComponent({ name: 'UForm' }).props('state').name = 'NPM-LOCAL'
    await flushPromises()
    await submit()
    await vi.waitFor(() => expect(errors()).toEqual(['Already exists']))
    form.unmount()
  }, 60000)
})
