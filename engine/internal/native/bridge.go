// Package native runs the bundled Swift bridge that talks to Apple frameworks
// and app scripting interfaces. Each call is a bounded subprocess.
package native

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/mrahmadt/footbridge/engine/internal/tools"
)

const (
	maxRequestBytes        = 4 << 20
	DefaultMaxResponseSize = 8 << 20
	DefaultTimeout         = 20 * time.Second
)

// Caller is implemented by Bridge and by test fakes.
type Caller interface {
	Call(ctx context.Context, op string, params any, out any, opts ...Option) error
}

// Bridge invokes the native bridge executable.
type Bridge struct {
	path string
}

type options struct {
	timeout       time.Duration
	maxResponse   int
	nonIdempotent bool
}

// Option configures one call.
type Option func(*options)

// WithTimeout overrides the default timeout.
func WithTimeout(d time.Duration) Option { return func(o *options) { o.timeout = d } }

// WithMaxResponse overrides the response cap.
func WithMaxResponse(n int) Option { return func(o *options) { o.maxResponse = n } }

// NonIdempotent marks writes whose outcome is unknown after a timeout.
func NonIdempotent() Option { return func(o *options) { o.nonIdempotent = true } }

// CallOptions is the effective configuration of a call, for test doubles.
type CallOptions struct {
	Timeout       time.Duration
	MaxResponse   int
	NonIdempotent bool
}

// Resolve applies opts to zero options.
func Resolve(opts ...Option) CallOptions {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	return CallOptions{Timeout: o.timeout, MaxResponse: o.maxResponse, NonIdempotent: o.nonIdempotent}
}

type request struct {
	Op     string `json:"op"`
	Params any    `json:"params"`
}

type response struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	Error  *bridgeError    `json:"error"`
}

type bridgeError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

// ErrorFromCode converts a native failure reported outside the bridge, such as
// by the app, using the same code whitelist as bridge errors.
func ErrorFromCode(code, message string) *tools.Error {
	return translate(&bridgeError{Code: code, Message: message})
}

// NewBridge validates the helper path.
func NewBridge(path string) (*Bridge, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("native bridge path is required")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve native bridge path: %w", err)
	}
	info, err := os.Lstat(absolute)
	if err != nil {
		return nil, fmt.Errorf("inspect native bridge: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return nil, errors.New("native bridge must be an executable regular file")
	}
	return &Bridge{path: absolute}, nil
}

// Call runs op with params and decodes the result into out.
func (b *Bridge) Call(ctx context.Context, op string, params any, out any, opts ...Option) error {
	settings := options{timeout: DefaultTimeout, maxResponse: DefaultMaxResponseSize}
	for _, opt := range opts {
		opt(&settings)
	}
	input, err := json.Marshal(request{Op: op, Params: params})
	if err != nil {
		return &tools.Error{Code: tools.CodeInternal, Message: "request could not be encoded"}
	}
	if len(input) > maxRequestBytes {
		return tools.Invalid("request exceeds the native bridge input limit")
	}

	ctx, cancel := context.WithTimeout(ctx, settings.timeout)
	defer cancel()
	command := exec.CommandContext(ctx, b.path)
	command.Stdin = bytes.NewReader(input)
	command.Stderr = io.Discard
	command.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + os.Getenv("HOME"), "TMPDIR=" + os.TempDir(), "LANG=en_US.UTF-8"}
	command.WaitDelay = 2 * time.Second
	output := &cappedBuffer{limit: settings.maxResponse}
	command.Stdout = output
	runErr := command.Run()
	if output.exceeded {
		return &tools.Error{Code: tools.CodeResultTooLarge, Message: "the native response exceeded its size limit; request fewer items"}
	}
	if runErr != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			if settings.nonIdempotent {
				return &tools.Error{Code: tools.CodeOutcomeUnknown, Message: "the operation timed out after it may have been submitted; check the app before retrying"}
			}
			return &tools.Error{Code: tools.CodeTimeout, Message: "the operation timed out", Retryable: true}
		}
		if ctx.Err() != nil {
			if settings.nonIdempotent {
				return &tools.Error{Code: tools.CodeOutcomeUnknown, Message: "the operation was cancelled after it may have been submitted; check the app before retrying"}
			}
			return &tools.Error{Code: tools.CodeCancelled, Message: "the operation was cancelled"}
		}
		// A bridge that reports a structured error exits non-zero; fall through to decode.
		if output.buffer.Len() == 0 {
			if settings.nonIdempotent {
				return &tools.Error{Code: tools.CodeOutcomeUnknown, Message: "the native bridge stopped unexpectedly; check the app before retrying"}
			}
			return &tools.Error{Code: tools.CodeInternal, Message: "the native bridge failed"}
		}
	}

	var decoded response
	decoder := json.NewDecoder(bytes.NewReader(output.buffer.Bytes()))
	if err := decoder.Decode(&decoded); err != nil {
		return &tools.Error{Code: tools.CodeInternal, Message: "the native bridge returned an invalid response"}
	}
	if !decoded.OK {
		if decoded.Error == nil {
			return &tools.Error{Code: tools.CodeInternal, Message: "the native bridge failed"}
		}
		return translate(decoded.Error)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(decoded.Result, out); err != nil {
		return &tools.Error{Code: tools.CodeInternal, Message: "the native bridge returned an unexpected result"}
	}
	return nil
}

func translate(err *bridgeError) *tools.Error {
	code := tools.Code(err.Code)
	switch code {
	case tools.CodePermissionRequired, tools.CodePermissionDenied, tools.CodeSourceUnavailable,
		tools.CodeUnsupportedSchema, tools.CodeUnsupportedFormat, tools.CodeAmbiguous, tools.CodeNotFound,
		tools.CodeStaleIdentifier, tools.CodeInvalidInput, tools.CodeConfirmation, tools.CodeTimeout,
		tools.CodeOutcomeUnknown, tools.CodeUnsupportedFeature, tools.CodeAutomationDenied,
		tools.CodeAppNotRunning, tools.CodeFullDiskAccess, tools.CodeAttachmentForbidden,
		tools.CodePermissionNotAsked, tools.CodePermissionRestrict, tools.CodeReadOnly, tools.CodeScopeRequired,
		tools.CodeConflict, tools.CodeConfirmationStale, tools.CodeServiceUnavailable, tools.CodeShortcutFailed,
		tools.CodeContentUnavailable, tools.CodeRateLimited:
	default:
		code = tools.CodeInternal
	}
	message := err.Message
	if message == "" || len(message) > 500 {
		message = "the native operation failed"
	}
	return &tools.Error{Code: code, Message: message, Details: err.Details, Retryable: code == tools.CodeTimeout || code == tools.CodeAppNotRunning || code == tools.CodeRateLimited}
}

type cappedBuffer struct {
	buffer   bytes.Buffer
	limit    int
	exceeded bool
}

func (b *cappedBuffer) Write(value []byte) (int, error) {
	if len(value) > b.limit-b.buffer.Len() {
		b.exceeded = true
		return 0, errors.New("output limit exceeded")
	}
	return b.buffer.Write(value)
}
