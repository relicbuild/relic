package main

import (
	"cmp"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// The PEM texts the tests tell apart; setup does not read what is in them.
const (
	publicAuthority  = "-----BEGIN CERTIFICATE-----\ncHVibGlj\n-----END CERTIFICATE-----\n"
	companyAuthority = "-----BEGIN CERTIFICATE-----\nY29tcGFueQ==\n-----END CERTIFICATE-----\n"
	relicAuthority   = "-----BEGIN CERTIFICATE-----\ncmVsaWM=\n-----END CERTIFICATE-----\n"
	otherAuthority   = "-----BEGIN CERTIFICATE-----\nb3RoZXI=\n-----END CERTIFICATE-----\n"
)

func writeTestFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func privateServer(t *testing.T, host string) setupEnv {
	t.Helper()

	return setupEnv{
		repo:                 "npm",
		url:                  "https://" + host + "/npm/npm/",
		host:                 host,
		token:                "secret",
		certificateAuthority: relicAuthority,
		home:                 t.TempDir(),
		root:                 t.TempDir(),
	}
}

var nodeClients = []string{
	"npm",
	"pnpm",
	"yarn",
}

func TestNodeClientsKeepWhatTheyTrust(t *testing.T) {
	t.Parallel()

	for _, name := range nodeClients {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			client := setupClients[name]
			e := privateServer(t, "relic.example.com")
			writeTestFile(t, filepath.Join(authorityFolder(e), "other.crt"), otherAuthority, 0o600)
			writeTestFile(t, filepath.Join(authorityFolder(e), "other.bundle.crt"), publicAuthority, 0o600)

			e = withAuthority(e, client)

			steps, err := clientSteps(e, client)
			if err != nil {
				t.Fatal(err)
			}

			var printed strings.Builder

			contents := map[string]string{}
			for _, s := range steps {
				contents[stepPath(e, client, s.file)] = s.content
				printSetupStep(&printed, e, client, s)
			}

			if got, want := contents[serversFile(e)], relicAuthority+otherAuthority; got != want {
				t.Errorf("authorities = %q, want those of both servers, %q", got, want)
			}

			for _, replacing := range []string{
				"cafile",
				"networkSettings",
			} {
				if strings.Contains(printed.String(), replacing) {
					t.Errorf("setup prints %q, want nothing that replaces the trusted certificates", printed.String())
				}
			}

			want := "\nexport NODE_EXTRA_CA_CERTS=" + serversFile(e) + "\n"
			if note := trustNote(e, client); !strings.Contains(note, want) {
				t.Errorf("trust note = %q, want %q in it", note, want)
			}
		})
	}
}

