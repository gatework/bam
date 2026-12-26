package resource

import (
	"context"

	"github.com/gatework/bam"
)

// Reader exposes collection queries and individual resource reads.
type Reader[T any] struct {
	List[T]
}

// NewReader constructs read-only resource operations restricted to the supplied types.
func NewReader[T any](collection bam.Collection[T], kinds ...string) Reader[T] {
	return Reader[T]{List: NewList(collection.WithItemTypes(kinds...))}
}

// BindSession keeps a sequence of reads on one authentication generation.
func (r Reader[T]) BindSession(ctx context.Context) context.Context {
	return r.collection.BindSession(ctx)
}

// Get reads and validates the resource with the supplied ID.
func (r Reader[T]) Get(ctx context.Context, id int64) (T, error) {
	return r.collection.Get(ctx, id)
}

// Document reads the complete resource without projecting away unknown fields.
func (r Reader[T]) Document(ctx context.Context, id int64) (bam.Document, error) {
	return r.collection.Document(ctx, id)
}
