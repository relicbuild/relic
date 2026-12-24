import { afterEach, describe, expect, it, vi } from 'vitest'
import { mountSuspended } from '@nuxt/test-utils/runtime'
import { create } from '@bufbuild/protobuf'
import { GetNpmPackageResponseSchema } from '~/gen/relic/v1/package_pb'
import ArtifactNpmPackageTab from '~/components/artifact/ArtifactNpmPackageTab.vue'

describe('npm package tab', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    clearNuxtData()
  })

  it.each([
    { name: 'a plain version as it is', version: '1.0.0', command: 'npm install @example/app@1.0.0' },
    { name: 'a version with shell syntax quoted', version: '1.0.0; echo injected', command: 'npm install \'@example/app@1.0.0; echo injected\'' }
  ])('shows $name in the install command', async ({ version, command }) => {
    vi.spyOn(useRelic().packages, 'getNpmPackage').mockResolvedValue(create(GetNpmPackageResponseSchema, {
      name: '@example/app',
      version
    }))

    const tab = await mountSuspended(ArtifactNpmPackageTab, { props: { repo: 'npm-local', path: 'app.tgz' } })

    await vi.waitFor(() => expect(tab.find('dd.font-mono span').text()).toBe(command))
  })
})