func TestNodeTrustKeepsTheVariableTheUserSet(t *testing.T) {
	const (
		servers  = "HOME/.config/relic/certificate-authorities.crt"
		copied   = "HOME/.config/relic/node-certificates/COPY"
		header   = "# relic package setup copied HOME/company.crt and the authorities of Relic servers into this file.\n"
		exported = "\nexport NODE_EXTRA_CA_CERTS='"
		added    = copyAuthorities + "\n"
	)

	client := setupClients["npm"]

	for _, tt := range []struct {
		name    string
		value   string
		files   map[string]string
		link    string
		source  string
		want    string
		copy    string
		noCopy  bool
		missing string
	}{
		{
			name:   "no variable",
			want:   exported + servers + "'",
			noCopy: true,
		},
		{
			name:  "a file of the user's own",
			value: "HOME/company.crt",
			files: map[string]string{
				"HOME/company.crt": companyAuthority,
			},
			want: exported + copied + "'",
			copy: header + companyAuthority + added + relicAuthority,
		},
		{
			name:  "a file that has the authority",
			value: "HOME/company.crt",
			files: map[string]string{
				"HOME/company.crt": companyAuthority + relicAuthority,
			},
			want:    "names HOME/company.crt, which has it",
			noCopy:  true,
			missing: "export ",
		},
		{
			name:  "a Relic server's own file",
			value: "HOME/.config/relic/tls/ca.crt",
			files: map[string]string{
				"HOME/.config/relic/tls/ca.crt": companyAuthority,
			},
			want: exported + copied + "'",
			copy: strings.Replace(header, "company.crt", ".config/relic/tls/ca.crt", 1) +
				companyAuthority + added + relicAuthority,
			source: "HOME/.config/relic/tls/ca.crt",
		},
		{
			name:  "the copy, after the user stopped trusting a server",
			value: "HOME/.config/relic//node-certificates/COPY",
			files: map[string]string{
				"HOME/company.crt":                          companyAuthority,
				"HOME/.config/relic/node-certificates/COPY": header + companyAuthority + added + otherAuthority + relicAuthority,
			},
			want:    "names relic's copy of HOME/company.crt, with the authorities of the Relic servers set up.",
			copy:    header + companyAuthority + added + relicAuthority,
			missing: "export ",
		},
		{
			name:  "the copy, with Windows line ends",
			value: "HOME/.config/relic/node-certificates/COPY",
			files: map[string]string{
				"HOME/company.crt": companyAuthority,
				"HOME/.config/relic/node-certificates/COPY": strings.Replace(header, "\n", "\r\n", 1) +
					companyAuthority,
			},
			want: "names relic's copy of HOME/company.crt",
			copy: header + companyAuthority + added + relicAuthority,
		},
		{
			name:  "the copy of a file that has the authority",
			value: "HOME/.config/relic/node-certificates/COPY",
			files: map[string]string{
				"HOME/company.crt":                          companyAuthority + relicAuthority,
				"HOME/.config/relic/node-certificates/COPY": header + companyAuthority,
			},
			want: "names relic's copy of HOME/company.crt",
			copy: header + companyAuthority + relicAuthority + added,
		},
		{
			name:  "the copy of a file that is gone, after the user stopped trusting a server",
			value: "HOME/.config/relic/node-certificates/COPY",
			files: map[string]string{
				"HOME/.config/relic/node-certificates/COPY": header + companyAuthority + added + otherAuthority + relicAuthority,
			},
			want: "names relic's copy of HOME/company.crt, which relic cannot read",
			copy: header + companyAuthority + added + relicAuthority,
		},
		{
			name:  "a copy that names itself",
			value: "HOME/.config/relic/node-certificates/COPY",
			files: map[string]string{
				"HOME/.config/relic/node-certificates/COPY": strings.Replace(header, "company.crt",
					".config/relic/node-certificates/COPY", 1) + otherAuthority,
			},
			want:   "COPY, which is missing or is not a copy relic made.",
			noCopy: true,
		},
		{
			name:  "a file without the copy's first line",
			value: "HOME/.config/relic/node-certificates/COPY",
			files: map[string]string{
				"HOME/.config/relic/node-certificates/COPY": companyAuthority,
			},
			want:   "COPY, which is missing or is not a copy relic made.",
			noCopy: true,
		},
		{
			name:  "the authority an older relic named",
			value: "HOME/.config/relic/certificate-authorities/relic.example.com.crt",
			files: map[string]string{
				"HOME/.config/relic/certificate-authorities/relic.example.com.crt": otherAuthority,
			},
			want:   exported + servers + "'",
			noCopy: true,
		},
		{
			name:    "the authorities' own file, through a link",
			value:   "HOME/link.crt",
			link:    servers,
			want:    "names HOME/.config/relic/certificate-authorities.crt, with the authorities",
			noCopy:  true,
			missing: "export ",
		},
		{
			name:  "a copy whose first line lacks its end",
			value: "HOME/.config/relic/node-certificates/COPY",
			files: map[string]string{
				"HOME/company.crt":                          companyAuthority,
				"HOME/.config/relic/node-certificates/COPY": copyHeader + "HOME/company.crt\n" + companyAuthority,
			},
			want:   "COPY, which is missing or is not a copy relic made. Set",
			noCopy: true,
		},
		{
			name:  "a copy whose first line lacks its start",
			value: "HOME/.config/relic/node-certificates/COPY",
			files: map[string]string{
				"HOME/company.crt":                          companyAuthority,
				"HOME/.config/relic/node-certificates/COPY": "HOME/company.crt" + copyFooter + companyAuthority,
			},
			want:   "COPY, which is missing or is not a copy relic made. Set",
			noCopy: true,
		},
		{
			name:    "a copy that is gone, spelt another way",
			value:   "HOME/.config/relic//node-certificates/COPY",
			want:    "COPY, which is missing or is not a copy relic made. Set",
			noCopy:  true,
			missing: "copy of",
		},
		{
			name:    "a copy that is gone",
			value:   "HOME/.config/relic/node-certificates/COPY",
			want:    "COPY, which is missing or is not a copy relic made. Set",
			noCopy:  true,
			missing: "copy of",
		},
		{
			name:  "a file whose path has a line break",
			value: "HOME/my\ncompany.crt",
			files: map[string]string{
				"HOME/my\ncompany.crt": companyAuthority,
			},
			want:   "names a file whose path has a line break, which relic cannot copy",
			noCopy: true,
		},
		{
			name:    "a missing file",
			value:   "~/company.crt",
			want:    exported + servers + "'",
			noCopy:  true,
			missing: "~",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Variables describe the user's own home only.
			home := filepath.Join(t.TempDir(), "my home")
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)

			source := filepath.Join(
				home,
				filepath.FromSlash(strings.TrimPrefix(cmp.Or(tt.source, "HOME/company.crt"), "HOME/")),
			)
			copyName := filepath.Base(newNodeCopy(setupEnv{
				home: home,
			}, source).file)

			inHome := func(text string) string {
				text = strings.ReplaceAll(text, "COPY", copyName)

				return filepath.FromSlash(strings.ReplaceAll(text, "HOME", filepath.ToSlash(home)))
			}

			e := privateServer(t, "relic.example.com")
			e.home = home
			e.getenv = func(name string) string {
				return map[string]string{
					nodeExtraCertificates: inHome(tt.value),
				}[name]
			}

			for file, content := range tt.files {
				writeTestFile(t, inHome(file), inHome(content), 0o600)
			}

			if tt.link != "" {
				writeTestFile(t, inHome(tt.link), companyAuthority, 0o600)

				if err := os.Symlink(inHome(tt.link), inHome(tt.value)); err != nil {
					t.Skip(err)
				}
			}

			e = withAuthority(e, client)

			note := trustNote(e, client)
			if !strings.Contains(note, inHome(tt.want)) || tt.missing != "" && strings.Contains(note, tt.missing) {
				t.Errorf("trust note = %q, want %q and not %q", note, inHome(tt.want), tt.missing)
			}

			if !strings.Contains(note, "If cafile (npm config get cafile) names a file") {
				t.Errorf("trust note = %q, want the setting that hides the variable", note)
			}

			steps, err := clientSteps(e, client)
			if err != nil {
				t.Fatal(err)
			}

			copies := 0

			for _, s := range steps {
				if stepPath(e, client, s.file) == inHome(copied) {
					copies++

					if s.content != inHome(tt.copy) || !s.owned {
						t.Errorf("copy = %q, owned: %t, want %q", s.content, s.owned, inHome(tt.copy))
					}
				}
			}

			if copies != 1 != tt.noCopy {
				t.Errorf("%d copies, want one: %t", copies, !tt.noCopy)
			}

			e.home = t.TempDir()
			if other := trustNote(withAuthority(e, client), client); strings.Contains(other, home) {
				t.Errorf("trust note for another home = %q, want it without this user's variable", other)
			}
		})
	}
}

