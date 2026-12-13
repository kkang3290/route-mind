package controlplane

type Grant struct {
	TenantID    string   `json:"tenant_id"`
	ProjectID   string   `json:"project_id"`
	GroupID     string   `json:"group_id"`
	PrincipalID string   `json:"principal_id"`
	Name        string   `json:"name"`
	Permissions []string `json:"permissions"`
	Models      []string `json:"models"`
	Providers   []string `json:"providers"`
	AllowAgent  bool     `json:"allow_agent"`
}
type Member struct {
	ID          string `json:"id"`
	Login       string `json:"login"`
	Name        string `json:"name"`
	Enabled     bool   `json:"enabled"`
	Pending     bool   `json:"pending"`
	Platform    bool   `json:"platform"`
	Revision    int64  `json:"revision"`
	PrincipalID string `json:"principal_id,omitempty"`
}
type Invitation struct {
	Login    string `json:"login"`
	Name     string `json:"name"`
	GroupID  string `json:"group_id,omitempty"`
	Platform bool   `json:"platform,omitempty"`
}
type InviteResult struct {
	ID    string `json:"id"`
	Token string `json:"token,omitempty"`
}
type Role struct {
	ID          string   `json:"id,omitempty"`
	ProjectID   string   `json:"project_id,omitempty"`
	Name        string   `json:"name"`
	Permissions []string `json:"permissions"`
	Revision    int64    `json:"revision,omitempty"`
}
type Group struct {
	ID         string   `json:"id,omitempty"`
	ProjectID  string   `json:"project_id"`
	Name       string   `json:"name"`
	Models     []string `json:"models" schema:"nullable"`
	Providers  []string `json:"providers" schema:"nullable"`
	Roles      []string `json:"roles"`
	Policy     Policy   `json:"policy"`
	Enabled    bool     `json:"enabled"`
	AllowAgent bool     `json:"allow_agent"`
	Revision   int64    `json:"revision,omitempty"`
}
type LoginInput struct {
	Login      string `json:"login,omitempty"`
	Credential string `json:"credential"`
}
type PersonalKey struct {
	GroupID string `json:"group_id"`
	Name    string `json:"name"`
}
type WorkspaceAction struct {
	PrincipalID string `json:"principal_id,omitempty"`
	ID          string `json:"id"`
	GroupID     string `json:"group_id,omitempty"`
	Revision    int64  `json:"revision,omitempty"`
	Enabled     bool   `json:"enabled,omitempty"`
}
type ProjectView struct {
	ID          string   `json:"id"`
	TenantID    string   `json:"tenant_id"`
	Name        string   `json:"name"`
	Permissions []string `json:"permissions"`
}

var ProjectPermissions = []string{"group.manage", "member.manage", "role.manage", "budget.manage", "analytics.read", "audit.read", "key.manage", "inference.use"}

type Analysis struct {
	ProjectID  string `json:"project_id"`
	GroupID    string `json:"group_id,omitempty"`
	UserID     string `json:"user_id,omitempty"`
	Model      string `json:"model,omitempty"`
	Provider   string `json:"provider,omitempty"`
	Deployment string `json:"deployment,omitempty"`
	Dimension  string `json:"dimension"`
	Days       int    `json:"days"`
	Personal   bool   `json:"personal,omitempty"`
}
type Statistics struct {
	Label        string  `json:"label"`
	Requests     int64   `json:"requests"`
	Successes    int64   `json:"successes"`
	Attempts     int64   `json:"attempts"`
	Tokens       int64   `json:"tokens"`
	Cost         string  `json:"cost_micros"`
	Unknown      int64   `json:"unknown"`
	Unpriced     int64   `json:"unpriced"`
	Active       int64   `json:"active"`
	FirstTokenMS float64 `json:"first_token_ms"`
}
type Report struct {
	Source  string       `json:"source"`
	Updated int64        `json:"updated"`
	Lag     int64        `json:"lag_seconds"`
	Rows    []Statistics `json:"rows"`
}
type Export struct {
	Status string  `json:"status"`
	ID     string  `json:"id"`
	Report *Report `json:"report,omitempty"`
}
