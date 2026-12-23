package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"relic/internal/platform/localdisk"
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

// lockSetup keeps another setup of the same home from preparing the files
// they share before this one has written them.
func lockSetup(e setupEnv) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(authorityFolder(e)), 0o700); err != nil {
		return nil, err
	}

	return localdisk.Lock(authorityFolder(e) + ".lock")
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

		for parent := lastSetting(lines[:i+1]); parent >= 0 &&
			strings.HasSuffix(strings.TrimSpace(lines[parent]), ":") && indentation(lines[parent]) < child &&
			nextIndentation(lines[parent+1:]) <= indentation(lines[parent]); parent = lastSetting(lines[:i+1]) {
			child = indentation(lines[parent])
			lines = slices.Delete(lines, parent, parent+1)
			i--
		}
	}

	return strings.Join(lines, "")
}

func indentation(line string) int {
	return len(line) - len(strings.TrimLeft(line, " "))
}

func isSetting(line string) bool {
	text := strings.TrimSpace(line)

	return text != "" && !strings.HasPrefix(text, "#")
}

func lastSetting(lines []string) int {
	for i, line := range slices.Backward(lines) {
		if isSetting(line) {
			return i
		}
	}

	return -1
}

func nextIndentation(lines []string) int {
	for _, line := range lines {
		if isSetting(line) {
			return indentation(line)
		}
	}

	return 0
}

// removeObsoleteAuthorities removes the certificate settings v0.2.0-beta.6 and
// beta.7 wrote from the files client reads, and returns the files it changed
// and those of other clients that still have one. The cafile hides the
// variable from npm, and Yarn 2 and 3 refuse theirs.
func removeObsoleteAuthorities(e setupEnv, client setupClient) (changed, kept []string, err error) {
	for _, setting := range []struct {
		file, key, suffix string
		reads             bool
	}{
		{
			file:   ".npmrc",
			key:    "cafile=",
			suffix: bundleSuffix,
			reads:  client.readsNpmrc,
		},
		{
			file:   ".yarnrc.yml",
			key:    "httpsCaFilePath:",
			suffix: ".crt",
			reads:  client.readsYarnrc,
		},
	} {
		file := filepath.Join(e.home, setting.file)

		old := fileContent(file)
		content := withoutSetting(old, setting.key, authorityFolder(e), setting.suffix)

		switch {
		case content == old:
		case !setting.reads:
			kept = append(kept, file)
		default:
			if err := writeFileAtomic(file, strings.NewReader(content), 0o600); err != nil {
				return changed, kept, err
			}

			changed = append(changed, file)
		}
	}

	return changed, kept, nil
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

	servers := serversFile(e)
	current := homeEnvironment(e)(nodeExtraCertificates)
	certificates, found := variableCopy(e)
	withoutOwnFile := "or, without a file of your own:\n"
	profile := "Run this line, and add it to your shell's profile:\n"
	replacing := "Set the variable to the copy in your shell's profile, in place of the line that sets it now, "

	if e.goos == "windows" {
		withoutOwnFile = "or, without a file of your own, in PowerShell:\n"
		profile = "Run this command in PowerShell, then open a new terminal:\n"
		replacing = "Set the variable to the copy in PowerShell, open a new terminal, "
	}

	withoutOwnFile += nodeExtraCertificatesCommand(e, servers)

	switch {
	case strings.ContainsAny(current, "\r\n"):
		return nodeExtraCertificates + " names a file whose path has a line break, which relic cannot copy. " +
			"Move it and run setup again, " + withoutOwnFile
	case found && sameFile(current, certificates.file) && certificates.sourceUnreadable:
		return nodeExtraCertificates + " names relic's copy of " + certificates.source + ", which relic cannot read: " +
			"the copy keeps the certificates it had, with the authorities of the Relic servers set up. To use another " +
			"file, set the variable to it and run setup again, " + withoutOwnFile
	case found && sameFile(current, certificates.file):
		return nodeExtraCertificates + " names relic's copy of " + certificates.source + ", with the authorities of the " +
			"Relic servers set up. Run setup again when " + certificates.source + " changes."
	case current != "" && inNodeCopiesFolder(e, current):
		return nodeExtraCertificates + " names " + current + ", which is missing or is not a copy relic made. " +
			"Set the variable to your own file again and run setup again, " + withoutOwnFile
	case found && certificates.holds(serverAuthorities(e)):
		return nodeExtraCertificates + " names " + certificates.source + ", which has it."
	case found:
		return required + "It names " + certificates.source + " now: relic keeps a copy of it with the authorities. " +
			replacing + "and run setup again when " + certificates.source + " changes:\n" +
			nodeExtraCertificatesCommand(e, certificates.file)
	case sameFile(current, servers):
		return nodeExtraCertificates + " names " + servers + ", with the authorities of the Relic servers set up."
	default:
		return required + profile + nodeExtraCertificatesCommand(e, servers)
	}
}

