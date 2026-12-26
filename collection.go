package bam

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// Collection shares JSON CRUD and pagination across domain modules. List and
// Create use the selected parent scope; Get, Document, Replace, and Delete
// address a resource by its globally unique ID, regardless of that parent.
// Not every BAM collection supports every verb; consult the device's OpenAPI
// schema. Relationship collections require their own linking operations.
type Collection[T any] struct {
	client     *Client
	path       string
	collection string
	err        error
	filter     Filter
	isLinked   bool
	itemTypes  []string
}

// NewCollection selects a root collection, such as "configurations".
func NewCollection[T any](client *Client, collection string) Collection[T] {
	c := Collection[T]{client: client, collection: collection, path: collection}
	if err := client.check(); err != nil {
		c.err = err
	} else if !validCollection(collection) {
		c.err = fmt.Errorf("bam: collection requires an alphanumeric collection name")
	}
	return c
}

// ChildCollection selects a parent's child resources. Invalid IDs are reported
// by operations without making a request, keeping scope selection side-effect free.
func ChildCollection[T any](client *Client, parent string, parentID int64, collection string) Collection[T] {
	c := NewCollection[T](client, collection)
	if c.err == nil && (!validCollection(parent) || parentID <= 0) {
		c.err = fmt.Errorf("bam: parent scope requires an alphanumeric collection name and positive ID")
	}
	c.path = parent + "/" + strconv.FormatInt(parentID, 10) + "/" + collection
	return c
}

// LinkedCollection selects a relationship whose item operations use the nested
// path. Deleting an item removes the link rather than the globally identified
// resource. Domain handles expose only the relationship's supported verbs.
func LinkedCollection[T any](client *Client, parent string, parentID int64, collection string) Collection[T] {
	c := ChildCollection[T](client, parent, parentID, collection)
	c.isLinked = true
	return c
}

// WithFilter returns a copy with a fixed collection predicate. Page and All
// combine it with caller filters, so callers cannot override the selected scope.
// Item operations still use resource IDs and do not apply collection filters.
func (c Collection[T]) WithFilter(filter Filter) Collection[T] {
	c.filter = And(c.filter, filter)
	return c
}

// WithItemTypes restricts single-resource reads, writes and their replies to
// the given wire types. Delete checks the type by ID first. Page and All may
// return mixed resources and use separate collection predicates.
func (c Collection[T]) WithItemTypes(kinds ...string) Collection[T] {
	if len(kinds) == 0 {
		return c
	}
	c.itemTypes = slices.Clone(kinds)
	for _, kind := range kinds {
		if strings.TrimSpace(kind) == "" && c.err == nil {
			c.err = fmt.Errorf("bam: item types must be nonempty")
		}
	}
	return c
}

func (c Collection[T]) accepts(kind string) bool {
	return len(c.itemTypes) == 0 || slices.Contains(c.itemTypes, kind)
}

// BindSession binds a multi-request operation to the collection's client session.
// It preserves an existing binding just like Client.BindSession.
func (c Collection[T]) BindSession(ctx context.Context) context.Context {
	return c.client.BindSession(ctx)
}

func validCollection(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return true
}

// Get reads the resource with a globally unique ID.
func (c Collection[T]) Get(ctx context.Context, id int64) (T, error) {
	path, err := c.itemPath(id)
	if err != nil {
		var zero T
		return zero, err
	}
	return c.resource(ctx, http.MethodGet, path, nil, Resource{ID: id})
}

// Create submits a resource specification. Domain specs infer the resource type
// and validate business values. Document may be used for device-specific fields.
func (c Collection[T]) Create(ctx context.Context, spec any, options ...WriteOption) (T, error) {
	var zero T
	if err := c.check(); err != nil {
		return zero, err
	}
	ctx = c.BindSession(ctx)
	data, err := json.Marshal(spec)
	if err != nil {
		return zero, fmt.Errorf("bam: encode resource specification: %w", err)
	}
	var object Document
	if json.Unmarshal(data, &object) != nil || object == nil {
		return zero, fmt.Errorf("bam: resource specification must be a JSON object")
	}
	var expected Resource
	if raw, ok := object["type"]; ok {
		if err := json.Unmarshal(raw, &expected.Type); err != nil || strings.TrimSpace(expected.Type) == "" {
			return zero, fmt.Errorf("bam: resource type must be a nonempty string")
		}
	}
	if !c.accepts(expected.Type) {
		return zero, fmt.Errorf("bam: unsupported resource specification type")
	}
	return c.resource(ctx, http.MethodPost, c.path, json.RawMessage(data), expected, options...)
}

// Document reads the complete resource without field projection. Unknown fields
// survive edits made through Document.Set and a subsequent Replace.
func (c Collection[T]) Document(ctx context.Context, id int64) (Document, error) {
	doc, _, err := c.readDocument(ctx, id)
	return doc, err
}

