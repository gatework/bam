package resource

import (
	"context"
	"iter"
	"net/http"
	"slices"
	"strings"

	"github.com/gatework/bam"
)

// PageOfType selects a resource kind locally on mixed child collections that
// reject a type filter. Limit, Offset and HAL links refer to the server page.
// Count describes the selected Data, which may be empty even with a next link.
func PageOfType[T any](
	ctx context.Context,
	list List[T],
	options bam.ListOptions,
	kind string,
	getType func(T) string,
) (bam.Page[T], error) {
	page, err := list.Page(ctx, withTypeField(options))
	if err != nil {
		return bam.Page[T]{}, err
	}

	// The page belongs exclusively to this call. Compact in place and drop
	// references to discarded items without changing the remaining order.
	kept := page.Data[:0]
	for _, item := range page.Data {
		match, err := matchesType(getType(item), kind)
		if err != nil {
			return bam.Page[T]{}, err
		}
		if match {
			kept = append(kept, item)
		}
	}
	clear(page.Data[len(kept):])
	page.Data, page.Count = kept, len(kept)
	return page, nil
}

// AllOfType lazily selects a resource kind across all mixed child pages.
// The underlying iterator owns pagination, cancellation and the query snapshot.
func AllOfType[T any](
	ctx context.Context,
	list List[T],
	options bam.ListOptions,
	kind string,
	getType func(T) string,
) iter.Seq2[T, error] {
	items := list.All(ctx, withTypeField(options))
	return func(yield func(T, error) bool) {
		var zero T
		for item, err := range items {
			if err != nil {
				yield(zero, err)
				return
			}
			match, err := matchesType(getType(item), kind)
			if err != nil {
				yield(zero, err)
				return
			}
			if match && !yield(item, nil) {
				return
			}
		}
	}
}

func withTypeField(options bam.ListOptions) bam.ListOptions {
	if len(options.Fields) > 0 && !slices.Contains(options.Fields, "type") {
		options.Fields = slices.Concat(options.Fields, []string{"type"})
	}
	return options
}

func matchesType(actual, expected string) (bool, error) {
	if strings.TrimSpace(actual) == "" {
		return false, &bam.ProtocolError{Method: http.MethodGet, Detail: "mixed collection item requires a resource type"}
	}
	return actual == expected, nil
}
