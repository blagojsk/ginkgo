package store

import "github.com/blagojsk/ginkgo/internal/apperr"

// Principal is the authenticated caller: a user key, or an org key that may
// be pinned to one org workspace.
type Principal struct {
	KeyID       string `json:"key_id"`
	KeyName     string `json:"key_name"`
	UserID      string `json:"user_id,omitempty"`
	Handle      string `json:"user,omitempty"`
	OrgID       string `json:"org_id,omitempty"`
	OrgSlug     string `json:"org,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"` // org key pinned to a workspace
	Workspace   string `json:"workspace,omitempty"`
	// Operator lets a user who signed in from a browser into /admin.
	Operator bool `json:"-"`
}

func (p *Principal) isUser() bool { return p.UserID != "" }

// MeInfo describes a principal and what it can reach, for GET /v1/me.
type MeInfo struct {
	*Principal
	Orgs       map[string]string `json:"orgs,omitempty"`       // slug → role
	Workspaces map[string]string `json:"workspaces,omitempty"` // path → role
}

// WhoAmI is what the whoami tool reports: the caller, what it belongs to, the
// workspace in context, and the layers a remember in that context accepts.
type WhoAmI struct {
	Caller     *Principal        `json:"caller"`
	Orgs       map[string]string `json:"orgs"`       // slug → role; empty for org keys
	Workspaces map[string]string `json:"workspaces"` // path → role; empty for org keys
	Workspace  *string           `json:"workspace"`  // null without a usable context
	// WorkspaceError says why the requested context cannot be used.
	WorkspaceError *apperr.Error `json:"workspace_error,omitempty"`
	WritableLayers []string      `json:"writable_layers"`
	// WritableOrgs names the orgs a remember with layer org may pass as org,
	// when no org workspace is in context to imply one.
	WritableOrgs []string `json:"writable_orgs,omitempty"`
}