func (c Collection[T]) readDocument(ctx context.Context, id int64) (Document, http.Header, error) {
	path, err := c.itemPath(id)
	if err != nil {
		return nil, nil, err
	}
	var document Document
	header, err := c.client.do(ctx, Request{Method: http.MethodGet, Path: path}, &document)
	if err != nil {
		return nil, nil, err
	}
	if err := c.validateResource(documentIdentity(document), http.MethodGet, path, Resource{ID: id}); err != nil {
		return nil, nil, err
	}
	return document, header, nil
}

// Replace performs PUT with a full representation, not a partial patch. Obtain
// the document using Document; incomplete bodies can reset server-side fields.
// Redacted resources are rejected. The input is not mutated; HAL links are
// omitted from the replacement. A successful response must confirm the same ID and type.
func (c Collection[T]) Replace(ctx context.Context, id int64, document Document, options ...WriteOption) (T, error) {
	var zero T
	path, err := c.itemPath(id)
	if err != nil {
		return zero, err
	}
	identity := documentIdentity(document)
	if !c.accepts(identity.Type) || identity.ID != id || strings.TrimSpace(identity.Type) == "" {
		return zero, fmt.Errorf("bam: replacement requires a complete resource document with matching id and nonempty type")
	}
	if err := checkRedacted(document); err != nil {
		return zero, err
	}
	body := document.Clone()
	delete(body, "_links")
	return c.resource(ctx, http.MethodPut, path, body, identity, options...)
}

// Delete removes the resource identified by its globally unique ID.
func (c Collection[T]) Delete(ctx context.Context, id int64, options ...WriteOption) error {
	path, err := c.itemPath(id)
	if err != nil {
		return err
	}
	ctx = c.BindSession(ctx)
	if len(c.itemTypes) > 0 {
		if _, err := c.Document(ctx, id); err != nil {
			return err
		}
	}
	header, err := writeHeaders(options)
	if err != nil {
		return err
	}
	return c.client.Do(ctx, Request{Method: http.MethodDelete, Path: path, Header: header}, nil)
}

func (c Collection[T]) resource(ctx context.Context, method, path string, body any, expected Resource, options ...WriteOption) (T, error) {
	ctx = c.BindSession(ctx)
	var zero, result T
	header, err := writeHeaders(options)
	if err != nil {
		return zero, err
	}
	var raw json.RawMessage
	if err = c.client.Do(ctx, Request{Method: method, Path: path, Body: body, Header: header}, &raw); err != nil {
		return zero, err
	}
	var id Resource
	if err = json.Unmarshal(raw, &id); err != nil {
		return zero, &ProtocolError{Method: method, Path: apiPath + "/" + path, Detail: "decode resource identity", Err: err}
	}
	if err = c.validateResource(id, method, path, expected); err != nil {
		return zero, err
	}
	if err = json.Unmarshal(raw, &result); err != nil {
		return zero, &ProtocolError{Method: method, Path: apiPath + "/" + path, Detail: "decode resource", Err: err}
	}
	return result, nil
}

// Read the two identity fields without encoding a complete lossless document.
func documentIdentity(d Document) Resource {
	var item Resource
	if json.Unmarshal(d["id"], &item.ID) != nil || json.Unmarshal(d["type"], &item.Type) != nil {
		return Resource{}
	}
	return item
}

func (c Collection[T]) validateResource(resource Resource, method, path string, expected Resource) error {
	if resource.ID <= 0 || strings.TrimSpace(resource.Type) == "" {
		return &ProtocolError{Method: method, Path: apiPath + "/" + path, Detail: "expected a resource with positive id and nonempty type"}
	}
	if !c.accepts(resource.Type) {
		return &ProtocolError{Method: method, Path: apiPath + "/" + path, Detail: "unexpected resource type"}
	}
	if expected.ID != 0 && resource.ID != expected.ID {
		return &ProtocolError{Method: method, Path: apiPath + "/" + path, Detail: "response resource ID does not match requested ID"}
	}
	if expected.Type != "" && resource.Type != expected.Type {
		return &ProtocolError{Method: method, Path: apiPath + "/" + path, Detail: "response resource type does not match submitted type"}
	}
	return nil
}

func (c Collection[T]) check() error {
	if c.err != nil {
		return c.err
	}
	if c.client == nil {
		return fmt.Errorf("bam: uninitialized collection")
	}
	return nil
}

func (c Collection[T]) itemPath(id int64) (string, error) {
	if err := c.check(); err != nil {
		return "", err
	}
	if id <= 0 {
		return "", fmt.Errorf("bam: resource ID must be positive")
	}
	path := c.collection
	if c.isLinked {
		path = c.path
	}
	return path + "/" + strconv.FormatInt(id, 10), nil
}
