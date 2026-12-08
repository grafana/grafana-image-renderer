package config

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // include fallback tzdata if none exist on the file system

	"github.com/chromedp/cdproto/network"
	"github.com/grafana/grafana-image-renderer/pkg/sandbox"
	"github.com/urfave/cli/v3"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

type LoggingConfig struct {
	// Level is the minimum level to log.
	Level LogLevel
	// Format is the log output format.
	Format LogFormat
}

func LoggingFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:    "log.level",
			Usage:   fmt.Sprintf("The minimum level to log at (enum: %s, %s, %s, %s) [config: log.level]", LogLevelDebug, LogLevelInfo, LogLevelWarn, LogLevelError),
			Value:   LogLevelInfo.String(),
			Sources: FromConfig("log.level", "LOG_LEVEL"),
			Validator: func(s string) error {
				if _, err := LogLevel(s).ToSlog(); err != nil {
					return err
				}
				return nil
			},
		},
		&cli.StringFlag{
			Name:    "log.format",
			Usage:   fmt.Sprintf("The log output format (enum: %s, %s) [config: log.format]", LogFormatText, LogFormatJSON),
			Value:   LogFormatText.String(),
			Sources: FromConfig("log.format", "LOG_FORMAT"),
			Validator: func(s string) error {
				switch LogFormat(strings.ToLower(s)) {
				case LogFormatText, LogFormatJSON:
					return nil
				default:
					return fmt.Errorf("unknown log format: %s", s)
				}
			},
		},
	}
}

func LoggingConfigFromCommand(c *cli.Command) (LoggingConfig, error) {
	return LoggingConfig{
		Level:  LogLevel(c.String("log.level")),
		Format: LogFormat(c.String("log.format")),
	}, nil
}

type LogLevel string

const (
	LogLevelDebug LogLevel = "debug"
	LogLevelInfo  LogLevel = "info"
	LogLevelWarn  LogLevel = "warn"
	LogLevelError LogLevel = "error"
)

func (l LogLevel) String() string {
	return string(l)
}

type LogFormat string

const (
	LogFormatText LogFormat = "text"
	LogFormatJSON LogFormat = "json"
)

func (f LogFormat) String() string {
	return string(f)
}

func (l LogLevel) ToSlog() (slog.Leveler, error) {
	switch LogLevel(strings.ToLower(string(l))) {
	case LogLevelDebug:
		return slog.LevelDebug, nil
	case LogLevelInfo:
		return slog.LevelInfo, nil
	case LogLevelWarn:
		return slog.LevelWarn, nil
	case LogLevelError:
		return slog.LevelError, nil
	default:
		return nil, fmt.Errorf("unknown log level: %s", l)
	}
}

type APIConfig struct {
	// DefaultEncoding is the encoding to use when the 'encoding' query parameter is not specified. One of: "pdf", "png".
	DefaultEncoding string

	// APISilenceRequestLogPath allows silencing the HTTP request logs for a certain path. It requires a direct match.
	APISilenceRequestLogPath []string
}

func APIFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:    "api.default-encoding",
			Usage:   "The default encoding for render requests when not specified. (values: pdf, png) [config: api.default-encoding]",
			Value:   "pdf",
			Sources: FromConfig("api.default-encoding", "API_DEFAULT_ENCODING"),
			Validator: func(e string) error {
				if e != "pdf" && e != "png" {
					return fmt.Errorf("invalid api default-encoding: %s", e)
				}

				return nil
			},
		},
		&cli.StringSliceFlag{
			Name:    "api.silence-request-log-path",
			Usage:   "Allows silencing the HTTP request logs for a certain path. It requires a direct match. Multiple values can be passed separated by comma or multiple flags. Examples: '/healthz', '/render/version'. [config: api.silence-request-log-path]",
			Sources: FromConfig("api.silence-request-log-path", "API_SILENCE_REQUEST_LOG_PATH"),
			Validator: func(paths []string) error {
				dup := make(map[string]struct{}, 0)

				for _, path := range paths {
					if strings.TrimSpace(path) == "" {
						return fmt.Errorf("path must not be empty")
					}

					if _, ok := dup[path]; ok {
						return fmt.Errorf("duplicate path %v not allowed", path)
					}

					dup[path] = struct{}{}
				}

				return nil
			},
		},
	}
}

func APIConfigFromCommand(c *cli.Command) (APIConfig, error) {
	return APIConfig{
		DefaultEncoding:          c.String("api.default-encoding"),
		APISilenceRequestLogPath: c.StringSlice("api.silence-request-log-path"),
	}, nil
}

type ServerConfig struct {
	// Addr is the HTTP address to listen on.
	// This must be a TCP address, e.g. ":8080" or "[::1]:1234".
	Addr string
	// AuthTokens are the tokens that must be presented in the X-Auth-Token header to authorize requests.
	AuthTokens      []string
	CertificateFile string
	KeyFile         string
	MinTLSVersion   TLSVersion
}

func ServerFlags() []cli.Flag {
	return slices.Concat(
		[]cli.Flag{
			&cli.StringFlag{
				Name:    "server.addr",
				Usage:   "The address to listen on for HTTP requests. [config: server.addr]",
				Value:   ":8081",
				Sources: FromConfig("server.addr", "SERVER_ADDR"),
			},
			&cli.StringSliceFlag{
				Name:    "server.auth-token",
				Aliases: []string{"server.auth-tokens", "server.token", "server.tokens"},
				Usage:   "The X-Auth-Token header value that must be sent to the service to permit requests. May be repeated. [config: server.auth-token]",
				Value:   []string{"-"},
				Sources: FromConfig("server.auth-token", "AUTH_TOKEN"),
			},
			&cli.StringFlag{
				Name:      "server.certificate-file",
				Aliases:   []string{"server.certificate", "server.cert-file", "server.cert"},
				Usage:     "A path to a TLS certificate file to use for HTTPS. If not set, HTTP is used. [config: server.certificate-file]",
				TakesFile: true,
				Sources:   FromConfig("server.certificate-file", "SERVER_CERTIFICATE_FILE"),
			},
			&cli.StringFlag{
				Name:      "server.key-file",
				Aliases:   []string{"server.key"},
				Usage:     "A path to a TLS key file to use for HTTPS. [config: server.key-file]",
				TakesFile: true,
				Sources:   FromConfig("server.key-file", "SERVER_KEY_FILE"),
			},
			&cli.StringFlag{
				Name:    "server.min-tls-version",
				Usage:   "The minimum TLS version to accept for HTTPS connections. (enum: 1.0, 1.1, 1.2, 1.3) [config: server.min-tls-version]",
				Value:   "1.2",
				Sources: FromConfig("server.min-tls-version", "SERVER_MIN_TLS_VERSION"),
			},
		},
	)
}

