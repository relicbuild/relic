package relicapi

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	relicv1 "relic/api/gen/relic/v1"
)

func TestEveryPutOfAnItemHasAPatch(t *testing.T) {
	t.Parallel()

	stored := Dependencies{}.storedItems()
	routes := patchRoutes()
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
