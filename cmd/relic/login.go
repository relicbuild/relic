package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"
	"uuid"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	relicv1 "relic/api/gen/relic/v1"
)

// webLoginPoll is how often a browser sign-in asks whether it was approved.
const webLoginPoll = time.Second

func loginCmd(g *globals) *cobra.Command {
	var (
		user, name, oidcToken, identity string
		certificateAuthorityFile        string
		passwordStdin                   bool
		expiresDays                     int32
	)

	cmd := &cobra.Command{
		Use: "login <url>",
		Annotations: map[string]string{
			progressAnnotation: "off",
		},
		Short: "Sign in and save an access token as a context",
		Long: "Signs in, creates an access token for the CLI and saves it, with the server URL, as a context\n" +
			"in the config file (mode 0600). Without --user, you approve the sign-in in the browser, where\n" +
			"single sign-on works. With --user, the password is read from the terminal, or from standard\n" +
			"input with --password-stdin; it is never stored. With --oidc-token, a CI job exchanges its\n" +
			"OIDC token through a workload identity for a token that lives up to an hour.\n\n" +
			"When the server's certificate comes from an authority this machine does not trust, such as the\n" +
			"one a Relic server generates, --ca-file names that authority's certificate; on a terminal, the\n" +
			"CLI shows its SHA-256 fingerprint and asks instead. The context keeps the authority.",
		Example: "  relic auth login https://relic.example.com\n" +
			"  relic auth login https://relic.example.com --user alice\n" +
			"  echo \"$PASSWORD\" | relic auth login https://relic.example.com --user ci --password-stdin --context ci\n" +
			"  relic auth login https://relic.example.com --identity github --oidc-token \"$ID_TOKEN\"\n" +
			"  relic auth login https://relic.example.com --user alice --ca-file ca.crt",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			base := strings.TrimRight(args[0], "/")

			u, err := url.Parse(base)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
				return fmt.Errorf("%q is not an http(s) URL without credentials", args[0])
			}

			canAsk := !passwordStdin && oidcToken != "-" && stdinIsTerminal(cmd)

			if name == "" {
				name = u.Host
			}

			saved, err := g.savedAuthority(name, base)
			if err != nil {
				return err
			}

			certificateAuthority, err := trustedAuthority(cmd, u, certificateAuthorityFile, saved, canAsk)
			if err != nil {
				return err
			}

			server := trustedServer{
				url:                  base,
				certificateAuthority: certificateAuthority,
			}

			var token, who string

			switch {
			case oidcToken != "":
				token, who, err = exchangeWorkloadToken(cmd, server, identity, oidcToken)
			case user != "":
				token, err = passwordLogin(cmd, server, user, passwordStdin, expiresDays)
				who = user
			default:
				token, who, err = browserLogin(cmd, server, expiresDays)
			}

			if err != nil {
				return err
			}

			var previous cliContext

			signedIn := cliContext{
				Name:                 name,
				URL:                  base,
				User:                 who,
				Token:                token,
				CertificateAuthority: certificateAuthority,
			}

			if err := g.updateConfig(func(c *cliConfig) error {
				previous, _ = c.find(name)
				c.set(signedIn)

				return nil
			}); err != nil {
				if revokeErr := revokeContextToken(cmd.Context(), signedIn); revokeErr != nil {
					return errors.Join(fmt.Errorf("save the context: %w", err), revokeErr)
				}

				return fmt.Errorf("save the context: %w; the new token is revoked", err)
			}

			if previous.Token != token {
				_ = revokeContextToken(cmd.Context(), previous)
			}

			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Signed in to %s as %s (context %s).\n", base, who, name)

			return nil
		},
	}
	cmd.Flags().StringVarP(&user, "user", "u", "", "user name, to sign in with a password")
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false, "read the password from standard input")
	cmd.Flags().StringVar(&name, "context", "", "context name (default: the server's host)")
	cmd.Flags().
		Int32Var(&expiresDays, "expires-days", 90, "token lifetime in days; 0 never expires for administrators and is 365 for other users")
	cmd.Flags().
		StringVar(&oidcToken, "oidc-token", "", "a CI job's OIDC token to exchange; - reads it from standard input")
	cmd.Flags().StringVar(&identity, "identity", "", "the workload identity that trusts the OIDC token's issuer")
	cmd.Flags().StringVar(
		&certificateAuthorityFile,
		"ca-file",
		"",
		"a PEM certificate authority to trust for this server (a Relic server's ca.crt)",
	)
	cmd.MarkFlagsRequiredTogether("oidc-token", "identity")
	cmd.MarkFlagsMutuallyExclusive("user", "oidc-token")

	return cmd
}

