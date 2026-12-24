package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/AbrahamCete/cis-cli/internal/cis"
	"github.com/AbrahamCete/cis-cli/internal/safe"
)

// Stable process exit codes.
const (
	ExitOK         = 0
	ExitUpstream   = 1
	ExitValidation = 2
	ExitNotFound   = 3
)

type errorBody struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	StatusCode int    `json:"status_code,omitempty"`
	RetryAfter string `json:"retry_after,omitempty"`
}

// classify maps an error to its exit code and its safe, machine-readable description.
func classify(err error) (int, errorBody) {
	var ve *cis.ValidationError
	var nf *cis.NotFoundError
	var ue *cis.UpstreamError
	exit, body := ExitUpstream, errorBody{Code: "internal_error", Message: err.Error()}
	switch {
	case errors.As(err, &ve):
		exit, body.Code = ExitValidation, "validation_error"
	case errors.As(err, &nf):
		exit, body.Code, body.StatusCode = ExitNotFound, "not_found", 404
	case errors.As(err, &ue):
		body.Code, body.StatusCode, body.RetryAfter = "upstream_error", ue.StatusCode, safe.Redact(ue.RetryAfter)
		if ue.Blocked {
			body.Code = "upstream_blocked"
		}
	case errors.Is(err, context.Canceled):
		body.Code, body.Message = "canceled", "operation canceled"
	case errors.Is(err, context.DeadlineExceeded):
		body.Code, body.Message = "timeout", "request timed out"
	}
	body.Message = safe.Redact(body.Message)
	return exit, body
}

// EffectiveHumanFlag inspects the arguments before full parsing to decide whether early errors
// (such as CIS_BASE_URL validation) are printed as text.
func EffectiveHumanFlag(args []string) bool {
	human := false
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--human" {
			human = true
		} else if v, ok := strings.CutPrefix(a, "--human="); ok {
			if b, err := strconv.ParseBool(v); err == nil {
				human = b
			}
		}
	}
	return human
}

// WriteError writes err to w as JSON, or as text when human is set, and returns the exit code.
// The write stops waiting when ctx is canceled.
func WriteError(ctx context.Context, w io.Writer, human bool, err error) int {
	exit, body := classify(err)
	if human {
		var buf bytes.Buffer
		fmt.Fprintf(&buf, "Error [%s]: %s\n", body.Code, safe.Text(body.Message))
		if body.RetryAfter != "" {
			fmt.Fprintf(&buf, "Retry-After: %s\n", safe.Text(body.RetryAfter))
		}
		_ = writeContext(ctx, w, buf.Bytes())
		return exit
	}
	_ = writeJSON(ctx, w, map[string]errorBody{"error": body})
	return exit
}

// writeContext writes data to w, but stops waiting when ctx is canceled, so a command blocked
// on an unread pipe still ends promptly on SIGTERM or SIGINT.
func writeContext(ctx context.Context, w io.Writer, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	errCh := make(chan error, 1)
	go func() {
		_, err := w.Write(data)
		errCh <- err
	}()
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func writeJSON(ctx context.Context, w io.Writer, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	return writeContext(ctx, w, safe.EscapeJSON(buf.Bytes()))
}
