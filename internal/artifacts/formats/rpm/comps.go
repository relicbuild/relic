package rpm

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	compsGroup       = "group"
	compsCategory    = "category"
	compsEnvironment = "environment"
	compsLangpacks   = "langpacks"
	compsPackageList = "packagelist"
)

func (p PublishedFiles) groupFiles() ([]dataFile, error) {
	var merged comps

	for _, f := range p.Groups {
		if err := f.read(maxGroupsBytes, func(body io.Reader) error {
			raw, err := io.ReadAll(body)
			if err != nil {
				return err
			}

			published, err := parseComps(raw, f.HidesName)
			if err != nil {
				return err
			}

			merged.add(published)

			return nil
		}); err != nil {
			return nil, fmt.Errorf("comps: %w", err)
		}
	}

	if len(merged.elements) == 0 {
		return nil, nil
	}

	plain := merged.document()

	compressed := newCompressedFile()
	_, _ = compressed.Write(plain)

	d, err := compressed.finish("group_gz", "comps.xml.gz")
	if err != nil {
		return nil, fmt.Errorf("comps: %w", err)
	}

	return []dataFile{
		plainFile("group", "comps.xml", plain),
		d,
	}, nil
}

// comps are package groups, categories, environments and language packs in their order.
type comps struct {
	elements []*compsElement
	byID     map[string]*compsElement
}

type compsElement struct {
	kind     string
	id       string
	startTag []byte
	body     []byte
	lists    []*compsList
}

// compsList is a list inside an element: the packages of a group, or the groups of a category or environment. The
// matches of langpacks are a list without a name.
type compsList struct {
	name    string
	entries []compsEntry
	names   map[string]bool
}

type compsEntry struct {
	name string
	raw  []byte
}

// add merges other into c: an element that c already has gets the list entries it lacks.
func (c *comps) add(other comps) {
	if c.byID == nil {
		c.byID = map[string]*compsElement{}
	}

	for _, e := range other.elements {
		key := e.kind + "\x00" + e.id

		known, found := c.byID[key]
		if !found {
			c.byID[key] = e
			c.elements = append(c.elements, e)

			continue
		}

		for _, l := range e.lists {
			known.list(l.name).add(l.entries)
		}
	}
}

func (c *comps) document() []byte {
	var b bytes.Buffer

	b.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n" +
		"<!DOCTYPE comps PUBLIC \"-//Red Hat, Inc.//DTD Comps info//EN\" \"comps.dtd\">\n<comps>\n")

	for _, e := range c.elements {
		e.writeTo(&b)
	}

	b.WriteString("</comps>\n")

	return b.Bytes()
}

func (e *compsElement) list(name string) *compsList {
	for _, l := range e.lists {
		if l.name == name {
			return l
		}
	}

	l := &compsList{
		name:  name,
		names: map[string]bool{},
	}
	e.lists = append(e.lists, l)

	return l
}

func (e *compsElement) writeTo(b *bytes.Buffer) {
	b.Write(e.startTag)
	b.Write(bytes.TrimRight(e.body, " \t\r\n"))
	b.WriteByte('\n')

	for _, l := range e.lists {
		if l.name != "" {
			b.WriteString("<" + l.name + ">\n")
		}

		for _, entry := range l.entries {
			b.Write(entry.raw)
			b.WriteByte('\n')
		}

		if l.name != "" {
			b.WriteString("</" + l.name + ">\n")
		}
	}

	b.WriteString("</" + e.kind + ">\n")
}

func (l *compsList) add(entries []compsEntry) {
	for _, entry := range entries {
		if !l.names[entry.name] {
			l.names[entry.name] = true
			l.entries = append(l.entries, entry)
		}
	}
}

type compsParser struct {
	raw       []byte
	decoder   *xml.Decoder
	hidesName func(string) bool
}

