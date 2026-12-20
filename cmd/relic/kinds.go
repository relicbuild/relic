package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
)

type kind struct {
	name      string
	aliases   []string
	nameField string
	columns   []string
	new       func() proto.Message
	list      func(context.Context, *client) ([]proto.Message, error)
	// get answers a connect.CodeNotFound error for a missing resource.
	get    func(context.Context, *client, string) (proto.Message, error)
	create func(context.Context, *client, proto.Message) error
	// update saves what differs between before and after.
	update  func(ctx context.Context, c *client, before, after proto.Message) error
	delete  func(context.Context, *client, string) error
	ignored []string
	// sets are top-level lists of strings the server keeps sorted and
	// without repeats, compared regardless of order and repeats.
	sets    []string
	prepare func(map[string]any)
	// nouns are the singular and the plural in messages; the first two aliases when empty.
	nouns [2]string
	// command is the command that manages the kind; the first alias when empty.
	command string
	// example is a name for examples; acme when empty.
	example string
}

func (k *kind) singular() string {
	return cmp.Or(k.nouns[0], k.aliases[0])
}

func (k *kind) plural() string {
	return cmp.Or(k.nouns[1], k.aliases[1])
}

func (k *kind) commandPath() string {
	return cmp.Or(k.command, k.aliases[0])
}

func (k *kind) exampleName() string {
	return cmp.Or(k.example, "acme")
}

func withArticle(noun string) string {
	if strings.ContainsRune("aeioAEIOL", rune(noun[0])) {
		return "an " + noun
	}

	return "a " + noun
}

const apiVersion = "relic.build/v1"

