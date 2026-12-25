import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { mountSuspended } from '@nuxt/test-utils/runtime'
import { create } from '@bufbuild/protobuf'
import { Code, ConnectError } from '@connectrpc/connect'
import { AddProjectMemberResponseSchema, ProjectRole, ProjectSchema, RemoveProjectMemberResponseSchema } from '~/gen/relic/v1/project_pb'
import { PrincipalSchema } from '~/gen/relic/v1/session_pb'
import ProjectForm from '~/components/project/ProjectForm.vue'

const project = create(ProjectSchema, {
  key: 'web',
  members: [
    { name: 'alice', role: ProjectRole.ADMIN },
    { name: 'bob', role: ProjectRole.DEVELOPER }
  ]
})

async function click(selector: string) {
  document.body.querySelector<HTMLElement>(selector)!.click()
  await nextTick()
}

async function save() {
  document.body.querySelector('#project-form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }))
}

describe('project members form', () => {
  beforeEach(() => {
    useSession().me.value = create(PrincipalSchema, { username: 'alice' })
  })

  afterEach(() => {
    vi.restoreAllMocks()
    useToast().clear()
    useSession().me.value = null
  })

  async function mountForm() {
    const calls: string[] = []
    const { projects } = useRelic()
    const add = vi.spyOn(projects, 'addProjectMember').mockImplementation(async ({ member }) => {
      calls.push(`add ${member?.name}`)
      return create(AddProjectMemberResponseSchema)
    })
    const remove = vi.spyOn(projects, 'removeProjectMember').mockImplementation(async ({ name }) => {
      calls.push(`remove ${name}`)
      return create(RemoveProjectMemberResponseSchema)
    })
    const form = await mountSuspended(ProjectForm, {
      props: { project, taken: [], membersOnly: true },
      attrs: { open: true }
    })
    await vi.waitFor(() => expect(document.body.querySelector('#project-form')).not.toBeNull())
    return { form, calls, add, remove }
  }

  it('adds first, removes after, and removes the signed-in admin last', async () => {
    const { form, calls, add } = await mountForm()
    add.mockRejectedValueOnce(new ConnectError('unavailable', Code.Unavailable))
    await click('[aria-label="Remove member 1"]')
    await click('[aria-label="Remove member 1"]')
    const addMember = [...document.body.querySelectorAll('button')].find(b => b.textContent?.trim() === 'Add member')
    addMember!.click()
    await nextTick()
    const name = document.body.querySelector<HTMLInputElement>('input[aria-label="Member 1"]')!
    name.value = 'carol'
    name.dispatchEvent(new Event('input', { bubbles: true }))
    await nextTick()

    await save()
    await vi.waitFor(() => expect(useToast().toasts.value.map(t => t.title)).toContain('Could not save the project'))
    expect(calls).toEqual([])

    await save()
    await vi.waitFor(() => expect(form.emitted('close')).toEqual([[true]]))
    expect(calls).toEqual(['add carol', 'remove bob', 'remove alice'])

    form.unmount()
  }, 60000)

  it('takes a member that is already gone as removed', async () => {
    const { form, remove } = await mountForm()
    remove.mockRejectedValueOnce(new ConnectError('project member not found', Code.NotFound))
    await click('[aria-label="Remove member 2"]')

    await save()
    await vi.waitFor(() => expect(form.emitted('close')).toEqual([[true]]))
    expect(remove).toHaveBeenCalledExactlyOnceWith({ key: 'web', name: 'bob', group: false })

    form.unmount()
  }, 60000)
})
