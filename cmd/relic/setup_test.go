package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func setupTestCommand(t *testing.T) (*cobra.Command, *bytes.Buffer) {
	t.Helper()

	var out bytes.Buffer

	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())
	cmd.SetOut(&out)
	cmd.SetErr(&out)

	return cmd, &out
}

func applySetupSteps(t *testing.T, client string, e setupEnv) error {
	t.Helper()

	cmd, _ := setupTestCommand(t)

	steps, err := setupClients[client].steps(e)
	if err != nil {
		return err
	}

	for _, s := range steps {
		if err := applySetupStep(cmd, e, setupClients[client], s, false); err != nil {
			return err
		}
	}

	return nil
}

func TestPrintedSetupCommandsAreShell(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("checks the commands with sh")
	}

	e := setupEnv{
		repo:  "gems-local",
		url:   "https://relic.example.com/gems/gems-local/",
		user:  "ci",
		token: "<token>",
		home:  t.TempDir(),
		flags: map[string]string{
			"private": "git.example.com/*",
		},
	}

	for _, client := range []string{
		"ruby",
		"go",
		"conan",
		"nuget",
	} {
		steps, err := setupClients[client].steps(e)
		if err != nil {
			t.Fatal(err)
		}

		var out bytes.Buffer
		for _, s := range steps {
			printSetupStep(&out, e, setupClients[client], s)
		}

		for line := range strings.Lines(out.String()) {
			command, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "$ ")
			if !ok {
				continue
			}

			if err := exec.CommandContext(t.Context(), "sh", "-n", "-c", command).Run(); err != nil {
				t.Errorf("%s: %q is not a shell command: %v", client, command, err)
				continue
			}

			_, last, _ := strings.Cut(command, "| ")
			if client != "ruby" || !strings.HasPrefix(last, "ruby ") {
				continue
			}

			words, err := exec.CommandContext(t.Context(), "sh", "-c", `set -f; printf '%s\n' `+last).Output()
			if err != nil ||
				!strings.Contains(string(words), "\nBundler.settings.set_global(ARGV[0], $stdin.read.chomp)\n") {
				t.Errorf("ruby: %q does not pass the script as one word: %q %v", command, words, err)
			}
		}
	}

	if note := setupClients["ruby"].notes(e); !strings.Contains(note, "https://ci:<token>@relic.example.com/") {
		t.Errorf("gem note = %q", note)
	}
}