var kinds = []*kind{
	{
		name: "Repository",
		aliases: []string{
			"repository",
			"repositories",
			"repo",
			"repos",
		},
		nameField: "name",
		columns: []string{
			"class",
			"format",
			"project",
			"remote.url",
		},
		new: func() proto.Message {
			return &relicv1.Repository{}
		},
		list: func(ctx context.Context, c *client) ([]proto.Message, error) {
			r, err := c.repositories.ListRepositories(ctx, &relicv1.ListRepositoriesRequest{})
			return messages(r, err, (*relicv1.ListRepositoriesResponse).GetRepositories)
		},
		get: func(ctx context.Context, c *client, name string) (proto.Message, error) {
			r, err := c.repositories.GetRepository(ctx, &relicv1.GetRepositoryRequest{
				Name: name,
			})

			return message(r, err, (*relicv1.GetRepositoryResponse).GetRepository)
		},
		create: func(ctx context.Context, c *client, m proto.Message) error {
			_, err := c.repositories.CreateRepository(
				ctx,
				&relicv1.CreateRepositoryRequest{
					Repository: m.(*relicv1.Repository),
				},
			)

			return err
		},
		update: changed(func(ctx context.Context, c *client, m proto.Message, s saving) error {
			_, err := c.repositories.UpdateRepository(
				ctx,
				&relicv1.UpdateRepositoryRequest{
					Repository: m.(*relicv1.Repository),
					UpdateMask: s.mask,
					Expected:   s.expected,
				},
			)

			return err
		}),
		delete: func(ctx context.Context, c *client, name string) error {
			_, err := c.repositories.DeleteRepository(
				ctx,
				&relicv1.DeleteRepositoryRequest{
					Name: name,
				},
			)

			return err
		},
		ignored: []string{
			"remote.password",
			"created",
			"updated",
			"usedBytes",
		},
	},
	{
		name: "User",
		aliases: []string{
			"user",
			"users",
		},
		nameField: "name",
		columns: []string{
			"email",
			"admin",
			"disabled",
		},
		new: func() proto.Message {
			return &relicv1.User{}
		},
		list: func(ctx context.Context, c *client) ([]proto.Message, error) {
			r, err := c.security.ListUsers(ctx, &relicv1.ListUsersRequest{})
			return messages(r, err, (*relicv1.ListUsersResponse).GetUsers)
		},
		get: func(ctx context.Context, c *client, name string) (proto.Message, error) {
			r, err := c.security.GetUser(ctx, &relicv1.GetUserRequest{
				Name: name,
			})

			return message(r, err, (*relicv1.GetUserResponse).GetUser)
		},
		create: created(putUser),
		update: changed(updateUser),
		delete: func(ctx context.Context, c *client, name string) error {
			_, err := c.security.DeleteUser(ctx, &relicv1.DeleteUserRequest{
				Name: name,
			})

			return err
		},
		ignored: []string{
			"password",
			"realm",
		},
		sets: []string{
			"groups",
		},
	},
	{
		name: "Group",
		aliases: []string{
			"group",
			"groups",
		},
		nameField: "name",
		columns: []string{
			"description",
			"admin",
		},
		new: func() proto.Message {
			return &relicv1.Group{}
		},
		list: func(ctx context.Context, c *client) ([]proto.Message, error) {
			r, err := c.security.ListGroups(ctx, &relicv1.ListGroupsRequest{})
			return messages(r, err, (*relicv1.ListGroupsResponse).GetGroups)
		},
		get: func(ctx context.Context, c *client, name string) (proto.Message, error) {
			r, err := c.security.GetGroup(ctx, &relicv1.GetGroupRequest{
				Name: name,
			})

			return message(r, err, (*relicv1.GetGroupResponse).GetGroup)
		},
		create: created(putGroup),
		update: changed(putGroup),
		delete: func(ctx context.Context, c *client, name string) error {
			_, err := c.security.DeleteGroup(ctx, &relicv1.DeleteGroupRequest{
				Name: name,
			})

			return err
		},
		sets: []string{
			"members",
		},
	},
	{
		name: "Permission",
		aliases: []string{
			"permission",
			"permissions",
			"perm",
			"perms",
		},
		nameField: "name",
		columns: []string{
			"rules",
		},
		new: func() proto.Message {
			return &relicv1.Permission{}
		},
		list: func(ctx context.Context, c *client) ([]proto.Message, error) {
			r, err := c.security.ListPermissions(ctx, &relicv1.ListPermissionsRequest{})
			return messages(r, err, (*relicv1.ListPermissionsResponse).GetPermissions)
		},
		get: func(ctx context.Context, c *client, name string) (proto.Message, error) {
			r, err := c.security.GetPermission(ctx, &relicv1.GetPermissionRequest{
				Name: name,
			})

			return message(r, err, (*relicv1.GetPermissionResponse).GetPermission)
		},
		create: created(putPermission),
		update: changed(putPermission),
		delete: func(ctx context.Context, c *client, name string) error {
			_, err := c.security.DeletePermission(ctx, &relicv1.DeletePermissionRequest{
				Name: name,
			})

			return err
		},
	},
	{
		name: "LdapServer",
		aliases: []string{
			"ldapserver",
			"ldapservers",
			"ldap",
		},
		nameField: "name",
		nouns: [2]string{
			"LDAP server",
			"LDAP servers",
		},
		command: "ldap",
		example: "corp",
		columns: []string{
			"url",
			"enabled",
		},
		new: func() proto.Message {
			return &relicv1.LdapServer{}
		},
		list: listDirectories,
		get: func(ctx context.Context, c *client, name string) (proto.Message, error) {
			return findIn(ctx, c, listDirectories, "name", name)
		},
		create: created(putLdapServer),
		update: changed(putLdapServer),
		delete: func(ctx context.Context, c *client, name string) error {
			_, err := c.ldap.DeleteLdapServer(ctx, &relicv1.DeleteLdapServerRequest{
				Name: name,
			})

			return err
		},
		ignored: []string{
			"search.managerPassword",
			"hasManagerPassword",
		},
	},
	{
		name: "IdentityProvider",
		aliases: []string{
			"identityprovider",
			"identityproviders",
			"idp",
			"sso",
		},
		nameField: "name",
		nouns: [2]string{
			"identity provider",
			"identity providers",
		},
		command: "sso",
		example: "corp",
		columns: []string{
			"displayName",
			"enabled",
		},
		new: func() proto.Message {
			return &relicv1.IdentityProvider{}
		},
		list: listIdentityProviders,
		get: func(ctx context.Context, c *client, name string) (proto.Message, error) {
			r, err := c.identityProviders.GetIdentityProvider(
				ctx,
				&relicv1.GetIdentityProviderRequest{
					Name: name,
				},
			)
			if err != nil {
				return nil, err
			}

			return r.GetIdentityProvider(), nil
		},
		create: created(putIdentityProvider),
		update: changed(putIdentityProvider),
		delete: func(ctx context.Context, c *client, name string) error {
			_, err := c.identityProviders.DeleteIdentityProvider(
				ctx,
				&relicv1.DeleteIdentityProviderRequest{
					Name: name,
				},
			)

			return err
		},
		ignored: []string{
			"oidc.clientSecret",
			"saml.certificate",
			"callbackPath",
		},
	},
	{
		name: "PromotionGate",
		aliases: []string{
			"promotiongate",
			"promotiongates",
			"gate",
			"gates",
		},
		nameField: "name",
		nouns: [2]string{
			"promotion gate",
			"promotion gates",
		},
		command: "release gate",
		example: "clean",
		columns: []string{
			"environment",
			"condition",
		},
		new: func() proto.Message {
			return &relicv1.PromotionGate{}
		},
		list: func(ctx context.Context, c *client) ([]proto.Message, error) {
			r, err := c.promotionGates.ListPromotionGates(
				ctx,
				&relicv1.ListPromotionGatesRequest{},
			)

			return messages(r, err, (*relicv1.ListPromotionGatesResponse).GetPromotionGates)
		},
		get: func(ctx context.Context, c *client, name string) (proto.Message, error) {
			r, err := c.promotionGates.GetPromotionGate(
				ctx,
				&relicv1.GetPromotionGateRequest{
					Name: name,
				},
			)
			if err != nil {
				return nil, err
			}

			return r.GetPromotionGate(), nil
		},
		create: created(putPromotionGate),
		update: changed(putPromotionGate),
		delete: func(ctx context.Context, c *client, name string) error {
			_, err := c.promotionGates.DeletePromotionGate(
				ctx,
				&relicv1.DeletePromotionGateRequest{
					Name: name,
				},
			)

			return err
		},
		ignored: []string{
			"created",
			"updated",
		},
	},
	{
		name: "Webhook",
		aliases: []string{
			"webhook",
			"webhooks",
			"hook",
			"hooks",
		},
		nameField: "name",
		example:   "ci",
		columns: []string{
			"url",
			"format",
			"enabled",
		},
		new: func() proto.Message {
			return &relicv1.Webhook{}
		},
		list: func(ctx context.Context, c *client) ([]proto.Message, error) {
			r, err := c.webhooks.ListWebhooks(
				ctx,
				&relicv1.ListWebhooksRequest{},
			)

			return messages(r, err, (*relicv1.ListWebhooksResponse).GetWebhooks)
		},
		get: func(ctx context.Context, c *client, name string) (proto.Message, error) {
			r, err := c.webhooks.GetWebhook(
				ctx,
				&relicv1.GetWebhookRequest{
					Name: name,
				},
			)
			if err != nil {
				return nil, err
			}

			return r.GetWebhook(), nil
		},
		create: created(putWebhook),
		update: changed(putWebhook),
		delete: func(ctx context.Context, c *client, name string) error {
			_, err := c.webhooks.DeleteWebhook(
				ctx,
				&relicv1.DeleteWebhookRequest{
					Name: name,
				},
			)

			return err
		},
		ignored: []string{
			"secret",
			"hasSecret",
			"created",
			"updated",
		},
		sets: []string{
			"events",
		},
	},
	{
		name: "Project",
		aliases: []string{
			"project",
			"projects",
			"proj",
		},
		nameField: "key",
		columns: []string{
			"name",
			"repositories",
		},
		new: func() proto.Message {
			return &relicv1.Project{}
		},
		list: func(ctx context.Context, c *client) ([]proto.Message, error) {
			r, err := c.projects.ListProjects(
				ctx,
				&relicv1.ListProjectsRequest{},
			)

			return messages(r, err, (*relicv1.ListProjectsResponse).GetProjects)
		},
		get: func(ctx context.Context, c *client, name string) (proto.Message, error) {
			r, err := c.projects.GetProject(
				ctx,
				&relicv1.GetProjectRequest{
					Key: name,
				},
			)
			if err != nil {
				return nil, err
			}

			return r.GetProject(), nil
		},
		create: created(putProject),
		update: changed(putProject),
		delete: func(ctx context.Context, c *client, name string) error {
			_, err := c.projects.DeleteProject(
				ctx,
				&relicv1.DeleteProjectRequest{
					Key: name,
				},
			)

			return err
		},
		ignored: []string{
			"usedBytes",
			"repositories",
			"created",
			"updated",
		},
	},
	{
		name: "WorkloadIdentity",
		aliases: []string{
			"workloadidentity",
			"workloadidentities",
			"workload",
		},
		nameField: "name",
		nouns: [2]string{
			"workload identity",
			"workload identities",
		},
		command: "workload-identity",
		example: "github",
		columns: []string{
			"issuer",
			"audience",
			"enabled",
		},
		new: func() proto.Message {
			return &relicv1.WorkloadIdentity{}
		},
		list: listWorkloadIdentities,
		get: func(ctx context.Context, c *client, name string) (proto.Message, error) {
			r, err := c.workloadIdentities.GetWorkloadIdentity(
				ctx,
				&relicv1.GetWorkloadIdentityRequest{
					Name: name,
				},
			)
			if err != nil {
				return nil, err
			}

			return r.GetWorkloadIdentity(), nil
		},
		create: created(putWorkloadIdentity),
		update: changed(putWorkloadIdentity),
		delete: func(ctx context.Context, c *client, name string) error {
			_, err := c.workloadIdentities.DeleteWorkloadIdentity(
				ctx,
				&relicv1.DeleteWorkloadIdentityRequest{
					Name: name,
				},
			)

			return err
		},
	},
	{
		name: "LdapGroupMapping",
		aliases: []string{
			"ldapgroupmapping",
			"ldapgroupmappings",
			"groupmapping",
			"groupmappings",
			"ldapgroup",
			"ldapgroups",
		},
		nameField: "name",
		nouns: [2]string{
			"LDAP group mapping",
			"LDAP group mappings",
		},
		command: "ldap group-mapping",
		example: "corp-groups",
		columns: []string{
			"ldapServer",
			"strategy",
		},
		new: func() proto.Message {
			return &relicv1.LdapGroupMapping{}
		},
		list: listMappings,
		get: func(ctx context.Context, c *client, name string) (proto.Message, error) {
			return findIn(ctx, c, listMappings, "name", name)
		},
		create: created(putMapping),
		update: changed(putMapping),
		delete: func(ctx context.Context, c *client, name string) error {
			_, err := c.ldap.DeleteLdapGroupMapping(
				ctx,
				&relicv1.DeleteLdapGroupMappingRequest{
					Name: name,
				},
			)

			return err
		},
	},
	{
		name: "Policy",
		aliases: []string{
			"policy",
			"policies",
		},
		nameField: "name",
		command:   "security policy",
		example:   "baseline",
		columns: []string{
			"kind",
			"description",
		},
		new: func() proto.Message {
			return &relicv1.Policy{}
		},
		list: listPolicies,
		get: func(ctx context.Context, c *client, name string) (proto.Message, error) {
			return findIn(ctx, c, listPolicies, "name", name)
		},
		create: created(putPolicy),
		update: changed(putPolicy),
		delete: func(ctx context.Context, c *client, name string) error {
			_, err := c.scans.DeletePolicy(ctx, &relicv1.DeletePolicyRequest{
				Name: name,
			})

			return err
		},
		prepare: closeCVSSRanges,
	},
	{
		name: "Watch",
		aliases: []string{
			"watch",
			"watches",
		},
		nameField: "name",
		command:   "security watch",
		example:   "production",
		columns: []string{
			"active",
			"policies",
		},
		new: func() proto.Message {
			return &relicv1.Watch{}
		},
		list: listWatches,
		get: func(ctx context.Context, c *client, name string) (proto.Message, error) {
			return findIn(ctx, c, listWatches, "name", name)
		},
		create: created(putWatch),
		update: changed(putWatch),
		delete: func(ctx context.Context, c *client, name string) error {
			_, err := c.scans.DeleteWatch(ctx, &relicv1.DeleteWatchRequest{
				Name: name,
			})

			return err
		},
	},
	{
		name: "Replication",
		aliases: []string{
			"replication",
			"replications",
		},
		nameField: "repository",
		example:   "libs",
		columns: []string{
			"targetUrl",
			"direction",
			"enabled",
			"lastStatus",
		},
		new: func() proto.Message {
			return &relicv1.Replication{}
		},
		list: func(ctx context.Context, c *client) ([]proto.Message, error) {
			r, err := c.replications.ListReplications(ctx, &relicv1.ListReplicationsRequest{})
			return messages(r, err, (*relicv1.ListReplicationsResponse).GetReplications)
		},
		get: func(ctx context.Context, c *client, name string) (proto.Message, error) {
			r, err := c.replications.GetReplication(
				ctx,
				&relicv1.GetReplicationRequest{
					Repository: name,
				},
			)

			return message(r, err, (*relicv1.GetReplicationResponse).GetReplication)
		},
		create: created(putReplication),
		update: changed(putReplication),
		delete: func(ctx context.Context, c *client, name string) error {
			_, err := c.replications.DeleteReplication(
				ctx,
				&relicv1.DeleteReplicationRequest{
					Repository: name,
				},
			)

			return err
		},
		ignored: []string{
			"password",
			"hasPassword",
			"lastRun",
			"lastStatus",
			"lastError",
		},
	},
	{
		name: "CleanupPolicy",
		aliases: []string{
			"cleanuppolicy",
			"cleanuppolicies",
			"cleanup-policy",
			"cleanup-policies",
		},
		nameField: "name",
		nouns: [2]string{
			"cleanup policy",
			"cleanup policies",
		},
		command: "cleanup",
		example: "old-builds",
		columns: []string{
			"repositories",
			"pathPattern",
			"enabled",
		},
		new: func() proto.Message {
			return &relicv1.CleanupPolicy{}
		},
		list: func(ctx context.Context, c *client) ([]proto.Message, error) {
			r, err := c.cleanup.ListCleanupPolicies(ctx, &relicv1.ListCleanupPoliciesRequest{})
			return messages(r, err, (*relicv1.ListCleanupPoliciesResponse).GetPolicies)
		},
		get: func(ctx context.Context, c *client, name string) (proto.Message, error) {
			r, err := c.cleanup.GetCleanupPolicy(
				ctx,
				&relicv1.GetCleanupPolicyRequest{
					Name: name,
				},
			)

			return message(r, err, (*relicv1.GetCleanupPolicyResponse).GetPolicy)
		},
		create: created(putCleanupPolicy),
		update: changed(putCleanupPolicy),
		delete: func(ctx context.Context, c *client, name string) error {
			_, err := c.cleanup.DeleteCleanupPolicy(
				ctx,
				&relicv1.DeleteCleanupPolicyRequest{
					Name: name,
				},
			)

			return err
		},
		ignored: []string{
			"created",
			"updated",
			"lastRun",
			"lastMoved",
			"lastError",
		},
	},
}

