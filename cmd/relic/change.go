package main

import (
	"context"
	"fmt"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/fieldmaskpb"
)

// saving says what a request saves of an item and which stored version it expects; servers that know neither
// save the whole item.
type saving struct {
	mask     *fieldmaskpb.FieldMask
	expected []byte
}

type putItem func(ctx context.Context, c *client, m proto.Message, s saving) error

// created saves a new item and fails when there is one by that name.
func created(put putItem) func(context.Context, *client, proto.Message) error {
	return func(ctx context.Context, c *client, m proto.Message) error {
		return put(ctx, c, m, saving{
			expected: []byte{},
		})
	}
}

// changed saves the fields that differ between before and after, and fails with connect.CodeAborted when one of
// them is no longer as in before.
func changed(put putItem) func(ctx context.Context, c *client, before, after proto.Message) error {
	return func(ctx context.Context, c *client, before, after proto.Message) error {
		paths := changedFields(before.ProtoReflect(), after.ProtoReflect(), "")
		if len(paths) == 0 {
			return nil
		}

		expected, err := proto.Marshal(before)
		if err != nil {
			return fmt.Errorf("encode what was read: %w", err)
		}

		return put(ctx, c, after, saving{
			mask: &fieldmaskpb.FieldMask{
				Paths: paths,
			},
			expected: expected,
		})
	}
}

// changedFields are the update mask paths of the fields that differ: those inside a message both have one by
// one, lists and maps as a whole.
func changedFields(before, after protoreflect.Message, prefix string) []string {
	var paths []string

	fields := before.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		path := prefix + string(field.Name())
		both := before.Has(field) && after.Has(field)

		switch {
		case both && before.Get(field).Equal(after.Get(field)), !before.Has(field) && !after.Has(field):
		case both && field.Message() != nil && !field.IsList() && !field.IsMap() &&
			field.Message().FullName().Parent() != "google.protobuf":
			paths = append(paths, changedFields(before.Get(field).Message(), after.Get(field).Message(), path+".")...)
		default:
			paths = append(paths, path)
		}
	}

	return paths
}

const changeAttempts = 20

// retryChange runs change, which reads an item and saves it, again when somebody else changed the item in
// between.
func retryChange(change func() error) error {
	var err error

	for range changeAttempts {
		if err = change(); connect.CodeOf(err) != connect.CodeAborted {
			return err
		}
	}

	return err
}

// changeItem reads an item, changes it and saves the difference; change may run more than once.
func changeItem[M proto.Message](
	ctx context.Context,
	c *client,
	alias, name string,
	change func(M) error,
) error {
	return retryChange(func() error {
		before, err := getResource[M](ctx, c, alias, name)
		if err != nil {
			return err
		}

		after, _ := proto.Clone(before).(M)
		if err := change(after); err != nil {
			return err
		}

		if err := mustKind(alias).update(ctx, c, before, after); err != nil {
			return fmt.Errorf("update %s: %w", name, err)
		}

		return nil
	})
}
