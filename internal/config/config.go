// Package config loads and validates the opencode-go plugin configuration
// per spec 04 (configuration) and spec 05 §2 (HTTPS/timeouts).
package config

import (
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Plan selects which OpenCode product the inference endpoints target. One API
// key covers both: the Go subscription and the pay-as-you-go (Zen) balance
// share a workspace, so the same key serves either base URL.
type Plan string

const (
	// PlanGo is the fixed-fee subscription: https://opencode.ai/inference/go
	PlanGo Plan = "go"
	// PlanZen is the pay-as-you-go balance (formerly "OpenCode Zen", now
	// documented as OpenCode Models/Console): https://opencode.ai/inference
	PlanZen Plan = "zen"
)

// Valid reports whether p is a plan this plugin serves.
func (p Plan) Valid() bool { return p == PlanGo || p == PlanZen }

// Defaults (spec 04 §2/§4). Both plans are served from the Console inference
// gateway under different prefixes; the legacy /zen/go/v1 base URL remains
// available through an explicit base-url setting.
const (
	DefaultAPIBase            = "https://opencode.ai/inference/go"
	DefaultCatalogURL         = "https://opencode.ai/inference/go/v1/models"
	DefaultChatCompletionsURL = "https://opencode.ai/inference/go/openai/v1/chat/completions"
	DefaultResponsesURL       = "https://opencode.ai/inference/go/openai/v1/responses"
	DefaultMessagesURL        = "https://opencode.ai/inference/go/anthropic/v1/messages"
	DefaultGoogleBaseURL      = "https://opencode.ai/inference/go/google/v1beta"
	// DefaultUsageURL stays on the legacy host: the Console docs document
	// /inference/go/v1/usage, and the legacy host answers it identically.
	// Per the migration rule the original verified endpoint is preserved
	// rather than guessed from URL patterns.
	DefaultUsageURL         = "https://opencode.ai/zen/go/v1/usage"
	DefaultModelPrefix      = "opencode-go"
	DefaultZenModelPrefix   = "opencode-zen"
	DefaultRefreshInterval  = 15 * time.Minute
	DefaultRequestTimeout   = 5 * time.Minute
	DefaultMaxResponseBytes = int64(67108864) // 64 MiB
	// DefaultAPIKeysFilePoll is the cadence for re-reading api-keys-file.
	DefaultAPIKeysFilePoll = time.Minute

	// Zen endpoints. The pay-as-you-go plan has no /go segment, and its
	// balance is served by the Console billing API rather than a /usage
	// route (verified: /inference/v1/usage is 404, /console/api/billing/status
	// returns availableMicroCents).
	DefaultZenAPIBase            = "https://opencode.ai/inference"
	DefaultZenCatalogURL         = "https://opencode.ai/inference/v1/models"
	DefaultZenChatCompletionsURL = "https://opencode.ai/inference/openai/v1/chat/completions"
	DefaultZenResponsesURL       = "https://opencode.ai/inference/openai/v1/responses"
	DefaultZenMessagesURL        = "https://opencode.ai/inference/anthropic/v1/messages"
	DefaultZenGoogleBaseURL      = "https://opencode.ai/inference/google/v1beta"
	// DefaultZenBalanceURL is the account balance endpoint. It returns
	// billing status (availableMicroCents), not usage windows.
	DefaultZenBalanceURL = "https://opencode.ai/console/api/billing/status"
	// DefaultAccountURL is the Console identity endpoint (GET /api/v2/me,
	// access "any_key"): it answers the account email behind an API key so
	// the credential card can name the account instead of a file label.
	// Account IDs (user.id / key_id) are read from this document and
	// deliberately dropped — they are never stored or displayed.
	DefaultAccountURL = "https://opencode.ai/console/api/v2/me"
)

// Endpoints holds the per-protocol upstream URLs. Each protocol has its own
// full URL because the Console gateway serves them under different prefixes
// (/openai, /anthropic, /google); a single base URL can no longer express
// them. Usage is kept separate from the inference endpoints on purpose.
type Endpoints struct {
	ChatCompletions string
	Messages        string
	Responses       string
	// Google is the generateContent base; the model path is appended per
	// request (.../models/<model>:generateContent).
	Google string
	// Usage is the Go subscription usage endpoint: three percent meters
	// (rolling/weekly/monthly).
	Usage string
	// Balance is the pay-as-you-go (Zen) account balance endpoint. It shares
	// no shape with Usage: the upstream returns billing status in
	// micro-cents, not window percentages.
	Balance string
	// Account is the Console identity endpoint. It is plan-agnostic (one
	// credential identifies one account) and answers the account email that
	// the credential card displays. Empty disables the identity lookup and
	// leaves the card on the file label.
	Account string
}

// Zen is the pay-as-you-go endpoint set. It is configured independently of the
// Go set because the two plans live under different base URLs and expose
// different catalogs.
type Zen struct {
	// Enabled reports whether Zen models are registered and served.
	Enabled bool
	// BaseURL is the join base for route overrides.
	BaseURL string
	// CatalogURL lists the Zen model catalog (/inference/v1/models).
	CatalogURL  string
	Endpoints   Endpoints
	ModelPrefix ModelPrefix
}

// ModelPrefix controls the client-facing model ID prefix.
type ModelPrefix struct {
	Enabled bool
	Value   string
}

type APIKey struct {
	Name  string
	Value string
}

type Catalog struct {
	RefreshInterval       time.Duration
	StaleWhileUnavailable bool
}

// RoutingMode selects how the upstream protocol is chosen per request.
type RoutingMode string

const (
	// RoutingNative always uses the model's native protocol (pre-change
	// behavior; the default so upgrades stay compatible).
	RoutingNative RoutingMode = "native"
	// RoutingPreferClient uses the client protocol when the model can speak
	// it, falling back to the native protocol when translation is allowed.
	RoutingPreferClient RoutingMode = "prefer-client-protocol"
	// RoutingAnthropic routes every capable model through Anthropic Messages
	// (Claude Code deployments).
	RoutingAnthropic RoutingMode = "anthropic"
)

// Routing holds the protocol routing policy.
type Routing struct {
	Mode RoutingMode
	// AllowTranslation permits falling back to the native protocol when the
	// client protocol cannot be served for the model.
	AllowTranslation bool
}

type Protocols struct {
	ChatCompletions bool
	Messages        bool
	Responses       bool
	// Google gates models whose native protocol is Gemini generateContent.
	// Such models are served through chat-completions (Console translates
	// every text model across APIs); disabling this drops them.
	Google bool
}

type RouteOverride struct {
	Protocol string `yaml:"protocol"`
	Endpoint string `yaml:"endpoint"`
}

type Config struct {
	// BaseURL is the join base used for route-override paths. It is the
	// legacy base-url when set, otherwise the Console API base.
	BaseURL string
	// LegacyBase reports that base-url was explicitly configured, which
	// selects the pre-Console /zen/go/v1 path layout.
	LegacyBase  bool
	CatalogURL  string
	Endpoints   Endpoints
	ModelPrefix ModelPrefix
	APIKeys     []APIKey
	// ConfigAPIKeys holds only the YAML api-keys entries. api-keys-file
	// entries are merged into APIKeys on load and re-merged on poll.
	ConfigAPIKeys    []APIKey
	APIKeysFile      string
	APIKeysFilePoll  time.Duration
	Catalog          Catalog
	Protocols        Protocols
	Routing          Routing
	RouteOverrides   map[string]RouteOverride
	AllowHTTP        bool
	RequestTimeout   time.Duration
	MaxResponseBytes int64
	// Zen is the pay-as-you-go plan. When disabled, only Go models are
	// registered and the quota card shows Go meters alone.
	Zen Zen
}

// rawConfig mirrors the YAML shape; pointer fields distinguish "unset"
// (apply default) from explicitly-set values including "" (validate as-is).
// Unknown fields are ignored (host may pass extra keys).
type rawConfig struct {
	BaseURL            *string                  `yaml:"base-url"`
	CatalogURL         *string                  `yaml:"catalog-url"`
	ChatCompletionsURL *string                  `yaml:"chat-completions-url"`
	MessagesURL        *string                  `yaml:"messages-url"`
	ResponsesURL       *string                  `yaml:"responses-url"`
	GoogleURL          *string                  `yaml:"google-url"`
	UsageURL           *string                  `yaml:"usage-url"`
	AccountURL         *string                  `yaml:"account-url"`
	ModelPrefix        rawPrefix                `yaml:"model-prefix"`
	APIKeys            []rawKey                 `yaml:"api-keys"`
	APIKeysFile        *string                  `yaml:"api-keys-file"`
	APIKeysFilePoll    *string                  `yaml:"api-keys-file-poll"`
	Catalog            rawCatalog               `yaml:"catalog"`
	Protocols          rawProtocols             `yaml:"protocols"`
	Routing            rawRouting               `yaml:"routing"`
	RouteOverrides     map[string]RouteOverride `yaml:"route-overrides"`
	AllowHTTP          bool                     `yaml:"allow-http"`
	RequestTimeout     *string                  `yaml:"request-timeout"`
	MaxResponseBytes   *int64                   `yaml:"max-response-bytes"`
	Zen                *rawZen                  `yaml:"zen"`
}

// rawZen mirrors the optional zen: block. When the block is absent Zen stays
// disabled so existing deployments keep serving Go only.
type rawZen struct {
	Enabled            *bool                    `yaml:"enabled"`
	BaseURL            *string                  `yaml:"base-url"`
	CatalogURL         *string                  `yaml:"catalog-url"`
	ChatCompletionsURL *string                  `yaml:"chat-completions-url"`
	MessagesURL        *string                  `yaml:"messages-url"`
	ResponsesURL       *string                  `yaml:"responses-url"`
	GoogleURL          *string                  `yaml:"google-url"`
	BalanceURL         *string                  `yaml:"balance-url"`
	ModelPrefix        *rawPrefix               `yaml:"model-prefix"`
	RouteOverrides     map[string]RouteOverride `yaml:"route-overrides"`
}

type rawPrefix struct {
	Enabled *bool   `yaml:"enabled"`
	Value   *string `yaml:"value"`
}

type rawKey struct {
	Name  string `yaml:"name"`
	Value string `yaml:"value"`
}

type rawCatalog struct {
	RefreshInterval       *string `yaml:"refresh-interval"`
	StaleWhileUnavailable *bool   `yaml:"stale-while-unavailable"`
}

type rawProtocols struct {
	ChatCompletions *bool `yaml:"chat-completions"`
	Messages        *bool `yaml:"messages"`
	Responses       *bool `yaml:"responses"`
	Google          *bool `yaml:"google"`
}

type rawRouting struct {
	Mode             *string `yaml:"mode"`
	AllowTranslation *bool   `yaml:"allow-translation"`
}

var (
	validProtocols = map[string]bool{"chat-completions": true, "messages": true, "responses": true}
)

// Load decodes YAML, expands ${VAR} references in api-key values only,
// applies defaults, and validates (spec 04 §6). Decode errors never echo
// decoded node values — a malformed entry (e.g. a bare-scalar API key)
// must not leak into the invalid_config envelope the host logs.
func Load(yamlBytes []byte) (Config, error) {
	var raw rawConfig
	if err := yaml.Unmarshal(yamlBytes, &raw); err != nil {
		if n := regexp.MustCompile(`line (\d+)`).FindStringSubmatch(err.Error()); n != nil {
			return Config{}, fmt.Errorf("decode config: invalid YAML structure near line %s", n[1])
		}
		return Config{}, fmt.Errorf("decode config: invalid YAML structure")
	}
	configKeys := make([]APIKey, len(raw.APIKeys))
	for i, k := range raw.APIKeys {
		configKeys[i] = APIKey{Value: os.ExpandEnv(k.Value), Name: strings.TrimSpace(k.Name)}
	}
	// Duplicates inside the YAML list stay an error; cross-source duplicates
	// are deduplicated by MergeAPIKeys.
	seenConfig := make(map[string]bool, len(configKeys))
	for _, k := range configKeys {
		if seenConfig[k.Value] {
			return Config{}, fmt.Errorf("api-keys: duplicate key values are not allowed")
		}
		seenConfig[k.Value] = true
	}
	apiKeysFile := ""
	if raw.APIKeysFile != nil {
		apiKeysFile = strings.TrimSpace(*raw.APIKeysFile)
	}
	keys := configKeys
	if apiKeysFile != "" {
		fileKeys, errKeys := LoadKeysFile(apiKeysFile)
		if errKeys != nil {
			return Config{}, errKeys
		}
		keys = MergeAPIKeys(configKeys, fileKeys)
	}
	apiKeysPoll, errPoll := parseDuration("api-keys-file-poll", raw.APIKeysFilePoll, DefaultAPIKeysFilePoll)
	if errPoll != nil {
		return Config{}, errPoll
	}
	if apiKeysPoll < 10*time.Second {
		return Config{}, fmt.Errorf("api-keys-file-poll: must be at least 10s")
	}
	refreshInterval, err := parseDuration("catalog.refresh-interval", raw.Catalog.RefreshInterval, DefaultRefreshInterval)
	if err != nil {
		return Config{}, err
	}
	requestTimeout, err := parseDuration("request-timeout", raw.RequestTimeout, DefaultRequestTimeout)
	if err != nil {
		return Config{}, err
	}
	if requestTimeout <= 0 {
		return Config{}, fmt.Errorf("request-timeout: must be positive")
	}
	c := Config{
		BaseURL:    strings.TrimRight(orDefault(raw.BaseURL, DefaultAPIBase), "/"),
		LegacyBase: raw.BaseURL != nil,
		ModelPrefix: ModelPrefix{
			Enabled: orDefault(raw.ModelPrefix.Enabled, true),
			Value:   orDefault(raw.ModelPrefix.Value, DefaultModelPrefix),
		},
		APIKeys:         keys,
		ConfigAPIKeys:   configKeys,
		APIKeysFile:     apiKeysFile,
		APIKeysFilePoll: apiKeysPoll,
		Catalog: Catalog{
			RefreshInterval:       refreshInterval,
			StaleWhileUnavailable: orDefault(raw.Catalog.StaleWhileUnavailable, true),
		},
		Protocols: Protocols{
			ChatCompletions: orDefault(raw.Protocols.ChatCompletions, true),
			Messages:        orDefault(raw.Protocols.Messages, true),
			Responses:       orDefault(raw.Protocols.Responses, true),
			Google:          orDefault(raw.Protocols.Google, true),
		},
		RouteOverrides:   raw.RouteOverrides,
		AllowHTTP:        raw.AllowHTTP,
		RequestTimeout:   requestTimeout,
		MaxResponseBytes: orDefault(raw.MaxResponseBytes, DefaultMaxResponseBytes),
		Routing: Routing{
			Mode:             RoutingMode(orDefault(raw.Routing.Mode, string(RoutingNative))),
			AllowTranslation: orDefault(raw.Routing.AllowTranslation, true),
		},
	}
	// Endpoint layout: an explicit base-url selects the legacy
	// single-base layout (/zen/go/v1 style) for backward compatibility;
	// otherwise the Console gateway's per-protocol URLs apply.
	if c.LegacyBase {
		c.CatalogURL = joinLegacy(c.BaseURL, "/v1/models")
		c.Endpoints = Endpoints{
			ChatCompletions: joinLegacy(c.BaseURL, "/v1/chat/completions"),
			Messages:        joinLegacy(c.BaseURL, "/v1/messages"),
			Responses:       joinLegacy(c.BaseURL, "/v1/responses"),
			Usage:           c.BaseURL + "/usage",
			Account:         DefaultAccountURL,
		}
	} else {
		c.CatalogURL = DefaultCatalogURL
		c.Endpoints = Endpoints{
			ChatCompletions: DefaultChatCompletionsURL,
			Messages:        DefaultMessagesURL,
			Responses:       DefaultResponsesURL,
			Google:          DefaultGoogleBaseURL,
			Usage:           DefaultUsageURL,
			Account:         DefaultAccountURL,
		}
	}
	trimOverride(&c.CatalogURL, raw.CatalogURL)
	trimOverride(&c.Endpoints.ChatCompletions, raw.ChatCompletionsURL)
	trimOverride(&c.Endpoints.Messages, raw.MessagesURL)
	trimOverride(&c.Endpoints.Responses, raw.ResponsesURL)
	trimOverride(&c.Endpoints.Google, raw.GoogleURL)
	trimOverride(&c.Endpoints.Usage, raw.UsageURL)
	// The identity endpoint is not derivable from either plan base (it lives
	// on the Console API root), so both layouts default to it. An explicit
	// empty account-url opts out of the lookup and leaves the card label as
	// the file label.
	trimOverrideAllowEmpty(&c.Endpoints.Account, raw.AccountURL)
	// Zen layout is always populated so validation can reject a bad URL even
	// while the plan stays disabled; Enabled alone decides registration.
	c.Zen = defaultZen(raw.Zen)
	if err := c.validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// joinLegacy reproduces the pre-Console join: the base already carries the
// version segment, so a leading /v1 on the endpoint path is dropped instead
// of doubled.
func joinLegacy(base, path string) string {
	return strings.TrimSuffix(base, "/") + strings.TrimPrefix(path, "/v1")
}

// defaultZen expands the optional zen: block into a fully-populated endpoint
// set. A nil block disables Zen entirely so pre-existing configs keep their
// Go-only behavior.
func defaultZen(raw *rawZen) Zen {
	z := Zen{
		BaseURL:     DefaultZenAPIBase,
		CatalogURL:  DefaultZenCatalogURL,
		ModelPrefix: ModelPrefix{Enabled: false, Value: DefaultZenModelPrefix},
		Endpoints: Endpoints{
			ChatCompletions: DefaultZenChatCompletionsURL,
			Messages:        DefaultZenMessagesURL,
			Responses:       DefaultZenResponsesURL,
			Google:          DefaultZenGoogleBaseURL,
			Balance:         DefaultZenBalanceURL,
		},
	}
	if raw == nil {
		return z
	}
	z.Enabled = orDefault(raw.Enabled, true)
	if raw.BaseURL != nil {
		z.BaseURL = strings.TrimRight(*raw.BaseURL, "/")
		// A custom zen base mirrors the legacy layout: endpoints are derived
		// from it unless individually overridden below.
		z.CatalogURL = joinLegacy(z.BaseURL, "/v1/models")
		z.Endpoints = Endpoints{
			ChatCompletions: joinLegacy(z.BaseURL, "/v1/chat/completions"),
			Messages:        joinLegacy(z.BaseURL, "/v1/messages"),
			Responses:       joinLegacy(z.BaseURL, "/v1/responses"),
			Balance:         DefaultZenBalanceURL,
		}
	}
	if raw.ModelPrefix != nil {
		z.ModelPrefix = ModelPrefix{
			Enabled: orDefault(raw.ModelPrefix.Enabled, true),
			Value:   orDefault(raw.ModelPrefix.Value, DefaultZenModelPrefix),
		}
	}
	trimOverride(&z.CatalogURL, raw.CatalogURL)
	trimOverride(&z.Endpoints.ChatCompletions, raw.ChatCompletionsURL)
	trimOverride(&z.Endpoints.Messages, raw.MessagesURL)
	trimOverride(&z.Endpoints.Responses, raw.ResponsesURL)
	trimOverride(&z.Endpoints.Google, raw.GoogleURL)
	trimOverride(&z.Endpoints.Balance, raw.BalanceURL)
	return z
}

// trimOverride applies an explicit URL override, trimming trailing slashes
// so downstream joins cannot double separators.
func trimOverride(dst *string, p *string) {
	if p != nil {
		*dst = strings.TrimRight(*p, "/")
	}
}

// trimOverrideAllowEmpty is trimOverride for endpoints whose empty value is a
// meaningful "off" rather than a missing setting.
func trimOverrideAllowEmpty(dst *string, p *string) {
	if p != nil {
		*dst = strings.TrimRight(strings.TrimSpace(*p), "/")
	}
}

// PublicID returns the client-facing model ID (FR-003).
func PublicID(c Config, upstreamID string) string {
	if c.ModelPrefix.Enabled {
		return c.ModelPrefix.Value + "/" + upstreamID
	}
	return upstreamID
}

// ZenPublicID returns the client-facing ID for a Zen-plan model. Zen records
// always carry their own prefix so a model present in both catalogs stays
// addressable twice (opencode-go/x routes to Go, opencode-zen/x to Zen).
func ZenPublicID(c Config, upstreamID string) string {
	prefix := c.Zen.ModelPrefix
	if prefix.Enabled {
		return prefix.Value + "/" + upstreamID
	}
	// Zen entries must never collapse onto a Go ID: without a prefix the Go
	// record would win the index slot and the Zen route would be unreachable.
	return DefaultZenModelPrefix + "/" + upstreamID
}

// PrefixFor returns the client-facing prefix for p, or "" when the plan's
// prefix is disabled.
func (c Config) PrefixFor(p Plan) string {
	if p == PlanZen {
		if c.Zen.ModelPrefix.Enabled {
			return c.Zen.ModelPrefix.Value
		}
		return ""
	}
	if c.ModelPrefix.Enabled {
		return c.ModelPrefix.Value
	}
	return ""
}

// BaseFor returns the join base used by route overrides for p.
func (c Config) BaseFor(p Plan) string {
	if p == PlanZen {
		return c.Zen.BaseURL
	}
	return c.BaseURL
}

// EndpointsFor returns the per-protocol URLs for p.
func (c Config) EndpointsFor(p Plan) Endpoints {
	if p == PlanZen {
		return c.Zen.Endpoints
	}
	return c.Endpoints
}

func (c Config) validate() error {
	if err := validateURL("base-url", c.BaseURL, c.AllowHTTP); err != nil {
		return err
	}
	if err := validateURL("catalog-url", c.CatalogURL, c.AllowHTTP); err != nil {
		return err
	}
	if err := validateURL("chat-completions-url", c.Endpoints.ChatCompletions, c.AllowHTTP); err != nil {
		return err
	}
	if err := validateURL("messages-url", c.Endpoints.Messages, c.AllowHTTP); err != nil {
		return err
	}
	if err := validateURL("responses-url", c.Endpoints.Responses, c.AllowHTTP); err != nil {
		return err
	}
	// google-url is optional: the legacy layout has no Google endpoint, and
	// Google-native models are served through chat-completions.
	if c.Endpoints.Google != "" {
		if err := validateURL("google-url", c.Endpoints.Google, c.AllowHTTP); err != nil {
			return err
		}
	}
	if err := validateURL("usage-url", c.Endpoints.Usage, c.AllowHTTP); err != nil {
		return err
	}
	// account-url is optional in the other direction: an explicit empty
	// value disables the identity lookup, so validation only runs when set.
	if c.Endpoints.Account != "" {
		if err := validateURL("account-url", c.Endpoints.Account, c.AllowHTTP); err != nil {
			return err
		}
	}
	// Zen URLs are validated whenever the block is present, even if disabled:
	// a typo must surface at load instead of at the first Zen request after an
	// operator flips `enabled`. The zero Zen value (no block, plan off) is
	// skipped because BaseURL is empty.
	if c.Zen.BaseURL != "" {
		for _, item := range []struct{ name, value string }{
			{"zen.base-url", c.Zen.BaseURL},
			{"zen.catalog-url", c.Zen.CatalogURL},
			{"zen.chat-completions-url", c.Zen.Endpoints.ChatCompletions},
			{"zen.messages-url", c.Zen.Endpoints.Messages},
			{"zen.responses-url", c.Zen.Endpoints.Responses},
			{"zen.balance-url", c.Zen.Endpoints.Balance},
		} {
			if err := validateURL(item.name, item.value, c.AllowHTTP); err != nil {
				return err
			}
		}
		if c.Zen.Endpoints.Google != "" {
			if err := validateURL("zen.google-url", c.Zen.Endpoints.Google, c.AllowHTTP); err != nil {
				return err
			}
		}
		if c.Zen.ModelPrefix.Enabled && !validPrefix(c.Zen.ModelPrefix.Value) {
			return fmt.Errorf("zen.model-prefix.value: invalid provider-ID characters %q", c.Zen.ModelPrefix.Value)
		}
	}
	if len(c.APIKeys) == 0 {
		return fmt.Errorf("api-keys: at least one key is required")
	}
	for i, k := range c.APIKeys {
		if k.Value == "" {
			return fmt.Errorf("api-keys[%d].value: expanded to empty", i)
		}
	}
	seen := make(map[string]bool, len(c.APIKeys))
	for _, k := range c.APIKeys {
		if seen[k.Value] {
			return fmt.Errorf("api-keys: duplicate key values are not allowed")
		}
		seen[k.Value] = true
	}
	if c.Catalog.RefreshInterval < time.Minute {
		return fmt.Errorf("catalog.refresh-interval: must be at least 1m")
	}
	if c.MaxResponseBytes <= 0 {
		return fmt.Errorf("max-response-bytes: must be positive")
	}
	for name, o := range c.RouteOverrides {
		if !validProtocols[o.Protocol] {
			return fmt.Errorf("route-overrides[%s].protocol: unsupported protocol %q", name, o.Protocol)
		}
		// endpoint is optional: an empty value uses the protocol's configured
		// endpoint (chat-completions-url / messages-url / responses-url).
		// Whitespace-only values are treated as unset.
		o.Endpoint = strings.TrimSpace(o.Endpoint)
		if o.Endpoint != "" && !strings.HasPrefix(o.Endpoint, "/") {
			return fmt.Errorf("route-overrides[%s].endpoint: must start with /", name)
		}
		c.RouteOverrides[name] = o
	}
	if c.ModelPrefix.Enabled && !validPrefix(c.ModelPrefix.Value) {
		return fmt.Errorf("model-prefix.value: invalid provider-ID characters %q", c.ModelPrefix.Value)
	}
	switch c.Routing.Mode {
	case RoutingNative, RoutingPreferClient, RoutingAnthropic:
	default:
		return fmt.Errorf("routing.mode: unsupported mode %q", c.Routing.Mode)
	}
	if c.Routing.Mode == RoutingAnthropic && !c.Protocols.Messages {
		return fmt.Errorf("routing.mode anthropic requires protocols.messages enabled")
	}
	return nil
}

func validateURL(name, raw string, allowHTTP bool) error {
	if raw == "" {
		return fmt.Errorf("%s: must not be empty", name)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s: invalid URL", name)
	}
	if u.Scheme == "" || u.Host == "" {
		// Echo only scheme://host — the configured string may embed
		// userinfo credentials (https://user:key@host).
		return fmt.Errorf("%s: invalid URL %s://%s", name, u.Scheme, u.Host)
	}
	if u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return fmt.Errorf("%s: must not contain query, fragment, or userinfo", name)
	}
	// Scheme allowlist (spec 05 §2): https always; http only behind
	// allow-http; anything else (ftp://, file://, custom schemes) is
	// rejected at load instead of failing at transport time.
	switch u.Scheme {
	case "https":
	case "http":
		if !allowHTTP {
			return fmt.Errorf("%s: http scheme requires allow-http", name)
		}
	default:
		return fmt.Errorf("%s: unsupported scheme %q; use https", name, u.Scheme)
	}
	return nil
}

func validPrefix(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		alnum := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
		if i == 0 && !alnum {
			return false
		}
		if !alnum && r != '.' && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

func parseDuration(name string, p *string, def time.Duration) (time.Duration, error) {
	if p == nil {
		return def, nil
	}
	d, err := time.ParseDuration(*p)
	if err != nil {
		return 0, fmt.Errorf("%s: invalid duration", name)
	}
	return d, nil
}

func orDefault[T any](p *T, def T) T {
	if p != nil {
		return *p
	}
	return def
}

// LoadKeysFile reads an external key file. It accepts either a document with
// an api-keys list or a bare list of {value,name} entries, so a Kubernetes
// Secret can carry the same shape as the inline config.
func LoadKeysFile(path string) ([]APIKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("api-keys-file: cannot read file")
	}
	var doc struct {
		APIKeys []rawKey `yaml:"api-keys"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("api-keys-file: invalid YAML")
	}
	entries := doc.APIKeys
	if entries == nil {
		var bare []rawKey
		if err := yaml.Unmarshal(raw, &bare); err == nil {
			entries = bare
		}
	}
	keys := make([]APIKey, 0, len(entries))
	for _, entry := range entries {
		keys = append(keys, APIKey{Value: os.ExpandEnv(entry.Value), Name: strings.TrimSpace(entry.Name)})
	}
	return keys, nil
}

// MergeAPIKeys merges base and extra keys, keeping the first occurrence of
// each value so inline config names win over file names.
func MergeAPIKeys(base, extra []APIKey) []APIKey {
	seen := make(map[string]bool, len(base)+len(extra))
	out := make([]APIKey, 0, len(base)+len(extra))
	for _, list := range [][]APIKey{base, extra} {
		for _, key := range list {
			value := strings.TrimSpace(key.Value)
			if value == "" || seen[value] {
				continue
			}
			seen[value] = true
			out = append(out, APIKey{Value: value, Name: strings.TrimSpace(key.Name)})
		}
	}
	return out
}
