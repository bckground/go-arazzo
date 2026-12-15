package engine

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/speakeasy-api/openapi/arazzo"
	"github.com/speakeasy-api/openapi/marshaller"
	"github.com/speakeasy-api/openapi/validation"
	"go.yaml.in/yaml/v3"
)

// Document is a parsed Arazzo document with its source descriptions. Make one
// with NewDocument; the zero Document has no Arazzo document.
type Document struct {
	d *document
	// Imports holds one Document per arazzo source description whose workflows
	// a reachable workflow references, by source description name. The library
	// loads one level only, so the caller loads imported documents' sources.
	// Along referenced paths the tree must be acyclic: referencing a document
	// that already imports the referencing one is an import cycle.
	Imports map[string]Document
}

// document is what Compile reads of a Document: a private copy of the Arazzo
// document, validated and marshalled once. The library's validation and
// serialisation write to the document they work on, so they run here, before
// the copy is shared.
type document struct {
	arazzo  *arazzo.Arazzo
	sources *arazzo.SourceDocuments
	aliases error     // the YAML aliases would make validation overflow or stall; then nothing else is set
	invalid []Finding // error-severity validation findings
	yaml    []byte    // the copy, marshalled, for the snapshot fingerprint
}

// NewDocument makes a Document of a parsed Arazzo document and the documents
// loaded for its source descriptions. It first writes edits made to a's model
// back to a's YAML nodes, so a must not be in use elsewhere during the call;
// then it copies a. Compile reads the copy and sources and writes neither.
// Validation findings are reported by Compile.
func NewDocument(ctx context.Context, a *arazzo.Arazzo, sources *arazzo.SourceDocuments) (Document, error) {
	if a == nil {
		return Document{}, errors.New("engine: nil Arazzo document")
	}
	d := &document{sources: sources}
	if d.aliases = scanAliases(a.GetRootNode()); d.aliases != nil {
		return Document{d: d}, nil
	}
	if _, err := marshaller.Sync(ctx, a); err != nil {
		return Document{}, err
	}
	c, err := clone(ctx, a)
	if err != nil {
		return Document{}, err
	}
	d.arazzo = c
	errs := c.Validate(ctx)
	errs = append(errs, c.ValidateSources(ctx, sources)...)
	validation.SortValidationErrors(errs)
	for _, err := range errs {
		f := Finding{Message: err.Error()}
		var ve *validation.Error
		if errors.As(err, &ve) {
			if ve.Severity != validation.SeverityError {
				continue
			}
			f.Field = ve.Rule // the library exposes no path; line and column stay in Message
		}
		d.invalid = append(d.invalid, f)
	}
	var buf bytes.Buffer
	if err := arazzo.Marshal(ctx, c, &buf); err != nil {
		return Document{}, err
	}
	d.yaml = buf.Bytes()
	return Document{d: d}, nil
}

// clone copies a's YAML nodes, keeping their lines and aliases, and
// unmarshals the copy with a's formatting.
func clone(ctx context.Context, a *arazzo.Arazzo) (*arazzo.Arazzo, error) {
	core := a.GetCore()
	root := core.DocumentNode
	if root == nil {
		root = core.RootNode
	}
	if root == nil {
		return nil, errors.New("engine: Arazzo document has no YAML nodes")
	}
	var c arazzo.Arazzo
	if cfg := core.GetConfig(); cfg != nil {
		own := *cfg
		c.GetCore().SetConfig(&own)
	}
	// Unmarshalling errors repeat those the caller had when parsing a.
	if _, err := marshaller.UnmarshalNode(ctx, "", copyNode(root, map[*yaml.Node]*yaml.Node{}), &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// copyNode deep-copies the tree at n. A node reached twice, through an alias,
// is copied once.
func copyNode(n *yaml.Node, copies map[*yaml.Node]*yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	if c, ok := copies[n]; ok {
		return c
	}
	c := new(yaml.Node)
	*c = *n
	copies[n] = c
	c.Alias = copyNode(n.Alias, copies)
	if n.Content != nil {
		c.Content = make([]*yaml.Node, len(n.Content))
		for i, k := range n.Content {
			c.Content[i] = copyNode(k, copies)
		}
	}
	return c
}

// Config tunes compilation and execution.
type Config struct {
	// MaxRetryDelay caps the wait before any retry, from retryAfter or a
	// Retry-After header. Required: must be positive.
	MaxRetryDelay time.Duration `json:"maxRetryDelay"`
}

// SourceType is the kind of a source description.
type SourceType string

// Source types.
const (
	SourceOpenAPI  SourceType = "openapi"
	SourceAsyncAPI SourceType = "asyncapi"
)

// Requirement is a source description a workflow needs a client for.
type Requirement struct {
	Source   string           `json:"source"` // client key, as in Call.Source
	Type     SourceType       `json:"type"`
	Security []SecurityScheme `json:"security"`
}
