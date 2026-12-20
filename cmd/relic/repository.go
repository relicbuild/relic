package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/docker/go-units"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

var publicRegistries = map[relicv1.Format]string{
	relicv1.Format_FORMAT_ALPINE:      "https://dl-cdn.alpinelinux.org/alpine",
	relicv1.Format_FORMAT_CARGO:       "https://index.crates.io",
	relicv1.Format_FORMAT_CONAN:       "https://center2.conan.io",
	relicv1.Format_FORMAT_DEBIAN:      "https://deb.debian.org/debian",
	relicv1.Format_FORMAT_DOCKER:      "https://registry-1.docker.io",
	relicv1.Format_FORMAT_GOMOD:       "https://proxy.golang.org",
	relicv1.Format_FORMAT_GRADLE:      "https://repo1.maven.org/maven2",
	relicv1.Format_FORMAT_HUGGINGFACE: "https://huggingface.co",
	relicv1.Format_FORMAT_MAVEN:       "https://repo1.maven.org/maven2",
	relicv1.Format_FORMAT_NPM:         "https://registry.npmjs.org",
	relicv1.Format_FORMAT_NUGET:       "https://www.nuget.org",
	relicv1.Format_FORMAT_PYPI:        "https://files.pythonhosted.org",
	relicv1.Format_FORMAT_RUBYGEMS:    "https://rubygems.org",
}

const (
	classLocal   = relicv1.RepositoryClass_REPOSITORY_CLASS_LOCAL
	classRemote  = relicv1.RepositoryClass_REPOSITORY_CLASS_REMOTE
	classVirtual = relicv1.RepositoryClass_REPOSITORY_CLASS_VIRTUAL
)

var repositoryClassNames = []string{
	"local",
	"remote",
	"virtual",
}

func repositoryCreateCmd(g *globals) *cobra.Command {
	var (
		format                 string
		local, remote, virtual bool
		printOnly              bool
	)

	settings := repositorySettings{}

	cmd := &cobra.Command{
		Use:   "create <name>",
		Short: "Create a local, remote and virtual repository, or one of them",
		Long: "Creates three repositories:\n" +
			"  <name>-local   a local one, for your own packages\n" +
			"  <name>-remote  a remote one, for copies from the format's public registry, or from --url\n" +
			"  <name>         a virtual one, which joins both behind one address\n" +
			"With --local, --remote or --virtual it creates only that one, named <name>. The format is <name> when " +
			"that is a format.\n" +
			"--print writes the YAML that relic apply creates them from.",
		Example: "  relic repository create npm\n" +
			"  relic repository create team-python --format pypi\n" +
			"  relic repository create libs --format maven --local --max-storage 50GiB\n" +
			"  relic repository create npm --print >npm.yaml",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			f, err := chosenFormat(args[0], format)
			if err != nil {
				return err
			}

			class := relicv1.RepositoryClass_REPOSITORY_CLASS_UNSPECIFIED

			switch {
			case local:
				class = classLocal
			case remote:
				class = classRemote
			case virtual:
				class = classVirtual
			}

			repositories, err := newRepositories(args[0], f, class, settings.url)
			if err != nil {
				return err
			}

			if err := settings.apply(cmd, repositories...); err != nil {
				return err
			}

			if printOnly {
				return printRepositories(cmd.OutOrStdout(), repositories, "yaml", true)
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			if err := createRepositories(cmd.Context(), g, c, cmd.OutOrStdout(), repositories); err != nil {
				return err
			}

			if client := packageClient(f); client != "" && class != classLocal {
				_, err = fmt.Fprintf(
					cmd.OutOrStdout(),
					"\nConnect a package manager:\n  relic package setup %s %s --write\n",
					client,
					args[0],
				)
			}

			return err
		},
	}
	cmd.Flags().StringVar(&format, "format", "", "the kind of packages, such as npm, maven, docker or generic")
	cmd.Flags().BoolVar(&local, "local", false, "create one repository, for your own packages")
	cmd.Flags().BoolVar(&remote, "remote", false, "create one repository, for copies from another registry")
	cmd.Flags().BoolVar(&virtual, "virtual", false, "create one repository, joining the --members")
	cmd.Flags().BoolVar(&printOnly, "print", false, "print the YAML for relic apply instead of creating anything")
	cmd.MarkFlagsMutuallyExclusive("local", "remote", "virtual")
	settings.register(cmd)
	cmd.MarkFlagsMutuallyExclusive("print", "password-stdin")
	completeFormats(cmd)

	return cmd
}