func TestNodeCertificatesNamesTheFileWherever(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Chdir(home)
	writeTestFile(t, filepath.Join(home, "company.crt"), companyAuthority, 0o600)

	e := privateServer(t, "relic.example.com")
	e.home = home
	e.getenv = func(name string) string {
		return map[string]string{
			nodeExtraCertificates: "company.crt",
		}[name]
	}

	c, _ := variableCopy(withAuthority(e, setupClients["npm"]))
	if c.source != filepath.Join(home, "company.crt") {
		t.Errorf("source = %q, want the absolute path, which a copy reread elsewhere finds", c.source)
	}
}

func TestSetupUpdatesEveryCopy(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name      string
		authority string
		trusted   string
	}{
		{
			name:      "for a server with a private authority",
			authority: relicAuthority,
			trusted:   relicAuthority,
		},
		{
			name: "for a server without one",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			client := setupClients["npm"]
			e := privateServer(t, "relic.example.com")
			e.certificateAuthority = tt.authority
			e = withAuthority(e, client)

			first := newNodeCopy(e, filepath.Join(e.home, "first.crt"))
			gone := newNodeCopy(e, filepath.Join(e.home, "gone.crt"))
			emptied := newNodeCopy(e, filepath.Join(e.home, "emptied.crt"))
			first.certificates, gone.certificates, emptied.certificates = publicAuthority, publicAuthority, publicAuthority

			writeTestFile(t, first.source, companyAuthority, 0o600)
			writeTestFile(t, emptied.source, "", 0o600)

			writeTestFile(t, serversFile(e), otherAuthority, 0o600)

			for _, c := range []nodeCopy{
				first,
				gone,
				emptied,
			} {
				writeTestFile(t, c.file, c.content(otherAuthority), 0o600)
			}

			cmd, _ := setupTestCommand(t)
			if err := writeSetup(cmd, e, client, false); err != nil {
				t.Fatal(err)
			}

			first.certificates, emptied.certificates = companyAuthority, ""

			for file, want := range map[string]string{
				serversFile(e): tt.trusted,
				first.file:     first.content(tt.trusted),
				gone.file:      gone.content(tt.trusted),
				emptied.file:   emptied.content(tt.trusted),
			} {
				if got := fileContent(file); got != want {
					t.Errorf("%s = %q, want it without the server no longer trusted, %q", file, got, want)
				}
			}

			if tt.authority != "" {
				return
			}

			if steps := nodeTrustSteps(e); len(steps) != 0 {
				t.Errorf("steps = %v, want none when nothing changed", steps)
			}
		})
	}
}

