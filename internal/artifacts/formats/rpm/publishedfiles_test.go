package rpm

import (
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"relic/internal/artifacts/repository"
)

func publishedContent(t *testing.T, files Repodata) map[string]string {
	t.Helper()

	var md repomdDocument
	if err := xml.Unmarshal(files[RepoMD], &md); err != nil {
		t.Fatalf("repomd.xml: %v\n%s", err, files[RepoMD])
	}

	published := map[string]string{}

	for _, d := range md.Data {
		name := strings.TrimPrefix(d.Location.Href, "repodata/")

		body, found := files[name]
		if !found || int64(len(body)) != d.Size || !strings.HasPrefix(name, d.Checksum+"-") {
			t.Errorf("%s names %s of %d bytes, served: %v with %d bytes", d.Type, name, d.Size, found, len(body))
		}

		if strings.HasSuffix(name, ".gz") {
			zr, err := gzip.NewReader(bytes.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}

			if body, err = io.ReadAll(zr); err != nil {
				t.Fatal(err)
			}

			if int64(len(body)) != d.OpenSize {
				t.Errorf("%s: open size %d, want %d", d.Type, d.OpenSize, len(body))
			}
		} else if d.OpenChecksum != "" {
			t.Errorf("%s is not compressed and has an open checksum", d.Type)
		}

		published[d.Type] = string(body)
	}

	return published
}

func publishedText(name, text string, invalid *[]error) PublishedFile {
	return PublishedFile{
		Name: name,
		Open: func() (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(text)), nil
		},
		Invalid: func(err error) {
			*invalid = append(*invalid, err)
		},
	}
}

const (
	kernelAdvisory = "<update from=\"r\" status=\"final\" type=\"security\" version=\"2\"><id>RLSA-1</id>" +
		"<title>kernel &amp; tools</title><pkglist><collection short=\"b\"><name>b</name>" +
		"<package name=\"kernel\" version=\"6\" release=\"1\" epoch=\"0\" arch=\"x86_64\"><filename>kernel-6-1.x86_64.rpm</filename></package>" +
		"<package name=\"acme\" version=\"6\" release=\"1\" epoch=\"0\" arch=\"x86_64\"/>" +
		"</collection></pkglist></update>"
	acmeAdvisory = "<update type=\"security\"><id>RLSA-2</id><pkglist><collection>" +
		"<package name=\"acme\" version=\"7\" release=\"1\" epoch=\"0\" arch=\"x86_64\"/></collection></pkglist></update>"
	baseComps = "<?xml version=\"1.0\"?><!DOCTYPE comps PUBLIC \"x\" \"comps.dtd\"><comps>" +
		"<group><id>core</id><name>Core</name><packagelist><packagereq type=\"mandatory\">kernel</packagereq>" +
		"<packagereq type=\"optional\">acme</packagereq></packagelist></group>" +
		"<group><id>acme-tools</id><name>Acme</name><packagelist><packagereq>acme</packagereq></packagelist></group>" +
		"<environment><id>minimal</id><name>Minimal</name><grouplist><groupid>core</groupid></grouplist></environment>" +
		"<langpacks><match install=\"hunspell-%s\" name=\"hunspell\"/></langpacks></comps>"
	moreComps = "<comps><group><id>core</id><name>Other name</name><packagelist>" +
		"<packagereq type=\"mandatory\">kernel</packagereq><packagereq type=\"mandatory\">podman</packagereq>" +
		"</packagelist></group></comps>"
	nodeModule = "document: modulemd\nversion: 2\ndata:\n  name: nodejs\n  stream: \"20\"\n  profiles:\n    common:\n" +
		"      rpms:\n      - nodejs\n      - acme\n  artifacts:\n    rpms:\n    - nodejs-1:20.1-1.x86_64\n    - acme-0:1-1.noarch\n"
	acmeModule = "document: modulemd\nversion: 2\ndata:\n  name: acme\n  stream: \"1\"\n" +
		"  artifacts:\n    rpms:\n    - acme-0:1-1.noarch\n"
	nodeDefaults = "document: modulemd-defaults\nversion: 1\ndata:\n  module: nodejs\n  stream: \"20\"\n"
	acmeDefaults = "document: modulemd-defaults\nversion: 1\ndata:\n  module: acme\n  stream: \"1\"\n"
)