func TestSetupWritesWhereTheClientReads(t *testing.T) {
	t.Parallel()

	withPipDirectory := t.TempDir()
	if err := os.MkdirAll(filepath.Join(withPipDirectory, "Library", "Application Support", "pip"), 0o700); err != nil {
		t.Fatal(err)
	}

	own, configHome, appData := userHome(), t.TempDir(), t.TempDir()
	for _, tc := range []struct {
		client, goos, home, want string
		env                      map[string]string
	}{
		{
			client: "pip",
			goos:   "linux",
			home:   t.TempDir(),
			want:   ".config/pip/pip.conf",
		},
		{
			client: "pip",
			goos:   "linux",
			home:   own,
			env: map[string]string{
				"XDG_CONFIG_HOME": configHome,
				"APPDATA":         appData,
			},
			want: filepath.Join(configHome, "pip", "pip.conf"),
		},
		{
			client: "pip",
			goos:   "linux",
			home:   own,
			env: map[string]string{
				"XDG_CONFIG_HOME": "relative/config",
			},
			want: ".config/pip/pip.conf",
		},
		{
			client: "pip",
			goos:   "linux",
			home:   t.TempDir(),
			env: map[string]string{
				"XDG_CONFIG_HOME": configHome,
			},
			want: ".config/pip/pip.conf",
		},
		{
			client: "pip",
			goos:   "windows",
			home:   own,
			env: map[string]string{
				"APPDATA":         appData,
				"XDG_CONFIG_HOME": configHome,
			},
			want: filepath.Join(appData, "pip", "pip.ini"),
		},
		{
			client: "pip",
			goos:   "windows",
			home:   t.TempDir(),
			env: map[string]string{
				"APPDATA": appData,
			},
			want: "AppData/Roaming/pip/pip.ini",
		},
		{
			client: "terraform",
			goos:   "windows",
			home:   own,
			env: map[string]string{
				"APPDATA": appData,
			},
			want: filepath.Join(appData, "terraform.rc"),
		},
		{
			client: "terraform",
			goos:   "linux",
			home:   own,
			env: map[string]string{
				"APPDATA":         appData,
				"XDG_CONFIG_HOME": configHome,
			},
			want: ".terraformrc",
		},
		{
			client: "terraform",
			goos:   "linux",
			home:   own,
			env: map[string]string{
				"TF_CLI_CONFIG_FILE": filepath.Join(configHome, "relic.tfrc"),
			},
			want: filepath.Join(configHome, "relic.tfrc"),
		},
		{
			client: "pip",
			goos:   "darwin",
			home:   t.TempDir(),
			want:   ".config/pip/pip.conf",
		},
		{
			client: "pip",
			goos:   "darwin",
			home:   withPipDirectory,
			want:   "Library/Application Support/pip/pip.conf",
		},
		{
			client: "pip",
			goos:   "windows",
			home:   t.TempDir(),
			want:   "AppData/Roaming/pip/pip.ini",
		},
		{
			client: "terraform",
			goos:   "linux",
			home:   t.TempDir(),
			want:   ".terraformrc",
		},
		{
			client: "terraform",
			goos:   "windows",
			home:   t.TempDir(),
			want:   "AppData/Roaming/terraform.rc",
		},
	} {
		steps, err := setupClients[tc.client].steps(setupEnv{
			goos: tc.goos,
			home: tc.home,
			getenv: func(name string) string {
				return tc.env[name]
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		if steps[0].file != tc.want {
			t.Errorf("%s on %s with %v writes %s, want %s", tc.client, tc.goos, tc.env, steps[0].file, tc.want)
		}
	}
}

func TestHuggingFaceTokenGoesWhereHuggingFaceHubReadsIt(t *testing.T) {
	t.Parallel()

	own, other := userHome(), t.TempDir()
	for _, tc := range []struct {
		name string
		home string
		env  map[string]string
		want string
	}{
		{
			name: "the default",
			home: own,
			want: filepath.Join(own, ".cache", "huggingface", "token"),
		},
		{
			name: "HF_TOKEN_PATH",
			home: own,
			//nolint:gosec // G101: file paths, no credentials
			env: map[string]string{
				"HF_TOKEN_PATH":  "/srv/hf/token",
				"HF_HOME":        "/srv/hf-home",
				"XDG_CACHE_HOME": "/srv/cache",
			},
			want: "/srv/hf/token",
		},
		{
			name: "HF_HOME",
			home: own,
			env: map[string]string{
				"HF_HOME":        "/srv/hf-home",
				"XDG_CACHE_HOME": "/srv/cache",
			},
			want: "/srv/hf-home/token",
		},
		{
			name: "XDG_CACHE_HOME",
			home: own,
			env: map[string]string{
				"XDG_CACHE_HOME": "/srv/cache",
			},
			want: "/srv/cache/huggingface/token",
		},
		{
			name: "another home than the user's",
			home: other,
			env: map[string]string{
				"HF_HOME": "/srv/hf-home",
			},
			want: filepath.Join(other, ".cache", "huggingface", "token"),
		},
	} {
		e := setupEnv{
			home: tc.home,
			getenv: func(name string) string {
				return tc.env[name]
			},
		}

		steps, err := setupClients["huggingface"].steps(e)
		if err != nil {
			t.Fatal(err)
		}

		if got := stepPath(e, setupClients["huggingface"], steps[0].file); got != filepath.FromSlash(tc.want) {
			t.Errorf("%s: token at %s, want %s", tc.name, got, tc.want)
		}
	}
}

func TestSetupCommandsRunUnderHome(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("the command is a shell script")
	}

	home, seen := t.TempDir(), t.TempDir()
	cmd, _ := setupTestCommand(t)

	err := applySetupStep(cmd, setupEnv{
		home: home,
	}, setupClient{}, setupStep{
		command: []string{
			"sh",
			"-c",
			`printf %s "$HOME" > "$0/home"; printf %s "${XDG_CONFIG_HOME-unset}" > "$0/config"`,
			seen,
		},
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	for file, want := range map[string]string{
		"home":   home,
		"config": "unset",
	} {
		if b, err := os.ReadFile(filepath.Join(seen, file)); err != nil || string(b) != want {
			t.Errorf("%s = %q %v, want %q", file, b, err, want)
		}
	}
}

func TestNuGetSetupRunsAgain(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in dotnet is a shell script")
	}

	bin := t.TempDir()
	sources := filepath.Join(t.TempDir(), "sources")
	dotnet := `#!/bin/sh
for last; do :; done
case "$1 $2" in
"nuget remove")
	grep -qx "$4" "` + sources + `" 2>/dev/null || { echo "no such source" >&2; exit 1; }
	grep -vx "$4" "` + sources + `" > "` + sources + `.new"; mv "` + sources + `.new" "` + sources + `" ;;
*)
	name=$(sed -n '/^--name$/{n;p;}' "${last#@}")
	grep -qx "$name" "` + sources + `" 2>/dev/null && { echo "The name specified has already been added" >&2; exit 1; }
	echo "$name" >> "` + sources + `" ;;
esac
`

	//nolint:gosec // a stand-in command must be executable
	if err := os.WriteFile(filepath.Join(bin, "dotnet"), []byte(dotnet), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	e := setupEnv{
		repo:  "nuget-local",
		url:   "https://relic.example.com/nuget/nuget-local/index.json",
		user:  "ci",
		token: "secret",
		home:  t.TempDir(),
	}

	for run := range 2 {
		if err := applySetupSteps(t, "nuget", e); err != nil {
			t.Fatalf("run %d: %v", run+1, err)
		}
	}

	if b, _ := os.ReadFile(sources); strings.Count(string(b), "nuget-local\n") != 1 {
		t.Errorf("sources = %q", b)
	}
}

func TestYarnSetupAuthenticatesUnscopedPackages(t *testing.T) {
	t.Parallel()

	home := t.TempDir()

	err := applySetupSteps(t, "yarn", setupEnv{
		repo:  "npm",
		url:   "https://relic.example.com/npm/npm/",
		token: "secret",
		home:  home,
	})
	if err != nil {
		t.Fatal(err)
	}

	b, err := os.ReadFile(filepath.Join(home, ".npmrc"))
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(b), "\n//relic.example.com/npm/npm/:always-auth=true\n") {
		t.Errorf(".npmrc = %q, want always-auth for the registry", b)
	}
}

func TestYarnSetupKeepsYarnrcValid(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		old     string
		repos   []string
		want    string
		wantErr bool
	}{
		{
			name: "a second repository replaces the first",
			old:  "enableTelemetry: false\n",
			repos: []string{
				"npm",
				"npm-local",
			},
			want: "enableTelemetry: false\n" +
				"# relic setup npm-local begin\n" +
				"npmRegistryServer: \"https://relic.example.com/npm/npm-local/\"\n" +
				"npmAlwaysAuth: true\n" +
				"npmAuthToken: \"secret\"\n" +
				"# relic setup npm-local end\n",
		},
		{
			name: "the same repository again",
			repos: []string{
				"npm",
				"npm",
			},
			want: "# relic setup npm begin\n" +
				"npmRegistryServer: \"https://relic.example.com/npm/npm/\"\n" +
				"npmAlwaysAuth: true\n" +
				"npmAuthToken: \"secret\"\n" +
				"# relic setup npm end\n",
		},
		{
			name: "a registry set outside the blocks",
			old:  "npmRegistryServer: \"https://registry.example.com\"\n",
			repos: []string{
				"npm",
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			home := t.TempDir()
			yarnrc := filepath.Join(home, ".yarnrc.yml")

			if tt.old != "" {
				if err := os.WriteFile(yarnrc, []byte(tt.old), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			var err error

			for _, repo := range tt.repos {
				err = applySetupSteps(t, "yarn", setupEnv{
					repo:  repo,
					url:   "https://relic.example.com/npm/" + repo + "/",
					token: "secret",
					home:  home,
				})
				if err != nil {
					break
				}
			}

			b, _ := os.ReadFile(yarnrc)

			if (err != nil) != tt.wantErr {
				t.Fatalf("setup yarn: %v, want an error: %v", err, tt.wantErr)
			}

			if tt.wantErr {
				if string(b) != tt.old {
					t.Errorf(".yarnrc.yml = %q, want it unchanged", b)
				}

				return
			}

			if string(b) != tt.want {
				t.Errorf(".yarnrc.yml = %q, want %q", b, tt.want)
			}
		})
	}
}

func TestApkSetupWritesKeysUnderTheKeysFolderOnly(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, keyPair, branch string
		wantErr               bool
	}{
		{
			name:    "a plain key pair name",
			keyPair: "relic-rsa",
			branch:  "v3.22",
		},
		{
			name:    "a key pair name with a path",
			keyPair: "../../../tmp/relic-traversal",
			branch:  "v3.22",
			wantErr: true,
		},
		{
			name:    "a branch with a path",
			keyPair: "relic-rsa",
			branch:  "../v3.22",
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			steps, err := setupClients["apk"].steps(setupEnv{
				url:  "https://relic.example.com/alpine/alpine",
				user: "admin",
				signingKeys: []signingKey{
					{
						name:      tc.keyPair,
						publicKey: "key",
					},
				},
				flags: map[string]string{
					"branch": tc.branch,
				},
			})
			if tc.wantErr {
				if err == nil {
					t.Errorf("apk setup wrote %v", steps)
				}

				return
			}

			if err != nil || len(steps) != 2 || steps[1].file != "etc/apk/keys/relic-rsa.rsa.pub" {
				t.Errorf("apk setup = %v, %v", steps, err)
			}
		})
	}
}

func TestPoetrySetupAvoidsPoetrysReservedName(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		repo, want string
	}{
		{
			repo: "pypi",
			want: "relic-pypi",
		},
		{
			repo: "PyPI",
			want: "relic-PyPI",
		},
		{
			repo: "pypi-virtual",
			want: "pypi-virtual",
		},
	} {
		t.Run(tc.repo, func(t *testing.T) {
			t.Parallel()

			e := setupEnv{
				repo:  tc.repo,
				url:   "https://relic.example.com/pypi/" + tc.repo + "/simple",
				user:  "ci",
				token: "secret",
			}

			steps, err := setupClients["poetry"].steps(e)
			if err != nil {
				t.Fatal(err)
			}

			var configured []string
			for _, s := range steps {
				configured = append(configured, s.command[2])
			}

			if !slices.Equal(configured, []string{
				"repositories." + tc.want,
				"http-basic." + tc.want,
			}) {
				t.Errorf("poetry config keys = %q, want them named %s", configured, tc.want)
			}

			if note := setupClients["poetry"].notes(e); !strings.Contains(note, " "+tc.want+" "+e.url) {
				t.Errorf("note = %q, want the source named %s", note, tc.want)
			}
		})
	}
}

func TestSetupTrustsTheContextsCertificateAuthority(t *testing.T) {
	t.Parallel()

	const authority = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"

	configured := map[string]string{
		"pip":    "cert = ",
		"twine":  "ca_cert = ",
		"poetry": "certificates.",
		"helm":   "--ca-file",
		"podman": ".config/containers/certs.d/relic.example.com:8443/ca.crt",
		"apt":    "::CaInfo \"",
		"dnf":    "sslcacert=",
		"npm":    "cafile=",
		"pnpm":   "cafile=",
		"yarn":   "networkSettings:\n  \"relic.example.com\":\n    httpsCaFilePath: ",
	}

	for name, client := range setupClients {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			e := setupEnv{
				repo:     "repo",
				url:      "https://relic.example.com:8443/repo/",
				registry: "relic.example.com:8443",
				host:     "relic.example.com:8443",
				user:     "ci",
				token:    "secret",
				home:     t.TempDir(),
				root:     t.TempDir(),
				flags: map[string]string{
					"branch":       "v3.21",
					"distribution": "bookworm",
				},
			}

			writeSystemCertificates(t, e.root)

			plain, err := clientSteps(withAuthority(e, client), client)
			if err != nil {
				t.Fatal(err)
			}

			own, _ := client.steps(e)
			if len(plain) != len(own) || trustNote(withAuthority(e, client), client) != "" {
				t.Errorf(
					"without an authority: %d steps, want the client's %d, and no trust note",
					len(plain),
					len(own),
				)
			}

			e.certificateAuthority = authority
			e = withAuthority(e, client)

			steps, err := clientSteps(e, client)
			if err != nil {
				t.Fatal(err)
			}

			written := stepPath(e, client, steps[0].file)
			if client.system {
				written = "/" + steps[0].file
			}

			if steps[0].content != authority || written != e.authorityFile || !steps[0].owned {
				t.Errorf(
					"first step writes %q to %s, want the authority at %s",
					steps[0].content,
					written,
					e.authorityFile,
				)
			}

			var configuration strings.Builder
			for _, s := range steps[1:] {
				configuration.WriteString(s.file + "\n" + s.content + "\n" + strings.Join(s.command, " ") + "\n")
			}

			note := trustNote(e, client)

			if want, ok := configured[name]; ok {
				if !strings.Contains(configuration.String(), want) || note != "" {
					t.Errorf(
						"steps = %q, want %q in them and no trust note, got %q",
						configuration.String(),
						want,
						note,
					)
				}

				return
			}

			if !strings.Contains(note, e.authorityFile) {
				t.Errorf("trust note = %q, want it to name %s", note, e.authorityFile)
			}
		})
	}
}

