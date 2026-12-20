package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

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
	plural := k.plural()

	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List the " + plural,
		Example: "  relic " + k.commandPath() + " list\n  relic " + k.commandPath() + " list -o json",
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
	example := "  relic " + k.commandPath() + " get " + k.exampleName()

	cmd := &cobra.Command{
		Use:     "get <" + k.nameField + ">",
		Short:   "Show " + withArticle(k.singular()),
		Example: example + "\n" + example + " -o yaml",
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

// deletion says how to delete named things of one sort.
type deletion struct {
	command, argument string
	singular, plural  string
	// consequence says what else the deletion does.
	consequence string
	example     string
	// find answers a connect.CodeNotFound error for a missing one.
	find   func(context.Context, *client, string) error
	delete func(context.Context, *client, string) error
}

func resourceDeleteCmd(g *globals, alias, consequence string) *cobra.Command {
	k := mustKind(alias)

	return deleteNamedCmd(g, deletion{
		command:     k.commandPath(),
		argument:    k.nameField,
		singular:    k.singular(),
		plural:      k.plural(),
		consequence: consequence,
		example:     k.exampleName(),
		find: func(ctx context.Context, c *client, name string) error {
			_, err := k.get(ctx, c, name)

			return err
		},
		delete: k.delete,
	})
}

// deleteNamedCmd deletes what its arguments name after asking.
func deleteNamedCmd(g *globals, d deletion) *cobra.Command {
	var yes, ignoreNotFound bool

	example := "  relic " + d.command + " delete " + d.example

	cmd := &cobra.Command{
		Use:     "delete <" + d.argument + ">...",
		Short:   "Delete " + d.plural,
		Long:    "Deletes " + d.plural + ". " + d.consequence + " It asks first (--yes does not).",
		Example: example + "\n" + example + " --yes",
		Args:    cobra.MinimumNArgs(1),
		Annotations: map[string]string{
			progressAnnotation: "off",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.dial()
			if err != nil {
				return err
			}

			doomed, err := d.findAll(cmd.Context(), c, args, ignoreNotFound)
			if err != nil || len(doomed) == 0 {
				return err
			}

			if !yes {
				question := fmt.Sprintf("This deletes %s. %s Delete? [y/N] ", strings.Join(doomed, ", "), d.consequence)
				if ok, err := confirmed(cmd, question); err != nil || !ok {
					return err
				}
			}

			deleted := terminal.Table{
				Headers: []string{
					strings.ToUpper(d.singular),
					"RESULT",
				},
			}

			for _, name := range doomed {
				if err := d.delete(cmd.Context(), c, name); err != nil {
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
	cmd.Flags().BoolVar(&ignoreNotFound, "ignore-not-found", false, "do not fail for "+d.plural+" that do not exist")

	return cmd
}

func (d deletion) findAll(ctx context.Context, c *client, names []string, ignoreNotFound bool) ([]string, error) {
	found := make([]string, 0, len(names))

	for _, name := range names {
		err := d.find(ctx, c, name)

		switch {
		case slices.Contains(found, name):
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
		return fmt.Errorf("%s %s already exists: change it with relic %s update", k.singular(), name, k.commandPath())
	case !isNotFound(err):
		return fmt.Errorf("get %s: %w", name, err)
	}

	return nil
}

type commandText struct {
	short, long, example string
}

// resourceCommands create and change the resources of a kind.
type resourceCommands[M proto.Message] struct {
	alias          string
	create, update commandText
	settings       func(*settingFlags[M])
	// blank is the resource create starts with.
	blank func(name string) M
	// complete registers what only create takes, and answers what fills in the rest of the resource; it may
	// be nil.
	complete func(*cobra.Command) func(M) error
	// next prints what to do after create; it may be nil.
	next func(*cobra.Command, *client, M) error
	// adjust changes what follows from an update; it may be nil.
	adjust func(cmd *cobra.Command, before, after M)
}

func (r resourceCommands[M]) command(verb string, text commandText) (*cobra.Command, *settingFlags[M]) {
	cmd := &cobra.Command{
		Use:     verb + " <" + mustKind(r.alias).nameField + ">",
		Short:   text.short,
		Long:    text.long,
		Example: text.example,
		Args:    cobra.ExactArgs(1),
		Annotations: map[string]string{
			progressAnnotation: "off",
		},
	}

	settings := newSettingFlags[M](cmd)
	r.settings(settings)

	return cmd, settings
}

func (r resourceCommands[M]) createCmd(g *globals) *cobra.Command {
	cmd, settings := r.command("create", r.create)
	complete := func(M) error {
		return nil
	}

	if r.complete != nil {
		complete = r.complete(cmd)
	}

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		c, err := g.dial()
		if err != nil {
			return err
		}

		if err := checkNameFree(cmd.Context(), c, r.alias, args[0]); err != nil {
			return err
		}

		m := r.blank(args[0])
		if err := errors.Join(settings.apply(m), complete(m)); err != nil {
			return err
		}

		if err := mustKind(r.alias).create(cmd.Context(), c, m); err != nil {
			return fmt.Errorf("create %s: %w", args[0], err)
		}

		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Created %s\n", args[0]); err != nil || r.next == nil {
			return err
		}

		return r.next(cmd, c, m)
	}

	return cmd
}

func (r resourceCommands[M]) updateCmd(g *globals) *cobra.Command {
	cmd, settings := r.command("update", r.update)

	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if !settings.given() {
			return fmt.Errorf("nothing to change: name at least one setting, such as --%s", settings.names[0])
		}

		return changeResource(cmd, g, r.alias, args[0], func(_ *client, m M) error {
			before, _ := proto.Clone(m).(M)
			if err := settings.apply(m); err != nil || r.adjust == nil {
				return err
			}

			r.adjust(cmd, before, m)

			return nil
		})
	}

	return cmd
}

// changeResource reads a resource, changes it and saves it; change may run more than once.
func changeResource[M proto.Message](
	cmd *cobra.Command,
	g *globals,
	alias, name string,
	change func(*client, M) error,
) error {
	c, err := g.dial()
	if err != nil {
		return err
	}

	if err := changeItem(cmd.Context(), c, alias, name, func(m M) error {
		return change(c, m)
	}); err != nil {
		return err
	}

	_, err = fmt.Fprintf(cmd.OutOrStdout(), "Updated %s\n", name)

	return err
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

func parseEnum(ed protoreflect.EnumDescriptor, text string) (protoreflect.EnumNumber, error) {
	name, _ := expandEnum(text, ed).(string)

	v := ed.Values().ByName(protoreflect.Name(name))
	if v == nil || v.Number() == 0 {
		return 0, fmt.Errorf("unknown value %q: use %s", text, strings.Join(enumNames(ed), ", "))
	}

	return v.Number(), nil
}

func parseEnums[E protoreflect.Enum](flag string, texts []string, value func(protoreflect.EnumNumber) E) ([]E, error) {
	ed := value(0).Descriptor()
	values := make([]E, 0, len(texts))

	for _, text := range texts {
		number, err := parseEnum(ed, text)
		if err != nil {
			return nil, fmt.Errorf("--%s: %w", flag, err)
		}

		values = append(values, value(number))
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

func (t *settingsTable) list(name string, values []string) {
	t.text(name, strings.Join(values, ", "))
}

func (t *settingsTable) number(name string, value int64) {
	if value != 0 {
		t.text(name, strconv.FormatInt(value, 10))
	}
}

func (t *settingsTable) choice(name string, value protoreflect.Enum) {
	t.text(name, enumText(value.Descriptor(), value.Number()))
}

func (t *settingsTable) enabled(on bool) {
	if on {
		t.text("enabled", "yes")
	} else {
		t.text("enabled", "no")
	}
}

func (t *settingsTable) duration(name string, value time.Duration) {
	if value > 0 {
		t.text(name, value.String())
	}
}