func repositoryUpdateCmd(g *globals) *cobra.Command {
	settings := repositorySettings{}

	cmd := &cobra.Command{
		Use:   "update <name>",
		Short: "Change settings of a repository",
		Long: "Changes the settings you name and keeps the others. --members and --local-only replace the whole list; " +
			"an empty value clears a setting. A repository's name, class and format cannot change.",
		Example: "  relic repository update npm-local --max-storage 100GiB --immutable\n" +
			"  relic repository update npm-remote --cooldown-days 7 --quarantine\n" +
			"  relic repository update npm --members npm-local,npm-remote --deploy-to npm-local",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !settings.given(cmd) {
				return errors.New("nothing to change: name at least one setting, such as --description")
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			if err := changeItem(cmd.Context(), c, "repository", args[0], func(r *relicv1.Repository) error {
				return settings.apply(cmd, r)
			}); err != nil {
				return err
			}

			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Updated %s\n", args[0])

			return err
		},
	}
	settings.register(cmd)

	return cmd
}

func repositoryListCmd(g *globals) *cobra.Command {
	var class, format, output string

	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List the repositories you may read",
		Example: "  relic repository list\n  relic repository list --class remote --format npm",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			request := &relicv1.ListRepositoriesRequest{}

			if class != "" {
				value, _ := expandEnum(class, classLocal.Descriptor()).(string)

				request.Class = relicv1.RepositoryClass(relicv1.RepositoryClass_value[value])
				if request.GetClass() == relicv1.RepositoryClass_REPOSITORY_CLASS_UNSPECIFIED {
					return fmt.Errorf("unknown class %q: use %s", class, strings.Join(repositoryClassNames, ", "))
				}
			}

			if format != "" {
				f, err := parseFormat(format)
				if err != nil {
					return err
				}

				request.Format = f
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			res, err := c.repositories.ListRepositories(cmd.Context(), request)
			if err != nil {
				return fmt.Errorf("list repositories: %w", err)
			}

			return printRepositories(cmd.OutOrStdout(), res.GetRepositories(), output, true)
		},
	}
	cmd.Flags().StringVar(&class, "class", "", "only local, remote or virtual repositories")
	cmd.Flags().StringVar(&format, "format", "", "only repositories of this format")
	_ = cmd.RegisterFlagCompletionFunc(
		"class",
		cobra.FixedCompletions(repositoryClassNames, cobra.ShellCompDirectiveNoFileComp),
	)

	outputFlag(cmd, &output)
	completeFormats(cmd)

	return cmd
}

func repositoryGetCmd(g *globals) *cobra.Command {
	var output string

	cmd := &cobra.Command{
		Use:     "get <name>",
		Short:   "Show a repository and its settings",
		Example: "  relic repository get npm\n  relic repository get npm -o yaml >npm.yaml",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.dial()
			if err != nil {
				return err
			}

			res, err := c.repositories.GetRepository(cmd.Context(), &relicv1.GetRepositoryRequest{
				Name: args[0],
			})
			if err != nil {
				return fmt.Errorf("get %s: %w", args[0], err)
			}

			if output == "text" {
				return repositoryDetails(res.GetRepository()).Print(cmd.OutOrStdout())
			}

			return printRepositories(cmd.OutOrStdout(), []*relicv1.Repository{
				res.GetRepository(),
			}, output, false)
		},
	}
	outputFlag(cmd, &output)

	return cmd
}

