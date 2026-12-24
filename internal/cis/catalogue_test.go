package cis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

// surveyJSON mirrors a live record, including the CIS quirks.
const surveyJSON = `{
 "authors":["CIS"],"code":"2135","collections":["0-Sin colección"],"country":"España",
 "dataURL":"https://www.cis.es/ws/v2/api/cis/estudio/1125","dateBdeCreated":"1995-02-16T07:00:00Z",
 "datePublished":"1900-01-01T07:50:39Z","externalURL":"[]","methodology":"Cuantitativo","orders":["CIS"],
 "publications":["{\"penumero\":\"207\",\"pepags\":\"340\",\"penotas\":\"\",\"petitulo\":\"Cambio y \\u201dadaptación\\u201d\",\"pudescripcion\":\"MONOGRAFÍAS CIS\",\"pemarginales\":\"0\"}","texto suelto"],
 "documents":[{"name":"cues2135pdf","mimeType":"application/pdf","size":393861,"updatedAt":"2023-10-03T14:12:11Z","downloadURL":"https://www.cis.es/documents/x"}],
 "series":[{"code":"B.2.01.05.004","title":"Confianza"}],
 "sampleMaxAge":999,"sampleMinAge":18,"sampleSize":1382,"score":13.8,"title":"La coyuntura \r de opinión"}`

func TestGetSurveyNormalizesQuirks(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != apiPrefix+"/surveys/2135" || r.Header.Get("User-Agent") != userAgent {
			t.Errorf("request = %s %s %q", r.Method, r.URL, r.Header.Get("User-Agent"))
		}
		_, _ = io.WriteString(w, surveyJSON)
	})
	res, err := c.GetSurvey(context.Background(), " 2135 ")
	if err != nil {
		t.Fatal(err)
	}
	s := res.Survey
	if s.DatePublished != nil || *s.DateCreated != "1995-02-16T07:00:00Z" {
		t.Errorf("dates = %v, %v", s.DatePublished, *s.DateCreated)
	}
	if s.SampleMaxAge != nil || !s.NoMaxAge || *s.SampleMinAge != 18 {
		t.Errorf("ages = %v, %v, %v", *s.SampleMinAge, s.SampleMaxAge, s.NoMaxAge)
	}
	if s.ExternalURLs != nil || s.Title != "La coyuntura de opinión" {
		t.Errorf("external = %v, title = %q", s.ExternalURLs, s.Title)
	}
	want := []Publication{
		{Title: "Cambio y ”adaptación”", Collection: "MONOGRAFÍAS CIS", Number: "207", Pages: "340", Other: map[string]string{"pemarginales": "0"}},
		{Raw: "texto suelto"},
	}
	if !reflect.DeepEqual(s.Publications, want) {
		t.Errorf("publications = %+v", s.Publications)
	}
	if len(s.Documents) != 1 || *s.Documents[0].SizeBytes != 393861 || len(s.Series) != 1 {
		t.Errorf("documents = %+v, series = %+v", s.Documents, s.Series)
	}
	if !reflect.DeepEqual(res.Notes, []string{noteUndated, noteRawPubl}) {
		t.Errorf("notes = %q", res.Notes)
	}
	if res.RetrievedAt != "2026-12-24T12:00:00Z" || !res.LoopbackOverride || res.Source.Attribution != AttributionText || res.Source.LegalNotice != LegalNoticeURL {
		t.Errorf("meta = %+v", res.Meta)
	}
}

