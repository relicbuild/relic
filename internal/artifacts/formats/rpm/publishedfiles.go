package rpm

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"hash"
	"io"

	"relic/internal/artifacts/repository"
)

const (
	maxAdvisoriesBytes = 1 << 30
	maxAdvisoryBytes   = 16 << 20
	maxGroupsBytes     = 16 << 20
	maxModulesBytes    = 128 << 20
	maxModuleBytes     = 16 << 20
)

var errOversized = errors.New("larger than Relic accepts")

// PublishedFile is an advisory, package group or module file that a member publishes.
type PublishedFile struct {
	// Name is the file's name, whose extension says how it is compressed.
	Name string
	// Open opens the file as it is stored.
	Open func() (io.ReadCloser, error)
	// HidesName reports the package names left out of the file; nil hides none.
	HidesName func(name string) bool
	// Invalid is told why content of the file is left out.
	Invalid func(err error)
}

// PublishedFiles are the files members publish next to their package metadata.
type PublishedFiles struct {
	Advisories []PublishedFile
	Groups     []PublishedFile
	Modules    []PublishedFile
}

func (p PublishedFiles) merged() ([]dataFile, error) {
	var merged []dataFile

	for _, build := range []func() ([]dataFile, error){
		p.advisoryFiles,
		p.groupFiles,
		p.moduleFiles,
	} {
		files, err := build()
		if err != nil {
			return nil, err
		}

		merged = append(merged, files...)
	}

	return merged, nil
}

// read gives parse the decompressed content of f, up to limit bytes. A missing file and content that cannot be
// decompressed or parsed are reported as invalid; only a failure to read the stored file is returned.
func (f PublishedFile) read(limit int64, parse func(io.Reader) error) error {
	file, err := f.Open()
	if errors.Is(err, repository.ErrNotFound) {
		f.Invalid(err)
		return nil
	}

	if err != nil {
		return err
	}

	defer func() {
		_ = file.Close()
	}()

	stored := &storedReader{
		file: file,
	}

	body, err := decompressed(f.Name, io.NopCloser(stored))
	if err == nil {
		err = parse(&boundedReader{
			body: body,
			left: limit + 1,
		})
		_ = body.Close()
	}

	if stored.failure != nil {
		return stored.failure
	}

	if err != nil {
		f.Invalid(err)
	}

	return nil
}

type storedReader struct {
	file    io.Reader
	failure error
}

func (s *storedReader) Read(p []byte) (int, error) {
	n, err := s.file.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		s.failure = err
	}

	return n, err
}

type boundedReader struct {
	body io.Reader
	left int64
}

func (b *boundedReader) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, errOversized
	}

	n, err := b.body.Read(p[:min(int64(len(p)), b.left)])
	b.left -= int64(n)

	return n, err
}

type compressedFile struct {
	compressed bytes.Buffer
	gzip       *gzip.Writer
	openHash   hash.Hash
	out        *countingWriter
}

func newCompressedFile() *compressedFile {
	f := &compressedFile{
		openHash: sha256.New(),
	}
	f.gzip = gzip.NewWriter(&f.compressed)
	f.out = &countingWriter{
		w: io.MultiWriter(f.gzip, f.openHash),
	}

	return f
}

func (f *compressedFile) Write(p []byte) (int, error) { return f.out.Write(p) }

func (f *compressedFile) finish(kind, name string) (dataFile, error) {
	if f.out.err != nil {
		return dataFile{}, f.out.err
	}

	if err := f.gzip.Close(); err != nil {
		return dataFile{}, err
	}

	d := plainFile(kind, name, f.compressed.Bytes())
	d.openChecksum = hex.EncodeToString(f.openHash.Sum(nil))
	d.openSize = f.out.n

	return d, nil
}

func plainFile(kind, name string, body []byte) dataFile {
	sum := sha256.Sum256(body)

	return dataFile{
		kind:     kind,
		name:     name,
		body:     body,
		checksum: hex.EncodeToString(sum[:]),
	}
}

