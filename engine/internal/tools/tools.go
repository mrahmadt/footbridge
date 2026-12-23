// Package tools defines Footbridge's integration tool registry, input
// validation, structured errors, and authorization-checked execution.
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/mrahmadt/footbridge/engine/internal/identity"
)

// MaxResultBytes bounds the serialized size of any tool result.
const MaxResultBytes = 2 << 20

// Spec describes a tool independent of its input type.
type Spec struct {
	Name        string
	Integration identity.Integration
	Title       string
	Description string
	ReadOnly    bool
	Destructive bool
	Idempotent  bool
	OpenWorld   bool
	// ICloudDriveSharing uses the separate public-sharing grant, not file write access.
	ICloudDriveSharing bool
	// RequiredAccess overrides the write default for independently gated link actions.
	RequiredAccess identity.AccessLevel
	// UIResource is the MCP Apps resource URI rendered for this tool's result.
	UIResource string
	// Enums constrains top-level string (or string-array) properties.
	Enums map[string][]string
}

// CheckAccess checks operation permissions after integration authorization.
func (s Spec) CheckAccess(client identity.Client) error {
	if client.Access(s.Integration) == identity.AccessOff {
		return &Error{Code: CodeIntegrationDenied, Message: "this client is not allowed to use the " + string(s.Integration) + " integration"}
	}
	if s.ICloudDriveSharing {
		if s.Integration != identity.ICloudDrive || !client.ICloudDriveShare {
			return &Error{Code: CodePermissionDenied, Message: "this client is not allowed to share iCloud Drive files publicly; enable Allow sharing in Footbridge Settings > Clients"}
		}
		return nil
	}
	if !s.ReadOnly && s.RequiredAccess != identity.AccessReadOnly && client.Access(s.Integration) != identity.AccessFull {
		return &Error{Code: CodeReadOnly, Message: "this client has Read Only access to " + string(s.Integration) + "; choose Full Access in Footbridge Settings > Clients to allow changes"}
	}
	return nil
}

// Tool is a registered, executable tool.
type Tool struct {
	Spec
	InputSchema *jsonschema.Schema
	resolved    *jsonschema.Resolved
	invoke      func(context.Context, Call, json.RawMessage) (any, error)
}

// Call carries per-invocation identity.
type Call struct {
	Principal identity.Principal
	Client    identity.Client
	allows    func(identity.Integration) bool
}

// Allows reports whether the caller may also use another integration, for
// example to enrich Messages results with Contacts names.
func (c Call) Allows(integration identity.Integration) bool {
	return c.allows != nil && c.allows(integration)
}

// New builds a tool whose arguments are validated against the schema inferred
// from In and then decoded strictly.
func New[In any](spec Spec, handler func(context.Context, Call, In) (any, error)) *Tool {
	schema, err := jsonschema.For[In](nil)
	if err != nil {
		panic(fmt.Sprintf("tool %s: infer schema: %v", spec.Name, err))
	}
	for property, values := range spec.Enums {
		prop := schema.Properties[property]
		if prop == nil {
			panic(fmt.Sprintf("tool %s: enum for unknown property %s", spec.Name, property))
		}
		target := prop
		if (prop.Type == "array" || slices.Contains(prop.Types, "array")) && prop.Items != nil {
			target = prop.Items
		}
		target.Enum = make([]any, len(values))
		for i, value := range values {
			target.Enum[i] = value
		}
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		panic(fmt.Sprintf("tool %s: resolve schema: %v", spec.Name, err))
	}
	return &Tool{
		Spec:        spec,
		InputSchema: schema,
		resolved:    resolved,
		invoke: func(ctx context.Context, call Call, raw json.RawMessage) (any, error) {
			var input In
			if err := decodeStrict(raw, &input); err != nil {
				return nil, Invalid("arguments could not be decoded: %v", err)
			}
			return handler(ctx, call, input)
		},
	}
}

