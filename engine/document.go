package engine

import (
	"time"

	"github.com/speakeasy-api/openapi/arazzo"
)

// Document is a parsed Arazzo document with its source descriptions.
type Document struct {
	Arazzo  *arazzo.Arazzo
	Sources *arazzo.SourceDocuments
	// Imports holds one Document per arazzo source description whose workflows
	// a reachable workflow references, by source description name. The library
	// loads one level only, so the caller loads imported documents' sources.
	// Along referenced paths the tree must be acyclic: referencing a document
	// that already imports the referencing one is an import cycle.
	Imports map[string]Document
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