func TestSetupsWithDifferentFilesKeepTheirOwnCopy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	client := setupClients["npm"]
	want := map[string]string{
		filepath.Join(home, "first.crt"):  companyAuthority,
		filepath.Join(home, "second.crt"): publicAuthority,
	}

	e := privateServer(t, "relic.example.com")
	e.home = home
	e = withAuthority(e, client)

	for source, certificates := range want {
		writeTestFile(t, source, certificates, 0o600)

		e.getenv = func(string) string {
			return source
		}

		cmd, _ := setupTestCommand(t)
		if err := writeSetup(cmd, e, client, false); err != nil {
			t.Fatal(err)
		}
	}

	copies := nodeCopies(e)
	if len(copies) != len(want) {
		t.Fatalf("copies = %v, want one for each file", copies)
	}

	for _, c := range copies {
		if got := mergedCertificates(fileContent(c.file)); got != want[c.source]+relicAuthority {
			t.Errorf("copy of %s = %q, want its certificates and the server's", c.source, got)
		}
	}
}

func TestConcurrentSetupsKeepEveryAuthority(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("setup locks on Unix only")
	}

	client := setupClients["npm"]
	home := t.TempDir()

	var setups sync.WaitGroup

	const servers = 12
	for i := range servers {
		e := privateServer(t, fmt.Sprintf("relic%d.example.com", i))
		e.home = home
		e.certificateAuthority = string(pem.EncodeToMemory(&pem.Block{
			Type:  "CERTIFICATE",
			Bytes: []byte(e.host),
		}))
		e = withAuthority(e, client)
		cmd, _ := setupTestCommand(t)

		setups.Go(func() {
			if err := writeSetup(cmd, e, client, false); err != nil {
				t.Error(err)
			}
		})
	}

	setups.Wait()

	authorities := fileContent(serversFile(setupEnv{
		home: home,
	}))
	if got := strings.Count(authorities, "BEGIN CERTIFICATE"); got != servers {
		t.Errorf("%d authorities, want those of all %d servers", got, servers)
	}
}

