package gems

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // Bundler checks the compact index by MD5
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"relic/internal/artifacts/repository"
	"relic/internal/platform/objectstore"
)

const (
	maxIndexHeaderBytes = 4 << 10
	maxIndexLayouts     = 1000
)

var errInvalidOffset = errors.New("gems: invalid offset")

// IndexFile is a compact index file, versions or info/<gem>, with the digests clients check it by.
type IndexFile struct {
	MD5    []byte
	SHA256 []byte

	repos *repository.Service
	parts []indexPart
}

// NewIndexFile returns the index file with the content text.
func NewIndexFile(text []byte) IndexFile {
	md5Sum := md5.Sum(text) //nolint:gosec // Bundler checks the compact index by MD5
	sha256Sum := sha256.Sum256(text)

	return IndexFile{
		MD5:    md5Sum[:],
		SHA256: sha256Sum[:],
		parts: []indexPart{
			textPart(text),
		},
	}
}

// Reader returns the content of f, read from storage with ctx.
func (f IndexFile) Reader(ctx context.Context) io.ReadSeekCloser {
	r := &indexReader{
		ctx:   ctx,
		repos: f.repos,
		parts: f.parts,
	}
	for _, p := range f.parts {
		r.size += p.size
	}

	return r
}

type indexPart struct {
	text   []byte
	stored repository.Item
	start  int64
	size   int64
}

func textPart(text []byte) indexPart {
	return indexPart{
		text: text,
		size: int64(len(text)),
	}
}

func storedPart(item repository.Item) indexPart {
	return indexPart{
		stored: item,
		size:   item.Size,
	}
}

func (p indexPart) split(at int64) (before, after indexPart) {
	before, after = p, p
	before.size = at
	after.start += at
	after.size -= at

	return before, after
}

func (p indexPart) digest() string {
	if p.stored.Checksums.SHA256 != "" {
		return p.stored.Checksums.SHA256
	}

	sum := sha256.Sum256(p.text)

	return hex.EncodeToString(sum[:])
}

func (p indexPart) open(ctx context.Context, repos *repository.Service, offset int64) (io.ReadCloser, error) {
	if p.stored.Checksums.SHA256 == "" {
		return io.NopCloser(bytes.NewReader(p.text[p.start+offset : p.start+p.size])), nil
	}

	return repos.Open(ctx, p.stored, &objectstore.Range{
		Start: p.start + offset,
		End:   p.start + p.size - 1,
	})
}

type indexReader struct {
	ctx    context.Context //nolint:containedctx // lives for one request
	repos  *repository.Service
	parts  []indexPart
	size   int64
	offset int64

	current    io.ReadCloser
	currentEnd int64
}

func (r *indexReader) Read(p []byte) (int, error) {
	for {
		if r.offset >= r.size {
			return 0, io.EOF
		}

		if r.current == nil {
			if err := r.openCurrent(); err != nil {
				return 0, err
			}
		}

		n, err := r.current.Read(p)
		r.offset += int64(n)

		if !errors.Is(err, io.EOF) {
			return n, err
		}

		if r.offset < r.currentEnd {
			return n, io.ErrUnexpectedEOF
		}

		if err := r.Close(); err != nil || n > 0 {
			return n, err
		}
	}
}

func (r *indexReader) openCurrent() error {
	var start int64

	for _, p := range r.parts {
		end := start + p.size
		if r.offset < end {
			current, err := p.open(r.ctx, r.repos, r.offset-start)
			if err != nil {
				return err
			}

			r.current, r.currentEnd = current, end

			return nil
		}

		start = end
	}

	return io.EOF
}

func (r *indexReader) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		offset += r.offset
	case io.SeekEnd:
		offset += r.size
	}

	if offset < 0 {
		return 0, errInvalidOffset
	}

	if offset != r.offset {
		if err := r.Close(); err != nil {
			return 0, err
		}
	}

	r.offset = offset

	return offset, nil
}

func (r *indexReader) Close() error {
	if r.current == nil {
		return nil
	}

	err := r.current.Close()
	r.current = nil

	return err
}

type indexLayout struct {
	headerSize int64
	terminated bool
	md5        []byte
	sha256     []byte
}

func (s *Service) mergedVersions(
	ctx context.Context,
	upstream indexPart,
	ahead, after []byte,
) (IndexFile, error) {
	key := upstream.digest() + textPart(ahead).digest() + textPart(after).digest()

	s.mu.Lock()
	layout, known := s.layouts[key]
	s.mu.Unlock()

	if !known {
		var err error
		if layout, err = s.upstreamLayout(ctx, upstream); err != nil {
			return IndexFile{}, err
		}
	}

	header, lines := upstream.split(layout.headerSize)
	file := IndexFile{
		repos: s.repos,
		parts: []indexPart{
			header,
			textPart(ahead),
			lines,
		},
	}

	if !layout.terminated {
		file.parts = append(file.parts, textPart([]byte("\n")))
	}

	file.parts = append(file.parts, textPart(after))

	if !known {
		md5Sum, sha256Sum := md5.New(), sha256.New() //nolint:gosec // Bundler checks the compact index by MD5

		content := file.Reader(ctx)

		_, err := io.Copy(io.MultiWriter(md5Sum, sha256Sum), content)
		if err := errors.Join(err, content.Close()); err != nil {
			return IndexFile{}, fmt.Errorf("read the versions file: %w", err)
		}

		layout.md5, layout.sha256 = md5Sum.Sum(nil), sha256Sum.Sum(nil)

		s.mu.Lock()
		if len(s.layouts) >= maxIndexLayouts {
			clear(s.layouts)
		}

		s.layouts[key] = layout
		s.mu.Unlock()
	}

	file.MD5, file.SHA256 = layout.md5, layout.sha256

	return file, nil
}

func (s *Service) upstreamLayout(ctx context.Context, upstream indexPart) (indexLayout, error) {
	if upstream.size == 0 {
		return indexLayout{
			terminated: true,
		}, nil
	}

	head, _ := upstream.split(min(upstream.size, maxIndexHeaderBytes))

	start, err := s.readPart(ctx, head)
	if err != nil {
		return indexLayout{}, err
	}

	_, tail := upstream.split(upstream.size - 1)

	last, err := s.readPart(ctx, tail)
	if err != nil {
		return indexLayout{}, err
	}

	layout := indexLayout{
		terminated: bytes.Equal(last, []byte("\n")),
	}

	const separator = "\n---\n"
	if at := bytes.Index(append([]byte("\n"), start...), []byte(separator)); at >= 0 {
		layout.headerSize = int64(at + len(separator) - 1)
	}

	return layout, nil
}

func (s *Service) readPart(ctx context.Context, p indexPart) ([]byte, error) {
	rc, err := p.open(ctx, s.repos, 0)
	if err != nil {
		return nil, err
	}

	defer func() {
		_ = rc.Close()
	}()

	return io.ReadAll(rc)
}
