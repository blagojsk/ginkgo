package store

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
}

func (p *Principal) isUser() bool { return p.UserID != "" }

// MeInfo describes a principal and what it can reach, for GET /v1/me.
type MeInfo struct {
	*Principal
	Orgs       map[string]string `json:"orgs,omitempty"`       // slug → role
	Workspaces map[string]string `json:"workspaces,omitempty"` // path → role
}