func decodeStrict(raw json.RawMessage, target any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage("{}")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("trailing data")
	}
	return nil
}

// Registry holds all tools.
type Registry struct {
	mu    sync.RWMutex
	tools map[string]*Tool
}

func NewRegistry() *Registry {
	return &Registry{tools: map[string]*Tool{}}
}

func (r *Registry) Register(tools ...*Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, tool := range tools {
		if _, exists := r.tools[tool.Name]; exists {
			panic("duplicate tool " + tool.Name)
		}
		r.tools[tool.Name] = tool
	}
}

func (r *Registry) Lookup(name string) (*Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	tool, ok := r.tools[name]
	return tool, ok
}

// All returns every tool sorted by name.
func (r *Registry) All() []*Tool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	tools := make([]*Tool, 0, len(r.tools))
	for _, tool := range r.tools {
		tools = append(tools, tool)
	}
	sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
	return tools
}

// Visible returns tools whose integration is in allowed.
func (r *Registry) Visible(allowed map[identity.Integration]bool, client identity.Client) []*Tool {
	var visible []*Tool
	for _, tool := range r.All() {
		if allowed[tool.Integration] && tool.CheckAccess(client) == nil {
			visible = append(visible, tool)
		}
	}
	return visible
}

// Authorizer is the subset of the identity store used at execution time.
type Authorizer interface {
	AuthorizePrincipal(identity.Principal, identity.Integration) (identity.Client, error)
}

// Executor runs tools after fresh authorization.
type Executor struct {
	Registry *Registry
	Store    Authorizer
	// Observe, when set, receives an audit record for each execution.
	Observe func(AuditRecord)
	// Available, when set, reports whether an integration's app exists on
	// this Mac. An error hides the integration's tools and is returned for
	// direct calls.
	Available func(identity.Integration) error
}

func (e *Executor) available(integration identity.Integration) error {
	if e.Available == nil {
		return nil
	}
	return e.Available(integration)
}

// unavailableForGrantee explains a denial caused by a missing app, whose
// switch is turned off when the app is removed, but only to a client that
// holds the grant.
func (e *Executor) unavailableForGrantee(principal identity.Principal, integration identity.Integration) *Error {
	verifier, ok := e.Store.(interface {
		VerifyPrincipal(identity.Principal) (identity.Client, error)
	})
	if !ok || e.Available == nil {
		return nil
	}
	client, err := verifier.VerifyPrincipal(principal)
	if err != nil || !client.IntegrationGrants[integration] {
		return nil
	}
	if err := e.Available(integration); err != nil {
		return AsError(err)
	}
	return nil
}

// Visible returns the tools a client may list: switched on, granted, and available.
func (e *Executor) Visible(allowed map[identity.Integration]bool, client identity.Client) []*Tool {
	checked := map[identity.Integration]bool{}
	var visible []*Tool
	for _, tool := range e.Registry.Visible(allowed, client) {
		ok, seen := checked[tool.Integration]
		if !seen {
			ok = e.available(tool.Integration) == nil
			checked[tool.Integration] = ok
		}
		if ok {
			visible = append(visible, tool)
		}
	}
	return visible
}

// AuditRecord is operational metadata only: it never includes arguments or results.
type AuditRecord struct {
	ClientID    string               `json:"client_id"`
	Tool        string               `json:"tool"`
	Integration identity.Integration `json:"integration,omitempty"`
	Outcome     string               `json:"outcome"`
	Via         string               `json:"via"`
}

