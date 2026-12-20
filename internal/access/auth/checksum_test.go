package auth

import (
	"strings"
	"testing"
)

func TestExcludingAFileExcludesItsChecksumFiles(t *testing.T) {
	t.Parallel()

	repo := Repository{
		Name:  "files",
		Class: "local",
	}
	reader := Subject{
		User: "reader",
	}

	for _, tt := range []struct {
		include, exclude, path string
		want                   bool
	}{
		{
			include: "**",
			exclude: "secret/*.jar",
			path:    "open/a.jar.sha1",
			want:    true,
		},
		{
			include: "**",
			exclude: "secret/*.jar",
			path:    "secret/a.jar.sha1",
		},
		{
			include: "**",
			exclude: "secret/*.jar",
			path:    "secret/a.jar.sha512/",
		},
		{
			include: "**",
			exclude: "secret/*.jar",
			path:    "secret/a.jar.sha256.md5",
		},
		{
			include: "**",
			exclude: "secret/*.jar",
			path:    "secret/.sha1",
			want:    true,
		},
		{
			include: "**",
			exclude: "secret/*.jar",
			path:    "secret/a.jar//.sha1",
		},
		{
			include: "**",
			exclude: "secret/*.jar",
			path:    "open/a" + strings.Repeat(".md5", 5),
		},
		{
			include: "**",
			path:    "open/a" + strings.Repeat(".md5", 5),
			want:    true,
		},
		{
			include: "releases/*.sha256",
			path:    "releases/checksums.sha256",
			want:    true,
		},
		{
			include: "acme.sha256/**",
			exclude: "secret/**",
			path:    "acme.sha256",
			want:    true,
		},
	} {
		permissions := Permissions{
			All: []Permission{
				{
					Name: "readers",
					Repository: &Section{
						Selector: Selector{
							Repositories: []string{
								repo.Name,
							},
						},
						Include: []string{
							tt.include,
						},
						Exclude: []string{
							tt.exclude,
						},
						Users: map[string][]Action{
							reader.User: {
								ActionRead,
							},
						},
					},
				},
			},
		}

		if got := permissions.CanInRepository(reader, repo, tt.path, ActionRead); got != tt.want {
			t.Errorf("include %q, exclude %q: read %s = %t, want %t", tt.include, tt.exclude, tt.path, got, tt.want)
		}

		if got := len(permissions.Effective(repo, tt.path)) > 0; got != tt.want {
			t.Errorf(
				"include %q, exclude %q: %s lists the reader: %t, want %t",
				tt.include,
				tt.exclude,
				tt.path,
				got,
				tt.want,
			)
		}
	}
}