func repositoryDeleteCmd(g *globals) *cobra.Command {
	var yes, ignoreNotFound bool

	cmd := &cobra.Command{
		Use:   "delete <name>...",
		Short: "Delete repositories and their files",
		Long: "Deletes repositories with all their files, for good: the files do not go to the trash. Virtual " +
			"repositories lose the deleted ones as members and keep the others. It shows what it will delete and " +
			"asks first (--yes does not).",
		Example: "  relic repository delete libs-old\n  relic repository delete npm npm-local npm-remote --yes",
		Args:    cobra.MinimumNArgs(1),
		Annotations: map[string]string{
			progressAnnotation: "off",
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.dial()
			if err != nil {
				return err
			}

			doomed, err := findRepositories(cmd.Context(), c, args, ignoreNotFound)
			if err != nil || len(doomed) == 0 {
				return err
			}

			if !yes {
				if ok, err := confirmDeletion(cmd, doomed); err != nil || !ok {
					return err
				}
			}

			deleted := terminal.Table{
				Headers: []string{
					"REPOSITORY",
					"RESULT",
				},
			}

			for _, r := range doomed {
				if _, err := c.repositories.DeleteRepository(cmd.Context(), &relicv1.DeleteRepositoryRequest{
					Name: r.GetName(),
				}); err != nil {
					return printCompleted(cmd.OutOrStdout(), deleted, fmt.Errorf("delete %s: %w", r.GetName(), err))
				}

				deleted.Rows = append(deleted.Rows, []string{
					r.GetName(),
					"deleted",
				})
			}

			return printCompleted(cmd.OutOrStdout(), deleted, nil)
		},
	}
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "do not ask before deleting")
	cmd.Flags().BoolVar(&ignoreNotFound, "ignore-not-found", false, "do not fail for repositories that do not exist")

	return cmd
}

func chosenFormat(name, format string) (relicv1.Format, error) {
	if format != "" {
		return parseFormat(format)
	}

	f, err := parseFormat(name)
	if err != nil {
		return 0, fmt.Errorf("say what %s holds with --format, such as npm, maven, docker or generic", name)
	}

	return f, nil
}

func parseFormat(s string) (relicv1.Format, error) {
	value, _ := expandEnum(s, relicv1.Format(0).Descriptor()).(string)

	f := relicv1.Format(relicv1.Format_value[value])
	if f == relicv1.Format_FORMAT_UNSPECIFIED {
		return 0, fmt.Errorf("unknown format %q: use one of %s", s, strings.Join(formatNames(), ", "))
	}

	return f, nil
}

func formatNames() []string {
	names := make([]string, 0, len(relicv1.Format_name))

	for _, n := range slices.Sorted(maps.Keys(relicv1.Format_name)) {
		switch f := relicv1.Format(n); f {
		case relicv1.Format_FORMAT_UNSPECIFIED,
			relicv1.Format_FORMAT_BUILD,
			relicv1.Format_FORMAT_RELEASE,
			relicv1.Format_FORMAT_EVIDENCE:
		default:
			names = append(names, formatName(f))
		}
	}

	return names
}

func completeFormats(cmd *cobra.Command) {
	_ = cmd.RegisterFlagCompletionFunc(
		"format",
		cobra.FixedCompletions(formatNames(), cobra.ShellCompDirectiveNoFileComp),
	)
}

// newRepositories are the repositories create makes: one of the given class, or without a class the three
// a package manager needs, members first.
func newRepositories(
	name string,
	format relicv1.Format,
	class relicv1.RepositoryClass,
	upstream string,
) ([]*relicv1.Repository, error) {
	if upstream == "" {
		upstream = publicRegistries[format]
	}

	if upstream == "" && class != classLocal && class != classVirtual {
		return nil, fmt.Errorf(
			"%s has no public registry relic knows: name the one to copy from with --url, "+
				"or create a repository for your own files with --local",
			formatName(format),
		)
	}

	local := &relicv1.Repository{
		Name:   name,
		Class:  classLocal,
		Format: format,
	}
	remote := &relicv1.Repository{
		Name:   name,
		Class:  classRemote,
		Format: format,
		Remote: &relicv1.RemoteRepositorySettings{
			Url: upstream,
		},
	}
	virtual := &relicv1.Repository{
		Name:    name,
		Class:   classVirtual,
		Format:  format,
		Virtual: &relicv1.VirtualRepositorySettings{},
	}

	switch class {
	case classLocal:
		return []*relicv1.Repository{
			local,
		}, nil
	case classRemote:
		return []*relicv1.Repository{
			remote,
		}, nil
	case classVirtual:
		return []*relicv1.Repository{
			virtual,
		}, nil
	default:
		local.Name, remote.Name = name+"-local", name+"-remote"
		virtual.Virtual.Members = []string{
			local.GetName(),
			remote.GetName(),
		}
		virtual.Virtual.DeployTo = local.GetName()

		return []*relicv1.Repository{
			local,
			remote,
			virtual,
		}, nil
	}
}

