package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"time"

	"sre-platform/backend/internal/settingsvc"
	"sre-platform/backend/internal/store"
)

// Every response in this package is built from the structs below, one
// conversion function per store type, with explicit json tags. Store and
// service structs are never encoded directly: a field added there later (a
// hash, a ciphertext) must not reach the wire by accident. The shapes are
// those of .superpowers/sdd/product-ui/contract.md.

// timestamp renders t as RFC 3339 UTC with millisecond precision.
func timestamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z07:00") }

func timestampPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := timestamp(*t)
	return &s
}

// --- clusters -----------------------------------------------------------------

type clusterDTO struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Environment string  `json:"environment"`
	Mode        string  `json:"mode"`
	Status      string  `json:"status"`
	K8sVersion  string  `json:"k8s_version"`
	NodeCount   *int    `json:"node_count"`
	LastSeen    *string `json:"last_seen"`
	CreatedAt   string  `json:"created_at"`
	// DataAvailable is true only for the cluster the backend runs in: it is
	// the only one whose incidents and topology the backend can see.
	DataAvailable bool `json:"data_available"`
}

func newClusterDTO(c store.Cluster) clusterDTO {
	var nodes *int
	if c.NodeCount != nil {
		n := *c.NodeCount
		nodes = &n
	}
	return clusterDTO{
		ID: c.ID, Name: c.Name, Environment: c.Environment, Mode: c.Mode, Status: c.Status,
		K8sVersion: c.K8sVersion, NodeCount: nodes, LastSeen: timestampPtr(c.LastSeen),
		CreatedAt: timestamp(c.CreatedAt), DataAvailable: c.Mode == store.ClusterModeInCluster,
	}
}

func newClusterDTOs(cs []store.Cluster) []clusterDTO {
	out := make([]clusterDTO, 0, len(cs)) // [] not null for an empty list
	for _, c := range cs {
		out = append(out, newClusterDTO(c))
	}
	return out
}

type createClusterRequest struct {
	Name        string `json:"name"`
	Environment string `json:"environment"`
}

type createClusterResponse struct {
	Cluster    clusterDTO `json:"cluster"`
	AgentToken string     `json:"agent_token"`
}

type rotateTokenResponse struct {
	AgentToken string `json:"agent_token"`
}

type heartbeatRequest struct {
	K8sVersion string `json:"k8s_version"`
	// A pointer so a missing node_count is told apart from 0.
	NodeCount *int `json:"node_count"`
}

// --- incidents ----------------------------------------------------------------

type incidentSummaryDTO struct {
	ID               string `json:"id"`
	Namespace        string `json:"namespace"`
	Kind             string `json:"kind"`
	Name             string `json:"name"`
	FailureMode      string `json:"failure_mode"`
	State            string `json:"state"`
	FirstSeen        string `json:"first_seen"`
	LastSeen         string `json:"last_seen"`
	ActionType       string `json:"action_type"`
	RequiresApproval *bool  `json:"requires_approval"`
	Outcome          string `json:"outcome"`
}

func newIncidentSummaryDTO(s store.IncidentSummary) incidentSummaryDTO {
	var requires *bool
	if s.RequiresApproval != nil {
		b := *s.RequiresApproval
		requires = &b
	}
	return incidentSummaryDTO{
		ID: s.ID, Namespace: s.Namespace, Kind: s.Kind, Name: s.Name, FailureMode: s.FailureMode,
		State: s.State, FirstSeen: timestamp(s.FirstSeen), LastSeen: timestamp(s.LastSeen),
		ActionType: s.ActionType, RequiresApproval: requires, Outcome: s.Outcome,
	}
}

type incidentListDTO struct {
	Items []incidentSummaryDTO `json:"items"`
}

func newIncidentListDTO(items []store.IncidentSummary) incidentListDTO {
	out := incidentListDTO{Items: make([]incidentSummaryDTO, 0, len(items))}
	for _, it := range items {
		out.Items = append(out.Items, newIncidentSummaryDTO(it))
	}
	return out
}

type actionDTO struct {
	ID               string  `json:"id"`
	ActionType       string  `json:"action_type"`
	Status           string  `json:"status"`
	ApprovalReason   string  `json:"approval_reason"`
	Outcome          string  `json:"outcome"`
	RequiresApproval bool    `json:"requires_approval"`
	ExecutedAt       *string `json:"executed_at"`
	VerifiedAt       *string `json:"verified_at"`
	CreatedAt        string  `json:"created_at"`
}

type approvalDTO struct {
	ActionID  string  `json:"action_id"`
	DecidedBy string  `json:"decided_by"`
	Decision  string  `json:"decision"`
	DecidedAt *string `json:"decided_at"`
}

type auditEventDTO struct {
	EventType string         `json:"event_type"`
	Detail    map[string]any `json:"detail"`
	Actor     string         `json:"actor"`
	CreatedAt string         `json:"created_at"`
}