// Execute authorizes, validates, and runs a tool by name.
func (e *Executor) Execute(ctx context.Context, principal identity.Principal, name string, raw json.RawMessage, via string) (json.RawMessage, error) {
	tool, ok := e.Registry.Lookup(name)
	if !ok {
		e.audit(principal, name, "", string(CodeUnknownTool), via)
		return nil, &Error{Code: CodeUnknownTool, Message: "unknown tool"}
	}
	client, err := e.Store.AuthorizePrincipal(principal, tool.Integration)
	if err != nil {
		if errors.Is(err, identity.ErrInvalidCredential) {
			e.audit(principal, name, tool.Integration, string(CodeUnauthorized), via)
			return nil, &Error{Code: CodeUnauthorized, Message: "client credential is no longer valid"}
		}
		if unavailable := e.unavailableForGrantee(principal, tool.Integration); unavailable != nil {
			e.audit(principal, name, tool.Integration, string(unavailable.Code), via)
			return nil, unavailable
		}
		e.audit(principal, name, tool.Integration, string(CodeIntegrationDenied), via)
		return nil, &Error{Code: CodeIntegrationDenied, Message: "this client is not allowed to use the " + string(tool.Integration) + " integration"}
	}
	if err := tool.CheckAccess(client); err != nil {
		e.audit(principal, name, tool.Integration, string(AsError(err).Code), via)
		return nil, err
	}
	if err := e.available(tool.Integration); err != nil {
		structured := AsError(err)
		e.audit(principal, name, tool.Integration, string(structured.Code), via)
		return nil, structured
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		raw = json.RawMessage("{}")
	}
	var instance any
	if err := json.Unmarshal(raw, &instance); err != nil {
		e.audit(principal, name, tool.Integration, string(CodeInvalidInput), via)
		return nil, Invalid("arguments must be a JSON object")
	}
	if _, isObject := instance.(map[string]any); !isObject {
		e.audit(principal, name, tool.Integration, string(CodeInvalidInput), via)
		return nil, Invalid("arguments must be a JSON object")
	}
	if err := tool.resolved.Validate(instance); err != nil {
		e.audit(principal, name, tool.Integration, string(CodeInvalidInput), via)
		return nil, Invalid("%s", cleanValidation(err))
	}
	allows := func(other identity.Integration) bool {
		_, err := e.Store.AuthorizePrincipal(principal, other)
		return err == nil
	}
	result, err := tool.invoke(ctx, Call{Principal: principal, Client: client, allows: allows}, raw)
	if err != nil {
		structured := AsError(err)
		e.audit(principal, name, tool.Integration, string(structured.Code), via)
		return nil, structured
	}
	current, accessErr := e.Store.AuthorizePrincipal(principal, tool.Integration)
	if accessErr == nil {
		accessErr = tool.CheckAccess(current)
	}
	if accessErr != nil {
		// Access changed while the tool ran. Withhold the result; a write may already be committed.
		e.audit(principal, name, tool.Integration, string(CodeIntegrationDenied), via)
		message := "access to the " + string(tool.Integration) + " integration was removed while this request ran; no result is returned"
		if !tool.ReadOnly {
			message += ", but the change may already have been made in the app"
		}
		return nil, &Error{Code: CodeIntegrationDenied, Message: message}
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		e.audit(principal, name, tool.Integration, string(CodeInternal), via)
		return nil, &Error{Code: CodeInternal, Message: "result could not be encoded"}
	}
	if len(encoded) > MaxResultBytes {
		e.audit(principal, name, tool.Integration, string(CodeResultTooLarge), via)
		return nil, &Error{Code: CodeResultTooLarge, Message: "result exceeds the response size limit; request fewer items or a smaller body"}
	}
	e.audit(principal, name, tool.Integration, "ok", via)
	return encoded, nil
}

func (e *Executor) audit(principal identity.Principal, name string, integration identity.Integration, outcome, via string) {
	if e.Observe != nil {
		e.Observe(AuditRecord{ClientID: principal.ClientID, Tool: name, Integration: integration, Outcome: outcome, Via: via})
	}
}

func cleanValidation(err error) string {
	message := err.Error()
	message = strings.TrimPrefix(message, "validating root: ")
	if len(message) > 300 {
		message = message[:300]
	}
	return "invalid arguments: " + message
}
