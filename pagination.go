package bam

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Link is a HAL resource link.
type Link struct {
	Href string `json:"href"`
}

// Page is one collection response. Count is the number returned in this page,
// not the total number of matching resources. Links["next"] advances the list.
type Page[T any] struct {
	Count int             `json:"count"`
	Data  []T             `json:"data"`
	Links map[string]Link `json:"_links"`
}

// ListOptions controls a collection query. Filter uses BAM's documented filter
// grammar. Limit defaults to 1000, Offset to zero. All follows HAL next links
// even when the server returns fewer than Limit items. MaxPages defaults to
// 10000 and bounds an iteration; reaching it with a next link returns an error.
type ListOptions struct {
	Filter   string
	Where    Filter
	Fields   []string
	OrderBy  []string
	Limit    int
	Offset   int
	MaxPages int
}

func (o ListOptions) query() (url.Values, error) {
	if err := o.Where.Err(); err != nil {
		return nil, err
	}
	if o.Limit < 0 || o.Offset < 0 || o.MaxPages < 0 {
		return nil, fmt.Errorf("bam: pagination values cannot be negative")
	}
	limit := o.Limit
	if limit == 0 {
		limit = 1000
	}
	q := url.Values{"limit": {strconv.Itoa(limit)}, "offset": {strconv.Itoa(o.Offset)}}
	filter := And(Filter{expression: o.Filter}, o.Where).String()
	if o.Where.String() == "" {
		filter = o.Filter
	}
	if o.Filter == "" {
		filter = o.Where.String()
	}
	for key, value := range map[string]string{
		"filter": filter, "fields": strings.Join(o.Fields, ","), "orderBy": strings.Join(o.OrderBy, ","),
	} {
		if value != "" {
			q.Set(key, value)
		}
	}
	return q, nil
}

// Page fetches exactly one page.
func (c Collection[T]) Page(ctx context.Context, options ListOptions) (Page[T], error) {
	if err := c.check(); err != nil {
		return Page[T]{}, err
	}
	options.Where = And(c.filter, options.Where)
	query, err := options.query()
	if err != nil {
		return Page[T]{}, err
	}
	return c.page(ctx, c.path, query)
}

// All lazily walks HAL next links. Breaking the range stops further requests;
// no goroutine is created. Each iteration starts a fresh query bound to one session.
// A changing server collection is not a snapshot; use stable ordering when
// appropriate. Authentication is never forwarded outside the configured origin.
func (c Collection[T]) All(ctx context.Context, options ListOptions) iter.Seq2[T, error] {
	options.Fields, options.OrderBy = slices.Clone(options.Fields), slices.Clone(options.OrderBy)
	options.Where = And(c.filter, options.Where)
	return func(yield func(T, error) bool) {
		var zero T
		if err := c.check(); err != nil {
			yield(zero, err)
			return
		}
		ctx := c.BindSession(ctx)
		query, err := options.query()
		if err != nil {
			yield(zero, err)
			return
		}
		current, err := c.client.resolve(c.path)
		if err != nil {
			yield(zero, err)
			return
		}
		current.RawQuery = query.Encode()
		maxPages := options.MaxPages
		if maxPages == 0 {
			maxPages = 10000
		}
		seen := make(map[string]struct{})
		for pages := 0; ; pages++ {
			key := current.String()
			_, repeated := seen[key]
			if repeated || pages >= maxPages {
				yield(zero, &ProtocolError{Method: http.MethodGet, Path: current.Path, Detail: "pagination cycle or page limit reached"})
				return
			}
			seen[key] = struct{}{}
			page, err := c.page(ctx, key, nil)
			if err != nil {
				yield(zero, err)
				return
			}
			if !yieldPage(ctx, page.Data, yield) {
				return
			}
			next, ok := page.Links["next"]
			if !ok {
				return
			}
			target, err := c.nextURL(current, next.Href, query)
			if err != nil {
				yield(zero, &ProtocolError{Method: http.MethodGet, Path: current.Path, Detail: "invalid pagination link", Err: err})
				return
			}
			current = target
		}
	}
}