func ServerConfigFromCommand(c *cli.Command) (ServerConfig, error) {
	minTLSVersion := TLSVersion(c.String("server.min-tls-version"))
	if _, err := minTLSVersion.ToTLSConstant(); err != nil {
		return ServerConfig{}, fmt.Errorf("invalid server min-tls-version: %w", err)
	}

	return ServerConfig{
		Addr:            c.String("server.addr"),
		AuthTokens:      c.StringSlice("server.auth-token"),
		CertificateFile: c.String("server.certificate-file"),
		KeyFile:         c.String("server.key-file"),
		MinTLSVersion:   minTLSVersion,
	}, nil
}

type TLSVersion string

const (
	TLSVersion1_0 TLSVersion = "1.0"
	TLSVersion1_1 TLSVersion = "1.1"
	TLSVersion1_2 TLSVersion = "1.2"
	TLSVersion1_3 TLSVersion = "1.3"
)

func (v TLSVersion) String() string {
	return string(v)
}

func (v TLSVersion) ToTLSConstant() (uint16, error) {
	switch v {
	case TLSVersion1_0:
		return tls.VersionTLS10, nil
	case TLSVersion1_1:
		return tls.VersionTLS11, nil
	case TLSVersion1_2:
		return tls.VersionTLS12, nil
	case TLSVersion1_3:
		return tls.VersionTLS13, nil
	default:
		return 0, fmt.Errorf("unknown TLS version: %s", v)
	}
}

type TracingConfig struct {
	Endpoint           string
	Insecure           *bool
	Headers            map[string]string
	Compressor         string
	Timeout            time.Duration
	TrustedCertificate string
	ClientCertificate  string
	ClientKey          string
	ServiceName        string
}

func TracingFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:    "tracing.endpoint",
			Usage:   "The tracing endpoint to send spans to. Use grpc://, http://, or https:// to specify the protocol (grpc:// is implied). [config: tracing.endpoint]",
			Sources: FromConfig("tracing.endpoint", "TRACING_ENDPOINT"),
			Validator: func(s string) error {
				before, _, found := strings.Cut(s, "://")
				if !found {
					return nil // grpc://
				}
				switch before {
				case "grpc", "http", "https":
					return nil
				default:
					return fmt.Errorf("unknown protocol scheme in tracing endpoint: %s", before)
				}
			},
		},
		&cli.BoolFlag{
			Name:    "tracing.insecure",
			Usage:   "Whether to skip TLS verification when connecting. If set, the scheme in the endpoint is overridden to be insecure. [config: tracing.insecure]",
			Sources: FromConfig("tracing.insecure", "TRACING_INSECURE"),
		},
		&cli.StringSliceFlag{
			Name:    "tracing.header",
			Aliases: []string{"tracing.headers"},
			Usage:   "A header to add to requests to the tracing endpoint. Syntax is `${key}=${value}`. May be repeated. This is useful for things like authentication. [config: tracing.header]",
			Sources: FromConfig("tracing.header", "TRACING_HEADER"),
			Validator: func(s []string) error {
				for _, kv := range s {
					if !strings.Contains(kv, "=") {
						return fmt.Errorf("invalid tracing header, missing =: %s", kv)
					}
				}
				return nil
			},
		},
		&cli.StringFlag{
			Name:    "tracing.compressor",
			Usage:   "The compression algorithm to use when sending traces. (enum: none, gzip) [config: tracing.compressor]",
			Value:   "none",
			Sources: FromConfig("tracing.compressor", "TRACING_COMPRESSOR"),
			Validator: func(s string) error {
				if s == "" || s == "none" || s == "gzip" {
					return nil
				}
				return fmt.Errorf("invalid tracing compressor: %s", s)
			},
		},
		&cli.DurationFlag{
			Name:    "tracing.timeout",
			Usage:   "The timeout for requests to the tracing endpoint. [config: tracing.timeout]",
			Value:   10 * time.Second,
			Sources: FromConfig("tracing.timeout", "TRACING_TIMEOUT"),
		},
		&cli.StringFlag{
			Name:      "tracing.trusted-certificate",
			Usage:     "A path to a PEM-encoded certificate to use as a trusted root when connecting to the tracing endpoint over gRPC or HTTPS. [config: tracing.trusted_certificate]",
			TakesFile: true,
			// FIXME(v6): rename config key to `trusted-certificate` on next major version.
			Sources: FromConfig("tracing.trusted_certificate", "TRACING_TRUSTED_CERTIFICATE"),
		},
		&cli.StringFlag{
			Name:      "tracing.client-certificate",
			Usage:     "A path to a PEM-encoded client certificate to use for mTLS when connecting to the tracing endpoint over gRPC or HTTPS. [config: tracing.client_certificate]",
			TakesFile: true,
			// FIXME(v6): rename config key to `client-certificate` on next major version.
			Sources: FromConfig("tracing.client_certificate", "TRACING_CLIENT_CERTIFICATE"),
		},
		&cli.StringFlag{
			Name:      "tracing.client-key",
			Usage:     "A path to a PEM-encoded client key to use for mTLS when connecting to the tracing endpoint over gRPC or HTTPS. [config: tracing.client_key]",
			TakesFile: true,
			// FIXME(v6): rename config key to `client-key` on next major version.
			Sources: FromConfig("tracing.client_key", "TRACING_CLIENT_KEY"),
		},
		&cli.StringFlag{
			Name:  "tracing.service-name",
			Usage: "The service name to use in traces. [config: tracing.service_name]",
			Value: "grafana-image-renderer",
			// FIXME(v6): rename config key to `service-name` on next major version.
			Sources: FromConfig("tracing.service_name", "TRACING_SERVICE_NAME"),
		},
	}
}