type incidentDetailDTO struct {
	incidentSummaryDTO
	Actions     []actionDTO     `json:"actions"`
	Approvals   []approvalDTO   `json:"approvals"`
	AuditEvents []auditEventDTO `json:"audit_events"`
}

func newIncidentDetailDTO(d store.IncidentDetail) incidentDetailDTO {
	out := incidentDetailDTO{
		incidentSummaryDTO: newIncidentSummaryDTO(d.IncidentSummary),
		Actions:            make([]actionDTO, 0, len(d.Actions)),
		Approvals:          make([]approvalDTO, 0, len(d.Approvals)),
		AuditEvents:        make([]auditEventDTO, 0, len(d.AuditEvents)),
	}
	for _, a := range d.Actions {
		out.Actions = append(out.Actions, actionDTO{
			ID: a.ID, ActionType: a.ActionType, Status: a.Status, ApprovalReason: a.ApprovalReason,
			Outcome: a.Outcome, RequiresApproval: a.RequiresApproval, ExecutedAt: timestampPtr(a.ExecutedAt),
			VerifiedAt: timestampPtr(a.VerifiedAt), CreatedAt: timestamp(a.CreatedAt),
		})
	}
	for _, a := range d.Approvals {
		out.Approvals = append(out.Approvals, approvalDTO{
			ActionID: a.ActionID, DecidedBy: a.DecidedBy, Decision: a.Decision, DecidedAt: timestampPtr(a.DecidedAt),
		})
	}
	for _, e := range d.AuditEvents {
		detail := e.Detail
		if detail == nil {
			detail = map[string]any{} // {} not null
		}
		out.AuditEvents = append(out.AuditEvents, auditEventDTO{
			EventType: e.EventType, Detail: detail, Actor: e.Actor, CreatedAt: timestamp(e.CreatedAt),
		})
	}
	return out
}

// --- overview -----------------------------------------------------------------

type overviewDTO struct {
	CountsByState map[string]int `json:"counts_by_state"`
	Open          int            `json:"open"`
	MTTRMedian    *float64       `json:"mttr_seconds_median"`
	Window        string         `json:"window"`
}

// incidentStates is every derived state, in the order the UI lists them.
var incidentStates = []string{
	store.StateDiagnosing, store.StateAwaitingApproval, store.StateDenied, store.StateExecuting,
	store.StateResolved, store.StateUnresolved, store.StateNoAction,
}

func newOverviewDTO(o store.Overview, window string) overviewDTO {
	counts := make(map[string]int, len(incidentStates))
	for _, s := range incidentStates { // every state present even if the store omits one
		counts[s] = o.CountsByState[s]
	}
	var mttr *float64
	if o.MTTRMedianSeconds != nil {
		v := *o.MTTRMedianSeconds
		mttr = &v
	}
	return overviewDTO{CountsByState: counts, Open: o.Open, MTTRMedian: mttr, Window: window}
}

// --- settings -----------------------------------------------------------------

type remediationDTO struct {
	Mode                string `json:"mode"`
	MaxAutoRemediations int    `json:"max_auto_remediations"`
	Source              string `json:"source"`
}

func newRemediationDTO(r settingsvc.RemediationSettings) remediationDTO {
	return remediationDTO{Mode: r.Mode, MaxAutoRemediations: r.MaxAutoRemediations, Source: r.Source}
}

type remediationRequest struct {
	Mode string `json:"mode"`
	// A pointer so a missing cap is told apart from an out-of-range 0.
	MaxAutoRemediations *int `json:"max_auto_remediations"`
}

type actionPermissionDTO struct {
	Name         string `json:"name"`
	Label        string `json:"label"`
	Enabled      bool   `json:"enabled"`
	Effective    string `json:"effective"`
	ApprovalOnly bool   `json:"approval_only"`
}

type readToolDTO struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

type permissionsDTO struct {
	Actions     []actionPermissionDTO `json:"actions"`
	ReadTools   []readToolDTO         `json:"read_tools"`
	SafetyFloor []string              `json:"safety_floor"`
	// ReadToolsEnforced: false when the backend has no runtime-config token, so
	// the read-tool switches do not reach ai/.
	ReadToolsEnforced bool `json:"read_tools_enforced"`
}

func newPermissionsDTO(p settingsvc.PermissionsSettings) permissionsDTO {
	out := permissionsDTO{
		Actions:           make([]actionPermissionDTO, 0, len(p.Actions)),
		ReadTools:         make([]readToolDTO, 0, len(p.ReadTools)),
		SafetyFloor:       append([]string{}, p.SafetyFloor...),
		ReadToolsEnforced: p.ReadToolsEnforced,
	}
	for _, a := range p.Actions {
		out.Actions = append(out.Actions, actionPermissionDTO{Name: a.Name, Label: a.Label, Enabled: a.Enabled, Effective: a.Effective, ApprovalOnly: a.ApprovalOnly})
	}
	for _, r := range p.ReadTools {
		out.ReadTools = append(out.ReadTools, readToolDTO{Name: r.Name, Enabled: r.Enabled})
	}
	return out
}