func putCleanupPolicy(ctx context.Context, c *client, m proto.Message, s saving) error {
	_, err := c.cleanup.PutCleanupPolicy(
		ctx,
		&relicv1.PutCleanupPolicyRequest{
			Policy:     m.(*relicv1.CleanupPolicy),
			UpdateMask: s.mask,
			Expected:   s.expected,
		},
	)

	return err
}

func putReplication(ctx context.Context, c *client, m proto.Message, s saving) error {
	_, err := c.replications.PutReplication(
		ctx,
		&relicv1.PutReplicationRequest{
			Replication: m.(*relicv1.Replication),
			UpdateMask:  s.mask,
			Expected:    s.expected,
		},
	)

	return err
}

func kindNamed(s string) (*kind, error) {
	for _, k := range kinds {
		if k.name == s || slices.Contains(k.aliases, strings.ToLower(s)) {
			return k, nil
		}
	}

	names := make([]string, 0, len(kinds))
	for _, k := range kinds {
		names = append(names, k.name)
	}

	return nil, fmt.Errorf("unknown kind %q (known: %s)", s, strings.Join(names, ", "))
}

func messages[R any, M proto.Message](r *R, err error, list func(*R) []M) ([]proto.Message, error) {
	if err != nil {
		return nil, err
	}

	out := make([]proto.Message, 0)
	for _, m := range list(r) {
		out = append(out, m)
	}

	return out, nil
}

