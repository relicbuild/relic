//go:build integration

package app

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
)

type patchCase struct {
	path string
	// list is the key of the items in the collection, for kinds without a GET of one.
	list string
	// full creates the item with the fields a patch must leave alone.
	full string
	// patch changes some fields, among them one to its empty value.
	patch string
	// want are the changed fields after the patch; nil ones are gone.
	want map[string]any
}

func patchCases() map[string]patchCase {
	return map[string]patchCase{
		"user": {
			path:  "users/alice",
			full:  `{"password":"Alice-pass-1","email":"a@example.com","viewer":true,"disabled":true,"groups":["team"]}`,
			patch: `{"email":"b@example.com","groups":[]}`,
			want: map[string]any{
				"email":  "b@example.com",
				"groups": nil,
			},
		},
		"group": {
			path:  "groups/developers",
			full:  `{"description":"first","viewer":true,"members":["bob"]}`,
			patch: `{"description":""}`,
			want: map[string]any{
				"description": nil,
			},
		},
		"permission": {
			path: "permissions/readers",
			full: `{"rules":[{"resource":"RESOURCE_KIND_REPOSITORY","selector":{"repositories":["libs"]},` +
				`"grants":[{"user":"bob","actions":["ACTION_READ"]}]}]}`,
			patch: `{"rules":[]}`,
			want: map[string]any{
				"rules": nil,
			},
		},
		"project": {
			path: "projects/acme",
			full: `{"name":"Acme","description":"first","storageQuotaBytes":"1000",` +
				`"members":[{"name":"bob","role":"PROJECT_ROLE_ADMIN"}]}`,
			patch: `{"description":"second","storageQuotaBytes":0}`,
			want: map[string]any{
				"description":       "second",
				"storageQuotaBytes": nil,
			},
		},
		"repository": {
			path: "repositories/mirror",
			full: `{"class":"REPOSITORY_CLASS_REMOTE","format":"FORMAT_NPM","description":"first","environments":["PROD"],` +
				`"remote":{"url":"https://registry.example.com","offline":true,"cooldownDays":3}}`,
			patch: `{"environments":[],"remote":{"cooldownDays":7}}`,
			want: map[string]any{
				"environments": nil,
				"remote": map[string]any{
					"url":          "https://registry.example.com",
					"offline":      true,
					"cooldownDays": 7.0,
				},
			},
		},
		"cleanup policy": {
			path:  "cleanup-policies/old",
			full:  `{"enabled":true,"repositories":["libs"],"pathPattern":"org/*","olderThanDays":9,"keepLatest":5}`,
			patch: `{"olderThanDays":0,"keepLatest":7}`,
			want: map[string]any{
				"olderThanDays": nil,
				"keepLatest":    7.0,
			},
		},
		"replication": {
			path: "repositories/libs/replication",
			full: `{"targetUrl":"https://eu.example.com/libs","username":"u","password":"p","schedule":"@daily",` +
				`"enabled":true,"syncDeletes":true}`,
			patch: `{"schedule":"@hourly","syncDeletes":false}`,
			want: map[string]any{
				"schedule":    "@hourly",
				"syncDeletes": nil,
			},
		},
		"promotion gate": {
			path:  "promotion-gates/clean",
			full:  `{"environment":"PROD","condition":"signed","description":"first"}`,
			patch: `{"condition":"scan.critical == 0"}`,
			want: map[string]any{
				"condition": "scan.critical == 0",
			},
		},
		"webhook": {
			path: "webhooks/ci",
			full: `{"url":"https://ci.example.com/a","events":["artifact.deployed"],"enabled":true,` +
				`"description":"first","secret":"s"}`,
			patch: `{"events":["artifact.deleted"],"description":null}`,
			want: map[string]any{
				"events": []any{
					"artifact.deleted",
				},
				"description": nil,
			},
		},
		"workload identity": {
			path: "workload-identities/github",
			full: `{"enabled":true,"issuer":"https://ci.example.com","audience":"relic","tokenLifetimeMinutes":5,` +
				`"rules":[{"claims":{"ref":"main"},"user":"bob"}]}`,
			patch: `{"enabled":false}`,
			want: map[string]any{
				"enabled": nil,
			},
		},
		"identity provider": {
			path: "identity-providers/corp",
			full: `{"displayName":"Corp","enabled":true,"autoCreateUsers":true,` +
				`"oidc":{"issuer":"https://login.example.com","clientId":"relic","clientSecret":"s","scopes":["openid"]}}`,
			patch: `{"autoCreateUsers":false,"oidc":{"clientId":"relic-2"}}`,
			want: map[string]any{
				"autoCreateUsers": nil,
				"oidc": map[string]any{
					"issuer":   "https://login.example.com",
					"clientId": "relic-2",
					"scopes": []any{
						"openid",
					},
				},
			},
		},
		"LDAP server": {
			path: "ldap-servers/corp",
			list: "ldapServers",
			full: `{"enabled":true,"url":"ldaps://ldap.example.com/dc=example","autoCreateUser":true,` +
				`"search":{"filter":"uid={0}","base":"ou=people","managerDn":"cn=relic","managerPassword":"p"}}`,
			patch: `{"enabled":false,"search":{"base":"ou=staff"}}`,
			want: map[string]any{
				"enabled": nil,
				"search": map[string]any{
					"filter":    "uid={0}",
					"base":      "ou=staff",
					"managerDn": "cn=relic",
				},
			},
		},
		"LDAP group mapping": {
			path: "ldap-group-mappings/corp-groups",
			list: "ldapGroupMappings",
			full: `{"ldapServer":"corp","baseDn":"ou=groups","nameAttribute":"cn","memberAttribute":"uniqueMember",` +
				`"subTree":true}`,
			patch: `{"baseDn":"","subTree":false}`,
			want: map[string]any{
				"baseDn":  nil,
				"subTree": nil,
			},
		},
		"policy": {
			path: "policies/baseline",
			list: "policies",
			full: `{"kind":"POLICY_KIND_SECURITY","description":"first",` +
				`"rules":[{"name":"malicious","malicious":true,"blockDownload":true}]}`,
			patch: `{"description":"second"}`,
			want: map[string]any{
				"description": "second",
			},
		},
		"watch": {
			path: "watches/prod",
			list: "watches",
			full: `{"active":true,"description":"first","policies":["nothing"],` +
				`"scopes":[{"kind":"WATCH_SCOPE_KIND_REPOSITORY","names":["libs"]}]}`,
			patch: `{"active":false,"policies":[]}`,
			want: map[string]any{
				"active":   nil,
				"policies": nil,
			},
		},
	}
}