func (g *globals) savedAuthority(name, base string) (string, error) {
	c, _, err := g.loadConfig()
	if err != nil {
		return "", err
	}

	saved, ok := c.find(name)
	if !ok || strings.TrimRight(saved.URL, "/") != base {
		return "", nil
	}

	return saved.CertificateAuthority, nil
}

type trustedServer struct {
	url                  string
	certificateAuthority string
}

func (s trustedServer) client(creds credentials) *client {
	return newClient(s.url, s.certificateAuthority, creds)
}

func revokeContextToken(ctx context.Context, saved cliContext) error {
	if saved.Token == "" {
		return nil
	}

	c := newClient(strings.TrimRight(saved.URL, "/"), saved.CertificateAuthority, credentials{
		token: saved.Token,
	})
	if _, err := c.sessions.Logout(ctx, &relicv1.LogoutRequest{}); err != nil {
		return fmt.Errorf("revoke the token of context %s on %s: %w", saved.Name, saved.URL, err)
	}

	return nil
}

func passwordLogin(
	cmd *cobra.Command,
	server trustedServer,
	user string,
	fromStdin bool,
	expiresDays int32,
) (string, error) {
	password, err := readPassword(cmd, fromStdin)
	if err != nil {
		return "", err
	}

	return cliToken(cmd, server.client(credentials{
		user:     user,
		password: password,
	}), expiresDays)
}

func cliToken(cmd *cobra.Command, c *client, expiresDays int32) (string, error) {
	resp, err := c.security.CreateToken(cmd.Context(), &relicv1.CreateTokenRequest{
		Description:      "relic CLI",
		ExpiresInSeconds: int64(expiresDays) * secondsPerDay,
	})
	if err != nil {
		return "", fmt.Errorf("sign in: %w", err)
	}

	return resp.GetAccessToken(), nil
}

// browserLogin has a signed-in user approve the sign-in in the browser,
// then trades the short token it gets for the CLI's own.
func browserLogin(cmd *cobra.Command, server trustedServer, expiresDays int32) (string, string, error) {
	anon := server.client(credentials{})
	session := uuid.New().String()

	started, err := anon.sessions.StartWebLogin(cmd.Context(), &relicv1.StartWebLoginRequest{
		Session: session,
	})
	if err != nil {
		return "", "", fmt.Errorf("start the sign-in: %w", err)
	}

	_, _ = fmt.Fprintf(
		cmd.ErrOrStderr(),
		"Open %s%s in your browser, sign in, and approve the code %s.\n",
		server.url,
		started.GetApprovePath(),
		started.GetCode(),
	)

	ticker := time.NewTicker(webLoginPoll)
	defer ticker.Stop()

	for {
		polled, err := anon.sessions.PollWebLogin(cmd.Context(), &relicv1.PollWebLoginRequest{
			Session:     session,
			Description: "relic CLI sign-in",
		})
		if err != nil {
			return "", "", fmt.Errorf("wait for the approval: %w", err)
		}

		if polled.GetApproved() {
			c := server.client(credentials{
				token: polled.GetAccessToken(),
			})

			me, err := c.sessions.GetCurrentUser(cmd.Context(), &relicv1.GetCurrentUserRequest{})
			if err != nil {
				return "", "", fmt.Errorf("sign in: %w", err)
			}

			token, err := cliToken(cmd, c, expiresDays)

			return token, me.GetPrincipal().GetUsername(), err
		}

		select {
		case <-cmd.Context().Done():
			return "", "", cmd.Context().Err()
		case <-ticker.C:
		}
	}
}