func TestNodeExtraCertificatesCommandQuotesThePath(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		goos string
		file string
		want string
	}{
		{
			name: "POSIX shell",
			goos: "linux",
			file: `/home/o'neil $team/relic.crt`,
			want: `export NODE_EXTRA_CA_CERTS='/home/o'\''neil $team/relic.crt'`,
		},
		{
			name: "PowerShell",
			goos: "windows",
			file: `C:\Users\o'neil $team\relic.crt`,
			want: `setx NODE_EXTRA_CA_CERTS 'C:\Users\o''neil $team\relic.crt'`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := setupEnv{
				goos: tt.goos,
			}
			if got := nodeExtraCertificatesCommand(e, tt.file); got != tt.want {
				t.Errorf("command = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestNodeTrustOnWindowsIsForPowerShell(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	client := setupClients["npm"]
	e := privateServer(t, "relic.example.com")
	e.home, e.goos = home, "windows"
	e = withAuthority(e, client)

	company := filepath.Join(home, "company.crt")
	writeTestFile(t, company, companyAuthority, 0o600)

	for _, tt := range []struct {
		name     string
		variable string
		file     string
	}{
		{
			name: "no variable",
			file: serversFile(e),
		},
		{
			name:     "a file of the user's own",
			variable: company,
			file:     newNodeCopy(e, company).file,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := e
			e.getenv = func(string) string {
				return tt.variable
			}

			note := trustNote(e, client)

			for _, want := range []string{
				"in PowerShell",
				nodeExtraCertificatesCommand(e, tt.file),
			} {
				if !strings.Contains(note, want) {
					t.Errorf("trust note = %q, want %q in it", note, want)
				}
			}

			for _, posix := range []string{
				"export ",
				"shell's profile",
			} {
				if strings.Contains(note, posix) {
					t.Errorf("trust note = %q, want no %q, which is for a POSIX shell", note, posix)
				}
			}
		})
	}
}

func TestServersFileFollowsTheServersSetUp(t *testing.T) {
	t.Parallel()

	e := privateServer(t, "relic.example.com")
	e.home = filepath.Join(e.home, "a[b]c")

	saved := filepath.Join(authorityFolder(e), "relic.example.com.crt")
	writeTestFile(t, saved, companyAuthority, 0o600)
	writeTestFile(t, filepath.Join(authorityFolder(e), "other.crt"),
		"-----BEGIN PRIVATE KEY-----\nc2VjcmV0\n-----END PRIVATE KEY-----\n"+otherAuthority, 0o600)
	writeTestFile(t, filepath.Join(authorityFolder(e), "notes.pem"), publicAuthority, 0o600)

	e = withAuthority(e, setupClients["npm"])
	if got, want := serverAuthorities(e), relicAuthority+otherAuthority; got != want {
		t.Errorf("authorities = %q, want this server's new one and the other server's, %q", got, want)
	}
}

func TestSetupRemovesTheCertificateSettingsOfEarlierReleases(t *testing.T) {
	t.Parallel()

	const (
		npmBlock  = "# relic setup libs begin\nregistry=https://relic.example.com/npm/libs/\n"
		yarnBlock = "# relic setup libs begin\nnpmAlwaysAuth: true\n"
		end       = "# relic setup libs end\n"
		mapping   = "networkSettings:\n"
		obsolete  = "  \"relic.example.com\":\n    httpsCaFilePath: \"FOLDER/relic.example.com.crt\"\n"
		company   = "  \"company.example.com\":\n    httpsCaFilePath: \"/etc/company.crt\"\n"
	)

	for _, tt := range []struct {
		name string
		file string
		old  string
		want string
	}{
		{
			name: "npm's cafile",
			file: ".npmrc",
			old:  npmBlock + "cafile=FOLDER/relic.example.com.bundle.crt\n" + end,
			want: npmBlock + end,
		},
		{
			name: "npm's cafile of the user's own",
			file: ".npmrc",
			old:  "cafile=/etc/company.bundle.crt\n",
			want: "cafile=/etc/company.bundle.crt\n",
		},
		{
			name: "npm's cafile of the user's own in relic's folder",
			file: ".npmrc",
			old:  "cafile=FOLDER/relic.example.com.crt\n",
			want: "cafile=FOLDER/relic.example.com.crt\n",
		},
		{
			name: "a comment between the host and its next",
			file: ".yarnrc.yml",
			old:  mapping + obsolete + "  # the company\n" + company,
			want: mapping + "  # the company\n" + company,
		},
		{
			name: "a comment under the host",
			file: ".yarnrc.yml",
			old:  mapping + obsolete + "    # set up by relic\n" + company,
			want: mapping + "    # set up by relic\n" + company,
		},
		{
			name: "a comment between the host and the setting",
			file: ".yarnrc.yml",
			old: mapping + "  \"relic.example.com\":\n    # its certificate\n" +
				"    httpsCaFilePath: \"FOLDER/relic.example.com.crt\"\nnodeLinker: pnp\n",
			want: "    # its certificate\nnodeLinker: pnp\n",
		},
		{
			name: "Windows line ends",
			file: ".npmrc",
			old:  "fund=false\r\ncafile=FOLDER/relic.example.com.bundle.crt\r\naudit=false\r\n",
			want: "fund=false\r\naudit=false\r\n",
		},
		{
			name: "Yarn's block",
			file: ".yarnrc.yml",
			old:  yarnBlock + mapping + obsolete + end,
			want: yarnBlock + end,
		},
		{
			name: "a host after it",
			file: ".yarnrc.yml",
			old:  mapping + obsolete + company + "nodeLinker: pnp\n",
			want: mapping + company + "nodeLinker: pnp\n",
		},
		{
			name: "a host before it",
			file: ".yarnrc.yml",
			old:  mapping + company + obsolete + "nodeLinker: pnp\n",
			want: mapping + company + "nodeLinker: pnp\n",
		},
		{
			name: "another setting of the host",
			file: ".yarnrc.yml",
			old:  mapping + obsolete + "    enableNetwork: true\n",
			want: mapping + "  \"relic.example.com\":\n    enableNetwork: true\n",
		},
		{
			name: "rewritten by yarn config set",
			file: ".yarnrc.yml",
			old:  "enableTelemetry: false\n\n" + mapping + "  localhost:\n    httpsCaFilePath: FOLDER/localhost_8443.crt\n\nnpmAlwaysAuth: true\n",
			want: "enableTelemetry: false\n\n\nnpmAlwaysAuth: true\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := privateServer(t, "relic.example.com")
			file := filepath.Join(e.home, tt.file)
			writeTestFile(t, file, strings.ReplaceAll(tt.old, "FOLDER", authorityFolder(e)), 0o644)

			changed, _, err := removeObsoleteAuthorities(e, setupClients["yarn"])
			if err != nil || (len(changed) == 1) != (tt.old != tt.want) {
				t.Fatalf("changed %v, %v", changed, err)
			}

			if got, want := fileContent(file), strings.ReplaceAll(tt.want, "FOLDER", authorityFolder(e)); got != want {
				t.Errorf("%s = %q, want %q", tt.file, got, want)
			}

			if info, err := os.Stat(file); err != nil {
				t.Error(err)
			} else if len(changed) == 1 && runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
				t.Errorf("%s has mode %v, want it private, as it holds a token", tt.file, info.Mode().Perm())
			}
		})
	}
}