func message[R any, M proto.Message](r *R, err error, get func(*R) M) (proto.Message, error) {
	if err != nil {
		return nil, err
	}

	return get(r), nil
}

func findIn(
	ctx context.Context,
	c *client,
	list func(context.Context, *client) ([]proto.Message, error),
	field, name string,
) (proto.Message, error) {
	all, err := list(ctx, c)
	if err != nil {
		return nil, err
	}

	for _, m := range all {
		if nameOf(m, field) == name {
			return m, nil
		}
	}

	return nil, connect.Errorf(connect.CodeNotFound, "%s not found", name)
}

func putUser(ctx context.Context, c *client, m proto.Message, s saving) error {
	_, err := c.security.PutUser(ctx, &relicv1.PutUserRequest{
		User:       m.(*relicv1.User),
		UpdateMask: s.mask,
		Expected:   s.expected,
	})

	return err
}

// updateUser saves an existing user. Servers without update masks keep the groups of a user sent without any.
func updateUser(ctx context.Context, c *client, m proto.Message, s saving) error {
	u, _ := m.(*relicv1.User)

	res, err := c.security.PutUser(ctx, &relicv1.PutUserRequest{
		User:       u,
		UpdateMask: s.mask,
		Expected:   s.expected,
	})
	if err != nil {
		return err
	}

	if kept := res.GetUser().GetGroups(); len(kept) > 0 && len(u.GetGroups()) == 0 &&
		slices.Contains(s.mask.GetPaths(), "groups") {
		return fmt.Errorf(
			"this server keeps the groups %s: take the user out with relic group member-remove",
			strings.Join(kept, ", "),
		)
	}

	return nil
}

