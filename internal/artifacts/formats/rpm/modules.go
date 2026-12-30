package rpm

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

func (p PublishedFiles) moduleFiles() ([]dataFile, error) {
	if len(p.Modules) == 0 {
		return nil, nil
	}

	merged := &moduleWriter{
		out:    newCompressedFile(),
		copied: map[[sha256.Size]byte]bool{},
	}

	for _, f := range p.Modules {
		if err := f.read(maxModulesBytes, func(body io.Reader) error {
			return merged.add(body, f)
		}); err != nil {
			return nil, fmt.Errorf("modules: %w", err)
		}
	}

	if len(merged.copied) == 0 {
		return nil, nil
	}

	d, err := merged.out.finish("modules", "modules.yaml.gz")
	if err != nil {
		return nil, fmt.Errorf("modules: %w", err)
	}

	return []dataFile{
		d,
	}, nil
}

type moduleWriter struct {
	out    *compressedFile
	copied map[[sha256.Size]byte]bool
}

// add writes the documents of a modules file. When f hides packages, it leaves their names out, and leaves out the
// modules without other packages with all documents about them.
func (w *moduleWriter) add(body io.Reader, f PublishedFile) error {
	listed := map[string]bool{}

	var aboutModules []moduleDocument

	documents := newModuleDocuments(body)
	for documents.next() {
		document, err := parseModuleDocument(documents.current)
		if err != nil {
			f.Invalid(err)
			continue
		}

		if f.HidesName == nil {
			w.write(document.raw)
			continue
		}

		if !document.describesModule() {
			aboutModules = append(aboutModules, document)
			continue
		}

		visible, err := document.withoutHidden(f.HidesName)
		if err != nil {
			return err
		}

		if len(visible) > 0 {
			listed[document.module()] = true

			w.write(visible)
		}
	}

	for _, document := range aboutModules {
		if listed[document.module()] {
			w.write(document.raw)
		}
	}

	return documents.err
}

func (w *moduleWriter) write(document []byte) {
	sum := sha256.Sum256(document)
	if w.copied[sum] {
		return
	}

	w.copied[sum] = true

	_, _ = io.WriteString(w.out, "---\n")
	_, _ = w.out.Write(document)
	_, _ = io.WriteString(w.out, "...\n")
}

// moduleDocuments reads the documents of a YAML stream one at a time.
type moduleDocuments struct {
	lines     *bufio.Scanner
	current   []byte
	remainder []byte
	err       error
}

func newModuleDocuments(body io.Reader) *moduleDocuments {
	lines := bufio.NewScanner(body)
	lines.Buffer(nil, maxModuleBytes)

	return &moduleDocuments{
		lines: lines,
	}
}

func (d *moduleDocuments) next() bool {
	if d.err != nil {
		return false
	}

	document := d.remainder
	d.remainder = nil

	for d.lines.Scan() {
		line := d.lines.Bytes()

		rest, starts := yamlMarker(line, "---")
		_, ends := yamlMarker(line, "...")

		if !starts && !ends {
			document = append(append(document, line...), '\n')
			if len(document) > maxModuleBytes {
				d.err = fmt.Errorf("a module document is %w", errOversized)
				return false
			}

			continue
		}

		if starts && len(bytes.TrimSpace(rest)) > 0 {
			d.remainder = append(slices.Clone(rest), '\n')
		}

		if hasYAMLContent(document) {
			d.current = document
			return true
		}

		document = d.remainder
		d.remainder = nil
	}

	if d.err = d.lines.Err(); d.err != nil {
		return false
	}

	d.current = document

	return hasYAMLContent(document)
}

func yamlMarker(line []byte, marker string) ([]byte, bool) {
	rest, found := bytes.CutPrefix(line, []byte(marker))

	return rest, found && (len(rest) == 0 || strings.ContainsRune(" \t\r", rune(rest[0])))
}

