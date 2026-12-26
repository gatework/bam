package bam

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// DocumentWithETag reads a complete resource and its strong entity tag in one GET.
// A missing, repeated, weak or malformed tag returns a ProtocolError and no document.
// Use Document when the endpoint does not support conditional requests.
func (c Collection[T]) DocumentWithETag(ctx context.Context, id int64) (Document, string, error) {
	doc, header, err := c.readDocument(ctx, id)
	if err != nil {
		return nil, "", err
	}
	tags := header.Values("ETag")
	if len(tags) != 1 || !IsStrongETag(tags[0]) {
		path, _ := c.itemPath(id)
		return nil, "", &ProtocolError{
			Method: http.MethodGet,
			Path:   apiPath + "/" + path,
			Detail: "expected one strong ETag",
		}
	}
	return doc, tags[0], nil
}

// IsStrongETag reports whether tag is a single quoted strong entity tag in
// BAM's supported subset (visible ASCII, at most 256 bytes including quotes).
func IsStrongETag(tag string) bool {
	if len(tag) < 2 || len(tag) > 256 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return false
	}
	return !strings.ContainsFunc(tag[1:len(tag)-1], func(r rune) bool {
		return r < 0x21 || r == '"' || r > 0x7e
	})
}

// WithIfMatch conditions one write on the exact quoted tag from DocumentWithETag.
// It does not test whether the server enforces preconditions. A rejected write
// returns an APIError (typically HTTP 412) without retrying.
func WithIfMatch(tag string) WriteOption {
	return func(header http.Header) error {
		if !IsStrongETag(tag) {
			return errors.New("bam: If-Match requires one strong ETag")
		}
		for key := range header {
			if strings.EqualFold(key, "If-Match") {
				return errors.New("bam: duplicate If-Match")
			}
		}
		header.Set("If-Match", tag)
		return nil
	}
}