func TestBuildMergesPublishedFiles(t *testing.T) {
	t.Parallel()

	updates := func(advisories ...string) string {
		return "<?xml version=\"1.0\"?>\n<updates>" + strings.Join(advisories, "\n") + "</updates>"
	}
	stream := func(documents ...string) string {
		return "---\n" + strings.Join(documents, "...\n---\n") + "...\n"
	}
	hidesAcme := func(name string) bool {
		return name == "acme"
	}

	for _, tt := range []struct {
		name      string
		advisory  []string
		groups    []string
		modules   []string
		hidesName func(string) bool
		types     []string
		contains  map[string][]string
		lacks     map[string][]string
		invalid   int
	}{
		{
			name: "no member publishes any",
		},
		{
			name: "files of several members",
			advisory: []string{
				updates(kernelAdvisory),
				updates(kernelAdvisory, acmeAdvisory),
			},
			groups: []string{
				baseComps,
				moreComps,
			},
			modules: []string{
				stream(nodeModule),
				stream(nodeModule, acmeModule),
			},
			types: []string{
				"updateinfo",
				"group",
				"group_gz",
				"modules",
			},
			contains: map[string][]string{
				"updateinfo": {
					kernelAdvisory,
					acmeAdvisory,
				},
				"group": {
					"<name>Core</name>",
					">kernel</packagereq>",
					">podman</packagereq>",
					"<groupid>core</groupid>",
					"name=\"hunspell\"",
				},
				"modules": {
					nodeModule,
					acmeModule,
				},
			},
			lacks: map[string][]string{
				"group": {
					"Other name",
				},
			},
		},
		{
			name: "hidden package names",
			advisory: []string{
				updates(kernelAdvisory, acmeAdvisory),
			},
			groups: []string{
				baseComps,
			},
			modules: []string{
				stream(acmeDefaults, nodeDefaults, nodeModule, acmeModule),
			},
			hidesName: hidesAcme,
			types: []string{
				"updateinfo",
				"group",
				"group_gz",
				"modules",
			},
			contains: map[string][]string{
				"updateinfo": {
					"RLSA-1",
					"<filename>kernel-6-1.x86_64.rpm</filename></package></collection>",
				},
				"group": {
					">kernel</packagereq>",
				},
				"modules": {
					"nodejs-1:20.1-1.x86_64",
					nodeDefaults,
				},
			},
			lacks: map[string][]string{
				"updateinfo": {
					"RLSA-2",
					"acme",
				},
				"group": {
					"acme",
				},
				"modules": {
					"acme",
				},
			},
		},
		{
			name: "only hidden package names",
			advisory: []string{
				updates(acmeAdvisory),
			},
			modules: []string{
				stream(acmeModule, acmeDefaults),
			},
			hidesName: hidesAcme,
		},
		{
			name: "damaged files",
			advisory: []string{
				"<updates>" + kernelAdvisory + "<update><id>cut",
				"<html></html>",
			},
			groups: []string{
				"<comps><group>",
				moreComps,
			},
			modules: []string{
				stream("a: [", nodeModule),
			},
			types: []string{
				"updateinfo",
				"group",
				"group_gz",
				"modules",
			},
			contains: map[string][]string{
				"updateinfo": {
					kernelAdvisory,
				},
				"group": {
					">podman</packagereq>",
				},
				"modules": {
					nodeModule,
				},
			},
			lacks: map[string][]string{
				"updateinfo": {
					"cut",
				},
			},
			invalid: 4,
		},
		{
			name: "an oversized advisory",
			advisory: []string{
				updates("<update><id>"+strings.Repeat("x", maxAdvisoryBytes+1<<20)+"</id></update>", kernelAdvisory),
				updates(kernelAdvisory),
			},
			types: []string{
				"updateinfo",
			},
			contains: map[string][]string{
				"updateinfo": {
					kernelAdvisory,
				},
			},
			lacks: map[string][]string{
				"updateinfo": {
					"xxx",
				},
			},
			invalid: 1,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var (
				invalid   []error
				published PublishedFiles
			)

			for _, kind := range []struct {
				texts []string
				name  string
				files *[]PublishedFile
			}{
				{
					texts: tt.advisory,
					name:  "updateinfo.xml",
					files: &published.Advisories,
				},
				{
					texts: tt.groups,
					name:  "comps.xml",
					files: &published.Groups,
				},
				{
					texts: tt.modules,
					name:  "modules.yaml",
					files: &published.Modules,
				},
			} {
				for _, text := range kind.texts {
					file := publishedText(kind.name, text, &invalid)
					file.HidesName = tt.hidesName
					*kind.files = append(*kind.files, file)
				}
			}

			files, err := Build(nil, []UpstreamMetadata{
				{
					Published: published,
				},
			}, time.Unix(1_700_000_000, 0))
			if err != nil {
				t.Fatal(err)
			}

			content := publishedContent(t, files)

			for _, kind := range []string{
				"updateinfo",
				"group",
				"group_gz",
				"modules",
			} {
				if _, listed := content[kind]; listed != slices.Contains(tt.types, kind) {
					t.Errorf("repomd.xml lists %s: %v, want %v", kind, listed, !listed)
				}
			}

			if content["group"] != content["group_gz"] {
				t.Error("group and group_gz differ")
			}

			for kind, wants := range tt.contains {
				for _, want := range wants {
					if strings.Count(content[kind], want) != 1 {
						t.Errorf(
							"%s has %q %d times, want once:\n%s",
							kind,
							want,
							strings.Count(content[kind], want),
							content[kind],
						)
					}
				}
			}

			for kind, unwanted := range tt.lacks {
				for _, text := range unwanted {
					if strings.Contains(content[kind], text) {
						t.Errorf("%s has %q", kind, text)
					}
				}
			}

			if len(invalid) != tt.invalid {
				t.Errorf("reported %d invalid files or documents, want %d: %v", len(invalid), tt.invalid, invalid)
			}
		})
	}
}

