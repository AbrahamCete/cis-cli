package cis

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// TestLive checks the client against www.cis.es. It is opt-in (CIS_LIVE=1) and spaces its
// requests to stay well under the documented 60 per minute.
func TestLive(t *testing.T) {
	if os.Getenv("CIS_LIVE") != "1" {
		t.Skip("set CIS_LIVE=1 to run live tests")
	}
	c := NewClient()
	run := func(name string, f func(t *testing.T, ctx context.Context)) {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			f(t, ctx)
		})
		time.Sleep(time.Second)
	}

	run("newest surveys", func(t *testing.T, ctx context.Context) {
		r, err := c.SearchSurveys(ctx, SearchOptions{Page: 1, PageSize: 3})
		if err != nil {
			t.Fatal(err)
		}
		if r.TotalCount < 2500 || len(r.Surveys) != 3 || r.Surveys[0].DatePublished == nil {
			t.Fatalf("result = %+v", r)
		}
		t.Logf("%d studies; newest: %s %s", r.TotalCount, r.Surveys[0].Code, r.Surveys[0].Title)
	})
	run("until includes its whole day", func(t *testing.T, ctx context.Context) {
		r, err := c.SearchSurveys(ctx, SearchOptions{Since: "2026-12-21", Until: "2026-12-21", Page: 1, PageSize: 5})
		if err != nil || r.TotalCount != 1 || r.Surveys[0].Code != "3532" {
			t.Fatalf("result = %+v, err = %v", r, err)
		}
	})
	run("question dates are study creation dates", func(t *testing.T, ctx context.Context) {
		// Study 3532 was created on 2026-06-22 and published on 2026-12-21.
		for day, want := range map[string]bool{"2026-06-22": true, "2026-12-21": false} {
			r, err := c.SearchQuestions(ctx, SearchOptions{Survey: "3532", Since: day, Until: day, Page: 1, PageSize: 5})
			if err != nil {
				t.Fatal(err)
			}
			if (r.TotalCount > 0) != want {
				t.Errorf("%s: %d questions, want a match = %v", day, r.TotalCount, want)
			}
		}
	})
	run("moved endpoint is not an unknown record", func(t *testing.T, ctx context.Context) {
		_, err := c.request(ctx, http.MethodGet, "/surveyz/1", nil, "a moved endpoint", maxBodyBytes)
		var ue *UpstreamError
		if !errors.As(err, &ue) || ue.StatusCode != http.StatusNotFound || ue.recordMissing {
			t.Fatalf("err = %#v", err)
		}
	})
	run("field search by code", func(t *testing.T, ctx context.Context) {
		r, err := c.SearchSurveys(ctx, SearchOptions{Query: "code:3544", Page: 1, PageSize: 5})
		if err != nil || r.TotalCount != 1 || r.Surveys[0].Code != "3544" {
			t.Fatalf("result = %+v, err = %v", r, err)
		}
	})
	run("page past the end is empty", func(t *testing.T, ctx context.Context) {
		r, err := c.SearchSurveys(ctx, SearchOptions{Page: 90, PageSize: 100})
		if err != nil || r.Returned != 0 || r.HasMore {
			t.Fatalf("result = %+v, err = %v", r, err)
		}
	})
	run("survey", func(t *testing.T, ctx context.Context) {
		r, err := c.GetSurvey(ctx, "3544")
		if err != nil {
			t.Fatal(err)
		}
		if s := r.Survey; s.Title != "Barómetro de febrero 2026" || !s.NoMaxAge || len(s.Documents) == 0 {
			t.Fatalf("survey = %+v", s)
		}
	})
	run("unknown survey", func(t *testing.T, ctx context.Context) {
		_, err := c.GetSurvey(ctx, "99999")
		var nf *NotFoundError
		if !errors.As(err, &nf) {
			t.Fatalf("err = %v", err)
		}
	})
	run("question with slashes", func(t *testing.T, ctx context.Context) {
		r, err := c.GetQuestion(ctx, "2135/0/0055")
		if err != nil {
			t.Fatal(err)
		}
		if s := r.Question.Survey; s == nil || s.Code != "2135" || s.DatePublished != nil || len(s.Publications) == 0 || s.Publications[0].Title == "" {
			t.Fatalf("question = %+v", r.Question)
		}
	})
	run("questions of one survey", func(t *testing.T, ctx context.Context) {
		r, err := c.SearchQuestions(ctx, SearchOptions{Survey: "3544", Page: 1, PageSize: 5})
		if err != nil || r.TotalCount == 0 {
			t.Fatalf("result = %+v, err = %v", r, err)
		}
		for _, q := range r.Questions {
			if q.SurveyCode != "3544" {
				t.Errorf("question of another study: %s", q.Code)
			}
		}
	})
	run("last reachable question", func(t *testing.T, ctx context.Context) {
		r, err := c.SearchQuestions(ctx, SearchOptions{Page: 3334, PageSize: 3})
		if err != nil || r.Returned != 1 || r.HasMore || r.TotalCount < MaxReachable {
			t.Fatalf("result = %+v, err = %v", r, err)
		}
	})
	run("series search and detail", func(t *testing.T, ctx context.Context) {
		r, err := c.SearchSeries(ctx, SearchOptions{Query: "vivienda", Page: 1, PageSize: 2})
		if err != nil || r.TotalCount == 0 || r.Series[0].Score == nil {
			t.Fatalf("result = %+v, err = %v", r, err)
		}
		d, err := c.GetSeries(ctx, "B.2.01.05.004")
		if err != nil || d.Series.Points == nil || d.Series.DateStart == nil {
			t.Fatalf("detail = %+v, err = %v", d, err)
		}
	})
	run("vocabulary codes match the API", func(t *testing.T, ctx context.Context) {
		r, err := c.Taxonomies(ctx, "", "")
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, v := range r.Vocabularies {
			got = append(got, v.Code)
		}
		if strings.Join(got, ",") != strings.Join(VocabularyCodes(), ",") {
			t.Errorf("vocabularies = %v", got)
		}
	})
	run("largest vocabulary", func(t *testing.T, ctx context.Context) {
		r, err := c.Taxonomies(ctx, "descriptors", "intencion de voto")
		if err != nil || r.TotalCount < 5000 || r.Returned == 0 {
			t.Fatalf("result = %+v, err = %v", r, err)
		}
	})
}
