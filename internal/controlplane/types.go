// Package controlplane contains transport-independent gateway management contracts.
package controlplane

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kkang3290/route-mind/pkg/agent"
	"github.com/kkang3290/route-mind/pkg/llm"
)

var identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.@:-]{0,127}$`)

func ValidID(s string) bool      { return identifier.MatchString(s) }
func NewID(prefix string) string { return prefix + "_" + llm.NewAttemptID() }
func Digest(s string) string     { v := sha256.Sum256([]byte(s)); return hex.EncodeToString(v[:]) }

type Limits struct {
	RequestRPM          int64 `json:"request_rpm,omitempty"`
	AttemptRPM          int64 `json:"attempt_rpm,omitempty"`
	TPM                 int64 `json:"tpm,omitempty"`
	MonthlyBudgetMicros int64 `json:"monthly_budget_micros,omitempty"`
}
type Policy struct {
	Limits
	Models map[string]Limits `json:"models,omitempty"`
}

func (p Policy) Validate() error {
	validate := func(v Limits) bool {
		return v.RequestRPM >= 0 && v.RequestRPM <= 100000000 && v.AttemptRPM >= 0 && v.AttemptRPM <= 100000000 && v.TPM >= 0 && v.TPM <= 1e12 && v.MonthlyBudgetMicros >= 0 && v.MonthlyBudgetMicros <= 1e15
	}
	if !validate(p.Limits) || len(p.Models) > 128 {
		return llm.Invalid("quota limits are outside supported bounds")
	}
	for k, v := range p.Models {
		if !ValidID(k) || !validate(v) {
			return llm.Invalid("invalid per-model quota")
		}
	}
	return nil
}
func Intersect(lists ...[]string) []string {
	var result []string
	for _, list := range lists {
		if list == nil {
			continue
		}
		if result == nil {
			result = append([]string{}, list...)
			continue
		}
		out := []string{}
		for _, s := range result {
			if slices.Contains(list, s) {
				out = append(out, s)
			}
		}
		result = out
	}
	sort.Strings(result)
	return slices.Compact(result)
}
func Cost(p *llm.Price, u llm.Usage) (*int64, error) {
	if p == nil || !u.Known {
		return nil, nil
	}
	if p.Version == "" || len(p.Version) > 128 || p.InputMicros < 0 || p.OutputMicros < 0 || u.InputTokens < 0 || u.OutputTokens < 0 {
		return nil, llm.Invalid("invalid price or usage")
	}
	a := new(big.Int).Mul(big.NewInt(u.InputTokens), big.NewInt(p.InputMicros))
	b := new(big.Int).Mul(big.NewInt(u.OutputTokens), big.NewInt(p.OutputMicros))
	a.Add(a, b)
	a.Add(a, big.NewInt(999999))
	a.Quo(a, big.NewInt(1000000))
	if !a.IsInt64() {
		return nil, llm.Invalid("cost exceeds supported integer range")
	}
	v := a.Int64()
	return &v, nil
}

type AgentSettings struct {
	DecisionModel string       `json:"decision_model"`
	Models        []string     `json:"models"`
	Providers     []string     `json:"providers"`
	Limits        agent.Limits `json:"limits"`
}
type Document struct {
	Models []llm.Model   `json:"models"`
	Agent  AgentSettings `json:"agent"`
}
type Connection struct {
	ID            string `json:"id"`
	Format        string `json:"format"`
	BaseURL       string `json:"base_url"`
	CredentialRef string `json:"credential_ref"`
	Resource      string `json:"resource"`
}
type QuotaResource struct {
	ID        string   `json:"id"`
	Providers []string `json:"providers"`
}
type Registry struct {
	Connections []Connection    `json:"connections"`
	Resources   []QuotaResource `json:"quota_resources"`
}
type BootstrapPrincipal struct {
	ID                             string
	Models, Providers, ServerTools []string
	AllowAgent                     bool
	KeyDigest, KeyPrefix           string
}
type BootstrapSpec struct {
	Document              Document
	Principals            []BootstrapPrincipal
	Digest, ResourceEpoch string
}
type Revision struct {
	ID             int64      `json:"id"`
	Version        int64      `json:"version"`
	State          string     `json:"state"`
	Document       Document   `json:"document"`
	SourceRevision *int64     `json:"source_revision,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	PublishedAt    *time.Time `json:"published_at,omitempty"`
}

// Routing resource mutations always name a draft and its expected version.
// They never update the publication pointer or bypass whole-document validation.
type DraftTarget struct {
	RevisionID int64 `json:"revision_id"`
	Version    int64 `json:"version"`
}
type ModelDraftInput struct {
	DraftTarget
	Model llm.Model `json:"model"`
}
type DeploymentDraftInput struct {
	DraftTarget
	ModelID    string         `json:"model_id"`
	Deployment llm.Deployment `json:"deployment"`
}
type PriceDraftInput struct {
	DraftTarget
	ModelID string     `json:"model_id"`
	Price   *llm.Price `json:"price"`
}