func TestBuildFailsWhenAPublishedFileCannotBeRead(t *testing.T) {
	t.Parallel()

	errStorage := errors.New("storage is down")

	for _, tt := range []struct {
		name    string
		file    PublishedFile
		want    error
		invalid int
	}{
		{
			name: "opening fails",
			file: PublishedFile{
				Name: "updateinfo.xml",
				Open: func() (io.ReadCloser, error) {
					return nil, errStorage
				},
			},
			want: errStorage,
		},
		{
			name: "reading fails",
			file: PublishedFile{
				Name: "updateinfo.xml.gz",
				Open: func() (io.ReadCloser, error) {
					return io.NopCloser(io.MultiReader(strings.NewReader("\x1f\x8b"), failingReader{
						err: errStorage,
					})), nil
				},
			},
			want: errStorage,
		},
		{
			name: "the file is missing",
			file: PublishedFile{
				Name: "updateinfo.xml.gz",
				Open: func() (io.ReadCloser, error) {
					return nil, repository.ErrNotFound
				},
			},
			invalid: 1,
		},
		{
			name: "the file is not compressed as its name says",
			file: PublishedFile{
				Name: "updateinfo.xml.gz",
				Open: func() (io.ReadCloser, error) {
					return io.NopCloser(strings.NewReader("<updates></updates>")), nil
				},
			},
			invalid: 1,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			invalid := 0
			tt.file.Invalid = func(error) {
				invalid++
			}

			_, err := Build(nil, []UpstreamMetadata{
				{
					Published: PublishedFiles{
						Advisories: []PublishedFile{
							tt.file,
						},
					},
				},
			}, time.Unix(1_700_000_000, 0))
			if !errors.Is(err, tt.want) || invalid != tt.invalid {
				t.Errorf("Build = %v with %d invalid files, want %v with %d", err, invalid, tt.want, tt.invalid)
			}
		})
	}
}

type failingReader struct {
	err error
}

func (f failingReader) Read([]byte) (int, error) { return 0, f.err }
