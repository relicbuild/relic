package relicapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"google.golang.org/protobuf/types/known/fieldmaskpb"

	relicv1 "relic/api/gen/relic/v1"
	"relic/api/gen/relic/v1/relicv1connect"
)

func TestEveryPutOfAnItemHasAPatch(t *testing.T) {
	t.Parallel()

	stored := Dependencies{}.storedItems()
	routes := patchRoutes()
	locks := itemLocks()
	masked := 0

	protoregistry.GlobalFiles.RangeFilesByPackage("relic.v1", func(file protoreflect.FileDescriptor) bool {
		for i := range file.Services().Len() {
			service := file.Services().Get(i)
			for j := range service.Methods().Len() {
				method := service.Methods().Get(j)
				name := string(method.Name())
				hasMask := method.Input().Fields().ByName(updateMaskField) != nil

				replaces := strings.HasPrefix(name, "Put") && name != "PutHold" || name == "UpdateRepository"
				if replaces != hasMask {
					t.Errorf("%s: replaces an item = %t, has an update mask = %t", method.FullName(), replaces, hasMask)
				}

				if !hasMask {
					continue
				}

				masked++

				if stored["/"+string(service.FullName())+"/"+name] == nil {
					t.Errorf("%s has no stored item", method.FullName())
				}

				if method.Input().Fields().ByName("expected") == nil {
					t.Errorf("%s cannot say which item it expects", method.FullName())
				}

				deletion := protoreflect.Name("Delete" + string(itemField(method.Input()).Message().Name()))
				if service.Methods().ByName(deletion) == nil {
					t.Errorf("%s deletes without the lock of %s", service.FullName(), method.FullName())
				}

				if _, ok := locks["/"+string(service.FullName())+"/"+name]; !ok {
					t.Errorf("%s has no lock", method.FullName())
				}

				if !slices.ContainsFunc(routes, func(route patchRoute) bool {
					return route.item == itemField(method.Input()).Message()
				}) {
					t.Errorf("%s has no PATCH route", method.FullName())
				}
			}
		}

		return true
	})

	if masked != len(stored) || masked != len(routes) {
		t.Errorf("%d methods with a mask, %d stored items, %d PATCH routes", masked, len(stored), len(routes))
	}
}

func TestPatchMasks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, method, target, body string
		wantStatus                 int
		wantQuery, wantError       string
	}{
		{
			name:       "the fields of the body",
			method:     http.MethodPatch,
			target:     "/api/v1/users/alice",
			body:       `{"email":"","groups":[],"disabled":null}`,
			wantStatus: http.StatusOK,
			wantQuery:  "disabled,email,groups",
		},
		{
			name:       "nested fields one by one, lists as a whole",
			method:     http.MethodPatch,
			target:     "/api/v1/repositories/npm-remote",
			body:       `{"remote":{"cooldown_days":7,"indexUrl":"x"},"virtual":null,"environments":["PROD"]}`,
			wantStatus: http.StatusOK,
			wantQuery:  "environments,remote.cooldownDays,remote.indexUrl,virtual",
		},
		{
			name:       "a mask of the caller's stays",
			method:     http.MethodPatch,
			target:     "/api/v1/users/alice?updateMask=email",
			body:       `{"email":"a@example.com","admin":true}`,
			wantStatus: http.StatusOK,
			wantQuery:  "email",
		},
		{
			name:       "PUT gets none",
			method:     http.MethodPut,
			target:     "/api/v1/users/alice",
			body:       `{"email":""}`,
			wantStatus: http.StatusOK,
		},
		{
			name:       "other PATCH routes get none",
			method:     http.MethodPatch,
			target:     "/api/v1/releases/app/versions/1.0",
			body:       `{"sources":[]}`,
			wantStatus: http.StatusOK,
		},
		{
			name:       "no fields",
			method:     http.MethodPatch,
			target:     "/api/v1/repositories/npm-remote",
			body:       `{"remote":{}}`,
			wantStatus: http.StatusBadRequest,
			wantError:  "name at least one field to change",
		},
		{
			name:       "an unknown field",
			method:     http.MethodPatch,
			target:     "/api/v1/repositories/npm-remote",
			body:       `{"remote":{"adress":"x"}}`,
			wantStatus: http.StatusBadRequest,
			wantError:  `remote: unknown field \"adress\"`,
		},
		{
			name:       "not an object",
			method:     http.MethodPatch,
			target:     "/api/v1/users/alice",
			body:       `null`,
			wantStatus: http.StatusBadRequest,
			wantError:  "not a JSON object",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			query := ""
			h := patchMasks(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				query = r.URL.Query().Get("updateMask")
			}))
			rec := httptest.NewRecorder()
			h.ServeHTTP(
				rec,
				httptest.NewRequestWithContext(t.Context(), tt.method, tt.target, strings.NewReader(tt.body)),
			)

			if rec.Code != tt.wantStatus || query != tt.wantQuery ||
				!strings.Contains(rec.Body.String(), tt.wantError) {
				t.Errorf("status %d mask %q body %s", rec.Code, query, rec.Body)
			}
		})
	}
}

