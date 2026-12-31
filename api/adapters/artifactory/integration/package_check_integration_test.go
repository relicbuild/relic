//go:build integration

package integration

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"connectrpc.com/connect/v2"

	relicv1 "relic/api/gen/relic/v1"
	"relic/api/gen/relic/v1/relicv1connect"
	"relic/internal/platform/database"
	"relic/internal/scanning/scan"
)

func TestCheckPackage(t *testing.T) {
	t.Parallel()
	srv, db := serverDB(t)
	ctx := t.Context()

	old := time.Now().Add(-90 * 24 * time.Hour).UTC().Format(time.RFC3339)
	fresh := time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339)

	var upstream *httptest.Server

	upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/pad" {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"name":"pad","dist-tags":{"latest":"2.0.0"},
		  "time":{"1.0.0":"`+old+`","1.1.0":"`+old+`","1.5.0":"`+old+`","2.0.0":"`+fresh+`"},
		  "versions":{
		    "1.0.0":{"dist":{"tarball":"`+upstream.URL+`/pad/-/pad-1.0.0.tgz"}},
		    "1.1.0":{"dist":{"tarball":"`+upstream.URL+`/pad/-/pad-1.1.0.tgz"}},
		    "1.5.0":{"dist":{"tarball":"`+upstream.URL+`/pad/-/pad-1.5.0.tgz"}},
		    "2.0.0":{"dist":{"tarball":"`+upstream.URL+`/pad/-/pad-2.0.0.tgz"}}}}`)
	}))
	t.Cleanup(upstream.Close)

	repos := relicv1connect.NewRepositoryServiceClient(apiClient(relicHTTP("admin", "password"), srv.URL))
	if _, err := repos.CreateRepository(ctx, &relicv1.CreateRepositoryRequest{
		Repository: &relicv1.Repository{
			Name:   "npm-checked",
			Class:  relicv1.RepositoryClass_REPOSITORY_CLASS_REMOTE,
			Format: relicv1.Format_FORMAT_NPM,
			Remote: &relicv1.RemoteRepositorySettings{
				Url:          upstream.URL,
				CooldownDays: 7,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.UpsertMaliciousPackage(ctx, database.UpsertMaliciousPackageParams{
		ID:        "MAL-2026-11",
		Ecosystem: "npm",
		Name:      "pad",
		Versions: []string{
			"1.5.0",
		},
		Ranges:   []byte(`[]`),
		Summary:  "steals tokens",
		Modified: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	do(t, srv, call{
		method: http.MethodPut,
		path:   "/artifactory/api/repositories/pad-builds",
		body:   `{"rclass":"local","packageType":"generic"}`,
	})
	do(t, srv, call{
		method: http.MethodPut,
		path:   "/artifactory/pad-builds/app-1.0.tgz",
		body:   "bundles pad 1.1.0",
	})

	claimed, err := db.ClaimUnscanned(ctx, database.ClaimUnscannedParams{
		Now:         time.Now(),
		NamePattern: `^app-1\.0\.tgz$`,
		MaxRows:     1,
	})
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim = %v %v", claimed, err)
	}

	if err := db.FinishScanArtifact(ctx, database.FinishScanArtifactParams{
		Sha256: claimed[0].Sha256,
		Status: scan.StatusDone,
		Now:    time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.InsertFinding(ctx, database.InsertFindingParams{
		Sha256:         claimed[0].Sha256,
		VulnID:         "CVE-2026-1",
		Purl:           "pkg:npm/pad@1.1.0",
		PackageName:    "pad",
		PackageVersion: "1.1.0",
		Severity:       string(scan.SeverityCritical),
		Summary:        "remote code execution",
		Cves:           []string{},
		FixedVersions:  []string{},
		Cvss:           []byte(`[]`),
		Urls:           []string{},
	}); err != nil {
		t.Fatal(err)
	}

	if err := db.InsertFinding(ctx, database.InsertFindingParams{
		Sha256:         claimed[0].Sha256,
		VulnID:         "CVE-2026-2",
		Purl:           "pkg:maven/org.acme/lib@1.0",
		PackageName:    "org.acme:lib",
		PackageVersion: "1.0",
		Severity:       string(scan.SeverityCritical),
		Cves:           []string{},
		FixedVersions:  []string{},
		Cvss:           []byte(`[]`),
		Urls:           []string{},
	}); err != nil {
		t.Fatal(err)
	}

	scans := relicv1connect.NewScanServiceClient(apiClient(relicHTTP("admin", "password"), srv.URL))
	if _, err := scans.PutPolicy(ctx, &relicv1.PutPolicyRequest{
		Policy: &relicv1.Policy{
			Name: "no-critical",
			Kind: relicv1.PolicyKind_POLICY_KIND_SECURITY,
			Rules: []*relicv1.PolicyRule{
				{
					Name:        "critical",
					MinSeverity: relicv1.Severity_SEVERITY_CRITICAL,
					FailBuild:   true,
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := scans.PutWatch(ctx, &relicv1.PutWatchRequest{
		Watch: &relicv1.Watch{
			Name:   "npm",
			Active: true,
			Scopes: []*relicv1.WatchScope{
				{
					Kind: relicv1.WatchScopeKind_WATCH_SCOPE_KIND_REPOSITORY,
					Names: []string{
						"npm-checked",
					},
				},
			},
			Policies: []string{
				"no-critical",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	check := func(purl, repo string) (*relicv1.CheckPackageResponse, error) {
		r, err := scans.CheckPackage(ctx, &relicv1.CheckPackageRequest{
			Purl:       purl,
			Repository: repo,
		})
		if err != nil {
			return nil, err
		}

		return r, nil
	}

	kinds := func(r *relicv1.CheckPackageResponse) map[relicv1.PackageRefusalKind]bool {
		out := map[relicv1.PackageRefusalKind]bool{}
		for _, ref := range r.GetRefusals() {
			out[ref.GetKind()] = true
		}

		return out
	}

	tests := []struct {
		name, purl, repo string
		allowed          bool
		kinds            []relicv1.PackageRefusalKind
	}{
		{
			name:    "an old clean version",
			purl:    "pkg:npm/pad@1.0.0",
			repo:    "npm-checked",
			allowed: true,
		},
		{
			name: "a version cooling down",
			purl: "pkg:npm/pad@2.0.0",
			repo: "npm-checked",
			kinds: []relicv1.PackageRefusalKind{
				relicv1.PackageRefusalKind_PACKAGE_REFUSAL_KIND_NOT_OFFERED,
			},
		},
		{
			name: "a malicious version",
			purl: "pkg:npm/pad@1.5.0",
			repo: "npm-checked",
			kinds: []relicv1.PackageRefusalKind{
				relicv1.PackageRefusalKind_PACKAGE_REFUSAL_KIND_MALICIOUS,
				relicv1.PackageRefusalKind_PACKAGE_REFUSAL_KIND_NOT_OFFERED,
			},
		},
		{
			name: "a version with a finding a watch refuses",
			purl: "pkg:npm/pad@1.1.0",
			repo: "npm-checked",
			kinds: []relicv1.PackageRefusalKind{
				relicv1.PackageRefusalKind_PACKAGE_REFUSAL_KIND_POLICY,
			},
		},
		{
			name:    "a cooling-down version without a repository",
			purl:    "pkg:npm/pad@2.0.0",
			allowed: true,
		},
	}
	for _, tt := range tests {
		got, err := check(tt.purl, tt.repo)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}

		if got.GetAllowed() != tt.allowed {
			t.Errorf("%s: allowed = %v, want %v (%v)", tt.name, got.GetAllowed(), tt.allowed, got.GetRefusals())
		}

		k := kinds(got)
		if len(k) != len(tt.kinds) {
			t.Errorf("%s: refusals %v, want exactly the kinds %v", tt.name, got.GetRefusals(), tt.kinds)
		}

		for _, want := range tt.kinds {
			if !k[want] {
				t.Errorf("%s: refusals %v lack %s", tt.name, got.GetRefusals(), want)
			}
		}
	}

	checkPackageOriginsAndNames(t, srv, scans)

	if _, err := check("pkg:npm/pad", "npm-checked"); code(err) != connect.CodeInvalidArgument {
		t.Errorf("a package URL without a version: %v", err)
	}

	if _, err := check("pkg:pypi/six@99.99.99", "npm-checked"); code(err) != connect.CodeInvalidArgument {
		t.Errorf("a PyPI package checked against an npm repository: %v", err)
	}

	if _, err := check("pkg:npm/pad@1.0.0", "pad-builds"); err != nil {
		t.Errorf("an npm package checked against a generic repository: %v", err)
	}
}

func checkPackageOriginsAndNames(t *testing.T, srv *httptest.Server, scans relicv1connect.ScanServiceClient) {
	t.Helper()

	ctx := t.Context()

	for _, repo := range []struct {
		name   string
		config string
	}{
		{
			name:   "npm-plain",
			config: `{"rclass":"local","packageType":"npm"}`,
		},
		{
			name:   "npm-all",
			config: `{"rclass":"virtual","packageType":"npm","repositories":["npm-plain","npm-checked"]}`,
		},
		{
			name:   "mvn-plain",
			config: `{"rclass":"local","packageType":"maven"}`,
		},
		{
			name:   "mvn-checked",
			config: `{"rclass":"remote","packageType":"maven","url":"https://repo.example.com"}`,
		},
		{
			name:   "mvn-inner",
			config: `{"rclass":"virtual","packageType":"maven","repositories":["mvn-plain","mvn-checked"]}`,
		},
		{
			name:   "mvn-all",
			config: `{"rclass":"virtual","packageType":"maven","repositories":["mvn-inner"]}`,
		},
		{
			name:   "mvn-own",
			config: `{"rclass":"virtual","packageType":"maven","repositories":["mvn-plain","mvn-checked"]}`,
		},
	} {
		if resp, got := do(t, srv, call{
			method: http.MethodPut,
			path:   "/artifactory/api/repositories/" + repo.name,
			body:   repo.config,
		}); resp.StatusCode != http.StatusOK {
			t.Fatalf("create %s = %d %s", repo.name, resp.StatusCode, got)
		}
	}

	admin := apiClient(relicHTTP("admin", "password"), srv.URL)

	if _, err := relicv1connect.NewRepositoryServiceClient(admin).
		UpdateRepository(ctx, &relicv1.UpdateRepositoryRequest{
			Repository: &relicv1.Repository{
				Name:   "mvn-own",
				Class:  relicv1.RepositoryClass_REPOSITORY_CLASS_VIRTUAL,
				Format: relicv1.Format_FORMAT_MAVEN,
				Virtual: &relicv1.VirtualRepositorySettings{
					Members: []string{
						"mvn-plain",
						"mvn-checked",
					},
					LocalOnlyPatterns: []string{
						"org/acme/**",
					},
				},
			},
		}); err != nil {
		t.Fatal(err)
	}

	if _, err := scans.PutWatch(ctx, &relicv1.PutWatchRequest{
		Watch: &relicv1.Watch{
			Name:   "maven",
			Active: true,
			Scopes: []*relicv1.WatchScope{
				{
					Kind: relicv1.WatchScopeKind_WATCH_SCOPE_KIND_REPOSITORY,
					Names: []string{
						"mvn-checked",
					},
				},
			},
			Policies: []string{
				"no-critical",
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	security := relicv1connect.NewSecurityServiceClient(admin)

	for user, repositories := range map[string][]string{
		"reader": {
			"npm-all",
			"npm-checked",
			"mvn-all",
			"mvn-checked",
		},
		"guest": {
			"npm-plain",
			"npm-all",
			"mvn-all",
		},
		"outsider": nil,
		"auditor":  nil,
	} {
		if _, err := security.PutUser(ctx, &relicv1.PutUserRequest{
			User: &relicv1.User{
				Name:     user,
				Email:    user + "@example.com",
				Password: "Check-pass-12345",
				Viewer:   user == "auditor",
			},
		}); err != nil {
			t.Fatal(err)
		}

		if len(repositories) == 0 {
			continue
		}

		if _, err := security.PutPermission(ctx, &relicv1.PutPermissionRequest{
			Permission: &relicv1.Permission{
				Name: "check-" + user,
				Rules: []*relicv1.PermissionRule{
					{
						Resource: relicv1.ResourceKind_RESOURCE_KIND_REPOSITORY,
						Selector: &relicv1.RepositorySelector{
							Repositories: repositories,
						},
						Grants: []*relicv1.PermissionGrant{
							{
								Principal: &relicv1.PermissionGrant_User{
									User: user,
								},
								Actions: []relicv1.Action{
									relicv1.Action_ACTION_READ,
								},
							},
						},
					},
				},
			},
		}); err != nil {
			t.Fatal(err)
		}
	}

	const (
		npmPackage   = "pkg:npm/pad@1.1.0"
		mavenPackage = "pkg:maven/org.acme/lib@1.0"
	)

	tests := []struct {
		name    string
		user    string
		purl    string
		repo    string
		reasons []string
		policy  string
	}{
		{
			name: "a virtual npm repository, as an administrator",
			user: "admin",
			purl: npmPackage,
			repo: "npm-all",
			reasons: []string{
				"CVE-2026-1 violates policy no-critical (watch npm)",
			},
			policy: "no-critical",
		},
		{
			name: "a nested virtual Maven repository, as an administrator",
			user: "admin",
			purl: mavenPackage,
			repo: "mvn-all",
			reasons: []string{
				"CVE-2026-2 violates policy no-critical (watch maven)",
			},
			policy: "no-critical",
		},
		{
			name: "a package a virtual repository takes from local members only",
			user: "admin",
			purl: mavenPackage,
			repo: "mvn-own",
		},
		{
			name: "a member without a watch",
			user: "admin",
			purl: mavenPackage,
			repo: "mvn-plain",
		},
		{
			name: "no repository, as a viewer",
			user: "auditor",
			purl: npmPackage,
			reasons: []string{
				"CVE-2026-1 violates policy no-critical (watch maven)",
				"CVE-2026-1 violates policy no-critical (watch npm)",
			},
			policy: "no-critical",
		},
		{
			name: "a virtual repository, as a reader of it and its member",
			user: "reader",
			purl: npmPackage,
			repo: "npm-all",
			reasons: []string{
				"CVE-2026-1 violates a policy",
			},
		},
		{
			name: "no repository, as a reader of the watched one",
			user: "reader",
			purl: mavenPackage,
			reasons: []string{
				"CVE-2026-2 violates a policy",
			},
		},
		{
			name: "a virtual repository whose watched member the caller cannot read",
			user: "guest",
			purl: mavenPackage,
			repo: "mvn-all",
		},
		{
			name: "no repository, without access to the watched one",
			user: "guest",
			purl: npmPackage,
		},
		{
			name: "no repository, without access to any",
			user: "outsider",
			purl: npmPackage,
		},
	}
	for _, tt := range tests {
		caller := scans
		if tt.user != "admin" {
			caller = relicv1connect.NewScanServiceClient(apiClient(relicHTTP(tt.user, "Check-pass-12345"), srv.URL))
		}

		got, err := caller.CheckPackage(ctx, &relicv1.CheckPackageRequest{
			Purl:       tt.purl,
			Repository: tt.repo,
		})
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)

			continue
		}

		var reasons []string

		for _, refusal := range got.GetRefusals() {
			reasons = append(reasons, refusal.GetReason())

			if refusal.GetPolicy() != tt.policy || (refusal.GetWatch() == "") != (tt.policy == "") ||
				(refusal.GetRule() == "") != (tt.policy == "") {
				t.Errorf("%s: refusal %v, want policy %q", tt.name, refusal, tt.policy)
			}
		}

		if !slices.Equal(reasons, tt.reasons) || got.GetAllowed() != (len(tt.reasons) == 0) {
			t.Errorf("%s: allowed %t %q, want %q", tt.name, got.GetAllowed(), reasons, tt.reasons)
		}
	}
}