func TestExternalURLs(t *testing.T) {
	for in, want := range map[string][]string{
		"": nil, "[]": nil, " [ ] ": nil,
		"https://a.example":       {"https://a.example"},
		`["https://a.example/x"]`: {"https://a.example/x"},
		`[broken`:                 {`[broken`},
	} {
		if got := externalURLs(in); !reflect.DeepEqual(got, want) {
			t.Errorf("externalURLs(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUnknownCodesAndOther404s(t *testing.T) {
	ctx := context.Background()
	calls := map[string]func(*Client) error{
		"survey":     func(c *Client) error { _, err := c.GetSurvey(ctx, "99999"); return err },
		"question":   func(c *Client) error { _, err := c.GetQuestion(ctx, "99999/0/0001"); return err },
		"series":     func(c *Client) error { _, err := c.GetSeries(ctx, "X.9"); return err },
		"search":     func(c *Client) error { _, err := c.SearchSurveys(ctx, firstPage); return err },
		"taxonomies": func(c *Client) error { _, err := c.Taxonomies(ctx, "scope", ""); return err },
	}
	for name, call := range calls {
		for _, body := range []string{`{"status" : "NOT_FOUND"}`, "<html>gone</html>"} {
			t.Run(name+" "+body[:1], func(t *testing.T) {
				c, _ := newTestClient(t, reply(http.StatusNotFound, body))
				err := call(c)
				var nf *NotFoundError
				var ue *UpstreamError
				isRecord := name == "survey" || name == "question" || name == "series"
				if isRecord && body[0] == '{' {
					if !errors.As(err, &nf) {
						t.Fatalf("err = %v, want not found", err)
					}
				} else if !errors.As(err, &ue) || ue.StatusCode != 404 {
					t.Fatalf("err = %v, want an upstream 404", err)
				}
			})
		}
	}
}

func TestQuestionCodeIsPathEscaped(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.EscapedPath(); got != apiPrefix+"/questions/2135%2F0%2F0055" {
			t.Errorf("path = %s", got)
		}
		_, _ = io.WriteString(w, `{"code":"2135/0/0055","title":"Voto","survey":`+surveyJSON+`}`)
	})
	res, err := c.GetQuestion(context.Background(), "2135/0/0055")
	if err != nil {
		t.Fatal(err)
	}
	if q := res.Question; q.SurveyCode != "2135" || q.Survey == nil || q.Survey.Code != "2135" || q.Survey.Score != nil {
		t.Errorf("question = %+v", q)
	}
}

func TestResponsesAboutAnotherRecordAreRejected(t *testing.T) {
	c, _ := newTestClient(t, reply(200, `{"code":"B.2","title":"x"}`))
	if _, err := c.GetSeries(context.Background(), "b.2"); err != nil {
		t.Errorf("CIS matches codes case-insensitively: %v", err)
	}
	if _, err := c.GetSeries(context.Background(), "B.3"); err == nil {
		t.Error("a mismatched code must fail")
	}
}

func TestSearchRequestBodies(t *testing.T) {
	ctx := context.Background()
	surveys := func(c *Client, o SearchOptions) error { _, err := c.SearchSurveys(ctx, o); return err }
	questions := func(c *Client, o SearchOptions) error { _, err := c.SearchQuestions(ctx, o); return err }
	series := func(c *Client, o SearchOptions) error { _, err := c.SearchSeries(ctx, o); return err }
	tests := []struct {
		name string
		call func(*Client, SearchOptions) error
		opts SearchOptions
		path string
		want map[string]any
	}{
		{"newest studies first by default", surveys, SearchOptions{}, "surveys",
			map[string]any{"sort": "datePublished:desc"}},
		{"query sorts by relevance", surveys, SearchOptions{Query: ` "índice de confianza" `}, "surveys",
			map[string]any{"search": `"índice de confianza"`}},
		{"until covers the whole day and skips placeholders", surveys, SearchOptions{Until: "2024-12-31", Sort: "code"}, "surveys",
			map[string]any{"sort": "code:asc", "filter": "datePublished ge 1963-01-01T00:00:00Z and datePublished lt 2025-01-01T00:00:00Z"}},
		{"all question filters", questions, SearchOptions{Since: "2024-02-29", Category: "8000001", Survey: "3544"}, "questions",
			map[string]any{"sort": "code:asc", "filter": "datePublished ge 2024-02-29T00:00:00Z and taxonomies eq '8000001' and startswith(code,'3544/')"}},
		{"series by title", series, SearchOptions{Sort: "title:desc"}, "series",
			map[string]any{"sort": "title:desc"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != apiPrefix+"/"+tt.path+"/search" || r.URL.RawQuery != "" {
					t.Errorf("request = %s %s", r.Method, r.URL)
				}
				var got map[string]any
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Error(err)
				}
				tt.want["page"], tt.want["pageSize"] = 2.0, 50.0
				if !reflect.DeepEqual(got, tt.want) {
					t.Errorf("body = %v, want %v", got, tt.want)
				}
				_, _ = io.WriteString(w, `{"totalCount":0,"page":2,"`+tt.path+`":[]}`)
			})
			tt.opts.Page, tt.opts.PageSize = 2, 50
			if err := tt.call(c, tt.opts); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestInvalidCriteriaMakeNoRequest(t *testing.T) {
	c, hits := newTestClient(t, reply(200, emptySurveys))
	ctx := context.Background()
	search := func(edit func(*SearchOptions)) func() error {
		return func() error {
			o := firstPage
			edit(&o)
			_, err := c.SearchSurveys(ctx, o)
			return err
		}
	}
	tests := map[string]func() error{
		"page size zero":      search(func(o *SearchOptions) { o.PageSize = 0 }),
		"page size over 100":  search(func(o *SearchOptions) { o.PageSize = 101 }),
		"page zero":           search(func(o *SearchOptions) { o.Page = 0 }),
		"page beyond window":  search(func(o *SearchOptions) { o.Page = 501 }),
		"blank query":         search(func(o *SearchOptions) { o.Query = "  " }),
		"punctuation query":   search(func(o *SearchOptions) { o.Query = "-- !" }),
		"BiDi query":          search(func(o *SearchOptions) { o.Query = "a\u202eb" }),
		"invalid UTF-8 query": search(func(o *SearchOptions) { o.Query = "a\xff" }),
		"long query":          search(func(o *SearchOptions) { o.Query = strings.Repeat("ñ", MaxTextLen+1) }),
		"open quote":          search(func(o *SearchOptions) { o.Query = `"vivienda` }),
		"open parenthesis":    search(func(o *SearchOptions) { o.Query = "(rey OR reina" }),
		"stray parenthesis":   search(func(o *SearchOptions) { o.Query = "rey) (reina" }),
		"dangling operator":   search(func(o *SearchOptions) { o.Query = "vivienda AND" }),
		"trailing backslash":  search(func(o *SearchOptions) { o.Query = `vivienda\` }),
		"unknown sort":        search(func(o *SearchOptions) { o.Sort = "publishDate" }),
		"unknown direction":   search(func(o *SearchOptions) { o.Sort = "code:up" }),
		"injected sort":       search(func(o *SearchOptions) { o.Sort = "code:asc,title:asc" }),
		"impossible date":     search(func(o *SearchOptions) { o.Since = "2024-02-30" }),
		"short date":          search(func(o *SearchOptions) { o.Until = "2024-1-1" }),
		"date before CIS":     search(func(o *SearchOptions) { o.Until = "1900-01-01" }),
		"reversed dates":      search(func(o *SearchOptions) { o.Since, o.Until = "2024-02-01", "2024-01-31" }),
		"injected category":   search(func(o *SearchOptions) { o.Category = "1' or 1 eq 1" }),
		"survey for studies":  search(func(o *SearchOptions) { o.Survey = "3544" }),
		"dates for series": func() error {
			_, err := c.SearchSeries(ctx, SearchOptions{Page: 1, PageSize: 1, Since: "2024-01-01"})
			return err
		},
		"injected survey": func() error {
			_, err := c.SearchQuestions(ctx, SearchOptions{Page: 1, PageSize: 1, Survey: "1') or ('"})
			return err
		},
		"survey traversal":      func() error { _, err := c.GetSurvey(ctx, ".."); return err },
		"question without text": func() error { _, err := c.GetQuestion(ctx, "2135/0"); return err },
		"question traversal":    func() error { _, err := c.GetQuestion(ctx, "2135/../0055"); return err },
		"empty series":          func() error { _, err := c.GetSeries(ctx, ""); return err },
		"unknown vocabulary":    func() error { _, err := c.Taxonomies(ctx, "nope", ""); return err },
		"contains alone":        func() error { _, err := c.Taxonomies(ctx, "", "madrid"); return err },
		"blank contains":        func() error { _, err := c.Taxonomies(ctx, "scope", " "); return err },
	}
	for name, call := range tests {
		t.Run(name, func(t *testing.T) {
			var ve *ValidationError
			if err := call(); !errors.As(err, &ve) {
				t.Fatalf("err = %v, want a validation error", err)
			}
		})
	}
	if hits.Load() != 0 {
		t.Errorf("%d requests, want 0", hits.Load())
	}
}

func TestImplicitORNote(t *testing.T) {
	for query, want := range map[string]bool{
		"vivienda":                  false,
		"vivienda alquiler":         true,
		`"intención de voto"`:       false,
		`"intención de voto" joven`: true,
		"+vivienda +alquiler":       false,
		"+vivienda alquiler":        false,
		"barómetro -enero":          false,
		"vivienda AND alquiler":     false,
		"rey OR reina":              false,
		"vivienda NOT alquiler":     false,
		"(rey reina)":               true,
	} {
		if got := usesImplicitOR(query); got != want {
			t.Errorf("usesImplicitOR(%q) = %v, want %v", query, got, want)
		}
	}
}

func rows(n int) string {
	list := make([]string, n)
	for i := range list {
		list[i] = fmt.Sprintf(`{"code":"%d","title":"t","datePublished":"2024-01-01T00:00:00Z","score":2.0}`, i+1)
	}
	return "[" + strings.Join(list, ",") + "]"
}

func TestPaging(t *testing.T) {
	tests := []struct {
		name           string
		page, size     int
		body           string
		returned       int
		hasMore        bool
		totalPages     int64
		note, errorHas string
	}{
		{name: "middle page", page: 2, size: 2, body: `{"totalCount":5,"page":2,"surveys":` + rows(2) + `}`, returned: 2, hasMore: true, totalPages: 3},
		{name: "last partial page", page: 3, size: 2, body: `{"totalCount":5,"page":3,"surveys":` + rows(1) + `}`, returned: 1, totalPages: 3},
		{name: "past the end repeats the last rows", page: 4, size: 2, body: `{"totalCount":5,"page":4,"surveys":` + rows(2) + `}`, totalPages: 3, note: "past the last one"},
		{name: "last reachable page", page: 100, size: 100, body: `{"totalCount":176738,"page":100,"surveys":` + rows(100) + `}`, returned: 100, totalPages: 1768, note: "first 10000 of 176738"},
		{name: "page cut by the window", page: 3334, size: 3, body: `{"totalCount":176738,"page":3334,"surveys":` + rows(1) + `}`, returned: 1, totalPages: 58913, note: "first 10000"},
		{name: "missing rows are reported", page: 1, size: 3, body: `{"totalCount":9,"page":1,"surveys":` + rows(1) + `}`, returned: 1, hasMore: true, totalPages: 3, note: "1 of the 3 rows"},
		{name: "too many rows", page: 1, size: 2, body: `{"totalCount":9,"page":1,"surveys":` + rows(3) + `}`, errorHas: "3 rows"},
		{name: "rows without matches", page: 1, size: 2, body: `{"totalCount":0,"page":1,"surveys":` + rows(1) + `}`, errorHas: "zero totalCount"},
		{name: "missing total", page: 1, size: 2, body: `{"page":1,"surveys":[]}`, errorHas: "totalCount"},
		{name: "another page", page: 2, size: 2, body: `{"totalCount":9,"page":1,"surveys":` + rows(2) + `}`, errorHas: "another page"},
		{name: "missing list", page: 1, size: 2, body: `{"totalCount":0,"page":1}`, errorHas: "missing surveys list"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestClient(t, reply(200, tt.body))
			res, err := c.SearchSurveys(context.Background(), SearchOptions{Page: tt.page, PageSize: tt.size})
			if tt.errorHas != "" {
				var ue *UpstreamError
				if !errors.As(err, &ue) || !strings.Contains(ue.Message, tt.errorHas) {
					t.Fatalf("err = %v, want %q", err, tt.errorHas)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.Returned != tt.returned || len(res.Surveys) != tt.returned || res.HasMore != tt.hasMore || res.TotalPages != tt.totalPages {
				t.Errorf("paging = %+v with %d rows", res.Paging, len(res.Surveys))
			}
			if notes := strings.Join(res.Notes, "\n"); (tt.note == "") != (notes == "") || !strings.Contains(notes, tt.note) {
				t.Errorf("notes = %q, want %q", notes, tt.note)
			}
			for _, s := range res.Surveys {
				if s.Score != nil {
					t.Error("a score without a query is meaningless and must be dropped")
				}
			}
		})
	}
}

func TestEmptyResultForSpecialSyntaxIsExplained(t *testing.T) {
	c, _ := newTestClient(t, reply(200, emptySurveys))
	for query, want := range map[string]bool{"title:vivienda": true, "zzqqxx": false} {
		res, err := c.SearchSurveys(context.Background(), SearchOptions{Query: query, Page: 1, PageSize: 20})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(strings.Join(res.Notes, ""), noteUnparsed); got != want {
			t.Errorf("query %q: notes = %q", query, res.Notes)
		}
	}
}

func TestMalformedResponsesAreRejected(t *testing.T) {
	for name, body := range map[string]string{
		"empty":              "",
		"HTML":               "<html></html>",
		"duplicate key":      `{"totalCount":0,"totalCount":1,"page":1,"surveys":[]}`,
		"case-variant key":   `{"totalCount":0,"TotalCount":1,"page":1,"surveys":[]}`,
		"unpaired surrogate": `{"totalCount":1,"page":1,"surveys":[{"code":"1","title":"\ud800"}]}`,
		"wrong type":         `{"totalCount":"0","page":1,"surveys":[]}`,
		"row without code":   `{"totalCount":1,"page":1,"surveys":[{"title":"x"}]}`,
		"trailing data":      emptySurveys + "{}",
		"invalid UTF-8":      "{\"totalCount\":1,\"page\":1,\"surveys\":[{\"code\":\"1\",\"title\":\"\xe1\"}]}",
	} {
		t.Run(name, func(t *testing.T) {
			c, hits := newTestClient(t, reply(200, body))
			_, err := c.SearchSurveys(context.Background(), firstPage)
			var ue *UpstreamError
			if !errors.As(err, &ue) || hits.Load() != 1 {
				t.Fatalf("err = %v, requests = %d", err, hits.Load())
			}
		})
	}
}

func TestBadRequestReasonIsReported(t *testing.T) {
	c, _ := newTestClient(t, reply(400, `{"error":"Unable to sort by property: x at https://internal.example/a","upstream":400}`))
	_, err := c.SearchSurveys(context.Background(), firstPage)
	if err == nil || !strings.Contains(err.Error(), "Unable to sort") || strings.Contains(err.Error(), "internal.example") {
		t.Fatalf("err = %v", err)
	}
}

func TestTaxonomies(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == apiPrefix+"/taxonomies" {
			_, _ = io.WriteString(w, `{"vocabularies":[{"code":"scope","name":"Ámbito"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"code":"scope","name":"Ámbito","categories":[
			{"code":"1","name":"AUTONÓMICO","categories":[{"code":"2","name":"Málaga \r(pro.)"}]},{"code":"3","name":"Nacional"}]}`)
	})
	ctx := context.Background()
	list, err := c.Taxonomies(ctx, "", "")
	if err != nil || len(list.Vocabularies) != 1 || list.Categories != nil {
		t.Fatalf("vocabularies = %+v, err = %v", list, err)
	}
	all, err := c.Taxonomies(ctx, "SCOPE", "")
	if err != nil {
		t.Fatal(err)
	}
	want := []Category{{"1", "AUTONÓMICO", "", 1}, {"2", "Málaga (pro.)", "1", 2}, {"3", "Nacional", "", 1}}
	if !reflect.DeepEqual(all.Categories, want) || all.TotalCount != 3 {
		t.Errorf("categories = %+v", all.Categories)
	}
	some, err := c.Taxonomies(ctx, "scope", "malaga")
	if err != nil || some.Returned != 1 || some.TotalCount != 3 || some.Categories[0].Code != "2" {
		t.Errorf("filtered = %+v, err = %v", some, err)
	}
	if _, err := c.Taxonomies(ctx, "sex", ""); err == nil {
		t.Error("an answer about another vocabulary must fail")
	}
}
