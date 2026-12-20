package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"google.golang.org/protobuf/proto"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func identityProviderCmd(g *globals) *cobra.Command {
	return group("sso", "Let people sign in with your identity provider (OpenID Connect or SAML)", "",
		identityProviderCommands.createCmd(g),
		resourceListCmd(g, "identityprovider", nil),
		resourceGetCmd(g, "identityprovider", identityProviderDetails),
		identityProviderCommands.updateCmd(g),
		resourceDeleteCmd(g, "identityprovider", "Nobody signs in with them any more; the users they created stay."),
	)
}

var identityProviderCommands = resourceCommands[*relicv1.IdentityProvider]{
	alias: "identityprovider",
	create: commandText{
		short: "Add an identity provider",
		long: "Adds a button for an identity provider to the sign-in page. For OpenID Connect give --issuer and " +
			"--client-id; it asks for the client secret on a terminal, and --client-secret-stdin reads it from " +
			"standard input. Use --no-client-secret when the provider gave none. For SAML give --metadata-url or " +
			"--metadata-file.\n" +
			"It prints the address to give the provider.",
		example: "  relic sso create corp --display-name 'Acme SSO' --issuer https://login.example.com --client-id relic \\\n" +
			"    --auto-create-users\n" +
			"  relic sso create corp --metadata-url https://login.example.com/saml/metadata --auto-create-users",
	},
	update: commandText{
		short: "Change an identity provider",
		long: "Changes the settings you name and keeps the others, and the client secret. A provider stays with " +
			"OpenID Connect or SAML; delete it to change the protocol.",
		example: "  relic sso update corp --groups-claim groups\n  relic sso update corp --disabled",
	},
	settings: func(s *settingFlags[*relicv1.IdentityProvider]) {
		s.text("display-name", "what the button on the sign-in page says", func(p *relicv1.IdentityProvider) *string {
			return &p.DisplayName
		})
		s.text("issuer", "OpenID Connect: the provider's issuer URL", func(p *relicv1.IdentityProvider) *string {
			if oidc := oidcSettings(p); oidc != nil {
				return &oidc.Issuer
			}

			return nil
		})
		s.text(
			"client-id",
			"OpenID Connect: the client ID the provider gave Relic",
			func(p *relicv1.IdentityProvider) *string {
				if oidc := oidcSettings(p); oidc != nil {
					return &oidc.ClientId
				}

				return nil
			},
		)
		s.secret(
			"client-secret-stdin",
			"OpenID Connect: read the client secret from standard input",
			func(p *relicv1.IdentityProvider) *string {
				if oidc := oidcSettings(p); oidc != nil {
					return &oidc.ClientSecret
				}

				return nil
			},
		)
		s.list(
			"scopes",
			"OpenID Connect: the scopes to ask for (default openid, profile and email)",
			func(p *relicv1.IdentityProvider) *[]string {
				if oidc := oidcSettings(p); oidc != nil {
					return &oidc.Scopes
				}

				return nil
			},
		)
		s.text("metadata-url", "SAML: where the provider's metadata is", func(p *relicv1.IdentityProvider) *string {
			saml := samlSettings(p)
			if saml == nil {
				return nil
			}

			saml.MetadataXml = ""

			return &saml.MetadataUrl
		})
		s.file(
			"metadata-file",
			"SAML: a file with the provider's metadata; - is standard input",
			func(p *relicv1.IdentityProvider) *string {
				saml := samlSettings(p)
				if saml == nil {
					return nil
				}

				saml.MetadataUrl = ""

				return &saml.MetadataXml
			},
		)
		s.flag(
			"auto-create-users",
			"create a Relic user when somebody signs in for the first time",
			func(p *relicv1.IdentityProvider) *bool {
				return &p.AutoCreateUsers
			},
		)
		s.text(
			"username-claim",
			"the claim or attribute with the user name",
			func(p *relicv1.IdentityProvider) *string {
				return &p.UsernameClaim
			},
		)
		s.text(
			"groups-claim",
			"the claim or attribute with the user's groups",
			func(p *relicv1.IdentityProvider) *string {
				return &p.GroupsClaim
			},
		)
		s.disabled("do not offer it on the sign-in page", func(p *relicv1.IdentityProvider) *bool {
			return &p.Enabled
		})
		s.cmd.MarkFlagsMutuallyExclusive("metadata-url", "metadata-file")
	},
	blank: func(name string) *relicv1.IdentityProvider {
		return &relicv1.IdentityProvider{
			Name:    name,
			Enabled: true,
		}
	},
	complete: func(cmd *cobra.Command) func(*relicv1.IdentityProvider) error {
		cmd.MarkFlagsOneRequired("issuer", "metadata-url", "metadata-file")
		cmd.MarkFlagsRequiredTogether("issuer", "client-id")

		none := cmd.Flags().Bool("no-client-secret", false, "OpenID Connect: the provider gave Relic no client secret")

		cmd.MarkFlagsMutuallyExclusive("no-client-secret", "client-secret-stdin")

		return func(p *relicv1.IdentityProvider) error {
			if p.GetOidc() == nil || *none {
				return nil
			}

			return askSecret(cmd, "client-secret-stdin", "Client secret: ", &p.GetOidc().ClientSecret)
		}
	},
	next: func(cmd *cobra.Command, c *client, p *relicv1.IdentityProvider) error {
		saved, err := getResource[*relicv1.IdentityProvider](cmd.Context(), c, "identityprovider", p.GetName())
		if err != nil {
			return err
		}

		what, path := "redirect URI", saved.GetCallbackPath()
		if saved.GetSaml() != nil {
			what, path = "metadata address", strings.TrimSuffix(path, "/acs")+"/metadata"
		}

		_, err = fmt.Fprintf(
			cmd.OutOrStdout(),
			"\nGive the provider this %s, with the address people use for Relic:\n  %s\n",
			what,
			c.url+path,
		)

		return err
	},
}

var errOtherProtocol = errors.New("is for a provider with the other protocol")

// oidcSettings are the OpenID Connect settings of p, nil when it uses SAML.
func oidcSettings(p *relicv1.IdentityProvider) *relicv1.OidcSettings {
	if p.GetProtocol() == nil {
		p.Protocol = &relicv1.IdentityProvider_Oidc{
			Oidc: &relicv1.OidcSettings{},
		}
	}

	return p.GetOidc()
}

// samlSettings are the SAML settings of p, nil when it uses OpenID Connect.
func samlSettings(p *relicv1.IdentityProvider) *relicv1.SamlSettings {
	if p.GetProtocol() == nil {
		p.Protocol = &relicv1.IdentityProvider_Saml{
			Saml: &relicv1.SamlSettings{},
		}
	}

	return p.GetSaml()
}

func identityProviderDetails(m proto.Message) terminal.Table {
	p, _ := m.(*relicv1.IdentityProvider)
	table := newSettingsTable()

	table.text("name", p.GetName())
	table.enabled(p.GetEnabled())
	table.text("display name", p.GetDisplayName())
	table.text("issuer", p.GetOidc().GetIssuer())
	table.text("client id", p.GetOidc().GetClientId())
	table.list("scopes", p.GetOidc().GetScopes())
	table.text("metadata url", p.GetSaml().GetMetadataUrl())
	table.flag("metadata from a file", p.GetSaml().GetMetadataXml() != "")
	table.flag("auto-create users", p.GetAutoCreateUsers())
	table.text("username claim", p.GetUsernameClaim())
	table.text("groups claim", p.GetGroupsClaim())
	table.text("callback path", p.GetCallbackPath())

	return table.Table
}