func TracingConfigFromCommand(c *cli.Command) (TracingConfig, error) {
	headers := make(map[string]string)
	for _, kv := range c.StringSlice("tracing.header") {
		k, v, found := strings.Cut(kv, "=")
		if !found {
			return TracingConfig{}, fmt.Errorf("invalid tracing header, missing =: %s", kv)
		}
		headers[k] = v
	}

	var insecure *bool
	if c.IsSet("tracing.insecure") {
		v := c.Bool("tracing.insecure")
		insecure = &v
	}

	return TracingConfig{
		Endpoint:           c.String("tracing.endpoint"),
		Insecure:           insecure,
		Headers:            headers,
		Compressor:         c.String("tracing.compressor"),
		Timeout:            c.Duration("tracing.timeout"),
		TrustedCertificate: c.String("tracing.trusted-certificate"),
		ClientCertificate:  c.String("tracing.client-certificate"),
		ClientKey:          c.String("tracing.client-key"),
		ServiceName:        c.String("tracing.service-name"),
	}, nil
}

type BrowserConfig struct {
	// Path is the path to the browser binary.
	// This is resolved against PATH.
	Path string
	// Flags are the parameters to pass to the browser.
	// A leading `--` is implied, but still valid to pass in.
	Flags []string
	// GPU indicates whether to enable GPU support in the browser.
	GPU bool
	// Sandbox indicates whether to enable the browser's sandbox.
	// This may require extra configuration on the service to work properly in Kubernetes and similar environments, but in exchange, it is a very good security practice.
	Sandbox bool
	// Namespaced indicates whether to run the browser in a new namespace jail.
	// This is implemented by the service itself. It requires Linux and some capabilities (CAP_SYS_ADMIN, CAP_SYS_CHROOT) or a privileged user.
	// Most users don't need this, but it may be interesting for users who care more about security than performance.
	Namespaced bool
	// WSURLReadTimeout is the timeout for reading the WebSocket URL when connecting to the browser.
	// If <= 0, the chromedp default (20 seconds) is used.
	WSURLReadTimeout time.Duration
	// Sets the default User-Agent header for browser requests. If not set, Chromium's default will be used instead.
	UserAgent string
	// TimeZone is the timezone for the browser to use.
	TimeZone *time.Location // DeepClone: can be copied, because the value should be immutable
	// Cookies are injected into the browser for every request.
	// The browser will only send cookies to the domains they are valid for, in the situations they are valid to share.
	Cookies []*network.SetCookieParams // DeepClone: values can't just be copied
	// Headers are set on every request the browser makes, not only to a specific domain.
	// This is useful to pass around trace IDs and similar, but should be avoided for sensitive data (e.g. authentication).
	Headers network.Headers // DeepClone: can't just be copied (is a map)
	// DefaultRequestConfig contains default settings for handling rendering requests. Overrides for specific URL patterns can be configured separately.
	DefaultRequestConfig RequestConfig
	// RequestConfigOverrides contains pre-parsed request configurations for specific URL regex patterns.
	// Each override contains a precompiled regex and its associated RequestConfig.
	RequestConfigOverrides []RequestConfigOverride
	// Reuse configures keeping browsers running between renders.
	Reuse BrowserReuseConfig
}

// BrowserReuseConfig configures keeping a browser running between renders, rather than launching a new one for every render.
// Every render still gets its own browser context (like an incognito window), so cookies, storage, and caches are never shared between renders.
type BrowserReuseConfig struct {
	// Enabled makes renders share a long-lived browser process.
	Enabled bool
	// MaxRenders is how many renders a browser may serve before it is replaced by a new one.
	// This bounds the impact of memory leaks and other long-lived state in the browser.
	MaxRenders int
	// IdleTimeout is how long a browser may sit without any renders before it is stopped.
	// If <= 0, idle browsers are kept running.
	IdleTimeout time.Duration
}

// RequestConfigOverride pairs a precompiled regex pattern with its RequestConfig.
type RequestConfigOverride struct {
	Pattern *regexp.Regexp
	Config  RequestConfig
}

type RequestConfig struct {
	// We will scroll the entire web-page by the entire viewport over and over until we have seen everything.
	// That means for a viewport that is 500px high, and a webpage that is 2500px high, we will scroll 5 times, meaning a total wait duration of 6 * duration (as we have to wait on the first & last scrolls as well).
	TimeBetweenScrolls time.Duration

	// MinWidth is the minimum width of the browser viewport.
	// If larger than MaxWidth, MaxWidth is used instead.
	MinWidth int
	// MinHeight is the minimum height of the browser viewport.
	// If larger than MaxHeight, MaxHeight is used instead.
	MinHeight int
	// MaxWidth is the maximum width of the browser viewport.
	// A request cannot request a larger browser viewport than this.
	// If negative, it is ignored.
	MaxWidth int
	// MaxHeight is the maximum height of the browser viewport.
	// A request cannot request a larger browser viewport than this, except for when capturing full-page screenshots.
	// If negative, it is ignored.
	MaxHeight int
	// PageScaleFactor is the default page/device scale factor used for rendering.
	PageScaleFactor float64
	// MaxPageScaleFactor is the maximum page/device scale factor a request may use.
	// Requests that ask for a larger scale are clamped to this value.
	// Must be positive.
	MaxPageScaleFactor float64
	Landscape          bool

	// Readiness properties are a "best guess" configuration for waiting for the page to be ready for capture
	// ReadinessTimeout is the maximum time to wait for the web-page to become ready (i.e. no longer loading anything).
	ReadinessTimeout           time.Duration
	ReadinessIterationInterval time.Duration
	// ReadinessWaitForNQueryCycles is the number of readiness checks that must pass consecutively before considering the page ready. This handles the case where queries drop to 0 briefly before incrementing again.
	ReadinessWaitForNQueryCycles int
	// ReadinessPriorWait is the time to wait before checking for how ready the page is.
	// This lets you force the webpage to take a beat and just do its thing before the service starts looking for whether it's time to render anything.
	ReadinessPriorWait              time.Duration
	ReadinessDisableQueryWait       bool
	ReadinessFirstQueryTimeout      time.Duration
	ReadinessQueriesTimeout         time.Duration
	ReadinessDisableNetworkWait     bool
	ReadinessNetworkIdleTimeout     time.Duration
	ReadinessDisableDOMHashCodeWait bool
	ReadinessDOMHashCodeTimeout     time.Duration

	// ForcePollingMode forces the renderer to poll for scenes' query running count variable to detect when rendering is done, rather than use an event-based approach even when that is available.
	ForcePollingMode bool
}

