package plugin

import (
	"context"
	"encoding/json"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"net/http"
	"opencode-cliproxyapi/internal/config"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQuotaRegistration(t *testing.T) {
	m := NewManager(nil)
	var registration registrationResult
	decodeResult(t, registrationEnvelope(), &registration)
	if !registration.Capabilities.QuotaProvider || registration.Capabilities.ManagementAPI {
		t.Fatal("incorrect quota capabilities")
	}
	var desc pluginapi.QuotaDescribeResponse
	decodeResult(t, mustHandle(t, m, pluginabi.MethodQuotaDescribe, []byte(`{}`)), &desc)
	if len(desc.SupportedProviders) != 1 || desc.SupportedProviders[0] != ProviderID || desc.SupportsReset {
		t.Fatal("incorrect description")
	}
	for _, method := range []string{pluginabi.MethodManagementRegister, pluginabi.MethodManagementHandle, pluginabi.MethodQuotaReset} {
		var env pluginabi.Envelope
		json.Unmarshal(mustHandle(t, m, method, []byte(`{}`)), &env)
		if env.OK {
			t.Fatalf("obsolete/unsupported operation succeeded: %s", method)
		}
	}
}
func TestQuotaUsageURLConfigured(t *testing.T) {
	f := &fakeCaller{responder: func(method string, payload []byte) ([]byte, error) {
		var req pluginapi.HTTPRequest
		json.Unmarshal(payload, &req)
		if req.URL != "https://usage.test/v1/usage" {
			t.Fatalf("usage url = %q, want the configured usage-url", req.URL)
		}
		return hostOK(pluginapi.HTTPResponse{StatusCode: 200, Body: []byte(`{"usage":{"monthly":{"percent":10}}}`)}), nil
	}}
	m := NewManager(NewHostBridge(f.call))
	m.cfg = config.Config{
		BaseURL:   "https://unused.test",
		Endpoints: config.Endpoints{Usage: "https://usage.test/v1/usage"},
	}
	body, _ := json.Marshal(pluginapi.QuotaFetchRequest{Provider: ProviderID, Attributes: map[string]string{"api_key": "k"}})
	var got pluginapi.QuotaFetchResponse
	decodeResult(t, mustHandle(t, m, pluginabi.MethodQuotaFetch, body), &got)
	if len(got.Groups) != 1 || len(got.Groups[0].Buckets) != 1 {
		t.Fatalf("buckets = %+v", got)
	}
}

func TestQuotaSelectedCredential(t *testing.T) {
	f := &fakeCaller{responder: func(method string, payload []byte) ([]byte, error) {
		var req pluginapi.HTTPRequest
		json.Unmarshal(payload, &req)
		if method != pluginabi.MethodHostHTTPDo || req.Headers.Get("Authorization") != "Bearer selected" || req.URL != "https://quota.test/usage" {
			t.Fatal("wrong credential or URL")
		}
		return hostOK(pluginapi.HTTPResponse{StatusCode: 200, Body: []byte(`{"usage":{"rolling":{"percent":25,"resetsAt":"2026-10-01T00:00:00Z"},"weekly":{"percent":100},"monthly":{"percent":0}}}`)}), nil
	}}
	m := NewManager(NewHostBridge(f.call))
	m.cfg = config.Config{BaseURL: "https://quota.test/", APIKeys: []config.APIKey{{Value: "not-selected"}}}
	body, _ := json.Marshal(pluginapi.QuotaFetchRequest{Provider: ProviderID, Attributes: map[string]string{"api_key": "selected"}})
	var got pluginapi.QuotaFetchResponse
	decodeResult(t, mustHandle(t, m, pluginabi.MethodQuotaFetch, body), &got)
	if len(got.Groups) != 1 || len(got.Groups[0].Buckets) != 3 {
		t.Fatal("missing buckets")
	}
	for i, want := range []float64{0.75, 0, 1} {
		if got.Groups[0].Buckets[i].RemainingFraction != want {
			t.Fatal("wrong fraction")
		}
	}
	for _, req := range []pluginapi.QuotaFetchRequest{{Provider: "other", Attributes: map[string]string{"api_key": "selected"}}, {Provider: ProviderID}} {
		if _, err := m.FetchQuota(context.Background(), req); err == nil {
			t.Fatal("invalid credential accepted")
		}
	}
}
func TestQuotaValidation(t *testing.T) {
	for _, body := range []string{`{}`, `{"usage":{"rolling":{}}}`, `{"usage":{"rolling":{"percent":null}}}`, `{"usage":{"rolling":{"percent":-1}}}`, `{"usage":{"rolling":{"percent":101}}}`, `{"usage":{"rolling":{"percent":true}}}`, `{"usage":{"rolling":{"percent":1,"resetsAt":"invalid"}}}`} {
		if _, err := normalizeQuota([]byte(body)); err == nil {
			t.Fatalf("invalid response accepted: %s", body)
		}
	}
	got, err := normalizeQuota([]byte(`{"usage":{"weekly":{"percent":12.5}}}`))
	if err != nil || len(got.Buckets) != 1 || got.Buckets[0].RemainingFraction != 0.875 {
		t.Fatal("partial/fractional response failed")
	}
}
func TestQuotaErrorsRedacted(t *testing.T) {
	for _, response := range []pluginapi.HTTPResponse{{StatusCode: 401, Body: []byte("secret")}, {StatusCode: http.StatusOK, Body: []byte("secret")}} {
		m := NewManager(NewHostBridge((&fakeCaller{responder: func(string, []byte) ([]byte, error) { return hostOK(response), nil }}).call))
		m.cfg = config.Config{BaseURL: "https://quota.test"}
		_, err := m.FetchQuota(context.Background(), pluginapi.QuotaFetchRequest{Provider: ProviderID, Attributes: map[string]string{"api_key": "secret"}})
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatal("unredacted or missing error")
		}
	}
}
func TestAccountLabels(t *testing.T) {
	cfg, err := config.Load([]byte("api-keys:\n  - value: one\n    name: Personal\n  - value: two\n"))
	if err != nil {
		t.Fatal(err)
	}
	// Generated labels (including the legacy "OpenCode Go N" forms from builds
	// that served the Go plan only) are refreshed to the plan-neutral wording;
	// an operator-supplied name is preserved verbatim.
	for _, tt := range []struct{ key, old, want string }{
		{"one", "OpenCode Go credential hash", "Personal"},
		{"two", "opencode-go-key-hash", "OpenCode 2"},
		{"two", "OpenCode Go 2", "OpenCode 2"},
		{"two", "Work", "Work"},
		{"two", "OpenCode Work", "OpenCode Work"},
	} {
		if got := accountLabel(cfg, tt.key, tt.old, 0); got != tt.want {
			t.Fatalf("got %q want %q", got, tt.want)
		}
	}
	raw := []byte(`{"type":"opencode","id":"stable-id","label":"OpenCode Go credential hash","api_key":"one","disabled":true}`)
	result, err := (authProvider{cfg: cfg}).ParseAuth(context.Background(), pluginapi.AuthParseRequest{Provider: ProviderID, RawJSON: raw})
	if err != nil || result.Auth.Label != "Personal" || result.Auth.ID != "stable-id" || string(result.Auth.StorageJSON) != string(raw) {
		t.Fatal("name migration changed credential storage")
	}
	if accountLabel(config.Config{}, "key", "", 0) != "OpenCode" {
		t.Fatal("bad default name")
	}
}

