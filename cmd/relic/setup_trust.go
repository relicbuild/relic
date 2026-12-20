package main

import (
	"bytes"
	"encoding/pem"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

const (
	nodeExtraCertificates = "NODE_EXTRA_CA_CERTS"
	bundleSuffix          = ".bundle.crt"
)

func fileContent(path string) string {
	b, err := os.ReadFile(path) //nolint:gosec // G304: a file the user's own configuration names
	if err != nil {
		return ""
	}

	return string(b)
}

// mergedCertificates holds each certificate of the PEM texts once, in order.
func mergedCertificates(texts ...string) string {
	var out bytes.Buffer

	seen := map[string]bool{}

	for _, text := range texts {
		rest := []byte(text)

		for {
			var block *pem.Block
			if block, rest = pem.Decode(rest); block == nil {
				break
			}

			if block.Type != "CERTIFICATE" || seen[string(block.Bytes)] {
				continue
			}

			seen[string(block.Bytes)] = true

			block.Headers = nil
			_ = pem.Encode(&out, block)
		}
	}

	return out.String()
}

func authorityFolder(e setupEnv) string {
	return filepath.Join(e.home, ".config", "relic", "certificate-authorities")
}

// serversFile holds the authority of every Relic server set up, as Node.js
// reads one file of extra certificates.
func serversFile(e setupEnv) string {
	return authorityFolder(e) + ".crt"
}

func serverAuthorities(e setupEnv) string {
	authorities := []string{
		e.certificateAuthority,
	}

	files, _ := os.ReadDir(authorityFolder(e))
	for _, entry := range files {
		file := filepath.Join(authorityFolder(e), entry.Name())
		if file != e.authorityFile && filepath.Ext(file) == ".crt" && !strings.HasSuffix(file, bundleSuffix) {
			authorities = append(authorities, fileContent(file))
		}
	}

	return mergedCertificates(authorities...)
}

// withoutSetting removes the lines that set key to a file in folder, and the
// YAML mappings that leaves empty.
func withoutSetting(content, key, folder, suffix string) string {
	lines := strings.SplitAfter(content, "\n")

	for i := 0; i < len(lines); i++ {
		value, found := strings.CutPrefix(strings.TrimSpace(lines[i]), key)
		if !found {
			continue
		}

		value = strings.TrimSpace(value)
		if text, err := strconv.Unquote(value); err == nil {
			value = text
		}

		if !strings.HasPrefix(value, folder+string(filepath.Separator)) || !strings.HasSuffix(value, suffix) {
			continue
		}

		child := indentation(lines[i])
		lines = slices.Delete(lines, i, i+1)
		i--

		for i >= 0 && strings.HasSuffix(strings.TrimSpace(lines[i]), ":") && indentation(lines[i]) < child &&
			nextIndentation(lines[i+1:]) <= indentation(lines[i]) {
			child = indentation(lines[i])
			lines = slices.Delete(lines, i, i+1)
			i--
		}
	}

	return strings.Join(lines, "")
}

func indentation(line string) int {
	return len(line) - len(strings.TrimLeft(line, " "))
}

// nextIndentation is that of the first line that is neither empty nor a comment.
func nextIndentation(lines []string) int {
	for _, line := range lines {
		if text := strings.TrimSpace(line); text != "" && !strings.HasPrefix(text, "#") {
			return indentation(line)
		}
	}

	return 0
}

// removeObsoleteAuthorities removes the certificate settings v0.2.0-beta.6 and
// beta.7 wrote, and returns the files it changed. The cafile hides the
// variable from npm, and Yarn 2 and 3 refuse theirs.
func removeObsoleteAuthorities(e setupEnv) ([]string, error) {
	var changed []string

	for _, setting := range []struct {
		file, key, suffix string
	}{
		{
			file:   ".npmrc",
			key:    "cafile=",
			suffix: bundleSuffix,
		},
		{
			file:   ".yarnrc.yml",
			key:    "httpsCaFilePath:",
			suffix: ".crt",
		},
	} {
		file := filepath.Join(e.home, setting.file)

		old := fileContent(file)
		if content := withoutSetting(old, setting.key, authorityFolder(e), setting.suffix); content != old {
			if err := writeFileAtomic(file, strings.NewReader(content), 0o600); err != nil {
				return changed, err
			}

			changed = append(changed, file)
		}
	}

	return changed, nil
}

// nodeTrust is how a Node.js client comes to trust the server: with the
// variable, which adds to what it trusts. replacing names the client's own
// setting, which hides the variable.
func nodeTrust(replacing string) func(setupEnv) string {
	return func(e setupEnv) string {
		return nodeTrustCommand(e) + "\nIf " + replacing + " names a file, most versions ignore " +
			nodeExtraCertificates + ": add the certificates of " + serversFile(e) + " to that file."
	}
}

func nodeTrustCommand(e setupEnv) string {
	const required = "npm, pnpm and Yarn trust it only with " + nodeExtraCertificates + ". "

	servers, copyFile := serversFile(e), nodeCertificatesCopy(e)
	export := "export " + nodeExtraCertificates + "="
	current := homeEnvironment(e)(nodeExtraCertificates)
	source, certificates := nodeCertificates(e)

	switch {
	case strings.ContainsAny(current, "\r\n"):
		return nodeExtraCertificates + " names a file whose path has a line break, which relic cannot copy. " +
			"Move it and run setup again, or, without a file of your own:\n" + export + shellWord(servers)
	case sameFile(current, copyFile) && certificates != "":
		return nodeExtraCertificates + " names relic's copy of " + source + ", with the authorities of the Relic " +
			"servers set up. Run setup again when " + source + " changes."
	case sameFile(current, copyFile):
		problem := "is missing or is not a copy relic made"
		if copied := copiedFile(e); copied != "" && !sameFile(copied, copyFile) {
			problem = "is a copy of " + copied + ", which holds no certificates relic can copy"
		}

		return nodeExtraCertificates + " names " + copyFile + ", which " + problem + ". Set the variable to " +
			"your own file again and run setup again, or, without a file of your own:\n" + export + shellWord(servers)
	case certificates != "":
		return required + "It names " + source + " now: relic keeps a copy of it with the authorities. " +
			"Set the variable to the copy in your shell's profile, in place of the line that sets it now, " +
			"and run setup again when " + source + " changes:\n" + export + shellWord(copyFile)
	case source != "":
		return nodeExtraCertificates + " names " + source + ", which has it."
	case sameFile(current, servers):
		return nodeExtraCertificates + " names " + servers + ", with the authorities of the Relic servers set up."
	default:
		return required + "Run this line, and add it to your shell's profile:\n" + export + shellWord(servers)
	}
}

const copyHeader, copyFooter = "# relic package setup copied ", " and the authorities of Relic servers into this file.\n"

func nodeCertificatesCopy(e setupEnv) string {
	return filepath.Join(filepath.Dir(authorityFolder(e)), "node-certificates.crt")
}

// copiedFile is the file the first line of relic's copy names, or empty.
func copiedFile(e setupEnv) string {
	first, _, _ := strings.Cut(fileContent(nodeCertificatesCopy(e)), "\n")

	file, header := strings.CutPrefix(strings.TrimSuffix(first, "\r")+"\n", copyHeader)
	file, footer := strings.CutSuffix(file, copyFooter)

	if !header || !footer {
		return ""
	}

	return file
}

// nodeCertificates is the file of the user's own NODE_EXTRA_CA_CERTS names,
// directly or through relic's copy, and the certificates relic copies from it:
// empty when it holds the authorities already, and both empty when there is
// none or relic cannot read it.
func nodeCertificates(e setupEnv) (source, certificates string) {
	servers, copyFile := serversFile(e), nodeCertificatesCopy(e)
	current := homeEnvironment(e)(nodeExtraCertificates)

	source = current
	if sameFile(current, copyFile) {
		source = copiedFile(e)
	}

	if source == "" {
		return "", ""
	}

	if absolute, err := filepath.Abs(source); err == nil {
		source = absolute
	}

	certificates = mergedCertificates(fileContent(source))
	if certificates == "" || strings.ContainsAny(source, "\r\n") || filepath.Dir(source) == authorityFolder(e) ||
		sameFile(source, servers) || sameFile(source, copyFile) {
		return "", ""
	}

	if !sameFile(current, copyFile) && mergedCertificates(certificates, serverAuthorities(e)) == certificates {
		return source, ""
	}

	return source, certificates
}

func sameFile(a, b string) bool {
	first, firstErr := os.Stat(a)
	second, secondErr := os.Stat(b)

	return filepath.Clean(a) == filepath.Clean(b) || firstErr == nil && secondErr == nil && os.SameFile(first, second)
}
