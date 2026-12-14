package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"opencode-cliproxyapi/internal/config"
)

// accountIdentity is the presentation identity of one API key's account,
// read from the Console /api/v2/me endpoint (access "any_key", so even a
// Models-only key can answer it). It exists so the credential card can name
// the account instead of a file label that says nothing about who the key
// belongs to.
//
// Only presentation fields are kept. The document also carries account IDs
// (credential.user.id, credential.key_id); those are read by json.Unmarshal
// into a struct that does not declare them and are therefore dropped — the
// requirement is to identify the account by its email, never by an opaque ID.
type accountIdentity struct {
	// Email is the account email behind the key. Empty for a service account
	// key that does not map to a mailbox; the caller keeps the file label.
	Email string
	// Kind names the credential type (personal_key / service_account).
	Kind string
	// Workspace is the workspace display name, kept for future presentation
	// use. It is not persisted today.
	Workspace string
}

// meResponse tolerantly decodes the /api/v2/me document. Only fields this
// plugin is allowed to display are declared; IDs never surface here.
type meResponse struct {
	Workspace struct {
		Name string `json:"name"`
	} `json:"workspace"`
	Credential struct {
		Kind string `json:"kind"`
		User struct {
			Email string `json:"email"`
		} `json:"user"`
	} `json:"credential"`
}

// fetchAccountIdentity asks the Console who a key acts as. Failures are
// cosmetic — the credential stays fully usable without an email — so the
// error text is a secret-free category for the caller to decide about.
func fetchAccountIdentity(ctx context.Context, bridge *HostBridge, url, key string) (*accountIdentity, error) {
	if bridge == nil || strings.TrimSpace(url) == "" || strings.TrimSpace(key) == "" {
		return nil, fmt.Errorf("account identity lookup unavailable")
	}
	resp, err := bridge.Do(ctx, pluginapi.HTTPRequest{
		Method:  http.MethodGet,
		URL:     url,
		Headers: http.Header{"Authorization": {"Bearer " + key}, "Accept": {"application/json"}},
	})
	if err != nil || resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("account identity request failed")
	}
	var doc meResponse
	if json.Unmarshal(resp.Body, &doc) != nil {
		return nil, fmt.Errorf("account identity response invalid")
	}
	return &accountIdentity{
		Email:     strings.TrimSpace(doc.Credential.User.Email),
		Kind:      strings.TrimSpace(doc.Credential.Kind),
		Workspace: strings.TrimSpace(doc.Workspace.Name),
	}, nil
}

// accountProbeTimeout bounds one identity lookup. The lookup runs only while
// a key's stored email is missing, so it shares the credential probe budget
// instead of getting its own scheduler.
const accountProbeTimeout = 10 * time.Second

// resolveAccountEmail returns the email to record for key: the one already
// persisted, or a freshly looked-up one. A key whose identity cannot be read
// (restricted upstream, network blip, service-account key with no mailbox)
// simply keeps its current presentation; the credential is never affected.
// An empty cfg.Endpoints.Account (explicit `account-url: ""`) opts out
// entirely, which keeps deployments that must not call the Console API clean.
func (m *Manager) resolveAccountEmail(ctx context.Context, cfg config.Config, key, stored string) string {
	if strings.TrimSpace(stored) != "" {
		return strings.TrimSpace(stored)
	}
	url := strings.TrimSpace(cfg.Endpoints.Account)
	if url == "" {
		return ""
	}
	probeCtx, cancel := context.WithTimeout(ctx, accountProbeTimeout)
	defer cancel()
	identity, err := fetchAccountIdentity(probeCtx, m.bridge, url, key)
	if err != nil || identity == nil || identity.Email == "" {
		return ""
	}
	return identity.Email
}