func (c patchCase) read(t *testing.T, admin rest) map[string]any {
	t.Helper()

	path := "/api/v1/" + c.path
	if c.list == "" {
		return admin.item(path)
	}

	collection, name := path[:strings.LastIndex(path, "/")], path[strings.LastIndex(path, "/")+1:]

	items, _ := decodeObject(t, admin.call(http.MethodGet, collection, "", http.StatusOK))[c.list].([]any)
	for _, item := range items {
		if fields, _ := item.(map[string]any); fields["name"] == name {
			return fields
		}
	}

	t.Fatalf("%s is not in %s", name, collection)

	return nil
}

func TestPatchChangesOnlyTheNamedFields(t *testing.T) {
	t.Parallel()

	srv := server(t)
	admin := rest{
		t: t,
		srv: func(c call) (reply, string) {
			return do(t, srv, c)
		},
	}

	for _, setup := range [][2]string{
		{
			"groups/team",
			`{}`,
		},
		{
			"users/bob",
			`{"password":"Bob-pass-1"}`,
		},
		{
			"policies/nothing",
			`{"kind":"POLICY_KIND_SECURITY","rules":[{"name":"critical","minSeverity":"SEVERITY_CRITICAL"}]}`,
		},
	} {
		admin.call(http.MethodPut, "/api/v1/"+setup[0], setup[1], http.StatusOK)
	}

	admin.call(
		http.MethodPost,
		"/api/v1/repositories",
		`{"name":"libs","class":"REPOSITORY_CLASS_LOCAL"}`,
		http.StatusOK,
	)
	admin.call(
		http.MethodPost,
		"/api/v1/repositories",
		`{"name":"mirror","class":"REPOSITORY_CLASS_REMOTE","format":"FORMAT_NPM"}`,
		http.StatusOK,
	)

	cases := patchCases()
	admin.call(http.MethodPut, "/api/v1/"+cases["LDAP server"].path, cases["LDAP server"].full, http.StatusOK)

	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			admin := admin
			admin.t = t
			path := "/api/v1/" + c.path

			if name != "repository" && name != "LDAP server" && name != "replication" {
				admin.call(http.MethodPatch, path, c.patch, http.StatusNotFound)
			}

			admin.call(http.MethodPut, path, c.full, http.StatusOK)
			want := c.read(t, admin)
			admin.call(http.MethodPatch, path, c.patch, http.StatusOK)
			got := c.read(t, admin)

			maps.Copy(want, c.want)
			maps.DeleteFunc(want, func(field string, value any) bool {
				return value == nil || field == "updated"
			})
			delete(got, "updated")

			if !reflect.DeepEqual(got, want) {
				t.Errorf("after %s\n got %v\nwant %v", c.patch, got, want)
			}

			admin.call(http.MethodPatch, path, `{}`, http.StatusBadRequest)
		})
	}
}

