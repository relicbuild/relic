package relicapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"
	"google.golang.org/genproto/googleapis/api/annotations"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/known/fieldmaskpb"

	relicv1 "relic/api/gen/relic/v1"
	"relic/api/gen/relic/v1/relicv1connect"
)

const updateMaskField = "update_mask"

// storedItem answers the stored version of the item a request carries.
type storedItem func(ctx context.Context, given proto.Message) (proto.Message, error)

// storedBy reads the stored item with get.
func storedBy[Item, Response proto.Message](
	get func(context.Context, Item) (Response, error),
	item func(Response) Item,
) storedItem {
	return func(ctx context.Context, given proto.Message) (proto.Message, error) {
		typed, ok := given.(Item)
		if !ok {
			return nil, fmt.Errorf("patch a %T with %T", typed, given)
		}

		response, err := get(ctx, typed)
		if err != nil {
			return nil, err
		}

		return item(response), nil
	}
}

type namedMessage interface {
	proto.Message
	GetName() string
}

// storedIn finds the stored item by its name among those list answers.
func storedIn[Item namedMessage, Response proto.Message](
	kind string,
	list func(context.Context) (Response, error),
	items func(Response) []Item,
) storedItem {
	return storedBy(
		func(ctx context.Context, given Item) (Item, error) {
			var none Item

			response, err := list(ctx)
			if err != nil {
				return none, err
			}

			for _, item := range items(response) {
				if item.GetName() == given.GetName() {
					return item, nil
				}
			}

			return none, connect.Errorf(connect.CodeNotFound, "%s %s not found", kind, given.GetName())
		},
		func(item Item) Item {
			return item
		},
	)
}