func putGroup(ctx context.Context, c *client, m proto.Message, s saving) error {
	_, err := c.security.PutGroup(ctx, &relicv1.PutGroupRequest{
		Group:      m.(*relicv1.Group),
		UpdateMask: s.mask,
		Expected:   s.expected,
	})

	return err
}

func putPermission(ctx context.Context, c *client, m proto.Message, s saving) error {
	_, err := c.security.PutPermission(
		ctx,
		&relicv1.PutPermissionRequest{
			Permission: m.(*relicv1.Permission),
			UpdateMask: s.mask,
			Expected:   s.expected,
		},
	)

	return err
}

func listDirectories(ctx context.Context, c *client) ([]proto.Message, error) {
	r, err := c.ldap.ListLdapServers(ctx, &relicv1.ListLdapServersRequest{})
	return messages(r, err, (*relicv1.ListLdapServersResponse).GetLdapServers)
}

func putLdapServer(ctx context.Context, c *client, m proto.Message, s saving) error {
	_, err := c.ldap.PutLdapServer(
		ctx,
		&relicv1.PutLdapServerRequest{
			LdapServer: m.(*relicv1.LdapServer),
			UpdateMask: s.mask,
			Expected:   s.expected,
		},
	)

	return err
}

func listWorkloadIdentities(ctx context.Context, c *client) ([]proto.Message, error) {
	r, err := c.workloadIdentities.ListWorkloadIdentities(
		ctx,
		&relicv1.ListWorkloadIdentitiesRequest{},
	)

	return messages(r, err, (*relicv1.ListWorkloadIdentitiesResponse).GetWorkloadIdentities)
}