func TestPutReplacesButKeepsGroups(t *testing.T) {
	t.Parallel()

	srv := server(t)
	admin := rest{
		t: t,
		srv: func(c call) (reply, string) {
			return do(t, srv, c)
		},
	}

	admin.call(http.MethodPut, "/api/v1/groups/team", `{"description":"first"}`, http.StatusOK)
	admin.call(
		http.MethodPut,
		"/api/v1/users/alice",
		`{"password":"Alice-pass-1","email":"a@example.com","viewer":true,"groups":["team"]}`,
		http.StatusOK,
	)
	admin.call(http.MethodPut, "/api/v1/users/alice", `{"email":"b@example.com"}`, http.StatusOK)

	user := admin.item("/api/v1/users/alice")
	if user["viewer"] != nil || !reflect.DeepEqual(user["groups"], []any{
		"team",
	}) {
		t.Errorf("after PUT without viewer and groups = %v, want neither viewer nor lost groups", user)
	}

	admin.call(http.MethodPut, "/api/v1/groups/team", `{}`, http.StatusOK)

	group := admin.item("/api/v1/groups/team")
	if group["description"] != nil || group["members"] != nil {
		t.Errorf("after PUT without fields = %v, want an empty group", group)
	}
}

func TestChangesAtTheSameTimeAreAllKept(t *testing.T) {
	t.Parallel()

	srv := server(t)
	admin := rest{
		t: t,
		srv: func(c call) (reply, string) {
			return do(t, srv, c)
		},
	}

	for round := range 10 {
		admin.call(http.MethodPut, "/api/v1/groups/team", `{}`, http.StatusOK)
		admin.call(http.MethodPut, "/api/v1/projects/acme", `{"name":"Acme"}`, http.StatusOK)
		admin.call(
			http.MethodPut,
			"/api/v1/users/alice",
			`{"password":"Alice-pass-1","email":"a@example.com"}`,
			http.StatusOK,
		)

		var changes sync.WaitGroup

		for _, change := range [][3]string{
			{
				http.MethodPatch,
				"users/alice",
				`{"disabled":true}`,
			},
			{
				http.MethodPatch,
				"users/alice",
				`{"email":"b@example.com"}`,
			},
			{
				http.MethodPatch,
				"groups/team",
				`{"members":["alice"]}`,
			},
			{
				http.MethodPatch,
				"groups/team",
				`{"description":"ours"}`,
			},
			{
				http.MethodPatch,
				"projects/acme",
				`{"description":"ours"}`,
			},
			{
				http.MethodPost,
				"projects/acme/members",
				`{"name":"alice","role":"PROJECT_ROLE_DEVELOPER"}`,
			},
		} {
			changes.Go(func() {
				if answer, body := do(t, srv, call{
					method: change[0],
					path:   "/api/v1/" + change[1],
					body:   change[2],
					headers: map[string]string{
						"Content-Type": "application/json",
					},
				}); answer.StatusCode != http.StatusOK {
					t.Errorf("%s %s = %d %s", change[0], change[1], answer.StatusCode, body)
				}
			})
		}

		changes.Wait()

		user, group := admin.item("/api/v1/users/alice"), admin.item("/api/v1/groups/team")
		if user["disabled"] != true || user["email"] != "b@example.com" || user["groups"] == nil {
			t.Fatalf("round %d: user = %v, want all three changes", round, user)
		}

		if group["description"] != "ours" || group["members"] == nil {
			t.Fatalf("round %d: group = %v, want both changes", round, group)
		}

		if project := admin.item("/api/v1/projects/acme"); project["description"] != "ours" ||
			project["members"] == nil {
			t.Fatalf("round %d: project = %v, want both changes", round, project)
		}
	}
}

