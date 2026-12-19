package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/docker/go-units"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"relic/internal/platform/terminal"
)

func mustKind(alias string) *kind {
	k, err := kindNamed(alias)
	if err != nil {
		panic(err)
	}

	return k
}

func checkOutput(output string) error {
	if !slices.Contains([]string{
		"text",
		"json",
		"yaml",
	}, output) {
		return fmt.Errorf("unknown output %q: use text, json or yaml", output)
	}

	return nil
}

// resourceListCmd lists the resources of a kind, as table or, when table is nil, with the kind's columns.
func resourceListCmd(g *globals, alias string, table func([]proto.Message) terminal.Table) *cobra.Command {
	var output string

	k := mustKind(alias)
	singular, plural := k.aliases[0], k.aliases[1]

	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List the " + plural,
		Example: "  relic " + singular + " list\n  relic " + singular + " list -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			items, err := k.list(cmd.Context(), c)
			if err != nil {
				return fmt.Errorf("list %s: %w", plural, err)
			}

			if output == "text" && table != nil {
				return table(items).Print(cmd.OutOrStdout())
			}

			return printResources(cmd.OutOrStdout(), k, items, output, true)
		},
	}
	outputFlag(cmd, &output)

	return cmd
}

func resourceGetCmd(g *globals, alias string, details func(proto.Message) terminal.Table) *cobra.Command {
	var output string

	k := mustKind(alias)
	singular := k.aliases[0]

	cmd := &cobra.Command{
		Use:     "get <" + k.nameField + ">",
		Short:   "Show a " + singular,
		Example: "  relic " + singular + " get acme\n  relic " + singular + " get acme -o yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkOutput(output); err != nil {
				return err
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			m, err := k.get(cmd.Context(), c, args[0])
			if err != nil {
				return fmt.Errorf("get %s: %w", args[0], err)
			}

			if output == "text" {
				return details(m).Print(cmd.OutOrStdout())
			}

			return printResources(cmd.OutOrStdout(), k, []proto.Message{
				m,
			}, output, false)
		},
	}
	outputFlag(cmd, &output)

	return cmd
}

// resourceDeleteCmd deletes resources of a kind after asking; consequence says what else the deletion does.
func resourceDeleteCmd(g *globals, alias, consequence string) *cobra.Command {
	var yes, ignoreNotFound bool

	k := mustKind(alias)
	singular, plural := k.aliases[0], k.aliases[1]

	cmd := &cobra.Command{
		Use:     "delete <" + k.nameField + ">...",
		Short:   "Delete " + plural,
		Long:    "Deletes " + plural + ". " + consequence + " It asks first (--yes does not).",
		Example: "  relic " + singular + " delete acme\n  relic " + singular + " delete acme --yes",
		Args:    cobra.MinimumNArgs(1),
		Annotations: map[string]string{
			progressAnnotation: "off",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.dial()
			if err != nil {
				return err
			}

			doomed, err := findNames(cmd.Context(), c, k, args, ignoreNotFound)
			if err != nil || len(doomed) == 0 {
				return err
			}

			if !yes {
				question := fmt.Sprintf("This deletes %s. %s Delete? [y/N] ", strings.Join(doomed, ", "), consequence)
				if ok, err := confirmed(cmd, question); err != nil || !ok {
					return err
				}
			}

			deleted := terminal.Table{
				Headers: []string{
					strings.ToUpper(singular),
					"RESULT",
				},
			}

			for _, name := range doomed {
				if err := k.delete(cmd.Context(), c, name); err != nil {
					return printCompleted(cmd.OutOrStdout(), deleted, fmt.Errorf("delete %s: %w", name, err))
				}

				deleted.Rows = append(deleted.Rows, []string{
					name,
					"deleted",
				})
			}

			return printCompleted(cmd.OutOrStdout(), deleted, nil)
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask before deleting")
	cmd.Flags().BoolVar(&ignoreNotFound, "ignore-not-found", false, "do not fail for "+plural+" that do not exist")

	return cmd
}

func findNames(ctx context.Context, c *client, k *kind, names []string, ignoreNotFound bool) ([]string, error) {
	found := make([]string, 0, len(names))

	for _, name := range names {
		_, err := k.get(ctx, c, name)

		switch {
		case isNotFound(err) && ignoreNotFound:
		case err != nil:
			return nil, fmt.Errorf("get %s: %w; nothing was deleted", name, err)
		default:
			found = append(found, name)
		}
	}

	return found, nil
}

func confirmed(cmd *cobra.Command, question string) (bool, error) {
	out := cmd.ErrOrStderr()
	_, _ = fmt.Fprint(out, question)

	line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return false, errors.New("no answer on stdin; pass --yes")
	}

	answer := strings.ToLower(strings.TrimSpace(line))
	if answer != "y" && answer != "yes" {
		_, _ = fmt.Fprintln(out, "Nothing was deleted.")

		return false, nil
	}

	return true, nil
}

// checkNameFree refuses a name that a resource of the kind has, so that create never changes one.
func checkNameFree(ctx context.Context, c *client, alias, name string) error {
	k := mustKind(alias)

	_, err := k.get(ctx, c, name)

	switch {
	case err == nil:
		return fmt.Errorf("%s %s already exists: change it with relic %s update", alias, name, alias)
	case !isNotFound(err):
		return fmt.Errorf("get %s: %w", name, err)
	}

	return nil
}

func getResource[M proto.Message](ctx context.Context, c *client, alias, name string) (M, error) {
	var none M

	m, err := mustKind(alias).get(ctx, c, name)
	if err != nil {
		return none, fmt.Errorf("get %s: %w", name, err)
	}

	typed, ok := m.(M)
	if !ok {
		return none, fmt.Errorf("get %s: unexpected %T", name, m)
	}

	return typed, nil
}

func anyFlagGiven(cmd *cobra.Command, names ...string) bool {
	given := false

	cmd.Flags().Visit(func(f *pflag.Flag) {
		given = given || slices.Contains(names, f.Name)
	})

	return given
}

func enumNames(ed protoreflect.EnumDescriptor) []string {
	names := make([]string, 0, ed.Values().Len())

	for i := range ed.Values().Len() {
		if name := enumText(ed, ed.Values().Get(i).Number()); name != "" {
			names = append(names, name)
		}
	}

	return names
}

func parseEnums[E protoreflect.Enum](flag string, texts []string, value func(protoreflect.EnumNumber) E) ([]E, error) {
	ed := value(0).Descriptor()
	values := make([]E, 0, len(texts))

	for _, text := range texts {
		name, _ := expandEnum(text, ed).(string)

		v := ed.Values().ByName(protoreflect.Name(name))
		if v == nil || v.Number() == 0 {
			return nil, fmt.Errorf("--%s: unknown value %q: use %s", flag, text, strings.Join(enumNames(ed), ", "))
		}

		values = append(values, value(v.Number()))
	}

	return values, nil
}

type settingsTable struct {
	terminal.Table
}

func newSettingsTable() *settingsTable {
	return &settingsTable{
		Table: terminal.Table{
			Headers: []string{
				"SETTING",
				"VALUE",
			},
		},
	}
}

func (t *settingsTable) text(name, value string) {
	if value != "" {
		t.Rows = append(t.Rows, []string{
			name,
			tableCell(value),
		})
	}
}

func (t *settingsTable) flag(name string, on bool) {
	if on {
		t.text(name, "yes")
	}
}

func (t *settingsTable) size(name string, bytes int64) {
	if bytes > 0 {
		t.text(name, units.BytesSize(float64(bytes)))
	}
}
