package gems

import (
	"bufio"
	"errors"
	"fmt"
	"io"
)

const (
	maxMarshalDepth  = 16
	maxMarshalString = 1 << 20
)

var errMarshal = errors.New("marshal: unsupported data")

type unlinkable struct{}

// marshalReader decodes the values of a Marshal 4.8 stream one after the other. Links to arrays are not supported.
type marshalReader struct {
	r       *bufio.Reader
	symbols []string
	objects []any
}

func (m *marshalReader) value(depth int) (any, error) {
	if depth > maxMarshalDepth {
		return nil, errMarshal
	}

	kind, err := m.r.ReadByte()
	if err != nil {
		return nil, truncated(err)
	}

	switch kind {
	case '0':
		return nil, nil
	case 'T', 'F':
		return kind == 'T', nil
	case 'i':
		return m.int()
	case ':', ';':
		symbol, err := m.symbolOf(kind)

		return Symbol(symbol), err
	case '@':
		return m.linked()
	case '"':
		return m.string()
	case 'I':
		return m.stringWithIvars(depth)
	case '[':
		return m.array(depth)
	case 'U':
		return m.userMarshal(depth)
	}

	return nil, fmt.Errorf("%w: type %q", errMarshal, kind)
}

func (m *marshalReader) linked() (any, error) {
	i, err := m.int()
	if err != nil {
		return nil, err
	}

	if i < 0 || i >= len(m.objects) {
		return nil, fmt.Errorf("%w: object link %d", errMarshal, i)
	}

	if _, ok := m.objects[i].(unlinkable); ok {
		return nil, fmt.Errorf("%w: link to an array", errMarshal)
	}

	return m.objects[i], nil
}

func (m *marshalReader) string() (string, error) {
	raw, err := m.bytes()
	if err != nil {
		return "", err
	}

	m.objects = append(m.objects, string(raw))

	return string(raw), nil
}

func (m *marshalReader) stringWithIvars(depth int) (any, error) {
	if kind, err := m.r.ReadByte(); err != nil || kind != '"' {
		return nil, fmt.Errorf("%w: instance variables of %q", errMarshal, kind)
	}

	text, err := m.string()
	if err != nil {
		return nil, err
	}

	ivars, err := m.int()
	if err != nil {
		return nil, err
	}

	for range ivars {
		if _, err := m.symbol(); err != nil {
			return nil, err
		}

		if _, err := m.value(depth + 1); err != nil {
			return nil, err
		}
	}

	return text, nil
}

func (m *marshalReader) array(depth int) (any, error) {
	m.objects = append(m.objects, unlinkable{})

	count, err := m.int()
	if err != nil {
		return nil, err
	}

	var out []any

	for range count {
		element, err := m.value(depth + 1)
		if err != nil {
			return nil, err
		}

		out = append(out, element)
	}

	return out, nil
}

func (m *marshalReader) userMarshal(depth int) (any, error) {
	at := len(m.objects)
	m.objects = append(m.objects, unlinkable{})

	class, err := m.symbol()
	if err != nil {
		return nil, err
	}

	data, err := m.value(depth + 1)
	if err != nil {
		return nil, err
	}

	object := UserMarshal{
		Class: class,
		Data:  data,
	}
	m.objects[at] = object

	return object, nil
}

func (m *marshalReader) symbol() (string, error) {
	kind, err := m.r.ReadByte()
	if err != nil {
		return "", truncated(err)
	}

	return m.symbolOf(kind)
}

func (m *marshalReader) symbolOf(kind byte) (string, error) {
	switch kind {
	case ':':
		raw, err := m.bytes()
		if err != nil {
			return "", err
		}

		m.symbols = append(m.symbols, string(raw))

		return string(raw), nil
	case ';':
		i, err := m.int()
		if err != nil {
			return "", err
		}

		if i < 0 || i >= len(m.symbols) {
			return "", fmt.Errorf("%w: symbol link %d", errMarshal, i)
		}

		return m.symbols[i], nil
	}

	return "", fmt.Errorf("%w: %q is not a symbol", errMarshal, kind)
}

func (m *marshalReader) bytes() ([]byte, error) {
	size, err := m.int()
	if err != nil {
		return nil, err
	}

	if size < 0 || size > maxMarshalString {
		return nil, fmt.Errorf("%w: a string of %d bytes", errMarshal, size)
	}

	raw := make([]byte, size)
	if _, err := io.ReadFull(m.r, raw); err != nil {
		return nil, truncated(err)
	}

	return raw, nil
}

func (m *marshalReader) int() (int, error) {
	head, _ := m.r.Peek(5)

	n, rest, err := readInt(head)
	if err != nil {
		return 0, err
	}

	_, err = m.r.Discard(len(head) - len(rest))

	return n, err
}

func truncated(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}

	return err
}
