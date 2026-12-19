package httpclient

import "net/http"

//go:generate go-options -new=false -cmp=false -namespace=ClientOptions -option=ClientOption -imports=net/http -output=zz_generated.clientoptions.options.go clientOptions
type clientOptions struct {
	// overrides the document's servers.
	BaseURL string
	// sets the underlying HTTP client.
	HTTPClient *http.Client
	// sets the secret lookup.
	Secrets SecretFunc
	// sets the client certificate lookup for mutualTLS schemes.
	Certificates CertificateFunc
	// reads each response's body for the Result.
	ResponseBody ResponseBodyFunc
}
