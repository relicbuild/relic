package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/spf13/cobra"

	relicv1 "relic/api/gen/relic/v1"
	"relic/internal/platform/terminal"
)

func signingKeyCmd(g *globals) *cobra.Command {
	return group("signing-key", "List, show and delete the keys Relic signs package lists and releases with", "",
		signingKeyListCmd(g),
		signingKeyGetCmd(g),
		deleteNamedCmd(g, deletion{
			command:     "signing-key",
			argument:    "name",
			singular:    "signing key",
			plural:      "signing keys",
			consequence: "Relic makes a new one when it next signs; clients must trust that one.",
			example:     "debian-signing",
			find: func(ctx context.Context, c *client, name string) error {
				_, err := findSigningKey(ctx, c, name)

				return err
			},
			delete: func(ctx context.Context, c *client, name string) error {
				_, err := c.signingKeys.DeleteKeyPair(ctx, &relicv1.DeleteKeyPairRequest{
					Name: name,
				})

				return err
			},
		}),
	)
}

func findSigningKey(ctx context.Context, c *client, name string) (*relicv1.KeyPair, error) {
	res, err := c.signingKeys.ListKeyPairs(ctx, &relicv1.ListKeyPairsRequest{})
	if err != nil {
		return nil, err
	}

	for _, key := range res.GetKeyPairs() {
		if key.GetName() == name {
			return key, nil
		}
	}

	return nil, connect.Errorf(connect.CodeNotFound, "%s not found", name)
}

func signingKeyListCmd(g *globals) *cobra.Command {
	var output string

	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List the signing keys",
		Example: "  relic signing-key list\n  relic signing-key list -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := g.dial()
			if err != nil {
				return err
			}

			res, err := c.signingKeys.ListKeyPairs(cmd.Context(), &relicv1.ListKeyPairsRequest{})
			if err != nil {
				return fmt.Errorf("list signing keys: %w", err)
			}

			return printMessage(cmd.OutOrStdout(), output, res, func(w io.Writer) error {
				table := terminal.Table{
					Headers: []string{
						"NAME",
						"KIND",
						"CREATED",
					},
				}

				for _, key := range res.GetKeyPairs() {
					table.Rows = append(table.Rows, []string{
						key.GetName(),
						key.GetKind(),
						localTime(key.GetCreated(), time.DateOnly),
					})
				}

				return table.Print(w)
			})
		},
	}
	outputFlag(cmd, &output)

	return cmd
}

func signingKeyGetCmd(g *globals) *cobra.Command {
	var output string

	cmd := &cobra.Command{
		Use:     "get <name>",
		Short:   "Print the public key of a signing key",
		Example: "  relic signing-key get relic-gpg >relic.asc\n  relic signing-key get relic-gpg -o json",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.dial()
			if err != nil {
				return err
			}

			key, err := findSigningKey(cmd.Context(), c, args[0])
			if err != nil {
				return fmt.Errorf("get %s: %w", args[0], err)
			}

			return printMessage(cmd.OutOrStdout(), output, key, func(w io.Writer) error {
				_, err := io.WriteString(w, key.GetPublicKey())

				return err
			})
		},
	}
	outputFlag(cmd, &output)

	return cmd
}