type State struct {
	Revision        int64     `json:"revision"`
	DesiredRevision int64     `json:"desired_revision"`
	ResourceEpoch   string    `json:"resource_epoch"`
	Draining        bool      `json:"draining"`
	UpdatedAt       time.Time `json:"updated_at"`
}
type Entity struct {
	ID          string    `json:"id"`
	Kind        string    `json:"kind"`
	ParentID    string    `json:"parent_id,omitempty"`
	Name        string    `json:"name"`
	Enabled     bool      `json:"enabled"`
	Revision    int64     `json:"revision"`
	Policy      Policy    `json:"policy"`
	Models      []string  `json:"models" schema:"nullable"`
	Providers   []string  `json:"providers" schema:"nullable"`
	AllowAgent  bool      `json:"allow_agent,omitempty"`
	ServerTools []string  `json:"server_tools,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}
type EntityInput struct {
	ID          string   `json:"id,omitempty"`
	ParentID    string   `json:"parent_id,omitempty"`
	Name        string   `json:"name"`
	Enabled     *bool    `json:"enabled,omitempty"`
	Revision    int64    `json:"revision,omitempty"`
	Policy      Policy   `json:"policy"`
	Models      []string `json:"models" schema:"nullable"`
	Providers   []string `json:"providers" schema:"nullable"`
	AllowAgent  bool     `json:"allow_agent,omitempty"`
	ServerTools []string `json:"server_tools,omitempty"`
}

func (v EntityInput) Validate() error {
	trimmed := strings.TrimSpace(v.Name)
	if v.ID != "" && !ValidID(v.ID) || v.ParentID != "" && !ValidID(v.ParentID) || len(trimmed) == 0 || len(v.Name) > 200 || !utf8.ValidString(v.Name) {
		return llm.Invalid("a bounded name and valid identity are required")
	}
	for _, r := range v.Name {
		if r < 0x20 || r == 0x7f {
			return llm.Invalid("name must not contain control characters")
		}
	}
	if len(v.Models) > 128 || len(v.Providers) > 128 || len(v.ServerTools) > 16 {
		return llm.Invalid("permission list too large")
	}
	for _, list := range [][]string{v.Models, v.Providers, v.ServerTools} {
		for _, id := range list {
			if !ValidID(id) || id == "auto" {
				return llm.Invalid("invalid permission identifier")
			}
		}
	}
	return v.Policy.Validate()
}

type DeploymentView struct {
	Model string `json:"model"`
	llm.Deployment
}
type PriceView struct {
	Model        string     `json:"model"`
	DeploymentID string     `json:"deployment_id"`
	Price        *llm.Price `json:"price"`
}
type PolicyRecord struct {
	Scope    string          `json:"scope"`
	ID       string          `json:"id"`
	Revision int64           `json:"revision"`
	Policy   Policy          `json:"policy"`
	Accounts []PolicyAccount `json:"accounts,omitempty"`
}

// PolicyAccount summarizes this owner, not an independently resettable balance.
type PolicyAccount struct {
	Metric          string    `json:"metric"`
	WindowStart     time.Time `json:"window_start"`
	Used            int64     `json:"used"`
	Reserved        int64     `json:"reserved"`
	CarriedReserved int64     `json:"carried_reserved"`
}
type KeyInfo struct {
	ID          string     `json:"id"`
	PrincipalID string     `json:"principal_id"`
	Name        string     `json:"name"`
	Prefix      string     `json:"prefix"`
	Enabled     bool       `json:"enabled"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	Revision    int64      `json:"revision"`
	Policy      Policy     `json:"policy"`
	Models      []string   `json:"models" schema:"nullable"`
	Providers   []string   `json:"providers" schema:"nullable"`
	CreatedAt   time.Time  `json:"created_at"`
}
type KeyInput struct {
	PrincipalID string     `json:"principal_id"`
	Name        string     `json:"name"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	Policy      Policy     `json:"policy"`
	Models      []string   `json:"models" schema:"nullable"`
	Providers   []string   `json:"providers" schema:"nullable"`
}
type KeyCreated struct {
	Key    KeyInfo `json:"key"`
	Secret string  `json:"secret"`
}
type Identity struct {
	Metadata                       llm.CallMetadata
	Models, Providers, ServerTools []string
	AllowAgent                     bool
	Scopes                         []Scope
}
type Scope struct {
	Kind, ID string
	Policy   Policy
}
type RequestStart struct {
	ID, Route, Model, RunID string
	Revision                int64
	Stream                  bool
	Deadline                time.Time
}
type RequestEnd struct {
	Status, Delivery, ErrorCode string
	HTTPStatus                  int
}
type AttemptRecord struct {
	ID                 string             `json:"id"`
	RequestID          string             `json:"request_id"`
	PrincipalID        string             `json:"principal_id"`
	RunID              string             `json:"run_id,omitempty"`
	Model              string             `json:"model"`
	Deployment         string             `json:"deployment"`
	Provider           string             `json:"provider"`
	Resource           string             `json:"resource"`
	Phase              string             `json:"phase"`
	ConfigRevision     int64              `json:"config_revision"`
	State              string             `json:"state"`
	Version            int64              `json:"version"`
	Spec               llm.AttemptSpec    `json:"spec"`
	Result             *llm.AttemptResult `json:"result,omitempty"`
	EstimatedTokens    int64              `json:"estimated_tokens"`
	ReservedCostMicros *int64             `json:"reserved_cost_micros"`
	CostMicros         *int64             `json:"cost_micros"`
	UsageKnown         bool               `json:"usage_known"`
	InputTokens        int64              `json:"input_tokens"`
	OutputTokens       int64              `json:"output_tokens"`
	ErrorCode          string             `json:"error_code"`
	DurationNS         int64              `json:"duration_ns"`
	FirstTokenNS       int64              `json:"first_token_ns"`
	DeadlineAt         time.Time          `json:"deadline_at"`
	StartedAt          time.Time          `json:"started_at"`
	UpdatedAt          time.Time          `json:"updated_at"`
}
type RequestRecord struct {
	ID             string     `json:"id"`
	TenantID       string     `json:"tenant_id"`
	ProjectID      string     `json:"project_id"`
	PrincipalID    string     `json:"principal_id"`
	KeyID          string     `json:"key_id"`
	Route          string     `json:"route"`
	Model          string     `json:"model"`
	ConfigRevision int64      `json:"config_revision"`
	RunID          string     `json:"run_id,omitempty"`
	Status         string     `json:"status"`
	Delivery       string     `json:"delivery"`
	HTTPStatus     int        `json:"http_status"`
	ErrorCode      string     `json:"error_code"`
	Stream         bool       `json:"stream"`
	StartedAt      time.Time  `json:"started_at"`
	DeadlineAt     time.Time  `json:"deadline_at"`
	EndedAt        *time.Time `json:"ended_at,omitempty"`
}
type UsageTotals struct {
	Attempts      int64 `json:"attempts"`
	InputTokens   int64 `json:"input_tokens"`
	OutputTokens  int64 `json:"output_tokens"`
	CostMicros    int64 `json:"cost_micros,string"`
	UnknownCount  int64 `json:"unknown_count"`
	UnpricedCount int64 `json:"unpriced_count"`
}
type ModelUsage struct {
	Model string `json:"model"`
	UsageTotals
}
type UsageBucket struct {
	At time.Time `json:"at"`
	UsageTotals
}
type UsageReport struct {
	From      time.Time     `json:"from"`
	To        time.Time     `json:"to"`
	Totals    UsageTotals   `json:"totals"`
	TopModels []ModelUsage  `json:"top_models"`
	Series    []UsageBucket `json:"series"`
}
type Instance struct {
	ID              string    `json:"id"`
	AppliedRevision *int64    `json:"applied_revision"`
	ResourceEpoch   string    `json:"resource_epoch"`
	ErrorCode       string    `json:"error_code"`
	HeartbeatAt     time.Time `json:"heartbeat_at"`
}
type LedgerEvent struct {
	ID        int64           `json:"id"`
	AttemptID string          `json:"attempt_id"`
	Kind      string          `json:"kind"`
	Data      json.RawMessage `json:"data"`
	CreatedAt time.Time       `json:"created_at"`
}

type Query struct {
	Cursor                             string
	Limit                              int
	ProjectID, Model, State, RequestID string
	From, To                           time.Time
}
type Page[T any] struct {
	Data       []T    `json:"data"`
	NextCursor string `json:"next_cursor,omitempty"`
}
type Session struct {
	AnalysisDays int     `json:"analysis_days,omitempty"`
	UserID       string  `json:"user_id,omitempty"`
	Login        string  `json:"login,omitempty"`
	Platform     bool    `json:"platform"`
	Grants       []Grant `json:"grants,omitempty"`

	ID        string    `json:"id"`
	ExpiresAt time.Time `json:"expires_at"`
	CSRFToken string    `json:"csrf_token,omitempty"`
}
type AuditEvent struct {
	ID        int64           `json:"id"`
	Actor     string          `json:"actor"`
	Action    string          `json:"action"`
	Target    string          `json:"target"`
	Data      json.RawMessage `json:"data"`
	CreatedAt time.Time       `json:"created_at"`
}