func (c BrowserConfig) DeepClone() BrowserConfig {
	cpy := c
	for i, cookie := range c.Cookies {
		cloned := *cookie
		cpy.Cookies[i] = &cloned
	}
	cpy.Headers = network.Headers(maps.Clone(c.Headers))
	cpy.RequestConfigOverrides = slices.Clone(c.RequestConfigOverrides)
	return cpy
}

// LookupRequestConfig returns the request config for a given URL, either the default config or an override config if the URL matches one of the override patterns.
// If there are multiple potential matches, only the first one is used.
func (c *BrowserConfig) LookupRequestConfig(span trace.Span, url string) RequestConfig {
	for _, override := range c.RequestConfigOverrides {
		if override.Pattern.MatchString(url) {
			span.AddEvent("request config override matched", trace.WithAttributes(
				attribute.String("pattern", override.Pattern.String()),
				attribute.String("url", url),
			))
			return override.Config
		}
	}
	return c.DefaultRequestConfig
}

// ApplyAll applies the function to both the default request config and to the overrides. It mutates the BrowserConfig instance.
func (c *BrowserConfig) ApplyAll(fn func(*RequestConfig)) {
	fn(&c.DefaultRequestConfig)

	for i := range c.RequestConfigOverrides {
		fn(&c.RequestConfigOverrides[i].Config)
	}
}

func BrowserFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:      "browser.path",
			Usage:     "The path to the browser's binary. This is resolved against PATH. [config: browser.path]",
			TakesFile: true,
			Value:     "chromium",
			Sources:   FromConfig("browser.path", "BROWSER_PATH"),
		},
		&cli.StringFlag{
			Name:    "browser.flag",
			Aliases: []string{"browser.flags"},
			Usage:   "Flags to pass to the browser. These are syntaxed `--${flag}` or `--${flag}=${value}`. Note the required `--` prefix for each flag. [config: browser.flag]",
			Sources: FromConfig("browser.flag", "BROWSER_FLAG", "BROWSER_FLAGS"),
		},
		&cli.BoolFlag{
			Name:    "browser.gpu",
			Usage:   "Enable GPU support in the browser. [config: browser.gpu]",
			Sources: FromConfig("browser.gpu", "BROWSER_GPU"),
		},
		&cli.BoolFlag{
			Name:    "browser.sandbox",
			Usage:   "Enable the browser's sandbox. Sets the `no-sandbox` flag to `false` for you. [config: browser.sandbox]",
			Sources: FromConfig("browser.sandbox", "BROWSER_SANDBOX"),
		},
		&cli.BoolFlag{
			Name:    "browser.namespaced",
			Usage:   "Enable namespacing the browser. This requires Linux and the CAP_SYS_ADMIN and CAP_SYS_CHROOT capabilities, or a privileged user. [config: browser.namespaced]",
			Sources: FromConfig("browser.namespaced", "BROWSER_NAMESPACED"),
			Validator: func(b bool) error {
				if b {
					ctx, cancel := context.WithTimeout(context.Background(), time.Second*5)
					defer cancel()
					if !sandbox.Supported(ctx) {
						// We could just not do the sandbox, but we don't want to employ a less secure environment than requested.
						// If this is important to the user, they will have to disable this themselves rather than silently be unaware.
						return fmt.Errorf("browser namespacing is not supported on this system")
					}
				}
				return nil
			},
		},
		&cli.DurationFlag{
			Name:    "browser.ws-url-read-timeout",
			Usage:   "The timeout for reading the WebSocket URL when connecting to the browser. If <= 0, uses chromedp default (20s). [config: browser.ws-url-read-timeout]",
			Value:   0,
			Sources: FromConfig("browser.ws-url-read-timeout", "BROWSER_WS_URL_READ_TIMEOUT"),
		},
		&cli.StringFlag{
			Name:    "browser.user-agent",
			Usage:   "Sets the default User-Agent header for browser requests. If not set, Chromium's default will be used instead. [config: browser.user-agent]",
			Sources: FromConfig("browser.user-agent", "BROWSER_USER_AGENT"),
		},
		&cli.StringFlag{
			Name:    "browser.timezone",
			Aliases: []string{"browser.tz", "browser.time-zone"},
			Usage:   "The timezone for the browser to use, e.g. 'America/New_York'. [config: browser.timezone]",
			Value:   "Etc/UTC",
			Sources: FromConfig("browser.timezone", "BROWSER_TIMEZONE", "TZ" /* standard practice in containers */),
		},
		&cli.StringSliceFlag{
			Name:    "browser.header",
			Aliases: []string{"browser.headers"},
			Usage:   "Headers to add to every request the browser makes. Syntax is `${key}=${value}`. May be repeated. [config: browser.header]",
			Sources: FromConfig("browser.header", "BROWSER_HEADER"),
			Validator: func(s []string) error {
				for _, kv := range s {
					if !strings.Contains(kv, "=") {
						return fmt.Errorf("invalid browser header, missing =: %s", kv)
					}
				}
				return nil
			},
		},
		&cli.DurationFlag{
			Name:    "browser.time-between-scrolls",
			Usage:   "The time between scroll events when capturing a full-page screenshot. [config: browser.time-between-scrolls]",
			Value:   time.Millisecond * 50,
			Sources: FromConfig("browser.time-between-scrolls", "BROWSER_TIME_BETWEEN_SCROLLS"),
		},
		&cli.DurationFlag{
			Name:    "browser.readiness.timeout",
			Usage:   "The maximum time to wait for a web-page to become ready (i.e. no longer loading anything). If <= 0, the timeout is disabled. [config: browser.readiness.timeout]",
			Value:   time.Second * 30,
			Sources: FromConfig("browser.readiness.timeout", "BROWSER_READINESS_TIMEOUT"),
		},
		&cli.DurationFlag{
			Name:    "browser.readiness.iteration-interval",
			Usage:   "How long to wait between each iteration of checking whether the page is ready. Must be positive. [config: browser.readiness.iteration-interval]",
			Value:   time.Millisecond * 100,
			Sources: FromConfig("browser.readiness.iteration-interval", "BROWSER_READINESS_ITERATION_INTERVAL"),
			Validator: func(d time.Duration) error {
				if d <= 0 {
					return fmt.Errorf("browser readiness iteration-interval must be positive (got %v)", d)
				}
				return nil
			},
		},
		&cli.IntFlag{
			Name:    "browser.readiness.wait-for-n-query-cycles",
			Usage:   "The number of readiness checks that must pass consecutively before considering the page ready. [config: browser.readiness.wait-for-n-query-cycles]",
			Value:   1,
			Sources: FromConfig("browser.readiness.wait-for-n-query-cycles", "BROWSER_READINESS_WAIT_FOR_N_QUERY_CYCLES"),
			Validator: func(i int) error {
				if i < 1 {
					return fmt.Errorf("browser readiness wait-for-n-query-cycles must be at least 1 (got %d)", i)
				}
				return nil
			},
		},
		&cli.DurationFlag{
			Name:    "browser.readiness.prior-wait",
			Usage:   "The time to wait before checking for how ready the page is. This lets you force the webpage to take a beat and just do its thing before the service starts looking for whether it's time to render anything. If <= 0, this is disabled. [config: browser.readiness.prior-wait]",
			Value:   time.Second,
			Sources: FromConfig("browser.readiness.prior-wait", "BROWSER_READINESS_PRIOR_WAIT"),
		},
		&cli.BoolFlag{
			Name:    "browser.readiness.disable-query-wait",
			Usage:   "Disable waiting for queries to finish before capturing. [config: browser.readiness.disable-query-wait]",
			Sources: FromConfig("browser.readiness.disable-query-wait", "BROWSER_READINESS_DISABLE_QUERY_WAIT"),
		},
		&cli.DurationFlag{
			Name:    "browser.readiness.give-up-on-first-query",
			Usage:   "How long to wait before giving up on a first query being registered. If <= 0, the give-up is disabled. [config: browser.readiness.give-up-on-first-query]",
			Value:   time.Second * 3,
			Sources: FromConfig("browser.readiness.give-up-on-first-query", "BROWSER_READINESS_GIVE_UP_ON_FIRST_QUERY"),
		},
		&cli.DurationFlag{
			Name:    "browser.readiness.give-up-on-all-queries",
			Usage:   "How long to wait before giving up on all running queries. If <= 0, the give-up is disabled. [config: browser.readiness.give-up-on-all-queries]",
			Value:   0,
			Sources: FromConfig("browser.readiness.give-up-on-all-queries", "BROWSER_READINESS_GIVE_UP_ON_ALL_QUERIES"),
		},
		&cli.BoolFlag{
			Name:    "browser.readiness.disable-network-wait",
			Usage:   "Disable waiting for network requests to finish before capturing. [config: browser.readiness.disable-network-wait]",
			Sources: FromConfig("browser.readiness.disable-network-wait", "BROWSER_READINESS_DISABLE_NETWORK_WAIT"),
		},
		&cli.DurationFlag{
			Name:    "browser.readiness.network-idle-timeout",
			Usage:   "How long to wait before giving up on the network being idle. If <= 0, the timeout is disabled. [config: browser.readiness.network-idle-timeout]",
			Value:   0,
			Sources: FromConfig("browser.readiness.network-idle-timeout", "BROWSER_READINESS_NETWORK_IDLE_TIMEOUT"),
		},
		&cli.BoolFlag{
			Name:    "browser.readiness.disable-dom-hashcode-wait",
			Usage:   "Disable waiting for the DOM to stabilize (i.e. not change) before capturing. [config: browser.readiness.disable-dom-hashcode-wait]",
			Sources: FromConfig("browser.readiness.disable-dom-hashcode-wait", "BROWSER_READINESS_DISABLE_DOM_HASHCODE_WAIT"),
		},
		&cli.DurationFlag{
			Name:    "browser.readiness.dom-hashcode-timeout",
			Usage:   "How long to wait before giving up on the DOM stabilizing (i.e. not changing). If <= 0, the timeout is disabled. [config: browser.readiness.dom-hashcode-timeout]",
			Value:   0,
			Sources: FromConfig("browser.readiness.dom-hashcode-timeout", "BROWSER_READINESS_DOM_HASHCODE_TIMEOUT"),
		},
		&cli.IntFlag{
			Name:    "browser.min-width",
			Usage:   "The minimum width of the browser viewport. This is the default width in requests. [config: browser.min-width]",
			Value:   1000,
			Sources: FromConfig("browser.min-width", "BROWSER_MIN_WIDTH"),
			Validator: func(i int) error {
				if i < 100 {
					return fmt.Errorf("browser min-width must be at least 100")
				}
				return nil
			},
		},
		&cli.IntFlag{
			Name:    "browser.min-height",
			Usage:   "The minimum height of the browser viewport. This is the default height in requests. [config: browser.min-height]",
			Value:   500,
			Sources: FromConfig("browser.min-height", "BROWSER_MIN_HEIGHT"),
			Validator: func(i int) error {
				if i < 100 {
					return fmt.Errorf("browser min-height must be at least 100")
				}
				return nil
			},
		},
		&cli.IntFlag{
			Name:    "browser.max-width",
			Usage:   "The maximum width of the browser viewport. Requests cannot request a larger width than this. Negative means ignored. [config: browser.max-width]",
			Value:   3000,
			Sources: FromConfig("browser.max-width", "BROWSER_MAX_WIDTH"),
			Validator: func(i int) error {
				if i >= 0 && i < 100 {
					return fmt.Errorf("browser max-width must be at least 100, or negative to be ignored")
				}
				return nil
			},
		},
		&cli.IntFlag{
			Name:    "browser.max-height",
			Usage:   "The maximum height of the browser viewport. Requests cannot request a larger height than this, except for when capturing full-page screenshots. Negative means ignored. [config: browser.max-height]",
			Value:   3000,
			Sources: FromConfig("browser.max-height", "BROWSER_MAX_HEIGHT"),
			Validator: func(i int) error {
				if i >= 0 && i < 100 {
					return fmt.Errorf("browser max-height must be at least 100, or negative to be ignored")
				}
				return nil
			},
		},
		&cli.Float64Flag{
			Name:    "browser.page-scale-factor",
			Usage:   "The page scale factor of the browser. [config: browser.page-scale-factor]",
			Value:   1.0,
			Sources: FromConfig("browser.page-scale-factor", "BROWSER_PAGE_SCALE_FACTOR"),
			Validator: func(f float64) error {
				if f <= 0 {
					return fmt.Errorf("browser page-scale-factor must be positive")
				}
				return nil
			},
		},
		&cli.Float64Flag{
			Name:    "browser.max-page-scale-factor",
			Usage:   "The maximum page scale factor of the browser. Requests cannot request a larger scale than this. [config: browser.max-page-scale-factor]",
			Value:   4.0,
			Sources: FromConfig("browser.max-page-scale-factor", "BROWSER_MAX_PAGE_SCALE_FACTOR"),
			Validator: func(f float64) error {
				if f <= 0 {
					return fmt.Errorf("browser max-page-scale-factor must be positive")
				}
				return nil
			},
		},
		&cli.BoolFlag{
			Name:    "browser.portrait",
			Usage:   "Use a portrait viewport instead of the default landscape. [config: browser.portrait]",
			Sources: FromConfig("browser.portrait", "BROWSER_PORTRAIT"),
		},
		&cli.StringSliceFlag{
			Name:    "browser.override",
			Aliases: []string{"browser.overrides"},
			Usage:   "URL pattern override in format: 'pattern=--flag=value --flag2=value2'. Pattern is a regex. May be repeated. Example: --browser.override='^https://slow\\.example\\.com/.*=--browser.readiness.timeout=60s' [config: browser.override]",
			Sources: FromConfig("browser.override", "BROWSER_OVERRIDE"),
		},
		&cli.BoolFlag{
			Name:    "browser.force-polling-mode",
			Usage:   "Forces the renderer to poll for scenes' query running count variable to detect when rendering is done, rather than use an event-based approach even when that is available. [config: browser.force-polling-mode]",
			Sources: FromConfig("browser.force-polling-mode", "BROWSER_FORCE_POLLING_MODE"),
		},
		&cli.BoolFlag{
			Name:    "browser.reuse.enabled",
			Usage:   "Keep a browser running between renders instead of launching one per render. Every render still gets its own isolated browser context (like an incognito window). This greatly reduces CPU usage and latency under load, but means renders share a browser process. CSV renders always use a new browser. [config: browser.reuse.enabled]",
			Sources: FromConfig("browser.reuse.enabled", "BROWSER_REUSE_ENABLED"),
		},
		&cli.IntFlag{
			Name:    "browser.reuse.max-renders",
			Usage:   "How many renders a reused browser may serve before it is replaced by a new one. Must be at least 1. [config: browser.reuse.max-renders]",
			Value:   100,
			Sources: FromConfig("browser.reuse.max-renders", "BROWSER_REUSE_MAX_RENDERS"),
			Validator: func(i int) error {
				if i < 1 {
					return fmt.Errorf("browser reuse max-renders must be at least 1 (got %d)", i)
				}
				return nil
			},
		},
		&cli.DurationFlag{
			Name:    "browser.reuse.idle-timeout",
			Usage:   "How long a reused browser may sit idle before it is stopped. If <= 0, idle browsers are kept running. [config: browser.reuse.idle-timeout]",
			Value:   time.Minute,
			Sources: FromConfig("browser.reuse.idle-timeout", "BROWSER_REUSE_IDLE_TIMEOUT"),
		},
	}
}

