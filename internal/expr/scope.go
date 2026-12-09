package expr

// Message is a request, response or AsyncAPI message.
type Message struct {
	Header map[string][]string // case-insensitive lookup; first value wins
	Query  map[string]any
	Path   map[string]any
	Body   any
}

// WorkflowIO holds a workflow's inputs and outputs.
type WorkflowIO struct{ Inputs, Outputs map[string]any }

// Scope is everything an expression can read. Absent data resolves to nil.
type Scope struct {
	Inputs     map[string]any
	Steps      map[string]map[string]any // stepId -> outputs
	Outputs    map[string]any            // $outputs.<name>
	Workflows  map[string]WorkflowIO     // $workflows.<id>
	Sources    map[string]map[string]any // $sourceDescriptions.<name>.<field>
	Self       string
	URL        string
	Method     string
	StatusCode *int
	Request    *Message
	Response   *Message
	Message    *Message // $message (1.1)
}
