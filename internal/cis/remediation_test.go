package cis

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"strings"
	"testing"
)

const emptyQuestions = `{"totalCount":0,"page":1,"questions":[]}`

func TestDateNotesMatchTheResource(t *testing.T) {
	const undated, created = "publication date CIS does not publish", "created the study"
	dated := SearchOptions{Since: "2026-06-22", Until: "2026-06-22", Page: 1, PageSize: 20}
	tests := []struct {
		name                     string
		questions                bool
		opts                     SearchOptions
		wantUndated, wantCreated bool
	}{
		{"studies by date", false, dated, true, false},
		{"studies without dates", false, firstPage, false, false},
		{"questions by date", true, dated, false, true},
		{"questions newest first", true, firstPage, false, true},
		{"questions sorted by date", true, SearchOptions{Query: "voto", Sort: "datePublished", Page: 1, PageSize: 20}, false, true},
		{"questions by relevance", true, SearchOptions{Query: "voto", Page: 1, PageSize: 20}, false, false},
		{"questions of one study", true, SearchOptions{Survey: "3544", Page: 1, PageSize: 20}, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var notes []string
			if tt.questions {
				c, _ := newTestClient(t, reply(200, emptyQuestions))
				r, err := c.SearchQuestions(context.Background(), tt.opts)
				if err != nil {
					t.Fatal(err)
				}
				notes = r.Notes
			} else {
				c, _ := newTestClient(t, reply(200, emptySurveys))
				r, err := c.SearchSurveys(context.Background(), tt.opts)
				if err != nil {
					t.Fatal(err)
				}
				notes = r.Notes
			}
			all := strings.Join(notes, "\n")
			if strings.Contains(all, undated) != tt.wantUndated || strings.Contains(all, created) != tt.wantCreated {
				t.Errorf("notes = %q", notes)
			}
		})
	}
}

func TestMovedEndpointIsNotAnUnknownRecord(t *testing.T) {
	ctx := context.Background()
	calls := map[string]func(*Client) error{
		"survey":     func(c *Client) error { _, err := c.GetSurvey(ctx, "3544"); return err },
		"question":   func(c *Client) error { _, err := c.GetQuestion(ctx, "3544/0/0001"); return err },
		"series-get": func(c *Client) error { _, err := c.GetSeries(ctx, "A.1"); return err },
	}
	// Both bodies were captured from the live API.
	for name, call := range calls {
		t.Run(name+" unknown record", func(t *testing.T) {
			c, _ := newTestClient(t, reply(http.StatusNotFound, `{"status":"NOT_FOUND"}`))
			var nf *NotFoundError
			if err := call(c); !errors.As(err, &nf) {
				t.Fatalf("err = %v, want not found", err)
			}
		})
		t.Run(name+" moved endpoint", func(t *testing.T) {
			c, _ := newTestClient(t, reply(http.StatusNotFound, `{"status":"NOT_FOUND","title":"HTTP 404 Not Found"}`))
			var ue *UpstreamError
			if err := call(c); !errors.As(err, &ue) || ue.StatusCode != http.StatusNotFound {
				t.Fatalf("err = %v, want an upstream 404", err)
			}
		})
	}
}

func TestSampleSentinels(t *testing.T) {
	num := func(n int64) *int64 { return &n }
	same := func(a, b *int64) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
	tests := []struct {
		name             string
		sample           string
		size, minAge     *int64
		maxAge           *int64
		noMax, wantNoted bool
	}{
		{"unknown ages 999/999", `"sampleSize":2500,"sampleMinAge":999,"sampleMaxAge":999`, num(2500), nil, nil, false, false},
		{"unknown minimum with a maximum", `"sampleSize":2500,"sampleMinAge":999,"sampleMaxAge":65`, num(2500), nil, nil, false, false},
		{"nothing recorded 0/0/0", `"sampleSize":0,"sampleMinAge":0,"sampleMaxAge":0`, nil, nil, nil, false, true},
		{"all ages 0/999", `"sampleSize":1200,"sampleMinAge":0,"sampleMaxAge":999`, num(1200), num(0), nil, true, false},
		{"adults", `"sampleSize":1200,"sampleMinAge":18,"sampleMaxAge":999`, num(1200), num(18), nil, true, false},
		{"bounded ages", `"sampleSize":1200,"sampleMinAge":15,"sampleMaxAge":29`, num(1200), num(15), num(29), false, false},
		{"absent fields", `"title":"x"`, nil, nil, nil, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestClient(t, reply(200, `{"code":"1221",`+tt.sample+`}`))
			r, err := c.GetSurvey(context.Background(), "1221")
			if err != nil {
				t.Fatal(err)
			}
			s := r.Survey
			if !same(s.SampleSize, tt.size) || !same(s.SampleMinAge, tt.minAge) || !same(s.SampleMaxAge, tt.maxAge) || s.NoMaxAge != tt.noMax {
				t.Errorf("size = %v, min = %v, max = %v, no max = %v", s.SampleSize, s.SampleMinAge, s.SampleMaxAge, s.NoMaxAge)
			}
			if noted := strings.Contains(strings.Join(r.Notes, "\n"), "0/0/0"); noted != tt.wantNoted {
				t.Errorf("notes = %q", r.Notes)
			}
		})
	}
}

