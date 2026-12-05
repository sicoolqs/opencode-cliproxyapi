package plugin

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const entitlementCatalogBody = `{"type":"error","error":{"type":"EntitlementError","message":"OpenCode Go subscription required."}}`

// gatedCatalogResponder answers the Go catalog with status/body and everything
// else through next, so a test can simulate a lapsed subscription at boot.
func gatedCatalogResponder(status int, body string, next func(string, []byte) ([]byte, error)) func(string, []byte) ([]byte, error) {
	return func(method string, payload []byte) ([]byte, error) {
		var wire map[string]any
		_ = json.Unmarshal(payload, &wire)
		if method == pluginabi.MethodHostHTTPDo {
			if url, _ := wire["url"].(string); strings.HasSuffix(url, "/models") {
				return hostOK(pluginapi.HTTPResponse{StatusCode: status, Body: []byte(body)}), nil
			}
		}
		return next(method, payload)
	}
}

// newLapsedManager registers the plugin against a Go catalog that answers 403
// for a missing subscription.
func newLapsedManager(t *testing.T) (*Manager, *fakeCaller) {
	t.Helper()
	f := &fakeCaller{}
	m := NewManager(NewHostBridge(f.call))
	t.Cleanup(func() { _, _ = m.HandleCall(pluginabi.MethodPluginShutdown, nil) })
	f.responder = gatedCatalogResponder(http.StatusForbidden, entitlementCatalogBody, func(method string, payload []byte) ([]byte, error) {
		if method == pluginabi.MethodHostHTTPDo {
			return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusForbidden, Body: []byte(entitlementCatalogBody)}), nil
		}
		return hostOK(map[string]any{}), nil
	})
	if _, err := m.HandleCall(pluginabi.MethodPluginRegister, lifecycleRequestBody(testValidYAML)); err != nil {
		t.Fatalf("register: %v", err)
	}
	return m, f
}

// TestLapsedSubscriptionStillRegisters pins that a lapsed Go subscription is
// not a registration failure: the plugin must load, publish no Go models, and
// keep answering model.static so a reconfigure does not surface as an error.
func TestLapsedSubscriptionStillRegisters(t *testing.T) {
	m, _ := newLapsedManager(t)
	env := decodeEnv(t, mustHandle(t, m, pluginabi.MethodModelStatic, []byte(`{}`)))
	if !env.OK {
		t.Fatalf("model.static failed after a lapse: %s", env.Result)
	}
	var resp pluginapi.ModelResponse
	_ = json.Unmarshal(env.Result, &resp)
	if len(resp.Models) != 0 {
		t.Errorf("models = %d, want none while the subscription is inactive", len(resp.Models))
	}
}

// TestLapsedSubscriptionModelRequestExplainsItself: requesting a Go model that
// the lapse withdrew must not answer "invalid model" (a typo hunt); it must
// name the missing subscription.
func TestLapsedSubscriptionModelRequestExplainsItself(t *testing.T) {
	m, _ := newLapsedManager(t)
	env := decodeEnv(t, mustHandle(t, m, pluginabi.MethodExecutorExecute,
		execReqBodyWithKey("opencode-go/glm-5.3", "openai", []byte(`{"model":"opencode-go/glm-5.3","messages":[{"role":"user","content":"hi"}]}`), false, testKey)))
	if env.OK {
		t.Fatal("withdrawn model request succeeded")
	}
	if env.Error.Code != "auth_failure" || env.Error.HTTPStatus != http.StatusForbidden {
		t.Errorf("error = %+v, want auth_failure/403", env.Error)
	}
	if !strings.Contains(env.Error.Message, "subscription required") {
		t.Errorf("message %q does not explain the lapse", env.Error.Message)
	}
	if env.Error.Retryable {
		t.Error("a billing state must not be retryable")
	}
}

// TestLapsedSubscriptionZenMissStaysInvalidModel: a miss for a Zen-prefixed ID
// must never be blamed on the Go subscription.
func TestLapsedSubscriptionZenMissStaysInvalidModel(t *testing.T) {
	m, _ := newLapsedManager(t)
	env := decodeEnv(t, mustHandle(t, m, pluginabi.MethodExecutorExecute,
		execReqBodyWithKey("opencode-zen/not-a-model", "openai", []byte(`{"model":"opencode-zen/not-a-model","messages":[]}`), false, testKey)))
	if env.OK {
		t.Fatal("unknown model resolved")
	}
	if env.Error.HTTPStatus != http.StatusNotFound {
		t.Errorf("zen miss status = %d, want 404", env.Error.HTTPStatus)
	}
	if strings.Contains(env.Error.Message, "subscription") {
		t.Errorf("zen miss blamed on the Go subscription: %q", env.Error.Message)
	}
}
