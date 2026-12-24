package cli

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/AbrahamCete/cis-cli/internal/cis"
	"github.com/AbrahamCete/cis-cli/internal/safe"
)

const maxHumanTextRunes = 300

// printer builds sanitized human-readable output. Every string argument passes through
// safe.Text, so no caller can forget it.
type printer struct{ buf bytes.Buffer }

func (p *printer) linef(format string, args ...any) {
	for i, a := range args {
		if s, ok := a.(string); ok {
			args[i] = safe.Text(s)
		}
	}
	fmt.Fprintf(&p.buf, format+"\n", args...)
}

// field prints a labeled value and skips empty ones.
func (p *printer) field(label, value string) {
	if value != "" {
		p.linef("  %s: %s", label, value)
	}
}

func (p *printer) meta(m cis.Meta) {
	for _, n := range m.Notes {
		p.linef("Note: %s", n)
	}
	if m.LoopbackOverride {
		p.linef("Note: using the local loopback override (CIS_BASE_URL), not the official CIS site.")
	}
	p.linef("Source: %s — %s", m.Source.Provider, m.Source.URL)
	p.linef("%s", m.Source.Attribution)
	p.linef("Legal notice: %s", m.Source.LegalNotice)
	p.linef("Retrieved at: %s. %s", m.RetrievedAt, m.Source.LastUpdate)
	p.linef("%s", m.Source.Scope)
}

func (p *printer) paging(kind string, c cis.Criteria, pg cis.Paging) {
	p.linef("CIS %s: %d of %d matches (page %d of %d, sorted by %s, has_more=%t)",
		kind, pg.Returned, pg.TotalCount, pg.Page, pg.TotalPages, c.Sort, pg.HasMore)
}

// day shortens an RFC3339 instant to its calendar date.
func day(d *string) string {
	if d == nil {
		return "date unknown"
	}
	date, _, _ := strings.Cut(*d, "T")
	return date
}

func optDay(d *string) string {
	if d == nil {
		return ""
	}
	return day(d)
}

func optInt(n *int64) string {
	if n == nil {
		return ""
	}
	return fmt.Sprint(*n)
}

func ages(s cis.Survey) string {
	switch {
	case s.SampleMinAge != nil && s.SampleMaxAge != nil:
		return fmt.Sprintf("%d to %d", *s.SampleMinAge, *s.SampleMaxAge)
	case s.SampleMinAge != nil && s.NoMaxAge:
		return fmt.Sprintf("%d and over", *s.SampleMinAge)
	case s.SampleMinAge != nil:
		return fmt.Sprintf("from %d", *s.SampleMinAge)
	case s.SampleMaxAge != nil:
		return fmt.Sprintf("up to %d", *s.SampleMaxAge)
	}
	return ""
}

func (p *printer) surveys(r *cis.SurveysResult) {
	p.paging("studies", r.Criteria, r.Paging)
	for _, s := range r.Surveys {
		p.linef("%s  %s  %s", s.Code, day(s.DatePublished), s.Title)
		p.field("Sample size", optInt(s.SampleSize))
		p.field("URL", s.URL)
	}
	p.meta(r.Meta)
}

func (p *printer) survey(r *cis.SurveyResult) {
	s := r.Survey
	p.linef("Study %s — %s", s.Code, s.Title)
	p.field("Published", day(s.DatePublished))
	p.field("Preview", optDay(s.DatePreview))
	p.field("Methodology", s.Methodology)
	p.field("Country", s.Country)
	p.field("Sample size", optInt(s.SampleSize))
	p.field("Ages", ages(s))
	p.field("Summary", s.Summary)
	p.field("Authors", strings.Join(s.Authors, "; "))
	p.field("Commissioned by", strings.Join(s.CommissionedBy, "; "))
	p.field("Collections", strings.Join(s.Collections, "; "))
	p.field("Subjects", strings.Join(s.SubjectIndexes, "; "))
	p.field("External links", strings.Join(s.ExternalURLs, " "))
	p.field("URL", s.URL)
	if len(s.Documents) > 0 {
		p.linef("Documents (%d, links only):", len(s.Documents))
		for _, d := range s.Documents {
			p.linef("  - %s [%s, updated %s] %s", d.Name, d.MimeType, day(d.UpdatedAt), d.URL)
		}
	}
	if len(s.Publications) > 0 {
		p.linef("Publications (%d):", len(s.Publications))
		for _, pub := range s.Publications {
			p.linef("  - %s", strings.TrimSpace(pub.Title+pub.Raw+" "+strings.TrimSpace(pub.Collection+" "+pub.Number)))
		}
	}
	if len(s.Series) > 0 {
		p.linef("Time series (%d):", len(s.Series))
		for _, sr := range s.Series {
			p.linef("  - %s  %s", sr.Code, sr.Title)
		}
	}
	p.meta(r.Meta)
}

func (p *printer) questions(r *cis.QuestionsResult) {
	p.paging("questions", r.Criteria, r.Paging)
	for _, q := range r.Questions {
		p.linef("%s  %s", q.Code, q.Title)
		p.field("Text", safe.Truncate(q.Text, maxHumanTextRunes))
	}
	p.meta(r.Meta)
}

func (p *printer) question(r *cis.QuestionResult) {
	q := r.Question
	p.linef("Question %s — %s", q.Code, q.Title)
	p.field("Text", q.Text)
	if q.Survey != nil {
		p.linef("  Study: %s  %s  %s", q.Survey.Code, day(q.Survey.DatePublished), q.Survey.Title)
	}
	p.meta(r.Meta)
}

func (p *printer) seriesList(r *cis.SeriesResult) {
	p.paging("time series", r.Criteria, r.Paging)
	for _, s := range r.Series {
		p.linef("%s  %s", s.Code, s.Title)
		p.field("Period", period(s))
		p.field("URL", s.URL)
	}
	p.meta(r.Meta)
}

func period(s cis.Series) string {
	text := day(s.DateStart) + " to " + day(s.DateEnd)
	if s.Points != nil {
		text += fmt.Sprintf(" (%d data points)", *s.Points)
	}
	return text
}

func (p *printer) series(r *cis.SeriesDetailResult) {
	s := r.Series
	p.linef("Time series %s — %s", s.Code, s.Title)
	p.field("Period", period(s))
	p.field("Question", s.Question)
	p.field("Sample", s.Sample)
	p.field("Summary", s.Summary)
	p.field("Note", s.Note)
	p.field("Stages", strings.Join(s.Stages, "; "))
	p.field("URL", s.URL)
	p.meta(r.Meta)
}

func (p *printer) taxonomies(r *cis.TaxonomiesResult) {
	if r.Vocabulary == nil {
		p.linef("CIS vocabularies (%d):", r.Returned)
		for _, v := range r.Vocabularies {
			p.linef("  %s — %s", v.Code, v.Name)
		}
	} else {
		p.linef("%s — %s: %d of %d categories", r.Vocabulary.Code, r.Vocabulary.Name, r.Returned, r.TotalCount)
		for _, c := range r.Categories {
			p.linef("%s%s  %s", strings.Repeat("  ", c.Level), c.Code, c.Name)
		}
	}
	p.meta(r.Meta)
}