func parseComps(raw []byte, hidesName func(string) bool) (comps, error) {
	p := compsParser{
		raw:       raw,
		decoder:   xml.NewDecoder(bytes.NewReader(raw)),
		hidesName: hidesName,
	}

	var parsed comps

	insideRoot := false

	for {
		begin := p.decoder.InputOffset()

		tok, err := p.decoder.Token()
		if errors.Is(err, io.EOF) {
			return parsed, nil
		}

		if err != nil {
			return comps{}, err
		}

		start, isStart := tok.(xml.StartElement)
		if !isStart {
			continue
		}

		kind := start.Name.Local

		switch {
		case !insideRoot && kind != "comps":
			return comps{}, fmt.Errorf("unexpected <%s>", kind)
		case !insideRoot:
			insideRoot = true
		case kind == compsGroup, kind == compsCategory, kind == compsEnvironment, kind == compsLangpacks:
			element, listed, err := p.element(kind, begin)
			if err != nil {
				return comps{}, err
			}

			if listed {
				parsed.add(comps{
					elements: []*compsElement{
						element,
					},
				})
			}
		default:
			if err := p.decoder.Skip(); err != nil {
				return comps{}, err
			}
		}
	}
}

// element reads the element that starts at begin. It is not listed without an id, or when all its packages are hidden.
func (p compsParser) element(kind string, begin int64) (*compsElement, bool, error) {
	e := &compsElement{
		kind:     kind,
		startTag: p.raw[begin:p.decoder.InputOffset()],
	}
	copiedUpTo := p.decoder.InputOffset()
	hidden := 0

	for {
		offset := p.decoder.InputOffset()

		tok, err := p.decoder.Token()
		if err != nil {
			return nil, false, err
		}

		if _, isEnd := tok.(xml.EndElement); isEnd {
			e.body = append(e.body, p.raw[copiedUpTo:offset]...)
			break
		}

		start, isStart := tok.(xml.StartElement)
		if !isStart {
			continue
		}

		child := start.Name.Local

		switch {
		case child == compsPackageList, child == "grouplist", child == "optionlist":
			e.body = append(e.body, p.raw[copiedUpTo:offset]...)

			entries, hiddenEntries, err := p.entries()
			if err != nil {
				return nil, false, err
			}

			e.list(child).add(entries)

			hidden += hiddenEntries
			copiedUpTo = p.decoder.InputOffset()
		case kind == compsLangpacks:
			e.body = append(e.body, p.raw[copiedUpTo:offset]...)

			if err := p.decoder.Skip(); err != nil {
				return nil, false, err
			}

			copiedUpTo = p.decoder.InputOffset()

			if name := attribute(start, "name"); child == "match" && !p.hides(name) {
				e.list("").add([]compsEntry{
					{
						name: name,
						raw:  p.raw[offset:copiedUpTo],
					},
				})
			}
		case child == "id" && e.id == "":
			if err := p.decoder.DecodeElement(&e.id, &start); err != nil {
				return nil, false, err
			}

			e.id = strings.TrimSpace(e.id)
		default:
			if err := p.decoder.Skip(); err != nil {
				return nil, false, err
			}
		}
	}

	if kind == compsLangpacks {
		return e, len(e.lists) > 0, nil
	}

	return e, e.id != "" && (hidden == 0 || len(e.list(compsPackageList).entries) > 0), nil
}

func (p compsParser) entries() (entries []compsEntry, hidden int, err error) {
	for {
		begin := p.decoder.InputOffset()

		tok, err := p.decoder.Token()
		if err != nil {
			return nil, 0, err
		}

		if _, isEnd := tok.(xml.EndElement); isEnd {
			return entries, hidden, nil
		}

		start, isStart := tok.(xml.StartElement)
		if !isStart {
			continue
		}

		var name string
		if err := p.decoder.DecodeElement(&name, &start); err != nil {
			return nil, 0, err
		}

		name = strings.TrimSpace(name)
		if start.Name.Local == "packagereq" && p.hides(name) {
			hidden++
			continue
		}

		entries = append(entries, compsEntry{
			name: name,
			raw:  p.raw[begin:p.decoder.InputOffset()],
		})
	}
}

func (p compsParser) hides(name string) bool { return p.hidesName != nil && p.hidesName(name) }
