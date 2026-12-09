package engine

import (
	"time"

	"github.com/speakeasy-api/openapi/arazzo"
)

// Document is a parsed Arazzo document with its source descriptions.
type Document struct {
	Arazzo  *arazzo.Arazzo
	Sources *arazzo.SourceDocuments
	Imports map[string]Document
}

// Config tunes compilation and execution.
type Config struct {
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
	Source   string           `json:"source"`
	Type     SourceType       `json:"type"`
	Security []SecurityScheme `json:"security"`
}