// storedItems say, for each procedure with an update mask, how to read what it changes.
func (d Dependencies) storedItems() map[string]storedItem {
	security := &securityServer{
		d,
	}
	directories := &ldapServer{
		d,
	}
	scans := &scanServer{
		d,
	}

	return map[string]storedItem{
		relicv1connect.RepositoryServiceUpdateRepositoryProcedure: storedBy(
			func(ctx context.Context, r *relicv1.Repository) (*relicv1.GetRepositoryResponse, error) {
				return (&repositoryServer{
					d,
				}).GetRepository(ctx, &relicv1.GetRepositoryRequest{
					Name: r.GetName(),
				})
			},
			(*relicv1.GetRepositoryResponse).GetRepository,
		),
		relicv1connect.SecurityServicePutUserProcedure: storedBy(
			func(ctx context.Context, u *relicv1.User) (*relicv1.GetUserResponse, error) {
				return security.GetUser(ctx, &relicv1.GetUserRequest{
					Name: u.GetName(),
				})
			},
			(*relicv1.GetUserResponse).GetUser,
		),
		relicv1connect.SecurityServicePutGroupProcedure: storedBy(
			func(ctx context.Context, g *relicv1.Group) (*relicv1.GetGroupResponse, error) {
				return security.GetGroup(ctx, &relicv1.GetGroupRequest{
					Name: g.GetName(),
				})
			},
			(*relicv1.GetGroupResponse).GetGroup,
		),
		relicv1connect.SecurityServicePutPermissionProcedure: storedBy(
			func(ctx context.Context, p *relicv1.Permission) (*relicv1.GetPermissionResponse, error) {
				return security.GetPermission(ctx, &relicv1.GetPermissionRequest{
					Name: p.GetName(),
				})
			},
			(*relicv1.GetPermissionResponse).GetPermission,
		),
		relicv1connect.ProjectServicePutProjectProcedure: storedBy(
			func(ctx context.Context, p *relicv1.Project) (*relicv1.GetProjectResponse, error) {
				return (&projectServer{
					d,
				}).GetProject(ctx, &relicv1.GetProjectRequest{
					Key: p.GetKey(),
				})
			},
			(*relicv1.GetProjectResponse).GetProject,
		),
		relicv1connect.CleanupServicePutCleanupPolicyProcedure: storedBy(
			func(ctx context.Context, p *relicv1.CleanupPolicy) (*relicv1.GetCleanupPolicyResponse, error) {
				return (&cleanupServer{
					d,
				}).GetCleanupPolicy(ctx, &relicv1.GetCleanupPolicyRequest{
					Name: p.GetName(),
				})
			},
			(*relicv1.GetCleanupPolicyResponse).GetPolicy,
		),
		relicv1connect.ReplicationServicePutReplicationProcedure: storedBy(
			func(ctx context.Context, r *relicv1.Replication) (*relicv1.GetReplicationResponse, error) {
				return (&replicationServer{
					d,
				}).GetReplication(ctx, &relicv1.GetReplicationRequest{
					Repository: r.GetRepository(),
				})
			},
			(*relicv1.GetReplicationResponse).GetReplication,
		),
		relicv1connect.PromotionGateServicePutPromotionGateProcedure: storedBy(
			func(ctx context.Context, g *relicv1.PromotionGate) (*relicv1.GetPromotionGateResponse, error) {
				return (&promotionGateServer{
					d,
				}).GetPromotionGate(ctx, &relicv1.GetPromotionGateRequest{
					Name: g.GetName(),
				})
			},
			(*relicv1.GetPromotionGateResponse).GetPromotionGate,
		),
		relicv1connect.WebhookServicePutWebhookProcedure: storedBy(
			func(ctx context.Context, w *relicv1.Webhook) (*relicv1.GetWebhookResponse, error) {
				return (&webhookServer{
					d,
				}).GetWebhook(ctx, &relicv1.GetWebhookRequest{
					Name: w.GetName(),
				})
			},
			(*relicv1.GetWebhookResponse).GetWebhook,
		),
		relicv1connect.WorkloadIdentityServicePutWorkloadIdentityProcedure: storedBy(
			func(ctx context.Context, w *relicv1.WorkloadIdentity) (*relicv1.GetWorkloadIdentityResponse, error) {
				return (&workloadIdentityServer{
					d,
				}).GetWorkloadIdentity(ctx, &relicv1.GetWorkloadIdentityRequest{
					Name: w.GetName(),
				})
			},
			(*relicv1.GetWorkloadIdentityResponse).GetWorkloadIdentity,
		),
		relicv1connect.IdentityProviderServicePutIdentityProviderProcedure: storedBy(
			func(ctx context.Context, p *relicv1.IdentityProvider) (*relicv1.GetIdentityProviderResponse, error) {
				return (&identityProviderServer{
					d,
				}).GetIdentityProvider(ctx, &relicv1.GetIdentityProviderRequest{
					Name: p.GetName(),
				})
			},
			(*relicv1.GetIdentityProviderResponse).GetIdentityProvider,
		),
		relicv1connect.LdapServicePutLdapServerProcedure: storedIn(
			"LDAP server",
			func(ctx context.Context) (*relicv1.ListLdapServersResponse, error) {
				return directories.ListLdapServers(ctx, &relicv1.ListLdapServersRequest{})
			},
			(*relicv1.ListLdapServersResponse).GetLdapServers,
		),
		relicv1connect.LdapServicePutLdapGroupMappingProcedure: storedIn(
			"LDAP group mapping",
			func(ctx context.Context) (*relicv1.ListLdapGroupMappingsResponse, error) {
				return directories.ListLdapGroupMappings(ctx, &relicv1.ListLdapGroupMappingsRequest{})
			},
			(*relicv1.ListLdapGroupMappingsResponse).GetLdapGroupMappings,
		),
		relicv1connect.ScanServicePutPolicyProcedure: storedIn(
			"policy",
			func(ctx context.Context) (*relicv1.ListPoliciesResponse, error) {
				return scans.ListPolicies(ctx, &relicv1.ListPoliciesRequest{})
			},
			(*relicv1.ListPoliciesResponse).GetPolicies,
		),
		relicv1connect.ScanServicePutWatchProcedure: storedIn(
			"watch",
			func(ctx context.Context) (*relicv1.ListWatchesResponse, error) {
				return scans.ListWatches(ctx, &relicv1.ListWatchesRequest{})
			},
			(*relicv1.ListWatchesResponse).GetWatches,
		),
	}
}

// patchInterceptor completes a request that has an update mask: the fields the mask does not name get their
// stored values, so that the handler can save the whole item.
func patchInterceptor(stored map[string]storedItem) connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			request, ok := requestMessage(ctx).(interface {
				proto.Message
				GetUpdateMask() *fieldmaskpb.FieldMask
			})
			if !ok || request.GetUpdateMask() == nil {
				return next(ctx, spec, stream)
			}

			read, ok := stored[spec.Procedure]
			if !ok {
				return fmt.Errorf("%s has an update mask but no stored item", spec.Procedure)
			}

			if err := completeRequest(ctx, request, request.GetUpdateMask(), read); err != nil {
				return err
			}

			return next(ctx, spec, stream)
		}
	}
}

func completeRequest(ctx context.Context, request proto.Message, mask *fieldmaskpb.FieldMask, read storedItem) error {
	m := request.ProtoReflect()
	given := m.Mutable(itemField(m.Descriptor())).Message()

	if len(mask.GetPaths()) == 0 {
		return connect.NewError(connect.CodeInvalidArgument, "name at least one field to change")
	}

	if !mask.IsValid(given.Interface()) {
		return connect.Errorf(
			connect.CodeInvalidArgument,
			"updateMask names a field %s does not have",
			given.Descriptor().Name(),
		)
	}

	item, err := read(ctx, given.Interface())
	if err != nil {
		return err
	}

	merged := proto.Clone(item).ProtoReflect()
	for _, path := range mask.GetPaths() {
		copyField(merged, given, strings.Split(path, "."))
	}

	m.Set(itemField(m.Descriptor()), protoreflect.ValueOfMessage(merged))

	return nil
}