func TestOnlyYarnSetupChangesYarnsCertificateSetting(t *testing.T) {
	t.Parallel()

	for _, name := range nodeClients {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			client := setupClients[name]
			e := withAuthority(privateServer(t, "relic.example.com"), client)
			yarnrc := filepath.Join(e.home, ".yarnrc.yml")
			old := "networkSettings:\n  \"relic.example.com\":\n    httpsCaFilePath: \"" + e.authorityFile + "\"\n"
			writeTestFile(t, yarnrc, old, 0o600)

			cmd, out := setupTestCommand(t)
			if err := writeSetup(cmd, e, client, false); err != nil {
				t.Fatal(err)
			}

			isYarn := name == "yarn"
			if got := fileContent(yarnrc); strings.Contains(got, "httpsCaFilePath") == isYarn || !isYarn && got != old {
				t.Errorf(".yarnrc.yml = %q, want the setting removed: %t", got, isYarn)
			}

			if warned := strings.Contains(out.String(), "kept a certificate setting in "+yarnrc); warned == isYarn {
				t.Errorf("setup printed %q, want a warning about the setting: %t", out, !isYarn)
			}
		})
	}
}

func TestWrittenSetupReplacesAnEarlierReleases(t *testing.T) {
	t.Parallel()

	const refused = "npmRegistryServer: \"https://npm.example.com\"\n"

	for _, tt := range []struct {
		name    string
		yarnrc  string
		refused bool
	}{
		{
			name: "upgrade",
		},
		{
			name:    "a file relic refuses to write",
			yarnrc:  refused,
			refused: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			client := setupClients["yarn"]
			e := withAuthority(privateServer(t, "relic.example.com"), client)
			npmrc := filepath.Join(e.home, ".npmrc")
			old := "# relic setup npm begin\ncafile=" + authorityFolder(
				e,
			) + "/relic.example.com.bundle.crt\n# relic setup npm end\n" +
				"# relic setup libs begin\ncafile=" + authorityFolder(
				e,
			) + "/relic.example.com.bundle.crt\n# relic setup libs end\n"
			writeTestFile(t, npmrc, old, 0o600)
			writeTestFile(t, filepath.Join(e.home, ".yarnrc.yml"), tt.yarnrc, 0o600)

			for range 2 {
				cmd, _ := setupTestCommand(t)
				if err := writeSetup(cmd, e, client, false); (err != nil) != tt.refused {
					t.Fatalf("writeSetup = %v, want an error: %t", err, tt.refused)
				}

				// Another server, whose setup rewrites the file of all servers.
				writeTestFile(t, filepath.Join(authorityFolder(e), "other.crt"), otherAuthority, 0o600)
			}

			got := fileContent(npmrc)
			if tt.refused && got != old {
				t.Errorf(".npmrc = %q, want what works now, %q", got, old)
			}

			if !tt.refused && strings.Contains(got, "cafile") {
				t.Errorf(".npmrc = %q, want no cafile", got)
			}

			if authorities := fileContent(serversFile(e)); authorities != relicAuthority+otherAuthority {
				t.Errorf("authorities = %q, want both servers'", authorities)
			}
		})
	}
}
