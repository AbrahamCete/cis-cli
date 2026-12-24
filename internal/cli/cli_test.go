package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/AbrahamCete/cis-cli/internal/cis"
)

const (
	survey   = `{"code":"3544","title":"Barómetro \u001b[31mfebrero\u202e","datePublished":"2026-03-02T07:00:00Z","sampleSize":4027,"sampleMinAge":18,"sampleMaxAge":999,"publications":["{\"petitulo\":\"Libro\"}"],"documents":[{"name":"cues","mimeType":"application/pdf"}],"series":[{"code":"A.1","title":"Serie"}]}`
	question = `{"code":"3544/0/0001","title":"Sexo","text":"¿Sexo?","survey":` + survey + `}`
	series   = `{"code":"A.1","title":"Confianza","points":7,"dateStart":"1987-04-14T00:00:00Z"}`
)

// run executes the CLI against a loopback CIS double.
func run(t *testing.T, args ...string) (code int, stdout, stderr string, requests int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch strings.TrimPrefix(r.URL.Path, "/o/opendata/v1.0") {
		case "/surveys/search":
			_, _ = io.WriteString(w, `{"totalCount":1,"page":1,"surveys":[`+survey+`]}`)
		case "/questions/search":
			_, _ = io.WriteString(w, `{"totalCount":1,"page":1,"questions":[`+question+`]}`)
		case "/series/search":
			_, _ = io.WriteString(w, `{"totalCount":1,"page":1,"series":[`+series+`]}`)
		case "/surveys/3544":
			_, _ = io.WriteString(w, survey)
		case "/surveys/1221":
			_, _ = io.WriteString(w, `{"code":"1221","title":"x","sampleSize":2500,"sampleMinAge":999,"sampleMaxAge":999}`)
		case "/surveys/1008":
			_, _ = io.WriteString(w, `{"code":"1008","title":"x","sampleSize":0,"sampleMinAge":0,"sampleMaxAge":0}`)
		case "/surveys/moved":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"status":"NOT_FOUND","title":"HTTP 404 Not Found"}`)
		case "/surveys/429":
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
		case "/questions/3544/0/0001":
			_, _ = io.WriteString(w, question)
		case "/series/A.1":
			_, _ = io.WriteString(w, series)
		case "/taxonomies":
			_, _ = io.WriteString(w, `{"vocabularies":[{"code":"scope","name":"Ámbito"}]}`)
		case "/taxonomies/scope":
			_, _ = io.WriteString(w, `{"code":"scope","name":"Ámbito","categories":[{"code":"8000001","name":"Nacional"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"status":"NOT_FOUND"}`)
		}
	}))
	defer srv.Close()
	var out, errOut bytes.Buffer
	app := &App{
		Version: "v9.9.9", Client: cis.NewClient(cis.WithBaseURL(srv.URL)),
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut,
		RunMCP: func(context.Context, *cis.Client, io.Reader, io.Writer) error { return nil },
	}
	code = app.Run(context.Background(), args)
	return code, out.String(), errOut.String(), hits.Load()
}

func TestCommandsInJSONAndHuman(t *testing.T) {
	tests := []struct {
		args        []string
		json, human string
	}{
		{[]string{"surveys", "--query", "febrero"}, `"total_count": 1`, "3544  2026-03-02  Barómetro febrero"},
		{[]string{"survey", "3544"}, `"no_max_age": true`, "Ages: 18 and over"},
		{[]string{"questions", "--survey=3544"}, `"survey_code": "3544"`, "3544/0/0001  Sexo"},
		{[]string{"question", "3544/0/0001"}, `"text": "¿Sexo?"`, "Study: 3544  2026-03-02"},
		{[]string{"series", "--sort", "title"}, `"sort": "title:asc"`, "1987-04-14 to date unknown (7 data points)"},
		{[]string{"series-get", "A.1"}, `"points": 7`, "Time series A.1 — Confianza"},
		{[]string{"taxonomies"}, `"vocabularies"`, "scope — Ámbito"},
		{[]string{"taxonomies", "scope", "--contains", "nac"}, `"code": "8000001"`, "8000001  Nacional"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			code, out, errOut, _ := run(t, tt.args...)
			if code != ExitOK || !json.Valid([]byte(out)) || !strings.Contains(out, tt.json) || errOut != "" {
				t.Errorf("JSON: exit %d, stderr %q, output:\n%s", code, errOut, out)
			}
			if !strings.Contains(out, cis.AttributionText) || !strings.Contains(out, `"loopback_override": true`) {
				t.Error("JSON lacks attribution or the loopback marker")
			}
			code, out, _, _ = run(t, append(tt.args, "--human")...)
			for _, want := range []string{tt.human, "\nSource: ", cis.AttributionText, cis.LegalNoticeURL, "loopback override"} {
				if !strings.Contains(out, want) {
					t.Errorf("text lacks %q:\n%s", want, out)
				}
			}
			if code != ExitOK || strings.ContainsAny(out, "\x1b\u202e") {
				t.Errorf("exit %d, or unsafe text: %q", code, out)
			}
		})
	}
}

func TestJSONEscapesFormattingRunes(t *testing.T) {
	_, out, _, _ := run(t, "survey", "3544")
	if strings.ContainsRune(out, '\u202e') || !strings.Contains(out, `\u202e`) {
		t.Errorf("BiDi rune not escaped: %q", out)
	}
}

func TestVersionAndHelp(t *testing.T) {
	if code, out, _, _ := run(t, "version"); code != 0 || !strings.Contains(out, `"version": "v9.9.9"`) {
		t.Errorf("version = %d %s", code, out)
	}
	if _, out, _, _ := run(t, "--version", "--human"); out != "cis v9.9.9\n" {
		t.Errorf("text version = %q", out)
	}
	for _, args := range [][]string{{}, {"help"}, {"--help"}, {"-h"}} {
		if code, out, _, _ := run(t, args...); code != 0 || out != rootUsage {
			t.Errorf("%q: exit %d", args, code)
		}
	}
	for name, cmd := range commands() {
		if !strings.Contains(rootUsage, "\n  "+name+" ") {
			t.Errorf("root help lacks %s", name)
		}
		for _, args := range [][]string{{"help", name}, {name, "--help"}} {
			code, out, _, hits := run(t, args...)
			if code != 0 || hits != 0 || !strings.HasPrefix(out, "Usage: cis "+name) {
				t.Errorf("%q: exit %d, %d requests, %q", args, code, hits, out)
			}
			for flag := range cmd.flags {
				if !strings.Contains(out, "--"+flag) {
					t.Errorf("help for %s lacks --%s", name, flag)
				}
			}
		}
	}
}

func TestUsageErrorsExitTwoWithoutRequests(t *testing.T) {
	for _, args := range [][]string{
		{"nope"}, {"help", "nope"}, {"help", "survey", "x"},
		{"survey"}, {"survey", "1", "2"}, {"surveys", "vivienda"}, {"survey", ""},
		{"surveys", "--bogus"}, {"surveys", "-x"}, {"series", "--since", "2024-01-01"},
		{"surveys", "--query"}, {"surveys", "--query", ""}, {"surveys", "--query="}, {"surveys", "--query", "---"},
		{"surveys", "--query", "a", "--query", "b"}, {"surveys", "--human", "--human"},
		{"surveys", "--human=maybe"}, {"surveys", "--page", "0"}, {"surveys", "--page", "-1"},
		{"surveys", "--page", "+1"}, {"surveys", "--page-size", "101"}, {"surveys", "--page-size", "1e1"},
		{"surveys", "--query", "a\u202eb"}, {"surveys", "--query", "a\x07"},
		{"taxonomies", ""}, {"taxonomies", "nope"}, {"taxonomies", "--contains", "x"},
		{"mcp", "--human"}, {"mcp", "x"},
		{"surveys", "--until", "9999-12-31"}, {"questions", "--until=9999-12-31"},
		{"surveys", "--query", "vivienda AND OR alquiler"}, {"surveys", "--query", "vivienda ()"},
		{"surveys", "--query", "--page"}, {"surveys", "--query", "--page", "2"}, {"surveys", "--query", "--"},
		{"taxonomies", "scope", "--contains", "--human=false"},
	} {
		code, out, errOut, hits := run(t, args...)
		if code != ExitValidation || out != "" || hits != 0 {
			t.Errorf("%q: exit %d, stdout %q, %d requests", args, code, out, hits)
		}
		if !strings.Contains(errOut, "validation_error") {
			t.Errorf("%q: stderr %q", args, errOut)
		}
	}
}

func TestFlagValueMayStartWithDash(t *testing.T) {
	code, out, errOut, _ := run(t, "surveys", "--query", "-enero")
	if code != 0 || !strings.Contains(out, `"query": "-enero"`) {
		t.Errorf("exit %d, stderr %q", code, errOut)
	}
}

func TestForgottenFlagValueDoesNotConsumeTheNextFlag(t *testing.T) {
	// --human is still a flag here, so the error is text.
	code, out, errOut, hits := run(t, "surveys", "--query", "--human")
	if code != ExitValidation || out != "" || hits != 0 || !strings.HasPrefix(errOut, "Error [validation_error]") || !strings.Contains(errOut, "--query=") {
		t.Errorf("exit %d, %d requests, stdout %q, stderr %q", code, hits, out, errOut)
	}
	// With "=", the same text is a literal and does not switch the output mode.
	code, out, errOut, _ = run(t, "surveys", "--query=--human")
	if code != ExitOK || !json.Valid([]byte(out)) || !strings.Contains(out, `"query": "--human"`) {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
}

func TestUnrecordedSamplesAreNotPrinted(t *testing.T) {
	for code, unwanted := range map[string][]string{
		"1221": {"Ages:", "999"},
		"1008": {"Ages:", "Sample size:"},
	} {
		exit, out, _, _ := run(t, "survey", code, "--human")
		if exit != ExitOK {
			t.Fatalf("%s: exit %d", code, exit)
		}
		for _, s := range unwanted {
			if strings.Contains(out, s) {
				t.Errorf("%s: output contains %q:\n%s", code, s, out)
			}
		}
	}
}

func TestQuestionHelpDescribesCreationDates(t *testing.T) {
	_, out, _, _ := run(t, "help", "questions")
	if !strings.Contains(out, "creation date") || strings.Contains(out, "Published on") || strings.Contains(out, "shown as null") {
		t.Errorf("questions help:\n%s", out)
	}
	_, out, _, _ = run(t, "help", "surveys")
	if !strings.Contains(out, "Published on or after") || !strings.Contains(out, "shown as null") {
		t.Errorf("surveys help:\n%s", out)
	}
}

func TestUpstreamExitCodes(t *testing.T) {
	if code, _, errOut, _ := run(t, "survey", "99999"); code != ExitNotFound || !strings.Contains(errOut, `"not_found"`) {
		t.Errorf("unknown survey: exit %d, %s", code, errOut)
	}
	if code, _, errOut, _ := run(t, "survey", "moved"); code != ExitUpstream || !strings.Contains(errOut, `"upstream_error"`) {
		t.Errorf("moved endpoint: exit %d, %s", code, errOut)
	}
	code, _, errOut, hits := run(t, "survey", "429")
	if code != ExitUpstream || hits != 1 || !strings.Contains(errOut, `"upstream_blocked"`) || !strings.Contains(errOut, `"retry_after": "30"`) {
		t.Errorf("rate limit: exit %d, %d requests, %s", code, hits, errOut)
	}
	if _, _, errOut, _ := run(t, "survey", "429", "--human"); !strings.Contains(errOut, "Error [upstream_blocked]") || !strings.Contains(errOut, "Retry-After: 30") {
		t.Errorf("text error = %q", errOut)
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

type stalledWriter struct{ release chan struct{} }

func (w stalledWriter) Write(p []byte) (int, error) { <-w.release; return len(p), nil }

func TestOutputFailures(t *testing.T) {
	var errOut bytes.Buffer
	app := &App{Version: "v1", Stdout: brokenWriter{}, Stderr: &errOut}
	if code := app.Run(context.Background(), []string{"version"}); code != ExitUpstream || !strings.Contains(errOut.String(), "failed writing output") {
		t.Errorf("broken stdout: exit %d, %s", code, errOut.String())
	}

	w := stalledWriter{make(chan struct{})}
	defer close(w.release)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	app = &App{Version: "v1", Stdout: w, Stderr: w}
	if code := app.Run(ctx, []string{"version"}); code != ExitUpstream {
		t.Errorf("stalled output: exit %d", code)
	}
}

func TestEffectiveHumanFlag(t *testing.T) {
	for _, tt := range []struct {
		args string
		want bool
	}{
		{"surveys", false}, {"surveys --human", true}, {"surveys --human=false", false},
		{"surveys --human=1", true}, {"survey -- --human", false},
		{"", false}, {"--human", true}, {"nope --human", true}, {"help nope --human", true},
		{"surveys --bogus --human", true}, {"surveys --query --human", true}, {"surveys --query=--human", false},
		{"surveys --human --human=false", false}, {"mcp --human", true}, {"--version --human", true},
	} {
		if got := EffectiveHumanFlag(strings.Fields(tt.args)); got != tt.want {
			t.Errorf("%q = %v", tt.args, got)
		}
	}
}
