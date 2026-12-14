package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"opencode-cliproxyapi/internal/config"
)

// meDocument mirrors the live GET /console/api/v2/me response shape (values
// redacted): only presentation fields may be asserted on, never IDs.
const meDocument = `{
  "workspace": {"id": "wrk_REDACTED", "name": "Default"},
  "credential": {
    "kind": "personal_key",
    "user": {"id": "acc_REDACTED", "email": "owner@example.com"},
    "key_id": "sk_REDACTED",
    "key_prefix": "oc_sk_redacted"
  },
  "effective_role": "owner"
}`

func TestFetchAccountIdentity(t *testing.T) {
	for _, tt := range []struct {
		name       string
		status     int
		body       string
		wantEmail  string
		wantErr    bool
		wantKind   string
		wantWorksp string
	}{
		{"personal key with email", http.StatusOK, meDocument, "owner@example.com", false, "personal_key", "Default"},
		{"service account without mailbox", http.StatusOK, `{"workspace":{"name":"Acme"},"credential":{"kind":"service_account","user":{}}}`, "", false, "service_account", "Acme"},
		{"forbidden", http.StatusForbidden, `{}`, "", true, "", ""},
		{"invalid json", http.StatusOK, `not json`, "", true, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeCaller{responder: func(_ string, _ []byte) ([]byte, error) {
				return hostOK(pluginapi.HTTPResponse{StatusCode: tt.status, Body: []byte(tt.body)}), nil
			}}
			m := NewManager(NewHostBridge(f.call))
			identity, err := fetchAccountIdentity(context.Background(), m.bridge, "https://me.test/api/v2/me", "sk-x")
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatalf("fetch: %v", err)
			}
			if identity.Email != tt.wantEmail {
				t.Errorf("email = %q, want %q", identity.Email, tt.wantEmail)
			}
			if identity.Kind != tt.wantKind {
				t.Errorf("kind = %q, want %q", identity.Kind, tt.wantKind)
			}
			if identity.Workspace != tt.wantWorksp {
				t.Errorf("workspace = %q, want %q", identity.Workspace, tt.wantWorksp)
			}
		})
	}
}

// TestParseAuthSurfacesEmail: the file record's email must ride in
// Metadata["email"] so the host's authEmail() picks it up for the card.
func TestParseAuthSurfacesEmail(t *testing.T) {
	cfg := testConfig(t, "api-keys:\n  - value: sk-mail\n    name: Personal\n")
	for _, tt := range []struct {
		name      string
		raw       string
		wantEmail string
	}{
		{"with email", `{"type":"opencode","api_key":"sk-mail","email":"owner@example.com"}`, "owner@example.com"},
		{"no email", `{"type":"opencode","api_key":"sk-mail"}`, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := (authProvider{cfg: cfg}).ParseAuth(context.Background(), pluginapi.AuthParseRequest{
				Provider: ProviderID, RawJSON: []byte(tt.raw),
			})
			if err != nil || !resp.Handled {
				t.Fatalf("parse: handled=%v err=%v", resp.Handled, err)
			}
			got, _ := resp.Auth.Metadata["email"].(string)
			if got != tt.wantEmail {
				t.Errorf("metadata email = %q, want %q", got, tt.wantEmail)
			}
			// Identity must remain the file's id semantics, not the email.
			if resp.Auth.Label != "Personal" {
				t.Errorf("label = %q, want the operator name", resp.Auth.Label)
			}
		})
	}
}

