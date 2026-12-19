package httpclient

import "io"

// File is a file sent as a request body, whole or as a member of a
// multipart/form-data object payload. Its Body is streamed, never read
// into memory.
type File struct {
	Name        string // a multipart part's filename; "" is "file"
	ContentType string // "" is application/octet-stream
	Size        int64  // bytes Body holds; -1 when unknown
	Body        io.Reader
}
