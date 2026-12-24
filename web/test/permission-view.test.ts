import { describe, expect, it } from 'vitest'
import { create } from '@bufbuild/protobuf'
import { Action, PermissionSchema, ResourceKind } from '~/gen/relic/v1/security_pb'
import { permissionView } from '~/utils/mappers'

describe('permissionView', () => {
  it('joins the grants of one principal without repeating actions', () => {
    const view = permissionView(create(PermissionSchema, {
      name: 'developers',
      rules: [{
        resource: ResourceKind.REPOSITORY,
        grants: [
          { principal: { case: 'user', value: 'alice' }, actions: [Action.READ] },
          { principal: { case: 'group', value: 'alice' }, actions: [Action.DELETE] },
          { principal: { case: 'user', value: 'alice' }, actions: [Action.READ, Action.WRITE] },
          { principal: { case: 'group', value: 'alice' }, actions: [Action.ANNOTATE] }
        ]
      }]
    }))

    expect(view.users).toEqual({ alice: ['read', 'write'] })
    expect(view.groups).toEqual({ alice: ['delete', 'annotate'] })
  })
})