// accountResponder answers /usage probes as healthy and /me with the scripted
// document, so materialization runs its full path.
func accountResponder(meStatus int, meBody string, meCallsSeen *int) func(string, []byte) ([]byte, error) {
	return func(method string, payload []byte) ([]byte, error) {
		var wire struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(payload, &wire)
		switch {
		case strings.HasSuffix(wire.URL, "/me"):
			if meCallsSeen != nil {
				*meCallsSeen++
			}
			return hostOK(pluginapi.HTTPResponse{StatusCode: meStatus, Body: []byte(meBody)}), nil
		case strings.HasSuffix(wire.URL, "/usage"):
			return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"usage":{}}`)}), nil
		}
		return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(testCatalogJSON)}), nil
	}
}

// TestMaterializeNewKeyRecordsEmail: a fresh credential is persisted with the
// account email, and the lookup happens exactly once.
func TestMaterializeNewKeyRecordsEmail(t *testing.T) {
	meCallsSeen := 0
	f := &fakeCaller{responder: accountResponder(http.StatusOK, meDocument, &meCallsSeen)}
	m := NewManager(NewHostBridge(f.call))
	cfg := testConfig(t, "api-keys:\n  - value: sk-new\n")

	if err := m.materializeAuthRecords(context.Background(), cfg); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	saved := savedCredentials(t, f)
	rec := saved["sk-new"]
	if rec.Email != "owner@example.com" {
		t.Errorf("persisted email = %q, want owner@example.com", rec.Email)
	}
	if meCallsSeen != 1 {
		t.Errorf("/me calls = %d, want exactly 1", meCallsSeen)
	}
	// The wire body of the lookup must carry the key, but the persisted
	// record must never carry IDs from the /me document.
	if strings.Contains(rec.ID, "acc_") || strings.Contains(rec.ID, "sk_REDACTED") {
		t.Errorf("account id leaked into the record: %q", rec.ID)
	}
	if rec.ID != authIDFor("sk-new") {
		t.Errorf("id = %q, want the key hash", rec.ID)
	}
}

// TestMaterializeBackfillsEmailOnExistingRecord: an upgrade-era record without
// an email gets one written back, preserving unrelated fields.
func TestMaterializeBackfillsEmailOnExistingRecord(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Personal.json")
	id := authIDFor("sk-old")
	raw := []byte(`{"type":"opencode","id":"` + id + `","label":"Personal","api_key":"sk-old","custom":"keep"}`)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	existing := []pluginapi.HostAuthFileEntry{{ID: id, Name: "Personal.json", Provider: ProviderID, Path: path}}

	meCallsSeen := 0
	f := &fakeCaller{responder: func(method string, payload []byte) ([]byte, error) {
		var wire struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(payload, &wire)
		if method == pluginabi.MethodHostAuthList {
			return hostOK(hostAuthListResponse{Files: existing}), nil
		}
		if strings.HasSuffix(wire.URL, "/me") {
			meCallsSeen++
			return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(meDocument)}), nil
		}
		return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"usage":{}}`)}), nil
	}}
	m := NewManager(NewHostBridge(f.call))
	cfg := testConfig(t, "api-keys:\n  - value: sk-old\n")

	if err := m.materializeAuthRecords(context.Background(), cfg); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	var rewritten []byte
	for _, call := range f.callsOf(pluginabi.MethodHostAuthSave) {
		var wire pluginapi.HostAuthSaveRequest
		if json.Unmarshal(call.payload, &wire) != nil || wire.Name != "Personal.json" {
			continue
		}
		rewritten = wire.JSON
	}
	if rewritten == nil {
		t.Fatal("record was not rewritten with the email")
	}
	var persisted map[string]any
	if err := json.Unmarshal(rewritten, &persisted); err != nil {
		t.Fatalf("decode rewritten: %v", err)
	}
	if persisted["email"] != "owner@example.com" {
		t.Errorf("email = %v, want owner@example.com", persisted["email"])
	}
	if persisted["custom"] != "keep" {
		t.Errorf("unrelated field lost: %v", persisted["custom"])
	}
	if meCallsSeen != 1 {
		t.Errorf("/me calls = %d, want 1", meCallsSeen)
	}
}

