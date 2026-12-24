package cis

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/AbrahamCete/cis-cli/internal/jsonstrict"
)

const (
	// ageSentinel is the documented upstream value for "no upper age limit". As a minimum age it
	// cannot be real, so it marks unknown ages.
	ageSentinel = 999

	// maxCategories bounds one taxonomy. The largest real one has about 5,500 categories.
	maxCategories = 50_000

	noteUndated  = "date_published is null where CIS stores a 1900 placeholder instead of a real publication date."
	noteBadDate  = "Some dates could not be read and were omitted."
	noteRawPubl  = "Some publications are not in the usual format and are reported as raw text."
	noteUnparsed = `CIS also returns zero results for queries it cannot interpret, including most field:value searches (code:3544 does work); try plain words or an exact "phrase".`

	noteUndatedExcluded = "Date filters exclude the many older studies whose publication date CIS does not publish."
	noteQuestionDates   = "For questions, date filters and datePublished sorting use the date CIS created the study's record, not the study's publication date."
	noteNoSample        = "Sample size and ages are omitted where CIS stores 0/0/0, which appears to mean that they were not recorded."
)

type rawPage struct {
	TotalCount *int64            `json:"totalCount"`
	Page       *int64            `json:"page"`
	Surveys    []json.RawMessage `json:"surveys"`
	Questions  []json.RawMessage `json:"questions"`
	Series     []json.RawMessage `json:"series"`
}

type rawDocument struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	MimeType    string `json:"mimeType"`
	Size        *int64 `json:"size"`
	Version     string `json:"version"`
	UpdatedAt   string `json:"updatedAt"`
	DownloadURL string `json:"downloadURL"`
}

type rawSurvey struct {
	Code           string        `json:"code"`
	Title          string        `json:"title"`
	Summary        string        `json:"summary"`
	DatePublished  string        `json:"datePublished"`
	DatePreview    string        `json:"datePreview"`
	DateBdeCreated string        `json:"dateBdeCreated"`
	Methodology    string        `json:"methodology"`
	Country        string        `json:"country"`
	SampleSize     *int64        `json:"sampleSize"`
	SampleMinAge   *int64        `json:"sampleMinAge"`
	SampleMaxAge   *int64        `json:"sampleMaxAge"`
	Authors        []string      `json:"authors"`
	Orders         []string      `json:"orders"`
	Collections    []string      `json:"collections"`
	SubjectIndexes []string      `json:"subjectIndexes"`
	Publications   []string      `json:"publications"`
	ExternalURL    string        `json:"externalURL"`
	Documents      []rawDocument `json:"documents"`
	Series         []rawSeries   `json:"series"`
	SurveyURL      string        `json:"surveyURL"`
	Score          *float64      `json:"score"`
}

type rawQuestion struct {
	Code   string     `json:"code"`
	Title  string     `json:"title"`
	Text   string     `json:"text"`
	Survey *rawSurvey `json:"survey"`
	Score  *float64   `json:"score"`
}

type rawSeries struct {
	Code      string   `json:"code"`
	Title     string   `json:"title"`
	Summary   string   `json:"summary"`
	Question  string   `json:"question"`
	Sample    string   `json:"sample"`
	Note      string   `json:"note"`
	Points    *int64   `json:"points"`
	DateStart string   `json:"dateStart"`
	DateEnd   string   `json:"dateEnd"`
	Stages    []string `json:"stages"`
	SeriesURL string   `json:"seriesURL"`
	Score     *float64 `json:"score"`
}

type rawCategory struct {
	Code       string        `json:"code"`
	Name       string        `json:"name"`
	Categories []rawCategory `json:"categories"`
}

type rawVocabularies struct {
	Vocabularies []rawCategory `json:"vocabularies"`
}

