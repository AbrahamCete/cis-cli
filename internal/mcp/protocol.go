package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/AbrahamCete/cis-cli/internal/jsonstrict"
	"github.com/AbrahamCete/cis-cli/internal/safe"
)

const defaultProtocolVersion = "2025-06-18"

var supportedProtocolVersions = map[string]bool{
	"2024-11-05": true,
	"2025-06-18": true,
}

type handshake int

const (
	handshakeUninitialized handshake = iota
	handshakeInitializing
	handshakeReady
)

// request is a validated JSON-RPC envelope. id and params are nil when absent.
type request struct {
	id     json.RawMessage
	method string
	params json.RawMessage
}

// parseRequest validates the whole frame before interpreting any of it.
func parseRequest(frame []byte) (*request, *rpcError) {
	parseError := func(msg string) (*request, *rpcError) {
		return nil, &rpcError{Code: -32700, Message: "parse error: " + msg}
	}
	invalidRequest := func(msg string) (*request, *rpcError) {
		return nil, &rpcError{Code: -32600, Message: "invalid request: " + msg}
	}
	switch {
	case !utf8.Valid(frame):
		return parseError("invalid UTF-8")
	case !json.Valid(frame):
		return parseError("malformed JSON")
	case jsonstrict.HasUnpairedSurrogate(frame):
		return parseError("unpaired UTF-16 surrogate escape")
	case frame[0] != '{':
		return invalidRequest("expected JSON object")
	}
	if err := jsonstrict.Validate(frame, jsonstrict.StrictLimits()); err != nil {
		return invalidRequest(err.Error())
	}
	fields, err := parseObject(frame)
	if err != nil {
		return invalidRequest(err.Error())
	}
	_, hasResult := fields["result"]
	_, hasError := fields["error"]
	if hasResult || hasError {
		return invalidRequest("hybrid JSON-RPC request/response envelope is not allowed")
	}
	for k, v := range fields {
		switch k {
		case "jsonrpc", "id", "method", "params":
		case "_meta":
			if _, err := parseObject(v); err != nil {
				return invalidRequest("_meta must be a JSON object")
			}
		default:
			return invalidRequest(fmt.Sprintf("unexpected top-level field %q", safe.Label(k)))
		}
	}
	if v, err := parseString(fields["jsonrpc"]); err != nil || v != "2.0" {
		return invalidRequest(`jsonrpc must be "2.0"`)
	}
	method, err := parseString(fields["method"])
	if err != nil || strings.TrimSpace(method) == "" {
		return invalidRequest("method must be a non-empty string")
	}
	return &request{id: fields["id"], method: method, params: fields["params"]}, nil
}

func trimJSONWhitespace(b []byte) []byte { return bytes.Trim(b, " \t\r\n") }

// parseObject splits an object into raw members. Frames reach it already validated, so
// duplicate keys cannot occur.
func parseObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	if len(raw) == 0 || raw[0] != '{' {
		return nil, errors.New("expected JSON object")
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, errors.New("expected JSON object")
	}
	return fields, nil
}

func parseString(raw json.RawMessage) (string, error) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", errors.New("expected JSON string")
	}
	var s string
	err := json.Unmarshal(raw, &s)
	return s, err
}

func canonicalRequestID(raw json.RawMessage) (string, bool) {
	if s, err := parseString(raw); err == nil {
		return "s:" + s, true
	}
	n, err := jsonstrict.ParseExactInt64(raw)
	if err != nil {
		return "", false
	}
	return "n:" + strconv.FormatInt(n, 10), true
}

// validateParams accepts an object holding only _meta and the named string members.
func validateParams(raw json.RawMessage, stringFields map[string]bool) error {
	fields, err := parseObject(raw)
	if err != nil {
		return errors.New("params must be a JSON object")
	}
	for k, v := range fields {
		switch {
		case k == "_meta":
			if _, err := parseObject(v); err != nil {
				return errors.New("_meta must be a JSON object")
			}
		case stringFields[k]:
			if _, err := parseString(v); err != nil {
				return fmt.Errorf("%s must be a string", k)
			}
		default:
			return fmt.Errorf("unexpected parameter %q", safe.Label(k))
		}
	}
	return nil
}

func parseCancelledParams(raw json.RawMessage) (string, bool) {
	fields, err := parseObject(raw)
	if err != nil {
		return "", false
	}
	id := fields["requestId"]
	delete(fields, "requestId")
	for k, v := range fields {
		if k == "reason" {
			if _, err := parseString(v); err == nil {
				continue
			}
		} else if k == "_meta" {
			if _, err := parseObject(v); err == nil {
				continue
			}
		}
		return "", false
	}
	return canonicalRequestID(id)
}

// initialize validates the client hello and returns the server's answer.
func initialize(version string, params json.RawMessage) (map[string]any, error) {
	if params == nil {
		return nil, errors.New("missing params")
	}
	fields, err := parseObject(params)
	if err != nil {
		return nil, errors.New("params must be a JSON object")
	}
	for k, v := range fields {
		switch k {
		case "protocolVersion", "capabilities", "clientInfo":
		case "_meta":
			if _, err := parseObject(v); err != nil {
				return nil, errors.New("_meta must be a JSON object")
			}
		default:
			return nil, fmt.Errorf("unexpected field %q", safe.Label(k))
		}
	}
	requested, err := parseString(fields["protocolVersion"])
	if err != nil || strings.TrimSpace(requested) == "" {
		return nil, errors.New("protocolVersion must be a non-empty string")
	}
	if _, err := parseObject(fields["capabilities"]); err != nil {
		return nil, errors.New("capabilities must be a JSON object")
	}
	info, err := parseObject(fields["clientInfo"])
	if err != nil {
		return nil, errors.New("clientInfo must be a JSON object")
	}
	for _, name := range []string{"name", "version"} {
		if s, err := parseString(info[name]); err != nil || strings.TrimSpace(s) == "" {
			return nil, fmt.Errorf("clientInfo.%s must be a non-empty string", name)
		}
	}
	negotiated := defaultProtocolVersion
	if supportedProtocolVersions[requested] {
		negotiated = requested
	}
	return map[string]any{
		"protocolVersion": negotiated,
		"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
		"serverInfo":      map[string]any{"name": "cis-cli", "version": version},
	}, nil
}