func itemField(request protoreflect.MessageDescriptor) protoreflect.FieldDescriptor {
	return request.Fields().ByNumber(1)
}

func copyField(to, from protoreflect.Message, path []string) {
	field := to.Descriptor().Fields().ByName(protoreflect.Name(path[0]))

	switch {
	case len(path) > 1:
		if to.Has(field) || from.Has(field) {
			copyField(to.Mutable(field).Message(), from.Get(field).Message(), path[1:])
		}
	case from.Has(field):
		to.Set(field, from.Get(field))
	default:
		to.Clear(field)
	}
}

// patchRoute is a REST route that changes the fields its body names.
type patchRoute struct {
	segments []string
	item     protoreflect.MessageDescriptor
}

func patchRoutes() []patchRoute {
	var routes []patchRoute

	protoregistry.GlobalFiles.RangeFilesByPackage("relic.v1", func(file protoreflect.FileDescriptor) bool {
		services := file.Services()
		for i := range services.Len() {
			methods := services.Get(i).Methods()
			for j := range methods.Len() {
				input := methods.Get(j).Input()
				if input.Fields().ByName(updateMaskField) == nil {
					continue
				}

				rule, _ := proto.GetExtension(methods.Get(j).Options(), annotations.E_Http).(*annotations.HttpRule)
				for _, binding := range rule.GetAdditionalBindings() {
					if method, template := httpRulePattern(binding); method == http.MethodPatch {
						routes = append(routes, patchRoute{
							segments: strings.Split(template, "/"),
							item:     itemField(input).Message(),
						})
					}
				}
			}
		}

		return true
	})

	return routes
}

func (route patchRoute) matches(segments []string) bool {
	return slices.EqualFunc(route.segments, segments, func(want, got string) bool {
		return want == got || strings.HasPrefix(want, "{") && got != ""
	})
}

// patchMasks gives PATCH requests an update mask with the fields their body names, unless they bring one.
func patchMasks(next http.Handler) http.Handler {
	routes := patchRoutes()

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := slices.IndexFunc(routes, func(route patchRoute) bool {
			return r.Method == http.MethodPatch && route.matches(strings.Split(r.URL.EscapedPath(), "/"))
		})

		query := r.URL.Query()
		if i < 0 || query.Has("updateMask") || query.Has(updateMaskField) {
			next.ServeHTTP(w, r)

			return
		}

		body, paths, err := readPatch(w, r, routes[i].item)
		if err != nil {
			writeRESTError(w, restHTTPStatus(err.Code()), err)

			return
		}

		query.Set("updateMask", strings.Join(paths, ","))

		r2 := r.Clone(r.Context())
		r2.URL.RawQuery = query.Encode()
		r2.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r2)
	})
}

func readPatch(
	w http.ResponseWriter,
	r *http.Request,
	item protoreflect.MessageDescriptor,
) ([]byte, []string, *connect.Error) {
	if encoding := r.Header.Get("Content-Encoding"); encoding != "" && encoding != "identity" {
		return nil, nil, connect.NewError(
			connect.CodeInvalidArgument,
			"send the body uncompressed, or name the fields to change in updateMask",
		)
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	if err != nil {
		if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
			return nil, nil, connect.NewError(connect.CodeResourceExhausted, "the body is too large")
		}

		return nil, nil, connect.NewError(connect.CodeInvalidArgument, "the body cannot be read")
	}

	paths, err := fieldPaths(body, item)
	if err != nil {
		return nil, nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
	}

	if len(paths) == 0 {
		return nil, nil, connect.NewError(connect.CodeInvalidArgument, "name at least one field to change")
	}

	return body, paths, nil
}

// fieldPaths are the update mask paths of the fields object names: those inside a nested message one by one,
// lists and maps as a whole.
func fieldPaths(object []byte, item protoreflect.MessageDescriptor) ([]string, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(object, &fields); err != nil || fields == nil {
		return nil, errors.New("the body is not a JSON object")
	}

	var paths []string

	for name, value := range fields {
		field := item.Fields().ByJSONName(name)
		if field == nil {
			field = item.Fields().ByTextName(name)
		}

		if field == nil {
			return nil, fmt.Errorf("unknown field %q", name)
		}

		if !isNestedObject(field, value) {
			paths = append(paths, field.JSONName())

			continue
		}

		nested, err := fieldPaths(value, field.Message())
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}

		for _, path := range nested {
			paths = append(paths, field.JSONName()+"."+path)
		}
	}

	slices.Sort(paths)

	return paths, nil
}

func isNestedObject(field protoreflect.FieldDescriptor, value json.RawMessage) bool {
	return field.Kind() == protoreflect.MessageKind &&
		!field.IsList() &&
		!field.IsMap() &&
		field.Message().FullName().Parent() != "google.protobuf" &&
		bytes.HasPrefix(bytes.TrimSpace(value), []byte("{"))
}