// requestConfigFromCommand extracts RequestConfig fields from a CLI command.
// Used for both the default config and per-pattern overrides.
func requestConfigFromCommand(c *cli.Command) (RequestConfig, error) {
	minWidth := c.Int("browser.min-width")
	minHeight := c.Int("browser.min-height")
	maxWidth := c.Int("browser.max-width")
	maxHeight := c.Int("browser.max-height")
	pageScaleFactor := c.Float64("browser.page-scale-factor")
	maxPageScaleFactor := c.Float64("browser.max-page-scale-factor")

	if maxWidth >= 0 && minWidth > maxWidth {
		return RequestConfig{}, fmt.Errorf("browser min-width (%d) cannot be larger than max-width (%d)", minWidth, maxWidth)
	}
	if maxHeight >= 0 && minHeight > maxHeight {
		return RequestConfig{}, fmt.Errorf("browser min-height (%d) cannot be larger than max-height (%d)", minHeight, maxHeight)
	}
	if pageScaleFactor > maxPageScaleFactor {
		return RequestConfig{}, fmt.Errorf("browser page-scale-factor (%g) cannot be larger than max-page-scale-factor (%g)", pageScaleFactor, maxPageScaleFactor)
	}

	return RequestConfig{
		TimeBetweenScrolls:              c.Duration("browser.time-between-scrolls"),
		MinWidth:                        minWidth,
		MinHeight:                       minHeight,
		MaxWidth:                        maxWidth,
		MaxHeight:                       maxHeight,
		PageScaleFactor:                 pageScaleFactor,
		MaxPageScaleFactor:              maxPageScaleFactor,
		Landscape:                       !c.Bool("browser.portrait"),
		ReadinessTimeout:                c.Duration("browser.readiness.timeout"),
		ReadinessIterationInterval:      c.Duration("browser.readiness.iteration-interval"),
		ReadinessWaitForNQueryCycles:    c.Int("browser.readiness.wait-for-n-query-cycles"),
		ReadinessPriorWait:              c.Duration("browser.readiness.prior-wait"),
		ReadinessDisableQueryWait:       c.Bool("browser.readiness.disable-query-wait"),
		ReadinessFirstQueryTimeout:      c.Duration("browser.readiness.give-up-on-first-query"),
		ReadinessQueriesTimeout:         c.Duration("browser.readiness.give-up-on-all-queries"),
		ReadinessDisableNetworkWait:     c.Bool("browser.readiness.disable-network-wait"),
		ReadinessNetworkIdleTimeout:     c.Duration("browser.readiness.network-idle-timeout"),
		ReadinessDisableDOMHashCodeWait: c.Bool("browser.readiness.disable-dom-hashcode-wait"),
		ReadinessDOMHashCodeTimeout:     c.Duration("browser.readiness.dom-hashcode-timeout"),
		ForcePollingMode:                c.Bool("browser.force-polling-mode"),
	}, nil
}

