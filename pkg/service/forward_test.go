package service

import (
	"net/http"
	"testing"

	"github.com/chromedp/cdproto/network"
	"github.com/grafana/grafana-image-renderer/pkg/config"
	"github.com/stretchr/testify/require"
)

func TestForwardHeaders(t *testing.T) {
	const targetURL = "https://grafana.example:443/dashboard"
	incoming := http.Header{
		"X-First":     {"one"},
		"X-Second":    {"two"},
		"X-Other":     {"private"},
		"X-Duplicate": {"one", "two"},
		"X-Empty":     {""},
	}
	base := NewBrowserService(config.BrowserConfig{ForwardHeaders: []string{"x-first", "X-Second", "X-Missing", "X-Duplicate", "X-Empty"}}, nil)
	scoped := base.WithForwardedHeaders(targetURL, "Grafana.example", incoming)
	for _, target := range []string{"https://grafana.example/dashboard", "https://grafana.example:443/api"} {
		headers := network.Headers{"x-FIRST": "page", "Accept": "text/html"}
		scoped.forwardHeaders(target, headers)
		require.Equal(t, network.Headers{"X-First": "one", "X-Second": "two", "Accept": "text/html"}, headers)
	}
	for _, target := range []string{
		"http://grafana.example",
		"https://grafana.example:8443",
		"https://sub.grafana.example",
		"https://grafana.example.invalid",
		"https://grafana.example@other.example",
		"file://grafana.example/test",
		"https://%",
	} {
		headers := network.Headers{}
		scoped.forwardHeaders(target, headers)
		require.Empty(t, headers, target)
	}
	for name, browser := range map[string]*BrowserService{
		"original service": base,
		"wrong domain":     base.WithForwardedHeaders(targetURL, "other.example", incoming),
		"missing domain":   base.WithForwardedHeaders(targetURL, "", incoming),
		"next request":     base.WithForwardedHeaders(targetURL, "grafana.example", nil),
		"disabled":         NewBrowserService(config.BrowserConfig{}, nil).WithForwardedHeaders(targetURL, "grafana.example", incoming),
	} {
		headers := network.Headers{}
		browser.forwardHeaders("https://grafana.example", headers)
		require.Empty(t, headers, name)
	}
}