func TestCopyField(t *testing.T) {
	t.Parallel()

	stored := &relicv1.Repository{
		Name:        "npm-remote",
		Description: "first",
		Environments: []string{
			"DEV",
			"PROD",
		},
		Remote: &relicv1.RemoteRepositorySettings{
			Url:          "https://registry.npmjs.org",
			CooldownDays: 3,
			Offline:      true,
		},
	}
	given := &relicv1.Repository{
		Environments: []string{
			"QA",
		},
		Remote: &relicv1.RemoteRepositorySettings{
			CooldownDays: 7,
		},
	}

	for _, path := range []string{
		"description",
		"environments",
		"remote.cooldown_days",
		"remote.offline",
		"virtual.deploy_to",
	} {
		copyField(stored.ProtoReflect(), given.ProtoReflect(), strings.Split(path, "."))
	}

	want := &relicv1.Repository{
		Name: "npm-remote",
		Environments: []string{
			"QA",
		},
		Remote: &relicv1.RemoteRepositorySettings{
			Url:          "https://registry.npmjs.org",
			CooldownDays: 7,
		},
	}
	if !proto.Equal(stored, want) {
		t.Errorf("merged = %v, want %v", stored, want)
	}
}

func TestItemLockKeys(t *testing.T) {
	t.Parallel()

	locks := itemLocks()

	tests := []struct {
		name, procedure string
		request         proto.Message
		want            string
	}{
		{
			name:      "a saved item",
			procedure: relicv1connect.WebhookServicePutWebhookProcedure,
			request: &relicv1.PutWebhookRequest{
				Webhook: &relicv1.Webhook{
					Name: "ci",
				},
			},
			want: "item:Webhook:ci",
		},
		{
			name:      "a deleted item",
			procedure: relicv1connect.WebhookServiceDeleteWebhookProcedure,
			request: &relicv1.DeleteWebhookRequest{
				Name: "ci",
			},
			want: "item:Webhook:ci",
		},
		{
			name:      "a member of a project",
			procedure: relicv1connect.ProjectServiceAddProjectMemberProcedure,
			request: &relicv1.AddProjectMemberRequest{
				Key: "acme",
			},
			want: "item:Project:acme",
		},
		{
			name:      "users and groups share one",
			procedure: relicv1connect.SecurityServiceDeleteGroupProcedure,
			request: &relicv1.DeleteGroupRequest{
				Name: "team",
			},
			want: "item:users-and-groups",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := locks[tt.procedure].key(tt.request.ProtoReflect()); got != tt.want {
				t.Errorf("lock = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCompleteRequestComparesWhatItChanges(t *testing.T) {
	t.Parallel()

	stored := &relicv1.Repository{
		Name:        "mirror",
		Description: "now",
		UsedBytes:   9,
		Remote: &relicv1.RemoteRepositorySettings{
			Url:          "https://registry.example.com",
			CooldownDays: 3,
		},
	}
	read := func(context.Context, proto.Message) (proto.Message, error) {
		return stored, nil
	}
	missing := func(context.Context, proto.Message) (proto.Message, error) {
		return nil, connect.NewError(connect.CodeNotFound, "gone")
	}
	asRead := func(change func(*relicv1.Repository)) []byte {
		r, _ := proto.Clone(stored).(*relicv1.Repository)
		change(r)

		b, err := proto.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}

		return b
	}

	tests := []struct {
		name     string
		read     storedItem
		paths    []string
		expected []byte
		want     connect.Code
	}{
		{
			name: "another field changed",
			read: read,
			paths: []string{
				"remote.cooldown_days",
			},
			expected: asRead(func(r *relicv1.Repository) {
				r.Description, r.UsedBytes = "before", 1
			}),
		},
		{
			name: "the same field changed",
			read: read,
			paths: []string{
				"remote.cooldown_days",
			},
			expected: asRead(func(r *relicv1.Repository) {
				r.Remote.CooldownDays = 1
			}),
			want: connect.CodeAborted,
		},
		{
			name: "not a message",
			read: read,
			paths: []string{
				"description",
			},
			expected: []byte("\xff"),
			want:     connect.CodeInvalidArgument,
		},
		{
			name:     "no mask",
			read:     read,
			expected: asRead(func(*relicv1.Repository) {}),
			want:     connect.CodeInvalidArgument,
		},
		{
			name:     "none expected, one stored",
			read:     read,
			expected: []byte{},
			want:     connect.CodeAlreadyExists,
		},
		{
			name:     "none expected, none stored",
			read:     missing,
			expected: []byte{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			request := &relicv1.UpdateRepositoryRequest{
				Repository: &relicv1.Repository{
					Name: "mirror",
					Remote: &relicv1.RemoteRepositorySettings{
						CooldownDays: 7,
					},
				},
				Expected: tt.expected,
			}
			if tt.paths != nil {
				request.UpdateMask = &fieldmaskpb.FieldMask{
					Paths: tt.paths,
				}
			}

			err := completeRequest(t.Context(), request, tt.read)
			if tt.want == 0 && err != nil || tt.want != 0 && connect.CodeOf(err) != tt.want {
				t.Fatalf("error = %v, want code %v", err, tt.want)
			}

			if tt.want == 0 && tt.paths != nil &&
				(request.GetRepository().GetDescription() != "now" ||
					request.GetRepository().GetRemote().GetCooldownDays() != 7) {
				t.Errorf("completed to %v", request.GetRepository())
			}
		})
	}
}