func putPromotionGate(ctx context.Context, c *client, m proto.Message, s saving) error {
	_, err := c.promotionGates.PutPromotionGate(
		ctx,
		&relicv1.PutPromotionGateRequest{
			PromotionGate: m.(*relicv1.PromotionGate),
			UpdateMask:    s.mask,
			Expected:      s.expected,
		},
	)

	return err
}

func putProject(ctx context.Context, c *client, m proto.Message, s saving) error {
	_, err := c.projects.PutProject(
		ctx,
		&relicv1.PutProjectRequest{
			Project:    m.(*relicv1.Project),
			UpdateMask: s.mask,
			Expected:   s.expected,
		},
	)

	return err
}

func putWebhook(ctx context.Context, c *client, m proto.Message, s saving) error {
	_, err := c.webhooks.PutWebhook(
		ctx,
		&relicv1.PutWebhookRequest{
			Webhook:    m.(*relicv1.Webhook),
			UpdateMask: s.mask,
			Expected:   s.expected,
		},
	)

	return err
}

func putWorkloadIdentity(ctx context.Context, c *client, m proto.Message, s saving) error {
	_, err := c.workloadIdentities.PutWorkloadIdentity(
		ctx,
		&relicv1.PutWorkloadIdentityRequest{
			WorkloadIdentity: m.(*relicv1.WorkloadIdentity),
			UpdateMask:       s.mask,
			Expected:         s.expected,
		},
	)

	return err
}

