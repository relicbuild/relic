package auth

import "testing"

func TestReadingAPublishedChecksumNeedsItsFile(t *testing.T) {
	t.Parallel()

	permissions := Permissions{
		All: []Permission{
			{
				Name: "reader",
				Repository: &Section{
					Selector: Selector{
						Repositories: []string{
							"own",
							"upstream",
						},
					},
					Include: []string{
						"**",
					},
					Exclude: []string{
						"secret/*.txt",
					},
					Users: map[string][]Action{
						"reader": {
							ActionRead,
							ActionWrite,
						},
					},
				},
			},
		},
	}
	reader := Subject{
		User: "reader",
	}

	for _, tt := range []struct {
		class, path string
		action      Action
		want        bool
	}{
		{
			class:  "remote",
			path:   "open/a.txt.sha1",
			action: ActionRead,
			want:   true,
		},
		{
			class:  "remote",
			path:   "secret/a.txt.sha1",
			action: ActionRead,
		},
		{
			class:  "remote",
			path:   "secret/a.txt.sha512/",
			action: ActionRead,
		},
		{
			class:  "remote",
			path:   "secret/.sha1",
			action: ActionRead,
			want:   true,
		},
		{
			class:  "remote",
			path:   "secret/a.txt.sha1",
			action: ActionWrite,
			want:   true,
		},
		{
			class:  "local",
			path:   "secret/a.txt.sha1",
			action: ActionRead,
			want:   true,
		},
	} {
		name := map[string]string{
			"local":  "own",
			"remote": "upstream",
		}[tt.class]
		if got := permissions.CanInRepository(reader, Repository{
			Name:  name,
			Class: tt.class,
		}, tt.path, tt.action); got != tt.want {
			t.Errorf("%s %s in a %s repository = %t, want %t", tt.action, tt.path, tt.class, got, tt.want)
		}
	}
}
