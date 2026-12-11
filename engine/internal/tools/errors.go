package tools

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Code is a stable, machine-readable error code.
type Code string

const (
	CodePermissionRequired  Code = "permission_required"
	CodePermissionDenied    Code = "permission_denied"
	CodeIntegrationDenied   Code = "integration_disabled"
	CodeUnauthorized        Code = "unauthorized"
	CodeSourceUnavailable   Code = "source_unavailable"
	CodeUnsupportedSchema   Code = "unsupported_schema"
	CodeUnsupportedFormat   Code = "unsupported_format"
	CodeAmbiguous           Code = "ambiguous_identifier"
	CodeNotFound            Code = "not_found"
	CodeStaleIdentifier     Code = "stale_identifier"
	CodeInvalidInput        Code = "invalid_input"
	CodeConfirmation        Code = "confirmation_required"
	CodeTimeout             Code = "timeout"
	CodeOutcomeUnknown      Code = "outcome_unknown"
	CodeRateLimited         Code = "rate_limited"
	CodeQueueFull           Code = "queue_full"
	CodeUnknownTool         Code = "unknown_tool"
	CodeResultTooLarge      Code = "result_too_large"
	CodeUnsupportedFeature  Code = "unsupported_operation"
	CodeInternal            Code = "internal_error"
	CodeCancelled           Code = "cancelled"
	CodeAutomationDenied    Code = "automation_denied"
	CodeAppNotRunning       Code = "app_unavailable"
	CodeFullDiskAccess      Code = "full_disk_access_required"
	CodeAttachmentForbidden Code = "attachment_path_not_allowed"
	CodePermissionNotAsked  Code = "permission_not_requested"
	CodePermissionRestrict  Code = "permission_restricted"
	CodeReadOnly            Code = "read_only"
	CodeScopeRequired       Code = "scope_required"
	CodeConflict            Code = "conflict"
	CodeConfirmationStale   Code = "confirmation_stale"
	CodeServiceUnavailable  Code = "service_unavailable"
	CodeShortcutFailed      Code = "shortcut_failed"
	CodeContentUnavailable  Code = "content_unavailable"
)

// Error is the structured error returned by tools.
type Error struct {
	Code      Code           `json:"code"`
	Message   string         `json:"message"`
	Retryable bool           `json:"retryable"`
	Details   map[string]any `json:"details,omitempty"`
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

// Invalid returns an invalid_input error.
func Invalid(format string, args ...any) *Error {
	return &Error{Code: CodeInvalidInput, Message: fmt.Sprintf(format, args...)}
}

// NotFound returns a not_found error.
func NotFound(what string) *Error {
	return &Error{Code: CodeNotFound, Message: what + " was not found"}
}

// AsError converts any error to a structured error without leaking internals.
func AsError(err error) *Error {
	var structured *Error
	if errors.As(err, &structured) {
		return structured
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Code: CodeTimeout, Message: "the operation timed out", Retryable: true}
	}
	if errors.Is(err, context.Canceled) {
		return &Error{Code: CodeCancelled, Message: "the operation was cancelled"}
	}
	return &Error{Code: CodeInternal, Message: "the operation failed"}
}

// Pagination bounds.
const (
	DefaultLimit = 50
	MaxLimit     = 200
)

// Limit normalizes a requested page size.
func Limit(requested, def, max int) (int, error) {
	if requested == 0 {
		return def, nil
	}
	if requested < 1 || requested > max {
		return 0, Invalid("limit must be between 1 and %d", max)
	}
	return requested, nil
}

type cursorPayload struct {
	Offset int    `json:"o"`
	Scope  string `json:"s"`
}

// EncodeCursor creates an opaque cursor bound to a query scope.
func EncodeCursor(offset int, scope string) string {
	data, _ := json.Marshal(cursorPayload{Offset: offset, Scope: scopeHash(scope)})
	return base64.RawURLEncoding.EncodeToString(data)
}

// DecodeCursor returns the offset for a cursor created for the same scope.
func DecodeCursor(cursor, scope string) (int, error) {
	if cursor == "" {
		return 0, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, Invalid("cursor is invalid")
	}
	var payload cursorPayload
	if err := json.Unmarshal(data, &payload); err != nil || payload.Offset < 0 {
		return 0, Invalid("cursor is invalid")
	}
	if payload.Scope != scopeHash(scope) {
		return 0, Invalid("cursor belongs to a different query")
	}
	return payload.Offset, nil
}

func scopeHash(scope string) string {
	sum := sha256.Sum256([]byte(scope))
	return base64.RawURLEncoding.EncodeToString(sum[:9])
}

// ScopeOf produces a stable cursor scope for a query value.
func ScopeOf(tool string, query any) string {
	data, _ := json.Marshal(query)
	return tool + ":" + string(data)
}

// ParseTime parses RFC 3339 timestamps (with offset) or YYYY-MM-DD dates in loc.
func ParseTime(field, value string, loc *time.Location) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339, value); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04:05", value, loc); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02T15:04", value, loc); err == nil {
		return t, nil
	}
	if t, err := time.ParseInLocation("2006-01-02", value, loc); err == nil {
		return t, nil
	}
	return time.Time{}, Invalid("%s must be an RFC 3339 timestamp or YYYY-MM-DD date", field)
}

// RequireText validates a required, bounded string.
func RequireText(field, value string, max int) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", Invalid("%s is required", field)
	}
	return value, BoundText(field, value, max)
}

// BoundText validates an optional string's length.
func BoundText(field, value string, max int) error {
	if !utf8.ValidString(value) {
		return Invalid("%s must be valid UTF-8", field)
	}
	if utf8.RuneCountInString(value) > max {
		return Invalid("%s must not exceed %d characters", field, max)
	}
	return nil
}

// FormatTime renders timestamps consistently.
func FormatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.RFC3339)
}