func hasYAMLContent(document []byte) bool {
	for line := range bytes.Lines(document) {
		line = bytes.TrimSpace(line)
		if len(line) > 0 && line[0] != '#' && line[0] != '%' {
			return true
		}
	}

	return false
}

type moduleDocument struct {
	raw  []byte
	root yaml.Node
}

func parseModuleDocument(raw []byte) (moduleDocument, error) {
	document := moduleDocument{
		raw: raw,
	}

	if err := yaml.Unmarshal(raw, &document.root); err != nil {
		return moduleDocument{}, err
	}

	if len(document.root.Content) != 1 || document.root.Content[0].Kind != yaml.MappingNode {
		return moduleDocument{}, fmt.Errorf("line %d: not a module document", document.root.Line)
	}

	return document, nil
}

func (d moduleDocument) field(names ...string) *yaml.Node {
	node := d.root.Content[0]
	for _, name := range names {
		if node = mappingValue(node, name); node == nil {
			return nil
		}
	}

	return node
}

func mappingValue(node *yaml.Node, key string) *yaml.Node {
	if node.Kind != yaml.MappingNode {
		return nil
	}

	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}

	return nil
}

func (d moduleDocument) describesModule() bool {
	kind := d.field("document")

	return kind != nil && (kind.Value == "modulemd" || kind.Value == "modulemd-packager")
}

func (d moduleDocument) module() string {
	for _, key := range []string{
		"name",
		"module",
	} {
		if node := d.field("data", key); node != nil {
			return node.Value
		}
	}

	return ""
}

// withoutHidden returns the document without the hidden packages, or nothing when it has no other packages.
func (d moduleDocument) withoutHidden(hides func(string) bool) ([]byte, error) {
	dropHiddenPackages(d.root.Content[0], hides, false)

	if packages := d.field("data", "artifacts", "rpms"); packages == nil || len(packages.Content) == 0 {
		return nil, nil
	}

	var b bytes.Buffer

	encoder := yaml.NewEncoder(&b)
	encoder.SetIndent(2)

	if err := encoder.Encode(&d.root); err != nil {
		return nil, fmt.Errorf("write module document: %w", err)
	}

	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("write module document: %w", err)
	}

	return b.Bytes(), nil
}

// dropHiddenPackages drops hidden packages from the rpms lists and maps below node. Lists under artifacts hold full
// package versions, all others names.
func dropHiddenPackages(node *yaml.Node, hides func(string) bool, insideArtifacts bool) {
	if node.Kind != yaml.MappingNode {
		for _, child := range node.Content {
			dropHiddenPackages(child, hides, insideArtifacts)
		}

		return
	}

	var kept []*yaml.Node

	for i := 0; i+1 < len(node.Content); i += 2 {
		key, value := node.Content[i], node.Content[i+1]

		switch key.Value {
		case "rpm-map":
			continue
		case "rpms":
			dropHiddenNames(value, func(name string) bool {
				if insideArtifacts {
					name = nameOfNEVRA(name)
				}

				return hides(name)
			})
		default:
			dropHiddenPackages(value, hides, insideArtifacts || key.Value == "artifacts")
		}

		kept = append(kept, key, value)
	}

	node.Content = kept
}

func dropHiddenNames(packages *yaml.Node, hides func(string) bool) {
	step := 1
	if packages.Kind == yaml.MappingNode {
		step = 2
	}

	var kept []*yaml.Node

	for entry := range slices.Chunk(packages.Content, step) {
		if !hides(entry[0].Value) {
			kept = append(kept, entry...)
		}
	}

	packages.Content = kept
}

// nameOfNEVRA returns the name in name-epoch:version-release.arch.
func nameOfNEVRA(nevra string) string {
	for range 2 {
		at := strings.LastIndexByte(nevra, '-')
		if at < 0 {
			return nevra
		}

		nevra = nevra[:at]
	}

	return nevra
}