// TestMaterializeSkipsLookupWhenEmailStored: a record that already carries the
// email must not trigger a /me call on any later health cycle.
func TestMaterializeSkipsLookupWhenEmailStored(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Personal.json")
	id := authIDFor("sk-known")
	raw := []byte(`{"type":"opencode","id":"` + id + `","label":"Personal","api_key":"sk-known","email":"owner@example.com"}`)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	existing := []pluginapi.HostAuthFileEntry{{ID: id, Name: "Personal.json", Provider: ProviderID, Path: path}}

	meCallsSeen := 0
	f := &fakeCaller{responder: func(method string, payload []byte) ([]byte, error) {
		var wire struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(payload, &wire)
		if method == pluginabi.MethodHostAuthList {
			return hostOK(hostAuthListResponse{Files: existing}), nil
		}
		if strings.HasSuffix(wire.URL, "/me") {
			meCallsSeen++
		}
		return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"usage":{}}`)}), nil
	}}
	m := NewManager(NewHostBridge(f.call))
	cfg := testConfig(t, "api-keys:\n  - value: sk-known\n")

	for i := 0; i < 2; i++ {
		if err := m.materializeAuthRecords(context.Background(), cfg); err != nil {
			t.Fatalf("materialize %d: %v", i, err)
		}
	}
	if meCallsSeen != 0 {
		t.Errorf("/me calls = %d, want 0 while the email is stored", meCallsSeen)
	}
	if saves := len(f.callsOf(pluginabi.MethodHostAuthSave)); saves != 0 {
		t.Errorf("auth saves = %d, want 0 (nothing to change)", saves)
	}
}

// TestMaterializeLookupFailureKeepsRecordUnchanged: /me failing is cosmetic;
// the credential record is neither rewritten nor errored.
func TestMaterializeLookupFailureKeepsRecordUnchanged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Personal.json")
	id := authIDFor("sk-blind")
	raw := []byte(`{"type":"opencode","id":"` + id + `","label":"Personal","api_key":"sk-blind"}`)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	existing := []pluginapi.HostAuthFileEntry{{ID: id, Name: "Personal.json", Provider: ProviderID, Path: path}}

	f := &fakeCaller{responder: func(method string, payload []byte) ([]byte, error) {
		var wire struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(payload, &wire)
		if method == pluginabi.MethodHostAuthList {
			return hostOK(hostAuthListResponse{Files: existing}), nil
		}
		if strings.HasSuffix(wire.URL, "/me") {
			return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusForbidden, Body: []byte(`{}`)}), nil
		}
		return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"usage":{}}`)}), nil
	}}
	m := NewManager(NewHostBridge(f.call))
	cfg := testConfig(t, "api-keys:\n  - value: sk-blind\n")

	if err := m.materializeAuthRecords(context.Background(), cfg); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	if saves := len(f.callsOf(pluginabi.MethodHostAuthSave)); saves != 0 {
		t.Errorf("auth saves = %d, want 0 on a failed lookup", saves)
	}
	if saved := savedCredentials(t, f); saved["sk-blind"].Disabled {
		t.Error("credential disabled by a cosmetic lookup failure")
	}
}

// TestAccountURLOptOut: an explicit empty account-url disables the lookup.
func TestAccountURLOptOut(t *testing.T) {
	cfg, err := config.Load([]byte("api-keys:\n  - value: sk-off\naccount-url: \"\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Endpoints.Account != "" {
		t.Fatalf("account-url = %q, want empty", cfg.Endpoints.Account)
	}
	meCallsSeen := 0
	f := &fakeCaller{responder: func(method string, payload []byte) ([]byte, error) {
		var wire struct {
			URL string `json:"url"`
		}
		_ = json.Unmarshal(payload, &wire)
		if strings.HasSuffix(wire.URL, "/me") {
			meCallsSeen++
		}
		return hostOK(pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(`{"usage":{}}`)}), nil
	}}
	m := NewManager(NewHostBridge(f.call))
	if err := m.materializeAuthRecords(context.Background(), cfg); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	if meCallsSeen != 0 {
		t.Errorf("/me calls = %d, want 0 when opted out", meCallsSeen)
	}
}