func TestQuerySyntax(t *testing.T) {
	for query, valid := range map[string]bool{
		"vivienda AND OR alquiler":     false,
		"vivienda NOT NOT alquiler":    false,
		"vivienda OR OR alquiler":      false,
		"vivienda NOT AND alquiler":    false,
		"vivienda ()":                  false,
		"vivienda ( )":                 false,
		"vivienda +()":                 false,
		"(AND vivienda)":               false,
		"(vivienda OR) alquiler":       false,
		"(vivienda)AND OR(alquiler)":   false,
		"vivienda AND NOT alquiler":    true,
		"vivienda OR NOT alquiler":     true,
		"NOT vivienda":                 true,
		"(vivienda) AND (NOT precio)":  true,
		`vivienda "AND OR ()"`:         true,
		`vivienda AND "OR"`:            true,
		`vivienda \(\)`:                true,
		"vivienda and or alquiler":     true,
		"+(vivienda alquiler) +precio": true,
		"code:3544":                    true,
	} {
		if err := checkQuerySyntax(query); (err == nil) != valid {
			t.Errorf("checkQuerySyntax(%q) = %v, want valid = %v", query, err, valid)
		}
	}
}

func TestEmptyResultForOperatorsIsExplained(t *testing.T) {
	c, _ := newTestClient(t, reply(200, emptySurveys))
	for query, want := range map[string]bool{
		"vivienda AND zzqqxx":   true,
		"vivienda OR zzqqxx":    true,
		"NOT vivienda":          true,
		"+(vivienda) +zzqqxx":   true,
		"vivienda and alquiler": false,
		"+vivienda +zzqqxx":     false,
	} {
		o := firstPage
		o.Query = query
		r, err := c.SearchSurveys(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(strings.Join(r.Notes, "\n"), noteUnparsed); got != want {
			t.Errorf("query %q: notes = %q", query, r.Notes)
		}
	}
}

func TestForbiddenGroupedQueryIsExplained(t *testing.T) {
	c, hits := newTestClient(t, reply(http.StatusForbidden, "<html></html>"))
	for query, want := range map[string]bool{
		"(vivienda OR alquiler) AND precio": true,
		"vivienda":                          false,
		"":                                  false,
	} {
		hits.Store(0)
		o := firstPage
		o.Query = query
		_, err := c.SearchSurveys(context.Background(), o)
		var ue *UpstreamError
		if !errors.As(err, &ue) || ue.StatusCode != http.StatusForbidden || !ue.Blocked || hits.Load() != 1 {
			t.Fatalf("query %q: err = %#v, requests = %d", query, err, hits.Load())
		}
		if got := strings.Contains(ue.Message, "firewall") && strings.Contains(ue.Message, "+(a b) +c"); got != want {
			t.Errorf("query %q: message = %q", query, ue.Message)
		}
	}
}

func TestDatesNearYear9999(t *testing.T) {
	c, hits := newTestClient(t, reply(200, emptySurveys))
	for _, o := range []SearchOptions{{Until: "9999-12-31"}, {Since: "9999-12-31"}} {
		o.Page, o.PageSize = 1, 20
		var ve *ValidationError
		if _, err := c.SearchSurveys(context.Background(), o); !errors.As(err, &ve) || hits.Load() != 0 {
			t.Errorf("%+v: err = %v, requests = %d", o, err, hits.Load())
		}
	}
	if _, err := c.SearchSurveys(context.Background(), SearchOptions{Until: "9999-12-30", Page: 1, PageSize: 20}); err != nil {
		t.Errorf("the last supported date must work: %v", err)
	}
}

func TestDenseTaxonomiesFailClosedCheaply(t *testing.T) {
	dense := func(entry string, n int) string {
		return `{"code":"scope","name":"x","categories":[` + strings.Repeat(entry+",", n-1) + entry + `]}`
	}
	const entry = `{"code":"a"}`
	tests := []struct {
		name, body string
		ok         bool
	}{
		{"at the category limit", dense(entry, 50_000), true},
		{"one category too many", dense(entry, 50_001), false},
		{"dense entries under the body limit", dense(entry, 300_000), false},
		{"empty objects under the body limit", dense(`{}`, 1_300_000), false},
		{"nested entries", dense(`{"code":"a","categories":[`+strings.Repeat(entry+",", 99)+entry+`]}`, 1000), false},
		{"16 MiB body", dense(entry, 1_290_000), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestClient(t, reply(200, tt.body))
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			r, err := c.Taxonomies(context.Background(), "scope", "")
			runtime.ReadMemStats(&after)
			if tt.ok {
				if err != nil || r.TotalCount != 50_000 {
					t.Fatalf("err = %v", err)
				}
				return
			}
			var ue *UpstreamError
			if !errors.As(err, &ue) {
				t.Fatalf("err = %v, want an upstream error", err)
			}
			// TotalAlloc is cumulative, so it bounds the peak from above.
			if mib := (after.TotalAlloc - before.TotalAlloc) >> 20; mib > 128 {
				t.Errorf("allocated %d MiB", mib)
			}
		})
	}
	t.Run("vocabulary list", func(t *testing.T) {
		body := `{"vocabularies":[` + strings.Repeat(entry+",", 50_000) + entry + `]}`
		c, _ := newTestClient(t, reply(200, body))
		if _, err := c.Taxonomies(context.Background(), "", ""); err == nil {
			t.Error("an oversized vocabulary list must fail")
		}
	})
}