// createRepositories creates all of repositories or, when one exists already, none.
func createRepositories(
	ctx context.Context,
	g *globals,
	c *client,
	out io.Writer,
	repositories []*relicv1.Repository,
) error {
	for _, r := range repositories {
		_, err := c.repositories.GetRepository(ctx, &relicv1.GetRepositoryRequest{
			Name: r.GetName(),
		})

		switch {
		case err == nil:
			return fmt.Errorf("%s already exists; nothing was created", r.GetName())
		case !isNotFound(err):
			return fmt.Errorf("get %s: %w", r.GetName(), err)
		}
	}

	created := terminal.Table{
		Headers: []string{
			"CREATED",
			"CLASS",
			"WHAT IT IS FOR",
		},
	}

	for _, r := range repositories {
		g.progress.describe("Creating " + r.GetName())

		if _, err := c.repositories.CreateRepository(ctx, &relicv1.CreateRepositoryRequest{
			Repository: r,
		}); err != nil {
			return printCompleted(out, created, fmt.Errorf("create %s: %w", r.GetName(), err))
		}

		created.Rows = append(created.Rows, []string{
			r.GetName(),
			enumText(r.GetClass().Descriptor(), r.GetClass().Number()),
			repositoryPurpose(r),
		})
	}

	return printCompleted(out, created, nil)
}

func repositoryPurpose(r *relicv1.Repository) string {
	switch r.GetClass() {
	case classRemote:
		return "copies from " + r.GetRemote().GetUrl()
	case classVirtual:
		return "one address for " + strings.Join(r.GetVirtual().GetMembers(), " and ")
	default:
		return "your own packages"
	}
}

func packageClient(format relicv1.Format) string {
	if client, ok := setupClients[formatName(format)]; ok && slices.Contains(client.formats, format) {
		return formatName(format)
	}

	for _, name := range slices.Sorted(maps.Keys(setupClients)) {
		if slices.Contains(setupClients[name].formats, format) {
			return name
		}
	}

	return ""
}

func findRepositories(
	ctx context.Context,
	c *client,
	names []string,
	ignoreNotFound bool,
) ([]*relicv1.Repository, error) {
	found := make([]*relicv1.Repository, 0, len(names))

	for _, name := range names {
		res, err := c.repositories.GetRepository(ctx, &relicv1.GetRepositoryRequest{
			Name: name,
		})

		switch {
		case isNotFound(err) && ignoreNotFound:
		case err != nil:
			return nil, fmt.Errorf("get %s: %w; nothing was deleted", name, err)
		default:
			found = append(found, res.GetRepository())
		}
	}

	return found, nil
}

func confirmDeletion(cmd *cobra.Command, doomed []*relicv1.Repository) (bool, error) {
	table := terminal.Table{
		Headers: []string{
			"REPOSITORY",
			"CLASS",
			"FILES",
		},
	}

	for _, r := range doomed {
		files := units.BytesSize(float64(r.GetUsedBytes()))
		if r.GetClass() == classVirtual {
			files = "none of its own"
		}

		table.Rows = append(table.Rows, []string{
			r.GetName(),
			enumText(r.GetClass().Descriptor(), r.GetClass().Number()),
			files,
		})
	}

	out := cmd.ErrOrStderr()
	if err := table.Print(out); err != nil {
		return false, err
	}

	return confirmed(cmd, "\nThe files are deleted for good; they do not go to the trash. Delete? [y/N] ")
}

func printRepositories(w io.Writer, repositories []*relicv1.Repository, output string, list bool) error {
	if err := checkOutput(output); err != nil {
		return err
	}

	k, err := kindNamed("repository")
	if err != nil {
		return err
	}

	items := make([]proto.Message, 0, len(repositories))
	for _, r := range repositories {
		items = append(items, r)
	}

	return printResources(w, k, items, output, list)
}

