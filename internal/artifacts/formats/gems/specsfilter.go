package gems

import (
	"bufio"
	"errors"
	"fmt"
	"io"
)

type keptEntries struct {
	entries *marshalReader
	left    int
	hides   func(name string) bool
	encoded *encoder
}

func newKeptEntries(entries *bufio.Reader, count int, hides func(name string) bool) *keptEntries {
	return &keptEntries{
		entries: &marshalReader{
			r: entries,
			objects: []any{
				unlinkable{},
			},
		},
		left:  count,
		hides: hides,
		encoded: &encoder{
			symbols: map[string]int{},
		},
	}
}

func (k *keptEntries) next() ([]any, error) {
	for k.left > 0 {
		k.left--

		value, err := k.entries.value(0)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidIndex, err)
		}

		entry, _ := value.([]any)
		if len(entry) == 0 {
			return nil, fmt.Errorf("%w: an entry is not an array", ErrInvalidIndex)
		}

		name, ok := entry[0].(string)
		if !ok {
			return nil, fmt.Errorf("%w: an entry has no name", ErrInvalidIndex)
		}

		if !k.hides(name) {
			return entry, nil
		}
	}

	return nil, io.EOF
}

func (k *keptEntries) count() (int, error) {
	for kept := 0; ; kept++ {
		if _, err := k.next(); errors.Is(err, io.EOF) {
			return kept, nil
		} else if err != nil {
			return 0, err
		}
	}
}

// Read implements io.Reader over the encoded entries.
func (k *keptEntries) Read(p []byte) (int, error) {
	if k.encoded.buf.Len() == 0 {
		entry, err := k.next()
		if err != nil {
			return 0, err
		}

		k.encoded.value(entry)
	}

	return k.encoded.buf.Read(p)
}