func (p PublishedFiles) advisoryFiles() ([]dataFile, error) {
	if len(p.Advisories) == 0 {
		return nil, nil
	}

	merged := newCompressedFile()
	copied := map[[sha256.Size]byte]bool{}

	_, _ = io.WriteString(merged, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<updates>\n")

	for _, f := range p.Advisories {
		if err := f.read(maxAdvisoriesBytes, func(body io.Reader) error {
			return newAdvisoryReader(body, f.HidesName).copyTo(merged, copied)
		}); err != nil {
			return nil, fmt.Errorf("updateinfo: %w", err)
		}
	}

	if len(copied) == 0 {
		return nil, nil
	}

	_, _ = io.WriteString(merged, "</updates>\n")

	d, err := merged.finish("updateinfo", "updateinfo.xml.gz")
	if err != nil {
		return nil, fmt.Errorf("updateinfo: %w", err)
	}

	return []dataFile{
		d,
	}, nil
}

type advisoryReader struct {
	recorder  *recorder
	decoder   *xml.Decoder
	hidesName func(string) bool
}

func newAdvisoryReader(body io.Reader, hidesName func(string) bool) advisoryReader {
	rec := &recorder{
		r:     body,
		limit: maxAdvisoryBytes,
	}

	return advisoryReader{
		recorder:  rec,
		decoder:   xml.NewDecoder(rec),
		hidesName: hidesName,
	}
}

func (a advisoryReader) copyTo(out io.Writer, copied map[[sha256.Size]byte]bool) error {
	insideRoot := false

	for {
		begin := a.decoder.InputOffset()

		tok, err := a.decoder.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return err
		}

		start, isStart := tok.(xml.StartElement)

		switch {
		case !isStart:
		case !insideRoot && start.Name.Local != "updates":
			return fmt.Errorf("unexpected <%s>", start.Name.Local)
		case !insideRoot:
			insideRoot = true
		case start.Name.Local != "update":
			if err := a.decoder.Skip(); err != nil {
				return err
			}
		default:
			advisory, err := a.advisory(begin)
			if err != nil {
				return err
			}

			sum := sha256.Sum256(advisory)
			if len(advisory) > 0 && !copied[sum] {
				copied[sum] = true

				if _, err := out.Write(append(advisory, '\n')); err != nil {
					return err
				}
			}
		}

		a.recorder.discardBefore(a.decoder.InputOffset())
	}
}

// advisory returns the <update> element that starts at begin without its hidden packages, or nothing when it names
// hidden packages only.
func (a advisoryReader) advisory(begin int64) ([]byte, error) {
	var (
		advisory         []byte
		packages, hidden int
	)

	copiedUpTo := begin

	for depth := 1; depth > 0; {
		offset := a.decoder.InputOffset()

		tok, err := a.decoder.Token()
		if err != nil {
			return nil, err
		}

		start, isStart := tok.(xml.StartElement)
		if _, isEnd := tok.(xml.EndElement); isEnd {
			depth--
		}

		if !isStart {
			continue
		}

		if start.Name.Local != "package" || a.hidesName == nil {
			depth++
			continue
		}

		if err := a.decoder.Skip(); err != nil {
			return nil, err
		}

		packages++

		if !a.hidesName(attribute(start, "name")) {
			continue
		}

		hidden++

		visible, err := a.recorder.between(copiedUpTo, offset)
		if err != nil {
			return nil, err
		}

		advisory = append(advisory, visible...)
		copiedUpTo = a.decoder.InputOffset()
	}

	if packages > 0 && hidden == packages {
		return nil, nil
	}

	rest, err := a.recorder.between(copiedUpTo, a.decoder.InputOffset())
	if err != nil {
		return nil, err
	}

	return bytes.TrimSpace(append(advisory, rest...)), nil
}

func attribute(element xml.StartElement, name string) string {
	for _, a := range element.Attr {
		if a.Name.Local == name {
			return a.Value
		}
	}

	return ""
}
