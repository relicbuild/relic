package main

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestZipModuleNeedsATerraformFile(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name, file string
		isRefused  bool
	}{
		{
			name:      "an empty folder",
			isRefused: true,
		},
		{
			name:      "only other files",
			file:      "README.md",
			isRefused: true,
		},
		{
			name:      "only files left out of the module",
			file:      ".terraform/modules/main.tf",
			isRefused: true,
		},
		{
			name: "a .tf file",
			file: "main.tf",
		},
		{
			name: "a .tf.json file",
			file: "main.tf.json",
		},
		{
			name: "a .tofu file",
			file: "main.tofu",
		},
		{
			name: "modules in folders only",
			file: "modules/network/main.tf",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()

			if tt.file != "" {
				p := filepath.Join(dir, filepath.FromSlash(tt.file))
				if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
					t.Fatal(err)
				}

				if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := zipModule(dir); (err != nil) != tt.isRefused {
				t.Errorf("zipModule = %v, want refused %v", err, tt.isRefused)
			}
		})
	}
}

func TestModuleVersionIsAFullSemanticVersion(t *testing.T) {
	t.Parallel()

	for version, want := range map[string]bool{
		"1.2.0":         true,
		"1.2.0-rc.1":    true,
		"1.2.0+build.5": true,
		"1.2.0-rc.1+b5": true,
		"1.2":           false,
		"1":             false,
		"banana":        false,
		"1.2.0.4":       false,
		"":              false,
		"01.2.0":        false,
		"1.2.0-rc..1":   false,
		"v1.2.0":        false,
	} {
		if err := checkModuleAddress("acme", "network", "aws", version); (err == nil) != want {
			t.Errorf("version %q = %v, want accepted %v", version, err, want)
		}
	}
}

func TestZipModuleKeepsFileModes(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix file modes")
	}

	dir := t.TempDir()
	for name, mode := range map[string]fs.FileMode{
		"main.tf": 0o644,
		"run.sh":  0o755,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := os.Chmod(filepath.Join(dir, name), mode); err != nil {
			t.Fatal(err)
		}
	}

	archive, err := zipModule(dir)
	if err != nil {
		t.Fatal(err)
	}

	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}

	modes := map[string]fs.FileMode{}
	for _, f := range zr.File {
		modes[f.Name] = f.Mode()

		if f.Method != zip.Deflate {
			t.Errorf("%s method = %d, want deflate", f.Name, f.Method)
		}
	}

	for name, want := range map[string]fs.FileMode{
		"main.tf": 0o644,
		"run.sh":  0o755,
	} {
		if modes[name] != want {
			t.Errorf("%s mode = %v, want %v", name, modes[name], want)
		}
	}
}