func BrowserConfigFromCommand(c *cli.Command) (BrowserConfig, error) {
	timeZone := time.UTC
	if tz := c.String("browser.timezone"); tz != "" {
		var err error
		timeZone, err = time.LoadLocation(tz)
		if err != nil {
			return BrowserConfig{}, fmt.Errorf("invalid browser timezone %q: %w", tz, err)
		}
	}

	var headers network.Headers
	if hdrs := c.StringSlice("browser.header"); len(hdrs) > 0 {
		headers = make(network.Headers, len(hdrs))
		for _, kv := range hdrs {
			h, v, _ := strings.Cut(kv, "=")
			headers[h] = v
		}
	}

	defaultRequestConfig, err := requestConfigFromCommand(c)
	if err != nil {
		return BrowserConfig{}, err
	}

	// Build per-pattern request config overrides at startup (eager evaluation)
	requestConfigOverrides, err := buildRequestConfigOverrides(c)
	if err != nil {
		return BrowserConfig{}, fmt.Errorf("failed to build request config overrides: %w", err)
	}

	return BrowserConfig{
		Path:             c.String("browser.path"),
		Flags:            customParseBrowserFlags(c.String("browser.flag")),
		GPU:              c.Bool("browser.gpu"),
		Sandbox:          c.Bool("browser.sandbox"),
		Namespaced:       c.Bool("browser.namespaced"),
		WSURLReadTimeout: c.Duration("browser.ws-url-read-timeout"),
		UserAgent:        c.String("browser.user-agent"),
		TimeZone:         timeZone,
		Cookies:          nil,
		Headers:          headers,

		DefaultRequestConfig:   defaultRequestConfig,
		RequestConfigOverrides: requestConfigOverrides,
		Reuse: BrowserReuseConfig{
			Enabled:     c.Bool("browser.reuse.enabled"),
			MaxRenders:  c.Int("browser.reuse.max-renders"),
			IdleTimeout: c.Duration("browser.reuse.idle-timeout"),
		},
	}, nil
}

// buildRequestConfigOverrides builds pre-parsed RequestConfig instances for each URL pattern override.
// It uses CLI re-parsing to apply overrides on top of the current config, providing eager validation.
// Regex patterns are compiled at startup for efficient matching at request time.
func buildRequestConfigOverrides(c *cli.Command) ([]RequestConfigOverride, error) {
	overrides := c.StringSlice("browser.override")
	if len(overrides) == 0 {
		return nil, nil
	}

	result := make([]RequestConfigOverride, 0, len(overrides))

	// Get the current flags as strings so we can re-parse with overrides
	baseFlags, err := reconstructFlags(c)
	if err != nil {
		return nil, fmt.Errorf("failed to reconstruct base flags: %w", err)
	}

	for _, override := range overrides {
		// Parse the override format: "pattern=--flag=value --flag2=value2"
		pattern, flagsStr, found := strings.Cut(override, "=")
		if !found {
			return nil, fmt.Errorf("invalid override format %q: expected 'pattern=--flag=value'", override)
		}

		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			return nil, fmt.Errorf("invalid override format %q: pattern cannot be empty", override)
		}

		// Compile the regex pattern (done once at startup)
		compiledPattern, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("invalid regex pattern %q: %w", pattern, err)
		}

		// Parse the override flags (space-separated)
		overrideFlags := parseOverrideFlags(flagsStr)

		// Build the config for this pattern by re-running CLI parsing with base + override flags
		overrideConfig, err := buildConfigWithOverrides(c, baseFlags, overrideFlags)
		if err != nil {
			return nil, fmt.Errorf("failed to build config for pattern %q: %w", pattern, err)
		}

		result = append(result, RequestConfigOverride{
			Pattern: compiledPattern,
			Config:  overrideConfig,
		})
	}

	return result, nil
}

// buildConfigWithOverrides creates a new RequestConfig by re-running CLI parsing
// with the base flags plus the override flags. This ensures all validation runs.
func buildConfigWithOverrides(original *cli.Command, baseFlags, overrideFlags []string) (RequestConfig, error) {
	var result RequestConfig
	var parseErr error

	// Create a clone command that only parses flags
	clone := &cli.Command{
		Flags: original.Flags,
		Action: func(ctx context.Context, c *cli.Command) error {
			var err error
			result, err = requestConfigFromCommand(c)
			return err
		},
		// Suppress all output
		Reader:    nopReader{},
		Writer:    nopWriter{},
		ErrWriter: nopWriter{},
	}

	// Combine base flags with override flags (overrides come last to take precedence)
	args := append([]string{""}, baseFlags...)
	args = append(args, overrideFlags...)

	if err := clone.Run(context.Background(), args); err != nil {
		return RequestConfig{}, err
	}

	return result, parseErr
}

// nopReader is a no-op io.Reader that returns EOF immediately.
type nopReader struct{}

func (nopReader) Read(p []byte) (n int, err error) {
	return 0, io.EOF
}

// nopWriter is a no-op io.Writer that discards all writes.
type nopWriter struct{}

func (nopWriter) Write(p []byte) (n int, err error) {
	return len(p), nil
}