func (c Collection[T]) page(ctx context.Context, path string, query url.Values) (Page[T], error) {
	var raw struct {
		Count *int              `json:"count"`
		Data  []json.RawMessage `json:"data"`
		Links map[string]Link   `json:"_links"`
	}
	if err := c.client.Do(ctx, Request{Method: http.MethodGet, Path: path, Query: query}, &raw); err != nil {
		return Page[T]{}, err
	}
	badPage := func(detail string, err error) (Page[T], error) {
		return Page[T]{}, &ProtocolError{Method: http.MethodGet, Path: apiPath + "/" + c.path, Detail: detail, Err: err}
	}
	if raw.Count == nil || *raw.Count < 0 || raw.Data == nil || *raw.Count != len(raw.Data) {
		return badPage("collection requires count matching its data array", nil)
	}
	if next, ok := raw.Links["next"]; ok && strings.TrimSpace(next.Href) == "" {
		return badPage("collection next link requires a nonempty href", nil)
	}
	page := Page[T]{Count: *raw.Count, Data: make([]T, len(raw.Data)), Links: raw.Links}
	for i, item := range raw.Data {
		if len(item) == 0 || item[0] != '{' {
			return badPage("collection item must be a resource object", nil)
		}
		if err := json.Unmarshal(item, &page.Data[i]); err != nil {
			return badPage("decode collection item", err)
		}
	}
	return page, nil
}

func (c Collection[T]) nextURL(current *url.URL, href string, original url.Values) (*url.URL, error) {
	reference, err := url.Parse(href)
	if err != nil {
		return nil, fmt.Errorf("bam: invalid pagination link")
	}
	next, err := c.client.resolve(current.ResolveReference(reference).String())
	if err != nil {
		return nil, err
	}
	if next.Path != current.Path {
		return nil, fmt.Errorf("bam: pagination link changed the collection scope")
	}
	query, err := url.ParseQuery(next.RawQuery)
	if err != nil {
		return nil, fmt.Errorf("bam: invalid pagination query")
	}
	if err := checkPageProgress(current, query); err != nil {
		return nil, err
	}
	for _, key := range []string{"filter", "fields", "orderBy"} {
		if actual, ok := query[key]; ok && !slices.Equal(actual, original[key]) {
			return nil, fmt.Errorf("bam: pagination link changed query field %s", key)
		}
	}
	for key, values := range original {
		if key == "limit" || key == "offset" {
			continue
		}
		query[key] = slices.Clone(values)
	}
	next.RawQuery = query.Encode()
	return next, nil
}

// The server can clamp the limit or supply an opaque cursor. An explicit
// offset must still advance even when a different limit makes the URL unique.
func checkPageProgress(current *url.URL, next url.Values) error {
	if values, present := next["limit"]; present {
		limit, err := strconv.Atoi(next.Get("limit"))
		if len(values) != 1 || err != nil || limit <= 0 {
			return fmt.Errorf("bam: invalid pagination limit")
		}
	}
	values, present := next["offset"]
	if !present {
		return nil
	}
	offset, err := strconv.Atoi(next.Get("offset"))
	if len(values) != 1 || err != nil || offset < 0 {
		return fmt.Errorf("bam: invalid pagination offset")
	}
	if raw := current.Query().Get("offset"); raw != "" {
		previous, err := strconv.Atoi(raw)
		if err != nil || offset <= previous {
			return fmt.Errorf("bam: pagination offset did not advance")
		}
	}
	return nil
}

func yieldPage[T any](ctx context.Context, data []T, yield func(T, error) bool) bool {
	var zero T
	for _, item := range data {
		if err := ctx.Err(); err != nil {
			yield(zero, err)
			return false
		}
		if !yield(item, nil) {
			return false
		}
	}
	return true
}