func listIdentityProviders(ctx context.Context, c *client) ([]proto.Message, error) {
	r, err := c.identityProviders.ListIdentityProviders(
		ctx,
		&relicv1.ListIdentityProvidersRequest{},
	)

	return messages(r, err, (*relicv1.ListIdentityProvidersResponse).GetIdentityProviders)
}

func putIdentityProvider(ctx context.Context, c *client, m proto.Message, s saving) error {
	_, err := c.identityProviders.PutIdentityProvider(
		ctx,
		&relicv1.PutIdentityProviderRequest{
			IdentityProvider: m.(*relicv1.IdentityProvider),
			UpdateMask:       s.mask,
			Expected:         s.expected,
		},
	)

	return err
}

func listMappings(ctx context.Context, c *client) ([]proto.Message, error) {
	r, err := c.ldap.ListLdapGroupMappings(ctx, &relicv1.ListLdapGroupMappingsRequest{})
	return messages(r, err, (*relicv1.ListLdapGroupMappingsResponse).GetLdapGroupMappings)
}

func putMapping(ctx context.Context, c *client, m proto.Message, s saving) error {
	_, err := c.ldap.PutLdapGroupMapping(
		ctx,
		&relicv1.PutLdapGroupMappingRequest{
			LdapGroupMapping: m.(*relicv1.LdapGroupMapping),
			UpdateMask:       s.mask,
			Expected:         s.expected,
		},
	)

	return err
}

func listPolicies(ctx context.Context, c *client) ([]proto.Message, error) {
	r, err := c.scans.ListPolicies(ctx, &relicv1.ListPoliciesRequest{})
	return messages(r, err, (*relicv1.ListPoliciesResponse).GetPolicies)
}

func putPolicy(ctx context.Context, c *client, m proto.Message, s saving) error {
	_, err := c.scans.PutPolicy(ctx, &relicv1.PutPolicyRequest{
		Policy:     m.(*relicv1.Policy),
		UpdateMask: s.mask,
		Expected:   s.expected,
	})

	return err
}

const maxCVSS = 10

func closeCVSSRanges(spec map[string]any) {
	rules, _ := spec["rules"].([]any)
	for _, r := range rules {
		rule, ok := r.(map[string]any)
		if !ok {
			continue
		}

		from := hasAnyKey(rule, "cvssFrom", "cvss_from")
		to := hasAnyKey(rule, "cvssTo", "cvss_to")

		switch {
		case from && !to:
			rule["cvssTo"] = maxCVSS
		case to && !from:
			rule["cvssFrom"] = 0
		}
	}
}

func hasAnyKey(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		if _, ok := m[k]; ok {
			return true
		}
	}

	return false
}

func listWatches(ctx context.Context, c *client) ([]proto.Message, error) {
	r, err := c.scans.ListWatches(ctx, &relicv1.ListWatchesRequest{})
	return messages(r, err, (*relicv1.ListWatchesResponse).GetWatches)
}

func putWatch(ctx context.Context, c *client, m proto.Message, s saving) error {
	_, err := c.scans.PutWatch(ctx, &relicv1.PutWatchRequest{
		Watch:      m.(*relicv1.Watch),
		UpdateMask: s.mask,
		Expected:   s.expected,
	})

	return err
}