// decodeStrict validates the whole document before decoding it.
func decodeStrict(raw []byte, dst any) error {
	if err := jsonstrict.Validate(raw, jsonstrict.UpstreamLimits()); err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

// decodeTaxonomy decodes a taxonomy response. Its limits are sized for maxCategories entries of
// four members each, so that a dense hostile body is rejected before it is expanded in memory.
func decodeTaxonomy(raw []byte, dst any) error {
	lim := jsonstrict.UpstreamLimits()
	lim.MaxTotalMembers = 4*maxCategories + 16
	lim.MaxTotalTokens = 9*maxCategories + 32
	if err := jsonstrict.Validate(raw, lim); err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

// noteSet collects notes once each, in order.
type noteSet []string

func (n *noteSet) add(note string) {
	for _, have := range *n {
		if have == note {
			return
		}
	}
	*n = append(*n, note)
}

// line collapses the stray line breaks CIS leaves inside names and titles.
func line(s string) string { return strings.Join(strings.Fields(s), " ") }

func lines(in []string) []string {
	var out []string
	for _, s := range in {
		if s = line(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// date returns the instant as published, or nil when it is absent or unreadable.
func date(raw string, notes *noteSet) (*string, time.Time) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, time.Time{}
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		notes.add(noteBadDate)
		return nil, time.Time{}
	}
	return &raw, t
}

func dateOnly(raw string, notes *noteSet) *string {
	d, _ := date(raw, notes)
	return d
}

// externalURLs reads externalURL, which is either plain text or a JSON-encoded list ("[]").
func externalURLs(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var list []string
	if strings.HasPrefix(raw, "[") && decodeStrict([]byte(raw), &list) == nil {
		return lines(list)
	}
	return []string{raw}
}

// publication decodes one JSON-encoded publication string.
func publication(raw string, notes *noteSet) Publication {
	var fields map[string]string
	if err := decodeStrict([]byte(raw), &fields); err != nil || len(fields) == 0 {
		notes.add(noteRawPubl)
		return Publication{Raw: raw}
	}
	var p Publication
	for key, val := range fields {
		val = line(val)
		switch key {
		case "petitulo":
			p.Title = val
		case "pudescripcion":
			p.Collection = val
		case "penumero":
			p.Number = val
		case "pepags":
			p.Pages = val
		case "penotas":
			p.Remarks = val
		default:
			if val != "" {
				if p.Other == nil {
					p.Other = map[string]string{}
				}
				p.Other[key] = val
			}
		}
	}
	return p
}

func (r *rawSurvey) normalize(notes *noteSet) (Survey, error) {
	s := Survey{
		Code:           strings.TrimSpace(r.Code),
		Title:          line(r.Title),
		Summary:        strings.TrimSpace(r.Summary),
		DatePreview:    dateOnly(r.DatePreview, notes),
		DateCreated:    dateOnly(r.DateBdeCreated, notes),
		Methodology:    line(r.Methodology),
		Country:        line(r.Country),
		SampleSize:     r.SampleSize,
		SampleMinAge:   r.SampleMinAge,
		SampleMaxAge:   r.SampleMaxAge,
		Authors:        lines(r.Authors),
		CommissionedBy: lines(r.Orders),
		Collections:    lines(r.Collections),
		SubjectIndexes: lines(r.SubjectIndexes),
		ExternalURLs:   externalURLs(r.ExternalURL),
		URL:            strings.TrimSpace(r.SurveyURL),
		Score:          r.Score,
	}
	if s.Code == "" {
		return s, errors.New("survey without a code")
	}
	if d, t := date(r.DatePublished, notes); d != nil {
		if t.Before(catalogueStart) {
			notes.add(noteUndated)
		} else {
			s.DatePublished = d
		}
	}
	is := func(v *int64, want int64) bool { return v != nil && *v == want }
	switch {
	case is(r.SampleMinAge, ageSentinel):
		s.SampleMinAge, s.SampleMaxAge = nil, nil
	case is(r.SampleSize, 0) && is(r.SampleMinAge, 0) && is(r.SampleMaxAge, 0):
		s.SampleSize, s.SampleMinAge, s.SampleMaxAge = nil, nil, nil
		notes.add(noteNoSample)
	case is(r.SampleMaxAge, ageSentinel):
		s.SampleMaxAge, s.NoMaxAge = nil, true
	}
	for _, p := range r.Publications {
		s.Publications = append(s.Publications, publication(p, notes))
	}
	for _, d := range r.Documents {
		s.Documents = append(s.Documents, Document{
			Name:        line(d.Name),
			Description: line(d.Description),
			MimeType:    line(d.MimeType),
			SizeBytes:   d.Size,
			Version:     line(d.Version),
			UpdatedAt:   dateOnly(d.UpdatedAt, notes),
			URL:         strings.TrimSpace(d.DownloadURL),
		})
	}
	for _, sr := range r.Series {
		s.Series = append(s.Series, Ref{Code: strings.TrimSpace(sr.Code), Title: line(sr.Title)})
	}
	return s, nil
}

func (r *rawQuestion) normalize(notes *noteSet) (Question, error) {
	q := Question{
		Code:  strings.TrimSpace(r.Code),
		Title: line(r.Title),
		Text:  strings.TrimSpace(r.Text),
		Score: r.Score,
	}
	if q.Code == "" {
		return q, errors.New("question without a code")
	}
	q.SurveyCode, _, _ = strings.Cut(q.Code, "/")
	if r.Survey != nil {
		s, err := r.Survey.normalize(notes)
		if err != nil {
			return q, err
		}
		s.Score = nil
		q.Survey = &s
	}
	return q, nil
}

func (r *rawSeries) normalize(notes *noteSet) (Series, error) {
	s := Series{
		Code:      strings.TrimSpace(r.Code),
		Title:     line(r.Title),
		Summary:   strings.TrimSpace(r.Summary),
		Question:  strings.TrimSpace(r.Question),
		Sample:    line(r.Sample),
		Note:      strings.TrimSpace(r.Note),
		Points:    r.Points,
		DateStart: dateOnly(r.DateStart, notes),
		DateEnd:   dateOnly(r.DateEnd, notes),
		Stages:    lines(r.Stages),
		URL:       strings.TrimSpace(r.SeriesURL),
		Score:     r.Score,
	}
	if s.Code == "" {
		return s, errors.New("series without a code")
	}
	return s, nil
}

// flatten appends the category tree to out in depth-first order.
func flatten(out []Category, in []rawCategory, parent string, level int) ([]Category, error) {
	var err error
	for _, c := range in {
		code := strings.TrimSpace(c.Code)
		if code == "" {
			return nil, errors.New("category without a code")
		}
		if len(out) == maxCategories {
			return nil, fmt.Errorf("more than %d categories", maxCategories)
		}
		out = append(out, Category{Code: code, Name: line(c.Name), ParentCode: parent, Level: level})
		if out, err = flatten(out, c.Categories, code, level+1); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// paging checks the page envelope and corrects what CIS misreports. It returns the number of
// rows that belong to the requested page.
func paging(p *searchPlan, raw *rawPage, rows int, notes *noteSet) (Paging, int, error) {
	page, size := p.body.Page, p.body.PageSize
	if raw.TotalCount == nil || *raw.TotalCount < 0 {
		return Paging{}, 0, errors.New("missing totalCount")
	}
	if raw.Page == nil || *raw.Page != int64(page) {
		return Paging{}, 0, errors.New("the response is for another page")
	}
	if rows > size {
		return Paging{}, 0, fmt.Errorf("%d rows for a page of %d", rows, size)
	}
	total := *raw.TotalCount
	offset := int64(page-1) * int64(size)
	reachable := min(total, MaxReachable)
	want := max(0, min(int64(size), reachable-offset))
	switch {
	case total == 0 && rows > 0:
		return Paging{}, 0, errors.New("rows with a zero totalCount")
	case total > 0 && offset >= total:
		// Past the last page CIS repeats the final rows.
		rows = 0
		notes.add("The requested page is past the last one.")
	case int64(rows) > want:
		return Paging{}, 0, fmt.Errorf("%d rows where at most %d can exist", rows, want)
	case int64(rows) < want:
		notes.add(fmt.Sprintf("CIS returned %d of the %d rows expected on this page.", rows, want))
	}
	if total > MaxReachable {
		notes.add(fmt.Sprintf("Only the first %d of %d matches can be paged through; narrow the search to reach the rest.", MaxReachable, total))
	}
	if total == 0 && hasSpecialSyntax(p.criteria.Query) {
		notes.add(noteUnparsed)
	}
	return Paging{
		TotalCount: total,
		TotalPages: (total + int64(size) - 1) / int64(size),
		Page:       page,
		PageSize:   size,
		Returned:   rows,
		HasMore:    offset+int64(size) < reachable,
	}, rows, nil
}
