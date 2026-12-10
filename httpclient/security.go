package httpclient

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/bckground/go-arazzo/engine"
)

// security is a resolved alternative.
type security struct {
	steps   []func(*request)
	mtlsKey string
}

func (s *security) apply(r *request) {
	for _, f := range s.steps {
		f(r)
	}
}

// resolveSecurity returns the first alternative whose secrets all resolve.
func (c *Client) resolveSecurity(ctx context.Context, alts []engine.SecurityRequirement) (*security, error) {
	for _, alt := range alts {
		n := 0
		for _, s := range alt {
			if s.Type == "mutualTLS" {
				n++
			}
		}
		if n > 1 {
			return nil, errors.New("httpclient: security alternative holds more than one mutualTLS scheme")
		}
	}
	unmet := map[string]bool{}
	for _, alt := range alts {
		sec, missing, err := c.resolveAlternative(ctx, alt)
		if err != nil {
			return nil, err
		}
		if len(missing) == 0 {
			return sec, nil
		}
		for _, k := range missing {
			unmet[k] = true
		}
	}
	keys := make([]string, 0, len(unmet))
	for k := range unmet {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return nil, fmt.Errorf(
		"httpclient: no satisfiable security alternative; unmet schemes: %s",
		strings.Join(keys, ", "),
	)
}

// resolveAlternative returns the keys that cannot be satisfied; error is for failures that end the call.
func (c *Client) resolveAlternative(ctx context.Context, alt engine.SecurityRequirement) (*security, []string, error) {
	sec := &security{}
	var missing []string
	for _, s := range alt {
		var (
			f   func(*request)
			err error
		)
		switch s.Type {
		case "apiKey":
			f, err = c.apiKey(ctx, s)
		case "http":
			switch strings.ToLower(s.Scheme) {
			case "basic":
				f, err = c.basic(ctx, s)
			case "bearer":
				f, err = c.bearer(ctx, s)
			default:
				err = errUnsupported
			}
		case "oauth2", "openIdConnect":
			f, err = c.bearer(ctx, s)
		case "mutualTLS":
			if _, err = c.certificate(ctx, s.Key); err == nil {
				sec.mtlsKey = s.Key
			}
		default:
			err = errUnsupported
		}
		switch {
		case err == nil:
			if f != nil {
				sec.steps = append(sec.steps, f)
			}
		case errors.Is(err, ErrSecretNotFound), errors.Is(err, errUnsupported):
			missing = append(missing, s.Key)
		default:
			return nil, nil, fmt.Errorf("httpclient: security scheme %q: %w", s.Key, err)
		}
	}
	return sec, missing, nil
}

var errUnsupported = errors.New("unsupported scheme")

func (c *Client) secret(ctx context.Context, key string) (string, error) {
	if c.secrets == nil {
		return "", ErrSecretNotFound
	}
	return c.secrets(ctx, key)
}

func (c *Client) apiKey(ctx context.Context, s engine.SecurityScheme) (func(*request), error) {
	v, err := c.secret(ctx, s.Key)
	if err != nil {
		return nil, err
	}
	switch s.In {
	case "header":
		return func(r *request) {
			if !r.params[paramKey("header", s.Name)] {
				r.Header.Set(s.Name, v)
			}
		}, nil
	case "query":
		return func(r *request) {
			if !r.params[paramKey("query", s.Name)] && !queryHas(r.querystring, s.Name) {
				r.query = append(r.query, escape(s.Name)+"="+escape(v))
				r.redact = append(r.redact, s.Name)
			}
		}, nil
	case "cookie":
		return func(r *request) {
			if !r.params[paramKey("cookie", s.Name)] {
				r.cookies = append(r.cookies, s.Name+"="+v)
			}
		}, nil
	}
	return nil, fmt.Errorf("apiKey location %q", s.In)
}

func authorization(value string) func(*request) {
	return func(r *request) {
		if !r.params[paramKey("header", "Authorization")] {
			r.Header.Set("Authorization", value)
		}
	}
}

func (c *Client) basic(ctx context.Context, s engine.SecurityScheme) (func(*request), error) {
	v, err := c.secret(ctx, s.Key)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(v, ":") {
		return nil, errors.New("basic secret must be user:password")
	}
	return authorization("Basic " + base64.StdEncoding.EncodeToString([]byte(v))), nil
}

func (c *Client) bearer(ctx context.Context, s engine.SecurityScheme) (func(*request), error) {
	v, err := c.secret(ctx, s.Key)
	if err != nil {
		return nil, err
	}
	return authorization("Bearer " + v), nil
}