func TestNetrcNamesTheHostAsEachClientMatchesIt(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, client, host string
		want, wantNot      []string
	}{
		{
			name:   "go on a server with a port",
			client: "go",
			host:   "127.0.0.1:8090",
			want: []string{
				"machine 127.0.0.1:8090 login ci password secret\n",
				"machine 127.0.0.1 login ci password secret\n",
			},
		},
		{
			name:   "pip on a server with a port",
			client: "pip",
			host:   "127.0.0.1:8090",
			want: []string{
				"machine 127.0.0.1:8090 login ci password secret\n",
				"machine 127.0.0.1 login ci password secret\n",
			},
		},
		{
			name:   "go on the default port",
			client: "go",
			host:   "relic.example.com",
			want: []string{
				"machine relic.example.com login ci password secret\n",
			},
			wantNot: []string{
				"machine relic.example.com:",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			steps, err := setupClients[tc.client].steps(setupEnv{
				repo:  "repo",
				url:   "https://" + tc.host + "/repo/",
				host:  tc.host,
				user:  "ci",
				token: "secret",
				home:  t.TempDir(),
			})
			if err != nil {
				t.Fatal(err)
			}

			i := slices.IndexFunc(steps, func(s setupStep) bool {
				return s.file == ".netrc"
			})
			if i < 0 {
				t.Fatalf("no .netrc step in %+v", steps)
			}

			for _, line := range tc.want {
				if !strings.Contains(steps[i].content, line) {
					t.Errorf(".netrc = %q, want %q", steps[i].content, line)
				}
			}

			for _, line := range tc.wantNot {
				if strings.Contains(steps[i].content, line) {
					t.Errorf(".netrc = %q, want no %q", steps[i].content, line)
				}
			}
		})
	}
}