func exchangeWorkloadToken(
	cmd *cobra.Command,
	server trustedServer,
	identity, oidcToken string,
) (string, string, error) {
	if oidcToken == "-" {
		line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", "", fmt.Errorf("read the OIDC token: %w", err)
		}

		oidcToken = strings.TrimSpace(line)
		if oidcToken == "" {
			return "", "", errors.New("no OIDC token on standard input")
		}
	}

	resp, err := server.client(credentials{}).sessions.ExchangeWorkloadToken(
		cmd.Context(),
		&relicv1.ExchangeWorkloadTokenRequest{
			Identity: identity,
			Token:    oidcToken,
		},
	)
	if err != nil {
		return "", "", fmt.Errorf("exchange the OIDC token: %w", err)
	}

	return resp.GetAccessToken(), resp.GetUsername(), nil
}

func passwordCmd(g *globals) *cobra.Command {
	var passwordStdin bool

	cmd := &cobra.Command{
		Use:   "password",
		Short: "Change your password",
		Long: "Changes the password of the user you are signed in as, given the current one. The new\n" +
			"password needs at least 8 characters. On a terminal, the CLI asks for both passwords; with\n" +
			"--password-stdin it reads the current password from the first line of standard input and the\n" +
			"new one from the second. Tokens and sessions stay valid. Users of LDAP or single sign-on change\n" +
			"their password there.",
		Example: "  relic auth password\n" +
			"  printf '%s\\n%s\\n' \"$OLD\" \"$NEW\" | relic auth password --password-stdin",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			current, next, err := readPasswordChange(cmd, passwordStdin)
			if err != nil {
				return err
			}

			c, err := g.dial()
			if err != nil {
				return err
			}

			if _, err := c.sessions.ChangePassword(cmd.Context(), &relicv1.ChangePasswordRequest{
				CurrentPassword: current,
				NewPassword:     next,
			}); err != nil {
				return fmt.Errorf("change the password: %w", err)
			}

			_, err = fmt.Fprintln(cmd.OutOrStdout(), "password changed")

			return err
		},
	}
	cmd.Flags().BoolVar(&passwordStdin, "password-stdin", false,
		"read the current and the new password from two lines of standard input")

	return cmd
}

func readPasswordChange(cmd *cobra.Command, fromStdin bool) (current, next string, err error) {
	if fromStdin {
		in := bufio.NewReader(cmd.InOrStdin())

		var lines [2]string
		for i := range lines {
			line, err := in.ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return "", "", fmt.Errorf("read the passwords: %w", err)
			}

			lines[i] = strings.TrimRight(line, "\r\n")
		}

		if lines[0] == "" || lines[1] == "" {
			return "", "", errors.New("standard input needs the current password and the new one, on two lines")
		}

		return lines[0], lines[1], nil
	}

	answers, err := askPasswords(cmd, "Current password: ", "New password: ", "New password again: ")
	if err != nil {
		return "", "", err
	}

	if answers[1] != answers[2] {
		return "", "", errors.New("the new passwords differ")
	}

	return answers[0], answers[1], nil
}

// askPasswords reads one password for each prompt from the terminal, without showing it.
func askPasswords(cmd *cobra.Command, prompts ...string) ([]string, error) {
	f, ok := cmd.InOrStdin().(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		return nil, errors.New("standard input is not a terminal: use --password-stdin")
	}

	answers := make([]string, 0, len(prompts))

	for _, prompt := range prompts {
		_, _ = fmt.Fprint(cmd.ErrOrStderr(), prompt)
		b, err := term.ReadPassword(int(f.Fd()))
		_, _ = fmt.Fprintln(cmd.ErrOrStderr())

		if err != nil {
			return nil, fmt.Errorf("read the password: %w", err)
		}

		answers = append(answers, string(b))
	}

	return answers, nil
}

func readPassword(cmd *cobra.Command, fromStdin bool) (string, error) {
	in := cmd.InOrStdin()
	if fromStdin {
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", fmt.Errorf("read the password: %w", err)
		}

		if p := strings.TrimRight(line, "\r\n"); p != "" {
			return p, nil
		}

		return "", errors.New("no password on standard input")
	}

	answers, err := askPasswords(cmd, "Password: ")
	if err != nil {
		return "", err
	}

	return answers[0], nil
}