func repositoryDetails(r *relicv1.Repository) terminal.Table {
	table := newSettingsTable()

	table.text("name", r.GetName())
	table.text("class", enumText(r.GetClass().Descriptor(), r.GetClass().Number()))
	table.text("format", formatName(r.GetFormat()))
	table.text("project", r.GetProject())
	table.text("description", r.GetDescription())
	table.text("url", r.GetRemote().GetUrl())
	table.text("username", r.GetRemote().GetUsername())
	table.flag("offline", r.GetRemote().GetOffline())

	if days := r.GetRemote().GetCooldownDays(); days > 0 {
		table.text("cooldown days", fmt.Sprint(days))
	}

	table.flag("quarantine", r.GetRemote().GetQuarantine())
	table.text("members", strings.Join(r.GetVirtual().GetMembers(), ", "))
	table.text("deploy to", r.GetVirtual().GetDeployTo())
	table.text("local only", strings.Join(r.GetVirtual().GetLocalOnlyPatterns(), ", "))
	table.flag("immutable", r.GetImmutable())
	table.size("max upload size", r.GetMaxUploadSize())
	table.size("max storage", r.GetMaxStorage())
	table.list("environments", r.GetEnvironments())
	table.text("signing key", r.GetSigningKey())
	table.text("secondary signing key", r.GetSecondarySigningKey())
	table.number("metadata depth", int64(r.GetMetadataDepth()))
	table.list("architectures", r.GetArchitectures())
	table.text("index url", r.GetRemote().GetIndexUrl())
	table.flag("disable cache", r.GetRemote().GetDisableCache())
	table.duration("cache period", time.Duration(r.GetRemote().GetCachePeriodSeconds())*time.Second)
	table.duration("timeout", time.Duration(r.GetRemote().GetTimeoutMilliseconds())*time.Millisecond)

	if remote := r.GetRemote(); remote != nil && remote.MissedRetrievalCachePeriodSeconds != nil {
		missed := time.Duration(remote.GetMissedRetrievalCachePeriodSeconds()) * time.Second
		table.text("missed retrieval cache period", missed.String())
	}

	table.text("notes", r.GetNotes())

	if r.GetClass() != classVirtual {
		table.text("used", units.BytesSize(float64(r.GetUsedBytes())))
	}

	return table.Table
}

// repositorySettings are the settings create and update take as flags.
type repositorySettings struct {
	description, project       string
	maxUploadSize, maxStorage  string
	immutable                  bool
	url, username              string
	passwordStdin              bool
	offline, quarantine        bool
	cooldownDays               int32
	members, localOnlyPatterns []string
	deployTo                   string
	notes                      string
	environments               []string
	signingKey                 string
	secondarySigningKey        string
	metadataDepth              int32
	architectures              []string
	indexURL                   string
	disableCache               bool
	cachePeriod, timeout       time.Duration
	missedRetrievalCachePeriod time.Duration
}

