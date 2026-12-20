package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// settingFlags are flags that each set one field of an M; only the flags given change it.
type settingFlags[M any] struct {
	cmd   *cobra.Command
	names []string
	set   map[string]func(M) error
}

func newSettingFlags[M any](cmd *cobra.Command) *settingFlags[M] {
	return &settingFlags[M]{
		cmd: cmd,
		set: map[string]func(M) error{},
	}
}

func (s *settingFlags[M]) add(name string, set func(M) error) {
	s.names = append(s.names, name)
	s.set[name] = set
}

// bind makes the flag set the field; field answers nil for an identity provider with the other protocol.
func (s *settingFlags[M]) bind[T any](name string, value *T, field func(M) *T) {
	s.add(name, func(m M) error {
		target := field(m)
		if target == nil {
			return errOtherProtocol
		}

		*target = *value

		return nil
	})
}

func (s *settingFlags[M]) text(name, usage string, field func(M) *string) {
	s.bind(name, s.cmd.Flags().String(name, "", usage), field)
}

func (s *settingFlags[M]) list(name, usage string, field func(M) *[]string) {
	s.bind(name, s.cmd.Flags().StringSlice(name, nil, usage), field)
}

func (s *settingFlags[M]) flag(name, usage string, field func(M) *bool) {
	s.bind(name, s.cmd.Flags().Bool(name, false, usage), field)
}

func (s *settingFlags[M]) number(name, usage string, field func(M) *int32) {
	s.bind(name, s.cmd.Flags().Int32(name, 0, usage), field)
}

// parsed registers a flag whose text parse turns into a change of the M.
func (s *settingFlags[M]) parsed(name, usage string, parse func(M, string) error) {
	text := s.cmd.Flags().String(name, "", usage)

	s.add(name, func(m M) error {
		return parse(m, *text)
	})
}

func (s *settingFlags[M]) size(name, usage string, field func(M) *int64) {
	s.parsed(name, usage, func(m M, text string) (err error) {
		*field(m), err = parseSize(text)

		return err
	})
}

// choice registers a flag that takes the values of an enum; an empty value clears the field.
func (s *settingFlags[M]) choice[E protoreflect.Enum](name, usage string, field func(M) *E) {
	var none E

	s.parsed(name, usage, func(m M, text string) error {
		if text == "" {
			*field(m) = none

			return nil
		}

		number, err := parseEnum(none.Descriptor(), text)
		if err != nil {
			return err
		}

		*field(m), _ = none.Type().New(number).(E)

		return nil
	})
	completeEnum(s.cmd, name, none.Descriptor())
}

// disabled registers --disabled, which turns the enabled field off.
func (s *settingFlags[M]) disabled(usage string, enabled func(M) *bool) {
	off := s.cmd.Flags().Bool("disabled", false, usage)

	s.add("disabled", func(m M) error {
		*enabled(m) = !*off

		return nil
	})
}

// secret registers a flag that reads the field from standard input.
func (s *settingFlags[M]) secret(name, usage string, field func(M) *string) {
	given := s.cmd.Flags().Bool(name, false, usage)
	read := sync.OnceValues(func() (string, error) {
		return readPassword(s.cmd, true)
	})

	s.add(name, func(m M) error {
		target := field(m)

		switch {
		case !*given:
			return nil
		case target == nil:
			return errOtherProtocol
		}

		value, err := read()
		*target = value

		return err
	})
}

// file registers a flag that reads the field from a file; - is standard input and an empty value clears it.
func (s *settingFlags[M]) file(name, usage string, field func(M) *string) {
	var (
		content []byte
		read    bool
	)

	s.parsed(name, usage, func(m M, path string) (err error) {
		target := field(m)

		switch {
		case target == nil:
			return errOtherProtocol
		case path == "":
			*target = ""

			return nil
		}

		if !read {
			if content, err = readFileOrStdin(s.cmd, path); err != nil {
				return err
			}

			read = true
		}

		*target = string(content)

		return nil
	})
	_ = s.cmd.MarkFlagFilename(name)
}

func (s *settingFlags[M]) given() bool {
	return anyFlagGiven(s.cmd, s.names...)
}

func (s *settingFlags[M]) apply(m M) error {
	var errs []error

	s.cmd.Flags().Visit(func(f *pflag.Flag) {
		set, ok := s.set[f.Name]
		if !ok {
			return
		}

		if err := set(m); err != nil {
			errs = append(errs, fmt.Errorf("--%s: %w", f.Name, err))
		}
	})

	return errors.Join(errs...)
}

func readFileOrStdin(cmd *cobra.Command, path string) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(cmd.InOrStdin())
	}

	return os.ReadFile(path) //nolint:gosec // the file the user names
}

// askSecret asks for a secret on the terminal unless the flag that reads it from standard input was given.
func askSecret(cmd *cobra.Command, flag, prompt string, secret *string) error {
	if cmd.Flags().Changed(flag) {
		return nil
	}

	f, ok := cmd.InOrStdin().(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return fmt.Errorf("standard input is not a terminal: use --%s", flag)
	}

	answers, err := askPasswords(cmd, prompt)
	if err != nil {
		return err
	}

	*secret = answers[0]

	return nil
}
