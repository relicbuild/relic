package main

import (
	"maps"
	"os"
	"regexp"
	"strings"
	"testing"

	relicv1 "relic/api/gen/relic/v1"
)

func TestRepositoryCreatePrints(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		args    []string
		want    []string
		absent  []string
		wantErr string
	}{
		{
			name: "three repositories named after the format",
			args: []string{
				"npm",
			},
			want: []string{
				"name: npm-local",
				"name: npm-remote",
				"url: https://registry.npmjs.org",
				"name: npm\n",
				"deployTo: npm-local",
			},
		},
		{
			name: "another name and registry",
			args: []string{
				"team",
				"--format",
				"PyPI",
				"--url",
				"https://pypi.example.com",
			},
			want: []string{
				"name: team-local",
				"url: https://pypi.example.com",
				"FORMAT_PYPI",
			},
		},
		{
			name: "each setting goes to its class",
			args: []string{
				"npm",
				"--max-storage",
				"1GiB",
				"--cooldown-days",
				"7",
				"--local-only",
				"@acme/*",
			},
			want: []string{
				"maxStorage: \"1073741824\"",
				"cooldownDays: 7",
				"'@acme/*'",
			},
		},
		{
			name: "one local repository",
			args: []string{
				"files",
				"--format",
				"generic",
				"--local",
			},
			want: []string{
				"name: files\n",
			},
			absent: []string{
				"files-remote",
				"---",
			},
		},
		{
			name: "one remote repository from the public registry",
			args: []string{
				"hub",
				"--format",
				"docker",
				"--remote",
			},
			want: []string{
				"name: hub\n",
				"url: https://registry-1.docker.io",
			},
		},
		{
			name: "one virtual repository",
			args: []string{
				"all",
				"--format",
				"maven",
				"--virtual",
				"--members",
				"a,b",
				"--deploy-to",
				"a",
			},
			want: []string{
				"- a",
				"- b",
				"deployTo: a",
			},
		},
		{
			name: "a name that is no format",
			args: []string{
				"team",
			},
			wantErr: "--format",
		},
		{
			name: "an unknown format",
			args: []string{
				"team",
				"--format",
				"floppy",
			},
			wantErr: `unknown format "floppy"`,
		},
		{
			name: "a format without a public registry",
			args: []string{
				"rpm",
			},
			wantErr: "--url",
		},
		{
			name: "a setting of another class",
			args: []string{
				"files",
				"--format",
				"generic",
				"--local",
				"--cooldown-days",
				"7",
			},
			wantErr: "--cooldown-days is for remote repositories; files is local",
		},
		{
			name: "not a size",
			args: []string{
				"npm",
				"--max-storage",
				"lots",
			},
			wantErr: "not a size",
		},
		{
			name: "two classes",
			args: []string{
				"npm",
				"--local",
				"--remote",
			},
			wantErr: "none of the others can be",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			out, err := runRelic(t, nil, append([]string{
				"repository",
				"create",
				"--print",
			}, tt.args...)...)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want one with %q", err, tt.wantErr)
				}

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			for _, want := range tt.want {
				if !strings.Contains(out, want) {
					t.Errorf("output lacks %q:\n%s", want, out)
				}
			}

			for _, absent := range tt.absent {
				if strings.Contains(out, absent) {
					t.Errorf("output has %q:\n%s", absent, out)
				}
			}

			if _, err := decodeDocuments(strings.NewReader(out)); err != nil {
				t.Errorf("relic apply refuses the output: %v", err)
			}
		})
	}
}

// The UI offers the same public registries.
func TestPublicRegistriesMatchTheUI(t *testing.T) {
	t.Parallel()

	source, err := os.ReadFile("../../web/app/utils/repository-formats.ts")
	if err != nil {
		t.Fatal(err)
	}

	ui := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^  (\w+): '(https://[^']+)'`).FindAllStringSubmatch(string(source), -1) {
		ui[m[1]] = m[2]
	}

	cli := map[string]string{}
	for f, url := range publicRegistries {
		cli[formatName(f)] = url
	}

	if !maps.Equal(cli, ui) {
		t.Errorf("the CLI's public registries = %v\nthe UI's = %v", cli, ui)
	}
}

func TestPackageClient(t *testing.T) {
	t.Parallel()

	for format, want := range map[relicv1.Format]string{
		relicv1.Format_FORMAT_NPM:     "npm",
		relicv1.Format_FORMAT_GENERIC: "",
	} {
		if got := packageClient(format); got != want {
			t.Errorf("packageClient(%s) = %q, want %q", formatName(format), got, want)
		}
	}

	for format := range publicRegistries {
		t.Logf("%s: %s", formatName(format), packageClient(format))
	}
}