func (s *repositorySettings) register(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&s.description, "description", "", "what the repository is for")
	f.StringVar(&s.project, "project", "", "the project it belongs to")
	f.StringVar(&s.maxUploadSize, "max-upload-size", "", "local: the largest file, such as 500MiB; 0 for no limit")
	f.StringVar(&s.maxStorage, "max-storage", "", "local: the most its files may take, such as 50GiB; 0 for no limit")
	f.BoolVar(&s.immutable, "immutable", false, "local: refuse replacing a file with other content")
	f.StringVar(&s.url, "url", "", "remote: the registry to copy from")
	f.StringVar(&s.username, "username", "", "remote: the user name at that registry")
	f.BoolVar(
		&s.passwordStdin,
		"password-stdin",
		false,
		"remote: read the password for that registry from standard input",
	)
	f.BoolVar(&s.offline, "offline", false, "remote: serve only what it already holds")
	f.BoolVar(&s.quarantine, "quarantine", false, "remote: hold what it copies until Relic Scan finds it not malicious")
	f.Int32Var(&s.cooldownDays, "cooldown-days", 0, "remote: leave out versions published in the last days (npm, PyPI)")
	f.StringSliceVar(&s.members, "members", nil, "virtual: the repositories it joins, in order")
	f.StringVar(&s.deployTo, "deploy-to", "", "virtual: the member that receives uploads")
	f.StringSliceVar(
		&s.localOnlyPatterns,
		"local-only",
		nil,
		"virtual: names only local members may answer, such as @acme/*",
	)
	f.StringVar(&s.notes, "notes", "", "notes for administrators")
	f.StringSliceVar(&s.environments, "environments", nil, "the environments releases are promoted to through it")
	f.StringVar(&s.signingKey, "signing-key", "", "the key that signs its package lists (Debian, RPM, Alpine)")
	f.StringVar(
		&s.secondarySigningKey,
		"secondary-signing-key",
		"",
		"a second key, for clients that must trust a new key before you change it",
	)
	f.Int32Var(&s.metadataDepth, "metadata-depth", 0, "local: how many folders down the package lists are (RPM)")
	f.StringSliceVar(&s.architectures, "architectures", nil, "virtual: the architectures it lists (Debian)")
	f.StringVar(&s.indexURL, "index-url", "", "remote: the registry's package index when it is not --url")
	f.BoolVar(&s.disableCache, "disable-cache", false, "remote: pass files on without keeping them")
	f.DurationVar(
		&s.cachePeriod,
		"cache-period",
		0,
		"remote: how long package lists are kept, such as 2h; 0 for the default",
	)
	f.DurationVar(&s.timeout, "timeout", 0, "remote: how long one request may take, such as 30s; 0 for the default")
	f.DurationVar(
		&s.missedRetrievalCachePeriod,
		"missed-retrieval-cache-period",
		0,
		"remote: how long a file the registry does not have is not asked for again, such as 30m; 0 to always ask",
	)
}

func wholeUnits(duration, unit time.Duration) (int64, error) {
	if duration < 0 || duration%unit != 0 {
		return 0, fmt.Errorf("%s: use 0 or more, in steps of %s", duration, unit)
	}

	return int64(duration / unit), nil
}

type repositorySetting struct {
	// class is the one the setting is for; unspecified is every class.
	class relicv1.RepositoryClass
	set   func(*relicv1.Repository) error
}

