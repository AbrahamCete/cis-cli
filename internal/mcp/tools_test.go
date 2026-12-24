package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/AbrahamCete/cis-cli/internal/cis"
)

func toolCall(id int, name, args string) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, id, name, args)
}

func byNumericID(resps []map[string]any) map[int]map[string]any {
	out := map[int]map[string]any{}
	for _, r := range resps {
		if f, ok := r["id"].(float64); ok {
			out[int(f)] = r
		}
	}
	return out
}

func errorMessage(r map[string]any) string {
	e, _ := r["error"].(map[string]any)
	msg, _ := e["message"].(string)
	return msg
}

func TestThreePhaseHandshake(t *testing.T) {
	resps, _, err := runBatch(t, cis.NewClient(), []string{
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		initializedLine, // ignored: initialize has not succeeded yet
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		initLine,
		`{"jsonrpc":"2.0","id":4,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"cis_list_taxonomies"}}`,
		strings.Replace(initLine, `"id":1`, `"id":6`, 1),
		initializedLine,
		`{"jsonrpc":"2.0","id":7,"method":"tools/list"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := byNumericID(resps)
	for id, want := range map[int]string{
		2: "not initialized", 3: "not initialized",
		4: "awaiting notifications/initialized", 5: "awaiting notifications/initialized",
		6: "already initialized",
	} {
		if msg := errorMessage(got[id]); !strings.Contains(msg, want) {
			t.Errorf("id %d error = %q, want %q", id, msg, want)
		}
	}
	if got[1]["result"] == nil || got[7]["result"] == nil {
		t.Errorf("initialize = %v, tools/list = %v", got[1], got[7])
	}
}

func TestInitializeRequiresCompleteClientHello(t *testing.T) {
	const caps, info = `"capabilities":{}`, `"clientInfo":{"name":"t","version":"1"}`
	const proto = `"protocolVersion":"2025-06-18"`
	tests := []struct {
		name, params, wantErr string
	}{
		{"complete", proto + "," + caps + "," + info, ""},
		{"unknown protocol negotiates default", `"protocolVersion":"2099-01-01",` + caps + "," + info, ""},
		{"missing protocol", caps + "," + info, "protocolVersion"},
		{"blank protocol", `"protocolVersion":" ",` + caps + "," + info, "protocolVersion"},
		{"missing capabilities", proto + "," + info, "capabilities"},
		{"capabilities not an object", proto + `,"capabilities":[],` + info, "capabilities"},
		{"missing clientInfo", proto + "," + caps, "clientInfo"},
		{"missing client name", proto + "," + caps + `,"clientInfo":{"version":"1"}`, "clientInfo.name"},
		{"blank client name", proto + "," + caps + `,"clientInfo":{"name":" ","version":"1"}`, "clientInfo.name"},
		{"missing client version", proto + "," + caps + `,"clientInfo":{"name":"t"}`, "clientInfo.version"},
		{"numeric client version", proto + "," + caps + `,"clientInfo":{"name":"t","version":1}`, "clientInfo.version"},
		{"unexpected field", proto + "," + caps + "," + info + `,"x":1`, "unexpected field"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := initialize("1.0", json.RawMessage("{"+tt.params+"}"))
			if tt.wantErr == "" {
				if err != nil || res["protocolVersion"] != defaultProtocolVersion {
					t.Fatalf("result = %v, err = %v", res, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
	if _, err := initialize("1.0", nil); err == nil {
		t.Error("missing params must fail")
	}
}

func TestToolDefinitions(t *testing.T) {
	want := []string{"cis_search_surveys", "cis_get_survey", "cis_search_questions", "cis_search_series", "cis_list_taxonomies"}
	raw, err := json.Marshal(listTools())
	if err != nil {
		t.Fatal(err)
	}
	var defs []struct {
		Name        string
		InputSchema map[string]any
		Annotations map[string]any
	}
	if err := json.Unmarshal(raw, &defs); err != nil {
		t.Fatal(err)
	}
	if len(defs) != len(want) {
		t.Fatalf("%d tools, want %d", len(defs), len(want))
	}
	for i, d := range defs {
		if d.Name != want[i] {
			t.Errorf("tool %d = %s, want %s", i, d.Name, want[i])
		}
		if d.InputSchema["additionalProperties"] != false {
			t.Errorf("%s accepts additional properties", d.Name)
		}
		a := d.Annotations
		if len(a) != 4 || a["readOnlyHint"] != true || a["destructiveHint"] != false || a["idempotentHint"] != true || a["openWorldHint"] != true {
			t.Errorf("%s annotations = %v", d.Name, a)
		}
	}
}

func TestDateArgumentsAreDescribedPerResource(t *testing.T) {
	for _, d := range listTools() {
		props := d.InputSchema["properties"].(map[string]any)
		for _, name := range []string{"since", "until"} {
			prop, ok := props[name].(map[string]any)
			if !ok {
				continue
			}
			text := prop["description"].(string)
			questions := d.Name == "cis_search_questions"
			if strings.Contains(text, "creation date") != questions || strings.Contains(text, "without a known date") == questions {
				t.Errorf("%s %s = %q", d.Name, name, text)
			}
		}
		if d.Name == "cis_search_questions" {
			if text := props["sort"].(map[string]any)["description"].(string); !strings.Contains(text, "creation date") {
				t.Errorf("sort = %q", text)
			}
		}
	}
}

func TestEveryToolSucceeds(t *testing.T) {
	srv := startMockMCPServer(t, 0, nil)
	defer srv.Close()
	resps, raw, err := runBatch(t, cis.NewClient(cis.WithBaseURL(srv.URL)), []string{
		initLine, initializedLine,
		toolCall(2, "cis_search_surveys", `{"query":"vivienda","since":"2020-01-01","page":1,"page_size":5}`),
		toolCall(3, "cis_get_survey", `{"code":"3544"}`),
		toolCall(4, "cis_search_questions", `{"survey":"3544"}`),
		toolCall(5, "cis_search_series", `{"category":"7000066"}`),
		toolCall(6, "cis_list_taxonomies", `{}`),
		toolCall(7, "cis_list_taxonomies", `{"vocabulary":"scope","contains":"nacional"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	got := byNumericID(resps)
	for id, want := range map[int]string{
		2: `"code":"3544"`, 3: `"code":"3544"`, 4: `"code":"3544/0/0001"`,
		5: `"code":"B.2.01.05.004"`, 6: `"vocabularies":[{"code":"scope"`, 7: `"code":"8000001"`,
	} {
		text := toolResultText(t, got[id])
		if got[id]["result"].(map[string]any)["isError"] == true || !strings.Contains(text, want) {
			t.Errorf("id %d = %s, want %s", id, text, want)
		}
		if !strings.Contains(text, cis.AttributionText) || !strings.Contains(text, cis.LegalNoticeURL) {
			t.Errorf("id %d lacks attribution", id)
		}
	}
	if strings.ContainsAny(raw, "\u0085\u009b\u202e") {
		t.Error("raw C1 or BiDi rune on the wire")
	}
}

func TestInvalidArgumentsNeverReachUpstream(t *testing.T) {
	var hits atomic.Int32
	srv := startMockMCPServer(t, 0, &hits)
	defer srv.Close()
	calls := []struct{ tool, args string }{
		{"cis_search_surveys", `{"page_size":0}`},
		{"cis_search_surveys", `{"page_size":101}`},
		{"cis_search_surveys", `{"page":0}`},
		{"cis_search_surveys", `{"page":1.5}`},
		{"cis_search_surveys", `{"page":"1"}`},
		{"cis_search_surveys", `{"page":4294967297}`},
		{"cis_search_surveys", `{"page":101,"page_size":100}`},
		{"cis_search_surveys", `{"query":""}`},
		{"cis_search_surveys", `{"query":"---"}`},
		{"cis_search_surveys", `{"query":"a\u202eb"}`},
		{"cis_search_surveys", `{"query":null}`},
		{"cis_search_surveys", `{"query":"\"abierta"}`},
		{"cis_search_surveys", `{"since":"01/02/2024"}`},
		{"cis_search_surveys", `{"until":"9999-12-31"}`},
		{"cis_search_questions", `{"until":"9999-12-31"}`},
		{"cis_search_surveys", `{"query":"vivienda AND OR alquiler"}`},
		{"cis_search_surveys", `{"query":"vivienda ()"}`},
		{"cis_search_surveys", `{"sort":"publishDate"}`},
		{"cis_search_surveys", `{"survey":"3544"}`},
		{"cis_search_series", `{"since":"2024-01-01"}`},
		{"cis_search_questions", `{"survey":"a/b"}`},
		{"cis_search_questions", `{"category":"x' or 1 eq 1"}`},
		{"cis_get_survey", `{}`},
		{"cis_get_survey", `{"code":3544}`},
		{"cis_get_survey", `{"code":"../x"}`},
		{"cis_list_taxonomies", `{"vocabulary":"nope"}`},
		{"cis_list_taxonomies", `{"contains":"madrid"}`},
		{"cis_list_taxonomies", `{"x":1}`},
	}
	// In small batches: the server accepts at most 16 concurrent calls.
	for start := 0; start < len(calls); start += 10 {
		batch := calls[start:min(start+10, len(calls))]
		lines := []string{initLine, initializedLine}
		for i, c := range batch {
			lines = append(lines, toolCall(i+2, c.tool, c.args))
		}
		resps, _, err := runBatch(t, cis.NewClient(cis.WithBaseURL(srv.URL)), lines)
		if err != nil {
			t.Fatal(err)
		}
		got := byNumericID(resps)
		for i, c := range batch {
			res, _ := got[i+2]["result"].(map[string]any)
			if res["isError"] != true || !strings.Contains(toolResultText(t, got[i+2]), `"code":"validation_error"`) {
				t.Errorf("%s %s = %v, want a validation error", c.tool, c.args, got[i+2])
			}
		}
	}
	if hits.Load() != 0 {
		t.Errorf("%d upstream requests, want 0", hits.Load())
	}
}

func TestToolErrors(t *testing.T) {
	srv := startMockMCPServer(t, 0, nil)
	defer srv.Close()
	resps, _, err := runBatch(t, cis.NewClient(cis.WithBaseURL(srv.URL)), []string{
		initLine, initializedLine,
		toolCall(2, "cis_get_survey", `{"code":"99999"}`),
		toolCall(3, "cis_search_surveys", `{"query":"fail"}`),
		toolCall(4, "unknown_tool", `{}`),
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"cis_get_survey","arguments":[]}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call"}`,
	})
	if err != nil {
		t.Fatal(err)
	}
	got := byNumericID(resps)
	if text := toolResultText(t, got[2]); !strings.Contains(text, `"code":"not_found"`) {
		t.Errorf("unknown survey = %s", text)
	}
	if text := toolResultText(t, got[3]); !strings.Contains(text, `"status_code":500`) {
		t.Errorf("upstream failure = %s", text)
	}
	for id, want := range map[int]string{4: "unknown tool", 5: "arguments must be", 6: "missing params"} {
		if msg := errorMessage(got[id]); !strings.Contains(msg, want) {
			t.Errorf("id %d error = %q, want %q", id, msg, want)
		}
	}
}

func TestEnvelopeRejections(t *testing.T) {
	tests := []struct {
		name, frame string
		code        float64
	}{
		{"malformed", `{"jsonrpc":`, -32700},
		{"batch array", `[]`, -32600},
		{"null id", `{"jsonrpc":"2.0","id":null,"method":"ping"}`, -32600},
		{"null result hybrid", `{"jsonrpc":"2.0","id":1,"method":"ping","result":null}`, -32600},
		{"error hybrid", `{"jsonrpc":"2.0","id":1,"method":"ping","error":{}}`, -32600},
		{"case-variant key", `{"jsonrpc":"2.0","id":1,"ID":2,"method":"ping"}`, -32600},
		{"wrong version", `{"jsonrpc":"1.0","id":1,"method":"ping"}`, -32600},
		{"missing method", `{"jsonrpc":"2.0","id":1}`, -32600},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resps, _, err := runBatch(t, cis.NewClient(), []string{tt.frame})
			if err != nil || len(resps) != 1 {
				t.Fatalf("responses = %v, err = %v", resps, err)
			}
			e, _ := resps[0]["error"].(map[string]any)
			if id, present := resps[0]["id"]; !present || id != nil || e["code"] != tt.code {
				t.Fatalf("response = %v, want id null and code %v", resps[0], tt.code)
			}
		})
	}
}
