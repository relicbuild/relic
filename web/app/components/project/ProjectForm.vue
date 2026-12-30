<script setup lang="ts">
import * as z from 'zod'
import type { FormSubmitEvent } from '@nuxt/ui'
import { ProjectRole, type Project } from '~/gen/relic/v1/project_pb'

const props = defineProps<{
  project?: Project
  taken: string[]
  // membersOnly edits the members alone, as a project admin may.
  membersOnly?: boolean
}>()
const emit = defineEmits<{ close: [saved: boolean] }>()
const { projects } = useRelic()
const { me } = useSession()
const toast = useToast()

const roles = [
  { label: 'Admin', value: ProjectRole.ADMIN },
  { label: 'Developer', value: ProjectRole.DEVELOPER },
  { label: 'Viewer', value: ProjectRole.VIEWER }
]
const MiB = 1048576n
const maxQuotaMiB = 8796093022207

const memberSchema = z.object({
  name: requiredText(),
  group: z.boolean(),
  role: z.enum(ProjectRole)
})
const schema = z.object({
  key: requiredMatch(/^[a-z][a-z0-9]{1,31}$/, 'Invalid key')
    .refine(k => !!props.project || !props.taken.includes(k), alreadyExistsMessage),
  name: z.string(),
  description: z.string(),
  quotaMiB: z.number().int().min(0).max(maxQuotaMiB, 'At most 8 EiB'),
  members: z.array(memberSchema)
})
type Schema = z.output<typeof schema>
type Member = z.output<typeof memberSchema>

const p = props.project
const state = reactive<Schema>({
  key: p?.key ?? '',
  name: p?.name ?? '',
  description: p?.description ?? '',
  quotaMiB: sizeInUnits(p?.storageQuotaBytes ?? 0n, MiB),
  members: p?.members.map(m => ({ name: m.name, group: m.group, role: m.role })) ?? []
})
const form = useTemplateRef('form')
const reportSaveFailure = useSaveFailure(form, 'key')
const saving = ref(false)

function addMember() {
  state.members.push({ name: '', group: false, role: ProjectRole.DEVELOPER })
}

const memberKey = (m: Pick<Member, 'name' | 'group'>) => `${m.group ? 'group' : 'user'}:${m.name}`
const savedMembers = new Map<string, Member>(p?.members.map(m => [memberKey(m), { name: m.name, group: m.group, role: m.role }]))

function isOwnAdminRole(m?: Member): boolean {
  const user = me.value
  return !!user && m?.role === ProjectRole.ADMIN && (m.group ? user.groups.includes(m.name) : m.name === user.username)
}

async function putMember(key: string, member: Member) {
  await projects.addProjectMember({ key, member })
  savedMembers.set(memberKey(member), member)
}

async function removeMember(key: string, member: Member) {
  try {
    await projects.removeProjectMember({ key, name: member.name, group: member.group })
  } catch (err) {
    if (!isNotFound(err)) {
      throw err
    }
  }
  savedMembers.delete(memberKey(member))
}

async function saveMemberChanges(key: string, members: Member[]) {
  const wanted = new Set(members.map(memberKey))
  const changes = [
    ...members.filter(m => savedMembers.get(memberKey(m))?.role !== m.role).map(member => ({ member, save: putMember })),
    ...[...savedMembers.values()].filter(m => !wanted.has(memberKey(m))).map(member => ({ member, save: removeMember }))
  ]
  const endsOwnAdminRole = ({ member }: { member: Member }) => isOwnAdminRole(savedMembers.get(memberKey(member)))
  const ordered = [...changes.filter(c => !endsOwnAdminRole(c)), ...changes.filter(endsOwnAdminRole)]
  for (const { member, save } of ordered) {
    await save(key, member)
  }
}

async function onSubmit(event: FormSubmitEvent<Schema>) {
  const d = event.data
  saving.value = true
  try {
    if (props.membersOnly) {
      await saveMemberChanges(d.key, d.members)
    } else {
      await projects.putProject({
        project: {
          key: d.key,
          name: d.name,
          description: d.description,
          storageQuotaBytes: sizeInBytes(d.quotaMiB, MiB, props.project?.storageQuotaBytes),
          members: d.members
        }
      })
    }
    toast.add({ title: `Project ${d.key} saved`, color: 'success', icon: 'i-lucide-check' })
    emit('close', true)
  } catch (err) {
    reportSaveFailure('Could not save the project', err)
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <USlideover
    :title="project ? (membersOnly ? `Members of ${project.key}` : `Edit project ${project.key}`) : 'New project'"
    description="Members get their role's actions on the repositories whose project is this key."
    :content="{ onOpenAutoFocus: focusFirstField }"
    :close="{ onClick: () => emit('close', false) }"
  >
    <template #body>
      <UForm
        id="project-form"
        ref="form"
        :schema="schema"
        :state="state"
        class="space-y-5"
        @submit="onSubmit"
      >
        <template v-if="!membersOnly">
          <UFormField
            name="key"
            label="Key"
            :help="project ? undefined : '2 to 32 lower-case letters and digits, starting with a letter'"
            required
          >
            <UInput v-model="state.key" :disabled="!!project" class="w-full font-mono" />
          </UFormField>
          <UFormField name="name" label="Name">
            <UInput v-model="state.name" class="w-full" />
          </UFormField>
          <UFormField name="description" label="Description">
            <UInput v-model="state.description" class="w-full" />
          </UFormField>
          <UFormField name="quotaMiB" label="Storage quota (MiB)" description="0 for no quota.">
            <UInputNumber
              v-model="state.quotaMiB"
              allow-invalid
              :min="0"
              :max="maxQuotaMiB"
              class="w-full"
            />
          </UFormField>
        </template>

        <USeparator label="Members" />
        <p class="text-sm text-muted">
          Admins and developers read, deploy, annotate and delete in the project's repositories; viewers read. Admins
          also manage the members and the project's repositories.
        </p>
        <div v-for="(m, i) in state.members" :key="i" class="flex items-start gap-2">
          <UFormField :name="`members.${i}.name`" class="flex-1">
            <UInput
              v-model="m.name"
              :placeholder="m.group ? 'Group' : 'User'"
              :aria-label="`Member ${i + 1}`"
              class="w-full"
            />
          </UFormField>
          <USwitch v-model="m.group" label="Group" class="mt-1.5" />
          <USelect
            v-model="m.role"
            :items="roles"
            :aria-label="`Role of member ${i + 1}`"
            class="w-32"
          />
          <UButton
            icon="i-lucide-x"
            color="neutral"
            variant="ghost"
            :aria-label="`Remove member ${i + 1}`"
            @click="state.members.splice(i, 1)"
          />
        </div>
        <UButton
          icon="i-lucide-plus"
          color="neutral"
          variant="outline"
          label="Add member"
          @click="addMember()"
        />
      </UForm>
    </template>

    <template #footer>
      <UButton
        label="Cancel"
        color="neutral"
        variant="outline"
        @click="emit('close', false)"
      />
      <UButton
        type="submit"
        form="project-form"
        label="Save"
        :loading="saving"
      />
    </template>
  </USlideover>
</template>
