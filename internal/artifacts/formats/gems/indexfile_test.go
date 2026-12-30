package gems

import (
	"io"
	"strings"
	"testing"
)

func TestMergedVersions(t *testing.T) {
	t.Parallel()

	const header = "created_at: 2026-01-01T00:00:00Z\n---\n"

	for _, tt := range []struct {
		name, upstream, ahead, after, want string
	}{
		{
			name:     "local gems go between the header and the upstream's lines",
			upstream: header + "rack 1.0 aa\n",
			ahead:    "demo 1.0 bb\n",
			want:     header + "demo 1.0 bb\nrack 1.0 aa\n",
		},
		{
			name:     "gems the upstream has too go last",
			upstream: header + "rack 1.0 aa\n",
			after:    "rack 2.0 cc\n",
			want:     header + "rack 1.0 aa\nrack 2.0 cc\n",
		},
		{
			name:     "an upstream file without a newline at its end",
			upstream: header + "rack 1.0 aa",
			ahead:    "demo 1.0 bb\n",
			after:    "rack 2.0 cc\n",
			want:     header + "demo 1.0 bb\nrack 1.0 aa\nrack 2.0 cc\n",
		},
		{
			name:     "an upstream file that starts with the separator",
			upstream: "---\nrack 1.0 aa\n",
			ahead:    "demo 1.0 bb\n",
			want:     "---\ndemo 1.0 bb\nrack 1.0 aa\n",
		},
		{
			name:     "an upstream file without a header",
			upstream: "rack 1.0 aa\n",
			ahead:    "demo 1.0 bb\n",
			want:     "demo 1.0 bb\nrack 1.0 aa\n",
		},
		{
			name:  "an empty upstream file",
			ahead: "demo 1.0 bb\n",
			want:  "demo 1.0 bb\n",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			service := &Service{
				layouts: map[string]indexLayout{},
			}
			whole := NewIndexFile([]byte(tt.want))

			for _, call := range []string{
				"first",
				"cached",
			} {
				file, err := service.mergedVersions(
					t.Context(),
					textPart([]byte(tt.upstream)),
					[]byte(tt.ahead),
					[]byte(tt.after),
				)
				if err != nil {
					t.Fatal(err)
				}

				got, err := io.ReadAll(file.Reader(t.Context()))
				if err != nil || string(got) != tt.want {
					t.Errorf("%s = %q, %v, want %q", call, got, err, tt.want)
				}

				if string(file.MD5) != string(whole.MD5) || string(file.SHA256) != string(whole.SHA256) {
					t.Errorf("%s digests = %x %x, want %x %x", call, file.MD5, file.SHA256, whole.MD5, whole.SHA256)
				}
			}
		})
	}
}

func TestIndexFileReaderSeeksAcrossItsParts(t *testing.T) {
	t.Parallel()

	const want = "header\nlocal\nupstream\n"

	header, lines := textPart([]byte("header\nupstream\n")).split(int64(len("header\n")))
	content := IndexFile{
		parts: []indexPart{
			header,
			textPart(nil),
			textPart([]byte("local\n")),
			lines,
		},
	}.Reader(t.Context())

	if size, err := content.Seek(0, io.SeekEnd); err != nil || size != int64(len(want)) {
		t.Fatalf("size = %d, %v, want %d", size, err, len(want))
	}

	for offset := range len(want) + 1 {
		if _, err := content.Seek(int64(offset), io.SeekStart); err != nil {
			t.Fatal(err)
		}

		first := make([]byte, 1)
		if _, err := content.Read(first); offset < len(want) && err != nil {
			t.Fatal(err)
		}

		if _, err := content.Seek(int64(offset), io.SeekStart); err != nil {
			t.Fatal(err)
		}

		var rest strings.Builder
		if _, err := io.Copy(&rest, content); err != nil || rest.String() != want[offset:] {
			t.Errorf("from %d = %q, %v, want %q", offset, rest.String(), err, want[offset:])
		}
	}

	if _, err := content.Seek(-1, io.SeekStart); err == nil {
		t.Error("a negative offset was accepted")
	}
}