func (s *repositorySettings) byFlag(cmd *cobra.Command) map[string]repositorySetting {
	every := func(set func(*relicv1.Repository)) repositorySetting {
		return repositorySetting{
			set: func(r *relicv1.Repository) error {
				set(r)
				return nil
			},
		}
	}
	local := func(set func(*relicv1.Repository) error) repositorySetting {
		return repositorySetting{
			class: classLocal,
			set:   set,
		}
	}
	remote := func(set func(*relicv1.RemoteRepositorySettings) error) repositorySetting {
		return repositorySetting{
			class: classRemote,
			set: func(r *relicv1.Repository) error {
				return set(r.GetRemote())
			},
		}
	}
	virtual := func(set func(*relicv1.VirtualRepositorySettings)) repositorySetting {
		return repositorySetting{
			class: classVirtual,
			set: func(r *relicv1.Repository) error {
				set(r.GetVirtual())
				return nil
			},
		}
	}

	return map[string]repositorySetting{
		"description": every(func(r *relicv1.Repository) {
			r.Description = s.description
		}),
		"project": every(func(r *relicv1.Repository) {
			r.Project = s.project
		}),
		"max-upload-size": local(func(r *relicv1.Repository) (err error) {
			r.MaxUploadSize, err = parseSize(s.maxUploadSize)
			return err
		}),
		"max-storage": local(func(r *relicv1.Repository) (err error) {
			r.MaxStorage, err = parseSize(s.maxStorage)
			return err
		}),
		"immutable": local(func(r *relicv1.Repository) error {
			r.Immutable = s.immutable
			return nil
		}),
		"url": remote(func(r *relicv1.RemoteRepositorySettings) error {
			r.Url = s.url
			return nil
		}),
		"username": remote(func(r *relicv1.RemoteRepositorySettings) error {
			r.Username = s.username
			return nil
		}),
		"password-stdin": remote(func(r *relicv1.RemoteRepositorySettings) (err error) {
			r.Password, err = readPassword(cmd, true)
			return err
		}),
		"offline": remote(func(r *relicv1.RemoteRepositorySettings) error {
			r.Offline = s.offline
			return nil
		}),
		"quarantine": remote(func(r *relicv1.RemoteRepositorySettings) error {
			r.Quarantine = s.quarantine
			return nil
		}),
		"cooldown-days": remote(func(r *relicv1.RemoteRepositorySettings) error {
			r.CooldownDays = s.cooldownDays
			return nil
		}),
		"members": virtual(func(v *relicv1.VirtualRepositorySettings) {
			v.Members = s.members
		}),
		"deploy-to": virtual(func(v *relicv1.VirtualRepositorySettings) {
			v.DeployTo = s.deployTo
		}),
		"local-only": virtual(func(v *relicv1.VirtualRepositorySettings) {
			v.LocalOnlyPatterns = s.localOnlyPatterns
		}),
		"notes": every(func(r *relicv1.Repository) {
			r.Notes = s.notes
		}),
		"environments": every(func(r *relicv1.Repository) {
			r.Environments = s.environments
		}),
		"signing-key": every(func(r *relicv1.Repository) {
			r.SigningKey = s.signingKey
		}),
		"secondary-signing-key": every(func(r *relicv1.Repository) {
			r.SecondarySigningKey = s.secondarySigningKey
		}),
		"metadata-depth": local(func(r *relicv1.Repository) error {
			r.MetadataDepth = s.metadataDepth
			return nil
		}),
		"architectures": {
			class: classVirtual,
			set: func(r *relicv1.Repository) error {
				r.Architectures = s.architectures
				return nil
			},
		},
		"index-url": remote(func(r *relicv1.RemoteRepositorySettings) error {
			r.IndexUrl = s.indexURL
			return nil
		}),
		"disable-cache": remote(func(r *relicv1.RemoteRepositorySettings) error {
			r.DisableCache = s.disableCache
			return nil
		}),
		"cache-period": remote(func(r *relicv1.RemoteRepositorySettings) error {
			seconds, err := wholeUnits(s.cachePeriod, time.Second)
			r.CachePeriodSeconds = seconds

			return err
		}),
		"timeout": remote(func(r *relicv1.RemoteRepositorySettings) error {
			milliseconds, err := wholeUnits(s.timeout, time.Millisecond)
			r.TimeoutMilliseconds = milliseconds

			return err
		}),
		"missed-retrieval-cache-period": remote(func(r *relicv1.RemoteRepositorySettings) error {
			seconds, err := wholeUnits(s.missedRetrievalCachePeriod, time.Second)
			r.MissedRetrievalCachePeriodSeconds = &seconds

			return err
		}),
	}
}

func (s *repositorySettings) given(cmd *cobra.Command) bool {
	given := false

	cmd.Flags().Visit(func(f *pflag.Flag) {
		_, ok := s.byFlag(cmd)[f.Name]
		given = given || ok
	})

	return given
}

// apply sets the flags given on the repositories of the class each is for; a flag for none of them is an
// error.
func (s *repositorySettings) apply(cmd *cobra.Command, repositories ...*relicv1.Repository) error {
	byFlag := s.byFlag(cmd)

	var errs []error

	cmd.Flags().Visit(func(f *pflag.Flag) {
		setting, ok := byFlag[f.Name]
		if !ok {
			return
		}

		used := false

		for _, r := range repositories {
			if setting.class != 0 && setting.class != r.GetClass() {
				continue
			}

			used = true

			if err := setting.set(r); err != nil {
				errs = append(errs, fmt.Errorf("--%s: %w", f.Name, err))
			}
		}

		if !used {
			errs = append(errs, fmt.Errorf(
				"--%s is for %s repositories; %s is %s",
				f.Name,
				enumText(setting.class.Descriptor(), setting.class.Number()),
				repositories[0].GetName(),
				enumText(setting.class.Descriptor(), repositories[0].GetClass().Number()),
			))
		}
	})

	return errors.Join(errs...)
}

func parseSize(s string) (int64, error) {
	if s == "" {
		return 0, nil
	}

	n, err := units.RAMInBytes(s)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%q is not a size: use a number with a unit, such as 500MiB or 50GiB", s)
	}

	return n, nil
}