func TestPatchNeedsTheRightsOfPut(t *testing.T) {
	t.Parallel()

	srv := server(t)
	send := func(c call) (reply, string) {
		return do(t, srv, c)
	}
	admin := rest{
		t:   t,
		srv: send,
	}
	dev := rest{
		t:    t,
		srv:  send,
		user: "dev:Dev-pass-12345",
	}

	admin.call(http.MethodPut, "/api/v1/users/dev", `{"password":"Dev-pass-12345"}`, http.StatusOK)
	admin.call(
		http.MethodPut,
		"/api/v1/projects/alpha",
		`{"name":"Alpha","members":[{"name":"dev","role":"PROJECT_ROLE_ADMIN"}]}`,
		http.StatusOK,
	)
	admin.call(http.MethodPut, "/api/v1/projects/beta", `{"name":"Beta"}`, http.StatusOK)

	for _, project := range []string{
		"alpha",
		"beta",
	} {
		admin.call(
			http.MethodPost,
			"/api/v1/repositories",
			`{"name":"`+project+`-libs","class":"REPOSITORY_CLASS_LOCAL","project":"`+project+`"}`,
			http.StatusOK,
		)
	}

	dev.call(http.MethodPatch, "/api/v1/repositories/alpha-libs", `{"description":"ours"}`, http.StatusOK)
	dev.call(http.MethodPatch, "/api/v1/repositories/alpha-libs", `{"project":"beta"}`, http.StatusForbidden)
	dev.call(http.MethodPatch, "/api/v1/repositories/beta-libs", `{"description":"theirs"}`, http.StatusNotFound)
	dev.call(http.MethodPatch, "/api/v1/users/dev", `{"admin":true}`, http.StatusForbidden)
	dev.call(http.MethodPatch, "/api/v1/projects/alpha", `{"storageQuotaBytes":0}`, http.StatusForbidden)

	if got := admin.item("/api/v1/repositories/alpha-libs"); got["project"] != "alpha" || got["description"] != "ours" {
		t.Errorf("alpha-libs = %v, want it in alpha with the description ours", got)
	}
}

// item is the one item path answers, without the response around it.
func (r rest) item(path string) map[string]any {
	r.t.Helper()

	for _, value := range decodeObject(r.t, r.call(http.MethodGet, path, "", http.StatusOK)) {
		if fields, ok := value.(map[string]any); ok {
			return fields
		}
	}

	r.t.Fatalf("%s answers no item", path)

	return nil
}

func decodeObject(t *testing.T, body string) map[string]any {
	t.Helper()

	var object map[string]any
	if err := json.Unmarshal([]byte(body), &object); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}

	return object
}