type RateLimitConfig struct {
	// Disabled indicates whether rate limiting is disabled.
	Disabled bool

	// TrackerDecay is the number N in decaying averages, `avg = ((N-1)*avg + new) / N`.
	// This must be a minimum of 1, which will not use a slow-moving average at all.
	TrackerDecay int64
	// TrackerInterval is how often to sample process statistics on the browser processes.
	// This must be a minimum of 1ms.
	TrackerInterval time.Duration

	// MinLimit is the minimum number of requests to permit.
	// Even if we don't have slots for it, we will permit at least this many requests.
	// Set to 0 to disable minimum; this is generally not recommended, especially in containerised environments like Kubernetes.
	MinLimit uint32
	// MaxLimit is the maximum number of requests to permit.
	// Even if we have memory slots for more, we won't exceed this.
	// Set to 0 to disable maximum; this is generally the way to go in horizontally scaled deployments.
	MaxLimit uint32

	// MaxAvailable is the maximum amount of memory (in bytes) available to processes.
	// If there is more memory than this, we will only consider this amount.
	// Set to 0 to use all available memory.
	MaxAvailable uint64
	// MinMemoryPerBrowser is the minimum amount of memory (in bytes) each browser process is expected to use.
	// If the process tracker reports less, this is the value used. Otherwise, we use the process tracker's value.
	// Set to 0 to disable the minimum.
	MinMemoryPerBrowser uint64
	// Headroom is how much memory (in bytes) should be left after the request's browser takes its share.
	// If this cannot be accommodated, we will reject the request.
	// Set to 0 to disable headroom.
	Headroom uint64
}

func RateLimitFlags() []cli.Flag {
	return []cli.Flag{
		&cli.BoolFlag{
			Name:    "rate-limit.disabled",
			Usage:   "Disable rate limiting entirely. [config: rate-limit.disabled]",
			Sources: FromConfig("rate-limit.disabled", "RATE_LIMIT_DISABLED"),
		},
		&cli.Int64Flag{
			Name:    "rate-limit.process-tracker.decay",
			Usage:   "The decay factor N to use in slow-moving averages of process statistics, where `avg = ((N-1)*avg + new) / N`. Must be at least 1. [config: rate-limit.process-tracker.decay]",
			Value:   5,
			Sources: FromConfig("rate-limit.process-tracker.decay", "RATE_LIMIT_PROCESS_TRACKER_DECAY"),
			Validator: func(i int64) error {
				if i < 1 {
					return fmt.Errorf("rate-limit.process-tracker.decay must be at least 1")
				}
				return nil
			},
		},
		&cli.DurationFlag{
			Name:    "rate-limit.process-tracker.interval",
			Usage:   "How often to sample process statistics on the browser processes. Must be >= 1ms. [config: rate-limit.process-tracker.interval]",
			Value:   50 * time.Millisecond,
			Sources: FromConfig("rate-limit.process-tracker.interval", "RATE_LIMIT_PROCESS_TRACKER_INTERVAL"),
			Validator: func(d time.Duration) error {
				if d < time.Millisecond {
					return fmt.Errorf("rate-limit.process-tracker.interval must be at least 1ms")
				}
				return nil
			},
		},
		&cli.Uint32Flag{
			Name:    "rate-limit.min-limit",
			Usage:   "The minimum number of requests to permit. Ratelimiting will not reject requests if the number of currently running requests is below this value. Set to 0 to disable minimum (not recommended). [config: rate-limit.min-limit]",
			Value:   3,
			Sources: FromConfig("rate-limit.min-limit", "RATE_LIMIT_MIN_LIMIT"),
		},
		&cli.Uint32Flag{
			Name:    "rate-limit.max-limit",
			Usage:   "The maximum number of requests to permit. Ratelimiting will reject requests if the number of currently running requests is at or above this value. Set to 0 to disable maximum. The v4 service used 5 by default. [config: rate-limit.max-limit]",
			Value:   0,
			Sources: FromConfig("rate-limit.max-limit", "RATE_LIMIT_MAX_LIMIT"),
		},
		&cli.Uint64Flag{
			Name:    "rate-limit.max-available",
			Usage:   "The maximum amount of memory (in bytes) available to processes. If more memory exists, only this amount is used. 0 disables the maximum. [config: rate-limit.max-available]",
			Value:   0,
			Sources: FromConfig("rate-limit.max-available", "RATE_LIMIT_MAX_AVAILABLE"),
		},
		&cli.Uint64Flag{
			Name:    "rate-limit.min-memory-per-browser",
			Usage:   "The minimum amount of memory (in bytes) each browser process is expected to use. Set to 0 to disable the minimum. [config: rate-limit.min-memory-per-browser]",
			Value:   64 * 1024 * 1024, // 64 MiB
			Sources: FromConfig("rate-limit.min-memory-per-browser", "RATE_LIMIT_MIN_MEMORY_PER_BROWSER"),
		},
		&cli.Uint64Flag{
			Name:    "rate-limit.headroom",
			Usage:   "The amount of memory (in bytes) to leave as headroom after allocating memory for browser processes. Set to 0 to disable headroom. [config: rate-limit.headroom]",
			Value:   32 * 1024 * 1024, // 32 MiB
			Sources: FromConfig("rate-limit.headroom", "RATE_LIMIT_HEADROOM"),
		},
	}
}

func RateLimitConfigFromCommand(c *cli.Command) (RateLimitConfig, error) {
	return RateLimitConfig{
		Disabled:            c.Bool("rate-limit.disabled"),
		TrackerDecay:        c.Int64("rate-limit.process-tracker.decay"),
		TrackerInterval:     c.Duration("rate-limit.process-tracker.interval"),
		MinLimit:            c.Uint32("rate-limit.min-limit"),
		MaxLimit:            c.Uint32("rate-limit.max-limit"),
		MaxAvailable:        c.Uint64("rate-limit.max-available"),
		MinMemoryPerBrowser: c.Uint64("rate-limit.min-memory-per-browser"),
		Headroom:            c.Uint64("rate-limit.headroom"),
	}, nil
}