// permissionsRequest lists the names switched ON. The lists are pointers so a
// missing or null list is refused instead of silently switching everything off.
type permissionsRequest struct {
	EnabledActions   *[]string `json:"enabled_actions"`
	EnabledReadTools *[]string `json:"enabled_read_tools"`
}

type secretDTO struct {
	Set    bool   `json:"set"`
	Last4  string `json:"last4"`
	Source string `json:"source"`
}

func newSecretDTO(s settingsvc.SecretStatus) secretDTO {
	return secretDTO{Set: s.Set, Last4: s.Last4, Source: s.Source}
}

type credentialsDTO struct {
	StorageEnabled bool `json:"storage_enabled"`
	LLM            struct {
		Provider string    `json:"provider"`
		Model    string    `json:"model"`
		Key      secretDTO `json:"key"`
	} `json:"llm"`
	Slack struct {
		Channel       string    `json:"channel"`
		BotToken      secretDTO `json:"bot_token"`
		SigningSecret secretDTO `json:"signing_secret"`
	} `json:"slack"`
	Langfuse struct {
		Host      string    `json:"host"`
		PublicKey string    `json:"public_key"`
		SecretKey secretDTO `json:"secret_key"`
	} `json:"langfuse"`
}

func newCredentialsDTO(c settingsvc.CredentialsSettings) credentialsDTO {
	var out credentialsDTO
	out.StorageEnabled = c.StorageEnabled
	out.LLM.Provider, out.LLM.Model, out.LLM.Key = c.LLM.Provider, c.LLM.Model, newSecretDTO(c.LLM.Key)
	out.Slack.Channel, out.Slack.BotToken, out.Slack.SigningSecret =
		c.Slack.Channel, newSecretDTO(c.Slack.BotToken), newSecretDTO(c.Slack.SigningSecret)
	out.Langfuse.Host, out.Langfuse.PublicKey, out.Langfuse.SecretKey =
		c.Langfuse.Host, c.Langfuse.PublicKey, newSecretDTO(c.Langfuse.SecretKey)
	return out
}

// secretPatch is one secret in a partial credentials update. JSON can say
// four different things about it, and they must not be confused:
//
//	field absent   -> leave it alone
//	"" (empty)     -> leave it alone (a form that did not touch the field)
//	"value"        -> replace it
//	null           -> clear it
//
// A plain string cannot tell absent from null, so the type records both. Its
// value never appears in an error: decoding failures name only the shape.
type secretPatch struct {
	present bool
	null    bool
	value   string
}

var errSecretShape = errors.New("a secret must be a string, or null to clear it")

func (p *secretPatch) UnmarshalJSON(b []byte) error {
	p.present = true
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		p.null = true
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return errSecretShape // not err itself: it is not secret, but the offset/type text is noise
	}
	p.value = s
	return nil
}

func (p secretPatch) update() settingsvc.SecretUpdate {
	switch {
	case !p.present, !p.null && p.value == "":
		return settingsvc.SecretUpdate{}
	case p.null:
		return settingsvc.SecretUpdate{Clear: true}
	default:
		return settingsvc.SecretUpdate{Set: true, Value: p.value}
	}
}

// String and GoString keep an accidental %v or log of a request from printing
// the value.
func (secretPatch) String() string   { return "secretPatch{redacted}" }
func (secretPatch) GoString() string { return "secretPatch{redacted}" }

// credentialsRequest is deliberately all-optional: groups and fields that are
// absent are not touched. Non-secret fields are *string: absent or null leaves
// them, "" clears them.
type credentialsRequest struct {
	LLM struct {
		Provider *string     `json:"provider"`
		Model    *string     `json:"model"`
		Key      secretPatch `json:"key"`
	} `json:"llm"`
	Slack struct {
		Channel       *string     `json:"channel"`
		BotToken      secretPatch `json:"bot_token"`
		SigningSecret secretPatch `json:"signing_secret"`
	} `json:"slack"`
	Langfuse struct {
		Host      *string     `json:"host"`
		PublicKey *string     `json:"public_key"`
		SecretKey secretPatch `json:"secret_key"`
	} `json:"langfuse"`
}

func (r credentialsRequest) update() settingsvc.CredentialsUpdate {
	return settingsvc.CredentialsUpdate{
		LLM: settingsvc.LLMUpdate{Provider: r.LLM.Provider, Model: r.LLM.Model, Key: r.LLM.Key.update()},
		Slack: settingsvc.SlackUpdate{
			Channel: r.Slack.Channel, BotToken: r.Slack.BotToken.update(), SigningSecret: r.Slack.SigningSecret.update(),
		},
		Langfuse: settingsvc.LangfuseUpdate{
			Host: r.Langfuse.Host, PublicKey: r.Langfuse.PublicKey, SecretKey: r.Langfuse.SecretKey.update(),
		},
	}
}

// --- topology -----------------------------------------------------------------

type ticketDTO struct {
	Ticket    string `json:"ticket"`
	ExpiresAt string `json:"expires_at"`
}