// nodeExtraCertificatesCommand sets the variable, on Windows from PowerShell
// and for the terminals opened after it.
func nodeExtraCertificatesCommand(e setupEnv, file string) string {
	if e.goos == "windows" {
		return "setx " + nodeExtraCertificates + " '" + strings.ReplaceAll(file, "'", "''") + "'"
	}

	return "export " + nodeExtraCertificates + "=" + shellWord(file)
}

const (
	copyHeader      = "# relic package setup copied "
	copyFooter      = " and the authorities of Relic servers into this file.\n"
	copyAuthorities = "# The authorities of Relic servers:"
)

// nodeCopy is relic's copy of a file of the user's own NODE_EXTRA_CA_CERTS
// names, with the authorities of the Relic servers set up.
type nodeCopy struct {
	file, source string
	// certificates are the source's, or those the copy had when the source cannot be read.
	certificates     string
	sourceUnreadable bool
}

func nodeCopiesFolder(e setupEnv) string {
	return filepath.Join(filepath.Dir(authorityFolder(e)), "node-certificates")
}

func inNodeCopiesFolder(e setupEnv, file string) bool {
	return sameFile(filepath.Dir(file), nodeCopiesFolder(e))
}

// newNodeCopy names the copy after its source, so setups with different files
// in the variable do not replace each other's.
func newNodeCopy(e setupEnv, source string) nodeCopy {
	digest := sha256.Sum256([]byte(source))

	return nodeCopy{
		file:         filepath.Join(nodeCopiesFolder(e), hex.EncodeToString(digest[:8])+".crt"),
		source:       source,
		certificates: mergedCertificates(fileContent(source)),
	}
}

func (c nodeCopy) content(authorities string) string {
	added := strings.TrimPrefix(mergedCertificates(c.certificates, authorities), c.certificates)

	return copyHeader + c.source + copyFooter + c.certificates + copyAuthorities + "\n" + added
}

func (c nodeCopy) holds(authorities string) bool {
	return mergedCertificates(c.certificates, authorities) == c.certificates
}

// nodeCopies are the copies relic made, each with its source's certificates now.
func nodeCopies(e setupEnv) []nodeCopy {
	var copies []nodeCopy

	files, _ := os.ReadDir(nodeCopiesFolder(e))
	for _, entry := range files {
		file := filepath.Join(nodeCopiesFolder(e), entry.Name())
		first, rest, _ := strings.Cut(fileContent(file), "\n")

		source, header := strings.CutPrefix(strings.TrimSuffix(first, "\r")+"\n", copyHeader)
		source, footer := strings.CutSuffix(source, copyFooter)

		if !header || !footer || source == "" || inNodeCopiesFolder(e, source) {
			continue
		}

		c := nodeCopy{
			file:         file,
			source:       source,
			certificates: mergedCertificates(fileContent(source)),
		}
		if _, err := os.ReadFile(source); err != nil { //nolint:gosec // G304: a file the user's own configuration names
			copied, _, _ := strings.Cut(rest, copyAuthorities)
			c.certificates, c.sourceUnreadable = mergedCertificates(copied), true
		}

		copies = append(copies, c)
	}

	return copies
}

// variableCopy is relic's copy of the file NODE_EXTRA_CA_CERTS names, whether
// the variable names that file or the copy. There is none when the file is
// one relic writes or holds no certificates.
func variableCopy(e setupEnv) (nodeCopy, bool) {
	current := homeEnvironment(e)(nodeExtraCertificates)
	if current == "" {
		return nodeCopy{}, false
	}

	for _, c := range nodeCopies(e) {
		if sameFile(current, c.file) {
			return c, true
		}
	}

	source, err := filepath.Abs(current)
	if err != nil || strings.ContainsAny(source, "\r\n") || inNodeCopiesFolder(e, source) ||
		filepath.Dir(source) == authorityFolder(e) || sameFile(source, serversFile(e)) {
		return nodeCopy{}, false
	}

	c := newNodeCopy(e, source)

	return c, c.certificates != ""
}

// nodeTrustSteps write the file of all authorities and relic's copies. Setup
// for a server without an authority only updates those there are, so that they
// drop the authorities of servers no longer trusted.
func nodeTrustSteps(e setupEnv) []setupStep {
	var steps []setupStep

	write := func(file, content string) {
		if e.authorityFile != "" || fileContent(file) != content {
			steps = append(steps, setupStep{
				file:    file,
				mode:    0o644,
				content: content,
				owned:   true,
			})
		}
	}

	authorities, copies := serverAuthorities(e), nodeCopies(e)

	if e.authorityFile != "" || fileContent(serversFile(e)) != "" {
		write(serversFile(e), authorities)
	}

	if c, found := variableCopy(e); found && e.authorityFile != "" && !c.holds(authorities) &&
		!slices.ContainsFunc(copies, func(existing nodeCopy) bool {
			return existing.file == c.file
		}) {
		copies = append(copies, c)
	}

	for _, c := range copies {
		write(c.file, c.content(authorities))
	}

	return steps
}

func sameFile(a, b string) bool {
	first, firstErr := os.Stat(a)
	second, secondErr := os.Stat(b)

	return filepath.Clean(a) == filepath.Clean(b) || firstErr == nil && secondErr == nil && os.SameFile(first, second)
}
