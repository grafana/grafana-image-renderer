package service

import (
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/chromedp/cdproto/network"
)

type origin struct {
	scheme, hostname, port string
}

func requestOrigin(rawURL string) origin {
	u, err := url.Parse(rawURL)
	if err != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return origin{}
	}
	port := u.Port()
	if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		port = ""
	}
	return origin{u.Scheme, strings.ToLower(u.Hostname()), port}
}

// WithForwardedHeaders returns a request-local copy. Only the render target's
// origin is eligible, and only when the caller explicitly names its hostname.
func (s BrowserService) WithForwardedHeaders(targetURL, domain string, headers http.Header) *BrowserService {
	s.forwarded = nil
	if domain == "" || len(s.cfg.ForwardHeaders) == 0 {
		return &s
	}
	s.destination = requestOrigin(targetURL)
	if s.destination.hostname != strings.ToLower(domain) {
		return &s
	}
	for _, name := range s.cfg.ForwardHeaders {
		values := headers.Values(name)
		if len(values) != 1 || values[0] == "" {
			continue
		}
		if s.forwarded == nil {
			s.forwarded = make(map[string]string)
			// Raw DevTools messages can include credentials in multiple encodings.
			s.log = slog.New(slog.DiscardHandler)
		}
		s.forwarded[http.CanonicalHeaderKey(name)] = values[0]
	}
	return &s
}

// Fetch overrides apply to one hop. Check each redirect and subresource afresh.
func (s *BrowserService) forwardHeaders(target string, headers network.Headers) {
	if len(s.forwarded) == 0 || requestOrigin(target) != s.destination {
		return
	}
	for name := range headers {
		if _, ok := s.forwarded[http.CanonicalHeaderKey(name)]; ok {
			delete(headers, name)
		}
	}
	for name, value := range s.forwarded {
		headers[name] = value
	}
}
