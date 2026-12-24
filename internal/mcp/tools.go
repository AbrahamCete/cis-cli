package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/AbrahamCete/cis-cli/internal/cis"
	"github.com/AbrahamCete/cis-cli/internal/jsonstrict"
	"github.com/AbrahamCete/cis-cli/internal/safe"
)

type toolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
}

type toolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema map[string]any  `json:"inputSchema"`
	Annotations toolAnnotations `json:"annotations"`
}

type toolContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolCallResult struct {
	Content []toolContent `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

// tool couples a definition with its handler. Handlers validate all arguments before any I/O.
type tool struct {
	name        string
	description string
	required    []string
	properties  map[string]any
	call        func(context.Context, *cis.Client, arguments) (any, error)
}

func stringProp(description string) map[string]any {
	return map[string]any{"type": "string", "minLength": 1, "description": description}
}

// searchProps adds the arguments shared by all searches to the given ones.
func searchProps(sortFields []string, extra map[string]any) map[string]any {
	props := map[string]any{
		"query": stringProp(`Search text, 1..256 characters. Separate words are joined with OR: use +word for required words, -word to exclude, "..." for an exact phrase.`),
		"category": map[string]any{"type": "string", "pattern": "^[0-9]{1,16}$",
			"description": "Category code from cis_list_taxonomies (for example 8000001)"},
		"sort": sortProp(sortFields, "."),
		"page": map[string]any{"type": "integer", "minimum": 1, "maximum": cis.MaxReachable, "default": 1,
			"description": "Page number. Only the first 10000 matches can be reached."},
		"page_size": map[string]any{"type": "integer", "minimum": 1, "maximum": cis.MaxPageSize, "default": cis.DefaultPageSize,
			"description": "Results per page"},
	}
	for k, v := range extra {
		props[k] = v
	}
	return props
}

func dateProps() map[string]any {
	return map[string]any{
		"since": stringProp("Earliest publication date, YYYY-MM-DD (UTC, inclusive). Records without a known date are excluded."),
		"until": stringProp("Latest publication date, YYYY-MM-DD (UTC, inclusive). Records without a known date are excluded."),
	}
}

func sortProp(fields []string, rest string) map[string]any {
	return stringProp("Sort field, optionally followed by :asc (default) or :desc. One of: " + strings.Join(fields, ", ") + ". Default: relevance when query is given" + rest)
}

// questionProps describes the question filters. On questions, CIS exposes the creation date of
// the study's record as datePublished.
func questionProps() map[string]any {
	return map[string]any{
		"survey": stringProp("Only questions of this study code (for example 3544)"),
		"since":  stringProp("Earliest creation date of the study's record at CIS, YYYY-MM-DD (UTC, inclusive). This is not the study's publication date."),
		"until":  stringProp("Latest creation date of the study's record at CIS, YYYY-MM-DD (UTC, inclusive). This is not the study's publication date."),
		"sort":   sortProp(cis.QuestionSortFields(), ", code when survey is given, otherwise datePublished:desc. For questions, datePublished is the creation date of the study's record, not its publication date."),
	}
}

const metadataOnly = " Returns catalogue metadata only, never percentages or microdata. Read-only."

func tools() []tool {
	return []tool{
		{
			name:        "cis_search_surveys",
			description: "Search the sociological studies (barometers, electoral and thematic surveys) of Spain's Centro de Investigaciones Sociológicas (CIS). Texts are in Spanish. date_published is null when CIS does not publish a real date." + metadataOnly,
			properties:  searchProps(cis.SurveySortFields(), dateProps()),
			call: func(ctx context.Context, c *cis.Client, a arguments) (any, error) {
				o, err := a.search()
				if err != nil {
					return nil, err
				}
				return c.SearchSurveys(ctx, o)
			},
		},
		{
			name:        "cis_get_survey",
			description: "Get one CIS study by code: sample, dates, authors, publications, attached documents (links only), and related time series." + metadataOnly,
			required:    []string{"code"},
			properties:  map[string]any{"code": stringProp("Study code, for example 3544")},
			call: func(ctx context.Context, c *cis.Client, a arguments) (any, error) {
				code, err := a.text("code")
				if err != nil {
					return nil, err
				}
				if code == "" {
					return nil, &cis.ValidationError{Message: `missing required argument "code"`}
				}
				return c.GetSurvey(ctx, code)
			},
		},
		{
			name:        "cis_search_questions",
			description: "Search the wording of questions asked in CIS studies, with their answer options when published. Use survey to list the questions of one study. Dates filter by when CIS created the study's record, not by its publication date: to use that date, search studies first." + metadataOnly,
			properties:  searchProps(cis.QuestionSortFields(), questionProps()),
			call: func(ctx context.Context, c *cis.Client, a arguments) (any, error) {
				o, err := a.search()
				if err != nil {
					return nil, err
				}
				return c.SearchQuestions(ctx, o)
			},
		},
		{
			name:        "cis_search_series",
			description: "Search CIS time series: questions repeated across studies, with their period and number of data points." + metadataOnly,
			properties:  searchProps(cis.SeriesSortFields(), nil),
			call: func(ctx context.Context, c *cis.Client, a arguments) (any, error) {
				o, err := a.search()
				if err != nil {
					return nil, err
				}
				return c.SearchSeries(ctx, o)
			},
		},
		{
			name:        "cis_list_taxonomies",
			description: "List the CIS vocabularies, or the categories of one vocabulary, whose codes work as the category argument of the searches. Some vocabularies are large (descriptors has over 5000 categories): use contains to filter by name. Read-only.",
			properties: map[string]any{
				"vocabulary": map[string]any{"type": "string", "enum": cis.VocabularyCodes(), "description": "Vocabulary to expand (default: list the vocabularies)"},
				"contains":   stringProp("Keep only categories whose name contains this text, ignoring case and accents. Requires vocabulary."),
			},
			call: func(ctx context.Context, c *cis.Client, a arguments) (any, error) {
				vocabulary, err := a.text("vocabulary")
				if err != nil {
					return nil, err
				}
				contains, err := a.text("contains")
				if err != nil {
					return nil, err
				}
				return c.Taxonomies(ctx, vocabulary, contains)
			},
		},
	}
}

func listTools() []toolDefinition {
	var defs []toolDefinition
	for _, t := range tools() {
		schema := map[string]any{"type": "object", "additionalProperties": false, "properties": t.properties}
		if t.required != nil {
			schema["required"] = t.required
		}
		defs = append(defs, toolDefinition{
			Name:        t.name,
			Description: t.description,
			InputSchema: schema,
			Annotations: toolAnnotations{ReadOnlyHint: true, DestructiveHint: false, IdempotentHint: true, OpenWorldHint: true},
		})
	}
	return defs
}

type arguments map[string]json.RawMessage

// text returns an optional string argument, or "" when it is absent.
func (a arguments) text(name string) (string, error) {
	raw, ok := a[name]
	if !ok {
		return "", nil
	}
	s, err := parseString(raw)
	if err != nil {
		return "", &cis.ValidationError{Message: fmt.Sprintf("argument %q must be a string", name)}
	}
	if strings.TrimSpace(s) == "" {
		return "", &cis.ValidationError{Message: fmt.Sprintf("argument %q must not be empty", name)}
	}
	return s, nil
}

func (a arguments) integer(name string, def int) (int, error) {
	raw, ok := a[name]
	if !ok {
		return def, nil
	}
	n, err := jsonstrict.ParseExactInt64(raw)
	if err != nil || int64(int32(n)) != n {
		return 0, &cis.ValidationError{Message: fmt.Sprintf("argument %q must be an integer in range", name)}
	}
	return int(n), nil
}

// search reads the common search arguments; the client validates their values.
func (a arguments) search() (cis.SearchOptions, error) {
	var o cis.SearchOptions
	var err error
	for name, dst := range map[string]*string{
		"query": &o.Query, "since": &o.Since, "until": &o.Until,
		"category": &o.Category, "survey": &o.Survey, "sort": &o.Sort,
	} {
		if *dst, err = a.text(name); err != nil {
			return o, err
		}
	}
	if o.Page, err = a.integer("page", 1); err != nil {
		return o, err
	}
	o.PageSize, err = a.integer("page_size", cis.DefaultPageSize)
	return o, err
}

func toolJSONResponse(id json.RawMessage, payload any, isError bool) rpcResponse {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		return errorResponse(id, -32603, "failed to encode tool payload")
	}
	return rpcResponse{JSONRPC: "2.0", ID: id, Result: toolCallResult{
		Content: []toolContent{{Type: "text", Text: strings.TrimSuffix(buf.String(), "\n")}},
		IsError: isError,
	}}
}

func toolErrorResponse(id json.RawMessage, err error) rpcResponse {
	code, msg := "upstream_error", err.Error()
	body := map[string]any{}

	var ve *cis.ValidationError
	var nf *cis.NotFoundError
	var ue *cis.UpstreamError
	switch {
	case errors.As(err, &ve):
		code = "validation_error"
	case errors.As(err, &nf):
		code = "not_found"
		body["status_code"] = 404
	case errors.As(err, &ue):
		if ue.Blocked {
			code = "upstream_blocked"
		}
		if ue.StatusCode > 0 {
			body["status_code"] = ue.StatusCode
		}
		if ue.RetryAfter != "" {
			body["retry_after"] = safe.Redact(ue.RetryAfter)
		}
	case errors.Is(err, context.DeadlineExceeded):
		code, msg = "timeout", "tool call timed out"
	}
	body["code"] = code
	body["message"] = safe.Truncate(safe.Redact(msg), maxErrorMessageRunes)
	return toolJSONResponse(id, map[string]any{"error": body}, true)
}

func handleToolCall(ctx context.Context, client *cis.Client, id json.RawMessage, params json.RawMessage) rpcResponse {
	invalidParams := func(msg string) rpcResponse {
		return errorResponse(id, -32602, "invalid tools/call params: "+msg)
	}
	fields, err := parseObject(params)
	if err != nil {
		return invalidParams("params must be a JSON object")
	}
	args := arguments{}
	for k, v := range fields {
		switch k {
		case "name":
		case "arguments":
			if args, err = parseObject(v); err != nil {
				return invalidParams("arguments must be a JSON object")
			}
		case "_meta":
			if _, err := parseObject(v); err != nil {
				return invalidParams("_meta must be a JSON object")
			}
		default:
			return invalidParams(fmt.Sprintf("unexpected field %q", safe.Label(k)))
		}
	}
	name, err := parseString(fields["name"])
	if err != nil || strings.TrimSpace(name) == "" {
		return invalidParams("name must be a non-empty string")
	}
	for _, t := range tools() {
		if t.name != name {
			continue
		}
		for k := range args {
			if _, ok := t.properties[k]; !ok {
				return toolErrorResponse(id, &cis.ValidationError{Message: fmt.Sprintf("unexpected argument %q", safe.Label(k))})
			}
		}
		res, err := t.call(ctx, client, args)
		if err != nil {
			return toolErrorResponse(id, err)
		}
		return toolJSONResponse(id, res, false)
	}
	return errorResponse(id, -32602, "unknown tool: "+safe.Label(name))
}