func TestReadableAuthFilenameAtColdStartDoesNotDuplicate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Personal.json")
	raw := []byte(`{"type":"opencode","api_key":"existing","label":"Personal","disabled":true}`)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	f := &fakeCaller{responder: func(method string, _ []byte) ([]byte, error) {
		if method == pluginabi.MethodHostAuthList {
			return hostOK(hostAuthListResponse{Files: []pluginapi.HostAuthFileEntry{{Name: "Personal.json", Provider: ProviderID, Path: path}}}), nil
		}
		return hostOK(map[string]any{}), nil
	}}
	m := NewManager(NewHostBridge(f.call))
	if err := m.materializeAuthRecords(context.Background(), config.Config{APIKeys: []config.APIKey{{Value: "existing"}}}); err != nil {
		t.Fatal(err)
	}
	// The host reported a file name instead of an ID. The plugin must recover
	// the identity from the file contents and see the credential already
	// exists: no second record, no rewritten metadata.
	if saves := f.callsOf(pluginabi.MethodHostAuthSave); len(saves) != 0 {
		t.Fatalf("auth saves = %d, want 0 (existing credential must be reused)", len(saves))
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(raw) {
		t.Fatal("existing credential metadata was modified")
	}
}

// TestZenBalanceNormalization pins the micro-cent conversion and the shape of
// the Zen group. The upstream sends amounts as strings, and creditLimit may be
// JSON null, so both cases are covered.
func TestZenBalanceNormalization(t *testing.T) {
	group, err := normalizeZenBalance([]byte(`{"billingMode":"prepaid","mode":"pay-as-you-go","balanceMicroCents":"999330794","creditLimitMicroCents":null,"availableMicroCents":"999330794"}`))
	if err != nil {
		t.Fatal(err)
	}
	if group.DisplayName != "OpenCode Zen" || len(group.Buckets) != 1 {
		t.Fatalf("unexpected group shape: %+v", group)
	}
	bucket := group.Buckets[0]
	if bucket.Window != "balance" {
		t.Fatalf("window = %q", bucket.Window)
	}
	// 999330794 micro-cents is $9.99330794; the balance must survive as money
	// text because QuotaBucket has no numeric field for it.
	if !strings.Contains(bucket.Description, "$9.99330794") {
		t.Fatalf("balance missing from description: %q", bucket.Description)
	}
	if !strings.Contains(bucket.Description, "预付") || !strings.Contains(bucket.Description, "按量付费") {
		t.Fatalf("billing labels missing: %q", bucket.Description)
	}
	// A prepaid balance has no ceiling, so the fraction stays full rather than
	// inventing a percentage the host would render as a misleading bar.
	if bucket.RemainingFraction != 1 {
		t.Fatalf("fraction = %v, want 1", bucket.RemainingFraction)
	}

	// availableMicroCents absent: fall back to balanceMicroCents.
	fallback, err := normalizeZenBalance([]byte(`{"balanceMicroCents":"500000000"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fallback.Buckets[0].Description, "$5") {
		t.Fatalf("fallback balance wrong: %q", fallback.Buckets[0].Description)
	}

	for _, body := range []string{`{}`, `{"availableMicroCents":""}`, `{"availableMicroCents":"abc"}`, `not json`} {
		if _, err := normalizeZenBalance([]byte(body)); err == nil {
			t.Fatalf("invalid zen response accepted: %s", body)
		}
	}
}

// TestQuotaBothPlansInOneRefresh is the card contract: one credential refresh
// returns BOTH groups, so a single button press updates Go meters and Zen
// balance together.
func TestQuotaBothPlansInOneRefresh(t *testing.T) {
	var urls []string
	f := &fakeCaller{responder: func(_ string, payload []byte) ([]byte, error) {
		var req pluginapi.HTTPRequest
		json.Unmarshal(payload, &req)
		urls = append(urls, req.URL)
		if req.Headers.Get("Authorization") != "Bearer selected" {
			t.Fatal("wrong credential")
		}
		switch req.URL {
		case "https://zen.test/balance":
			return hostOK(pluginapi.HTTPResponse{StatusCode: 200, Body: []byte(`{"availableMicroCents":"250000000","billingMode":"prepaid","mode":"pay-as-you-go"}`)}), nil
		case "https://go.test/usage":
			return hostOK(pluginapi.HTTPResponse{StatusCode: 200, Body: []byte(`{"usage":{"rolling":{"percent":40}}}`)}), nil
		}
		t.Fatalf("unexpected URL %q", req.URL)
		return nil, nil
	}}
	m := NewManager(NewHostBridge(f.call))
	cfg := config.Config{BaseURL: "https://go.test", APIKeys: []config.APIKey{{Value: "x"}}}
	cfg.Endpoints.Usage = "https://go.test/usage"
	cfg.Zen = config.Zen{Enabled: true, BaseURL: "https://zen.test"}
	cfg.Zen.Endpoints.Balance = "https://zen.test/balance"
	m.cfg = cfg

	body, _ := json.Marshal(pluginapi.QuotaFetchRequest{Provider: ProviderID, Attributes: map[string]string{"api_key": "selected"}})
	var got pluginapi.QuotaFetchResponse
	decodeResult(t, mustHandle(t, m, pluginabi.MethodQuotaFetch, body), &got)
	if len(got.Groups) != 2 {
		t.Fatalf("groups = %d, want 2", len(got.Groups))
	}
	if got.Groups[0].DisplayName != "OpenCode Go" || got.Groups[1].DisplayName != "OpenCode Zen" {
		t.Fatalf("group order/names wrong: %q, %q", got.Groups[0].DisplayName, got.Groups[1].DisplayName)
	}
	if !strings.Contains(got.Groups[1].Buckets[0].Description, "$2.5") {
		t.Fatalf("zen balance wrong: %q", got.Groups[1].Buckets[0].Description)
	}
}

// TestQuotaZenFailureKeepsGoMeters: a Zen outage must not blank the Go card.
func TestQuotaZenFailureKeepsGoMeters(t *testing.T) {
	f := &fakeCaller{responder: func(_ string, payload []byte) ([]byte, error) {
		var req pluginapi.HTTPRequest
		json.Unmarshal(payload, &req)
		if req.URL == "https://zen.test/balance" {
			return hostOK(pluginapi.HTTPResponse{StatusCode: 503, Body: []byte("down")}), nil
		}
		return hostOK(pluginapi.HTTPResponse{StatusCode: 200, Body: []byte(`{"usage":{"rolling":{"percent":10}}}`)}), nil
	}}
	m := NewManager(NewHostBridge(f.call))
	cfg := config.Config{BaseURL: "https://go.test", APIKeys: []config.APIKey{{Value: "x"}}}
	cfg.Endpoints.Usage = "https://go.test/usage"
	cfg.Zen = config.Zen{Enabled: true, BaseURL: "https://zen.test"}
	cfg.Zen.Endpoints.Balance = "https://zen.test/balance"
	m.cfg = cfg

	body, _ := json.Marshal(pluginapi.QuotaFetchRequest{Provider: ProviderID, Attributes: map[string]string{"api_key": "selected"}})
	var got pluginapi.QuotaFetchResponse
	decodeResult(t, mustHandle(t, m, pluginabi.MethodQuotaFetch, body), &got)
	if len(got.Groups) != 1 || got.Groups[0].DisplayName != "OpenCode Go" {
		t.Fatalf("go meters lost on zen failure: %+v", got.Groups)
	}
}

const entitlementQuotaBody = `{"type":"error","error":{"type":"EntitlementError","message":"OpenCode Go subscription required."}}`

// quotaManagerWith wires a Manager whose Go usage and Zen balance legs are
// answered by respond, so each test controls both statuses.
func quotaManagerWith(t *testing.T, zenEnabled bool, respond func(url string) pluginapi.HTTPResponse) *Manager {
	t.Helper()
	f := &fakeCaller{responder: func(_ string, payload []byte) ([]byte, error) {
		var req pluginapi.HTTPRequest
		json.Unmarshal(payload, &req)
		return hostOK(respond(req.URL)), nil
	}}
	m := NewManager(NewHostBridge(f.call))
	cfg := config.Config{BaseURL: "https://go.test", APIKeys: []config.APIKey{{Value: "x"}}}
	cfg.Endpoints.Usage = "https://go.test/usage"
	if zenEnabled {
		cfg.Zen = config.Zen{Enabled: true, BaseURL: "https://zen.test"}
		cfg.Zen.Endpoints.Balance = "https://zen.test/balance"
	}
	m.cfg = cfg
	return m
}

func fetchQuotaForTest(t *testing.T, m *Manager) (pluginapi.QuotaFetchResponse, *pluginabi.Envelope) {
	t.Helper()
	body, _ := json.Marshal(pluginapi.QuotaFetchRequest{Provider: ProviderID, Attributes: map[string]string{"api_key": "selected"}})
	raw := mustHandle(t, m, pluginabi.MethodQuotaFetch, body)
	var env pluginabi.Envelope
	json.Unmarshal(raw, &env)
	var got pluginapi.QuotaFetchResponse
	if env.OK {
		decodeResult(t, raw, &got)
	}
	return got, &env
}

// TestQuotaSubscriptionMissingIsExplained: after a lapsed Go subscription the
// Go leg answers 403 EntitlementError. The card must say so instead of showing
// an opaque "quota upstream request failed" that looks like a transient fault.
func TestQuotaSubscriptionMissingIsExplained(t *testing.T) {
	m := quotaManagerWith(t, false, func(url string) pluginapi.HTTPResponse {
		return pluginapi.HTTPResponse{StatusCode: http.StatusForbidden, Body: []byte(entitlementQuotaBody)}
	})
	got, env := fetchQuotaForTest(t, m)
	if !env.OK {
		t.Fatalf("subscription lapse must not fail the whole card: %+v", env.Error)
	}
	if len(got.Groups) != 1 || got.Groups[0].DisplayName != "OpenCode Go" {
		t.Fatalf("groups = %+v", got.Groups)
	}
	bucket := got.Groups[0].Buckets[0]
	if bucket.Window != "subscription" || !strings.Contains(bucket.Description, "订阅未生效") {
		t.Errorf("unexpected lapse bucket: %+v", bucket)
	}
	// No ceiling exists for a cancelled plan; a 0 fraction would render a
	// "quota exhausted" bar for a billing state.
	if bucket.RemainingFraction != 1 {
		t.Errorf("fraction = %v, want 1", bucket.RemainingFraction)
	}
}

// TestQuotaSubscriptionMissingKeepsZenBalance: the lapse group must not shadow
// the pay-as-you-go balance, which is still readable with the same key.
func TestQuotaSubscriptionMissingKeepsZenBalance(t *testing.T) {
	m := quotaManagerWith(t, true, func(url string) pluginapi.HTTPResponse {
		if url == "https://zen.test/balance" {
			return pluginapi.HTTPResponse{StatusCode: 200, Body: []byte(`{"availableMicroCents":"250000000","billingMode":"prepaid"}`)}
		}
		return pluginapi.HTTPResponse{StatusCode: http.StatusForbidden, Body: []byte(entitlementQuotaBody)}
	})
	got, env := fetchQuotaForTest(t, m)
	if !env.OK {
		t.Fatalf("card failed: %+v", env.Error)
	}
	if len(got.Groups) != 2 {
		t.Fatalf("groups = %d, want the lapse notice plus the zen balance: %+v", len(got.Groups), got.Groups)
	}
	if got.Groups[0].DisplayName != "OpenCode Go" || got.Groups[1].DisplayName != "OpenCode Zen" {
		t.Errorf("group order/names = %q, %q", got.Groups[0].DisplayName, got.Groups[1].DisplayName)
	}
	if !strings.Contains(got.Groups[1].Buckets[0].Description, "$2.5") {
		t.Errorf("zen balance lost: %+v", got.Groups[1].Buckets[0])
	}
}

// TestQuotaOtherForbiddenStaysOpaque: a 403 that does not name the missing
// entitlement (WAF page, proxy-injected block) must NOT be presented as a
// cancelled plan.
func TestQuotaOtherForbiddenStaysOpaque(t *testing.T) {
	m := quotaManagerWith(t, false, func(url string) pluginapi.HTTPResponse {
		return pluginapi.HTTPResponse{StatusCode: http.StatusForbidden, Body: []byte("<html>blocked by waf</html>")}
	})
	got, env := fetchQuotaForTest(t, m)
	if env.OK || env.Error.Code != "quota_failure" {
		t.Fatalf("opaque 403 accepted as a lapse: %+v", env)
	}
	if len(got.Groups) != 0 {
		t.Errorf("groups fabricated: %+v", got.Groups)
	}
}
