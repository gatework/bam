package resource

import (
	"context"

	"github.com/gatework/bam"
)

// Changes applies a domain-specific update to a complete document.
type Changes interface {
	Apply(document bam.Document) error
}

// Items manages existing resources. It deliberately has no Create method.
type Items[T any, U Changes] struct{ Reader[T] }

// NewItems constructs operations on existing resources restricted to the supplied types.
func NewItems[T any, U Changes](collection bam.Collection[T], kinds ...string) Items[T, U] {
	return Items[T, U]{Reader: NewReader(collection, kinds...)}
}

// Update reads the complete resource and applies typed changes without retrying the mutation.
func (r Items[T, U]) Update(ctx context.Context, id int64, changes U, options ...bam.WriteOption) (T, error) {
	return r.collection.Update(ctx, id, changes.Apply, options...)
}

// Delete checks the resource type before deleting a globally identified item.
func (r Items[T, U]) Delete(ctx context.Context, id int64, options ...bam.WriteOption) error {
	return r.collection.Delete(ctx, id, options...)
}

// Collection permits listing and typed creation under one parent. It has no
// ID-based operations because those requests would discard the parent path.
type Collection[T, S any] struct{ List[T] }

// NewCollection checks the supported resource kinds on create.
func NewCollection[T, S any](collection bam.Collection[T], kinds ...string) Collection[T, S] {
	return Collection[T, S]{List: NewList(collection.WithItemTypes(kinds...))}
}

// Create creates one typed resource without retrying the mutation.
func (r Collection[T, S]) Create(ctx context.Context, spec S, options ...bam.WriteOption) (T, error) {
	return r.collection.Create(ctx, spec, options...)
}