const systemCertificates = "system certificates\n"

func writeSystemCertificates(t *testing.T, root string) {
	t.Helper()

	path := filepath.Join(root, "etc", "ssl", "cert.pem")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(systemCertificates), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestNpmTrustsTheAuthorityAndTheSystemCertificates(t *testing.T) {
	t.Parallel()

	const (
		authority = "relic authority\n"
		bundle    = ".config/relic/certificate-authorities/127.0.0.1_8090.bundle.crt"
	)

	for _, tt := range []struct {
		name         string
		npmrc        string
		noSystem     bool
		wantBundle   bool
		wantNodeNote bool
	}{
		{
			name:       "no .npmrc",
			wantBundle: true,
		},
		{
			name:       "another registry",
			npmrc:      "@acme:registry=https://npm.example.com/\n",
			wantBundle: true,
		},
		{
			name:       "set up before",
			npmrc:      "# relic setup npm begin\ncafile=/old.crt\n# relic setup npm end\n",
			wantBundle: true,
		},
		{
			name:         "the user's own cafile",
			npmrc:        "cafile = /etc/company.crt\n",
			wantNodeNote: true,
		},
		{
			name:         "the user's own ca",
			npmrc:        "ca[]=\"-----BEGIN CERTIFICATE-----\"\n",
			wantNodeNote: true,
		},
		{
			name:         "no system certificates file",
			noSystem:     true,
			wantNodeNote: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := setupEnv{
				repo:                 "npm",
				url:                  "https://127.0.0.1:8090/npm/npm/",
				host:                 "127.0.0.1:8090",
				token:                "secret",
				certificateAuthority: authority,
				home:                 t.TempDir(),
				root:                 t.TempDir(),
			}

			if !tt.noSystem {
				writeSystemCertificates(t, e.root)
			}

			if err := os.WriteFile(filepath.Join(e.home, ".npmrc"), []byte(tt.npmrc), 0o600); err != nil {
				t.Fatal(err)
			}

			client := setupClients["npm"]
			e = withAuthority(e, client)

			steps, err := clientSteps(e, client)
			if err != nil {
				t.Fatal(err)
			}

			contents := map[string]string{}
			for _, s := range steps {
				contents[s.file] = s.content
			}

			wantContent, wantLine := "", ""
			if tt.wantBundle {
				wantContent = systemCertificates + authority
				wantLine = "cafile=" + filepath.Join(e.home, bundle) + "\n"
			}

			if contents[bundle] != wantContent {
				t.Errorf("bundle = %q, want %q", contents[bundle], wantContent)
			}

			if got := strings.Contains(contents[".npmrc"], "cafile="); got != tt.wantBundle ||
				!strings.Contains(contents[".npmrc"], wantLine) {
				t.Errorf(".npmrc = %q, want %q in it", contents[".npmrc"], wantLine)
			}

			if got := strings.Contains(trustNote(e, client), "NODE_EXTRA_CA_CERTS="); got != tt.wantNodeNote {
				t.Errorf("trust note = %q, want NODE_EXTRA_CA_CERTS in it: %t", trustNote(e, client), tt.wantNodeNote)
			}
		})
	}
}

func TestPrintedSetupNamesTheBundleWithoutItsContent(t *testing.T) {
	t.Parallel()

	var out strings.Builder

	printSetupStep(&out, setupEnv{
		home: "/home/ci",
	}, setupClient{}, setupStep{
		file:    "bundle.crt",
		content: systemCertificates,
		summary: "the system's certificates and the server's authority",
	})

	if got, want := out.String(), "# /home/ci/bundle.crt: the system's certificates and the server's authority\n"; got != want {
		t.Errorf("printed %q, want %q", got, want)
	}
}
