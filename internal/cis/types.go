// Package cis is a strictly read-only client for the open data catalogue API of Spain's
// Centro de Investigaciones Sociológicas (CIS): studies, survey questions, time series, and
// taxonomies. The API publishes metadata only, never percentages or microdata.
package cis

const (
	// DefaultBaseURL is the official CIS origin.
	DefaultBaseURL = "https://www.cis.es"
	// DocsURL is the human-facing documentation of the API.
	DocsURL = "https://www.cis.es/o/opendata/docs?lang=es"
	// LegalNoticeURL is the CIS legal notice governing reuse.
	LegalNoticeURL = "https://www.cis.es/en/legal-notice"
	// AttributionText is the citation the CIS legal notice asks reusers to include.
	AttributionText = "Origen de los datos: Centro de Investigaciones Sociológicas"

	// DefaultPageSize is the number of rows per page when none is requested.
	DefaultPageSize = 20
	// MaxPageSize is the largest page the API accepts.
	MaxPageSize = 100
	// MaxReachable is the number of leading matches the API can page through.
	MaxReachable = 10_000
	// MaxTextLen bounds free-text arguments in runes.
	MaxTextLen = 256
)

// ValidationError reports invalid input or configuration (CLI exit code 2).
type ValidationError struct{ Message string }

func (e *ValidationError) Error() string { return e.Message }

// NotFoundError reports a survey, question, or series code CIS does not know (CLI exit code 3).
type NotFoundError struct{ Message string }

func (e *NotFoundError) Error() string { return e.Message }

// UpstreamError reports an upstream, network, or response-shape failure (CLI exit code 1).
type UpstreamError struct {
	StatusCode int
	RetryAfter string
	Blocked    bool
	Message    string

	// recordMissing is true when a 404 carried the API's own NOT_FOUND body, as opposed to a
	// 404 from a moved endpoint or an intermediary.
	recordMissing bool
}

func (e *UpstreamError) Error() string { return e.Message }

// Source describes provenance, reuse terms, and the scope of the data.
type Source struct {
	Provider    string `json:"provider"`
	URL         string `json:"url"`
	LegalNotice string `json:"legal_notice"`
	Attribution string `json:"attribution"`
	LastUpdate  string `json:"last_update"`
	Scope       string `json:"scope"`
}

// DefaultSource returns the provenance block included in every result.
func DefaultSource() Source {
	return Source{
		Provider:    "CIS — Centro de Investigaciones Sociológicas",
		URL:         DocsURL,
		LegalNotice: LegalNoticeURL,
		Attribution: AttributionText,
		LastUpdate:  "The API publishes no catalogue-level update date: cite each record's own dates and retrieved_at.",
		Scope:       "Catalogue metadata only: no percentages, results, or microdata.",
	}
}

// Meta is the provenance and quality information shared by every result.
type Meta struct {
	Notes            []string `json:"notes,omitempty"`
	Source           Source   `json:"source"`
	RetrievedAt      string   `json:"retrieved_at"`
	LoopbackOverride bool     `json:"loopback_override"`
}

// Criteria echoes the validated search criteria.
type Criteria struct {
	Query    string `json:"query,omitempty"`
	Since    string `json:"since,omitempty"`
	Until    string `json:"until,omitempty"`
	Category string `json:"category,omitempty"`
	Survey   string `json:"survey,omitempty"`
	Sort     string `json:"sort"`
}

// Paging describes one page of results. TotalPages counts every match; HasMore is true only
// when the next page can be retrieved.
type Paging struct {
	TotalCount int64 `json:"total_count"`
	TotalPages int64 `json:"total_pages"`
	Page       int   `json:"page"`
	PageSize   int   `json:"page_size"`
	Returned   int   `json:"returned"`
	HasMore    bool  `json:"has_more"`
}

// Ref names a related record.
type Ref struct {
	Code  string `json:"code"`
	Title string `json:"title"`
}

// Publication is a printed work derived from a study.
type Publication struct {
	Title      string            `json:"title,omitempty"`
	Collection string            `json:"collection,omitempty"`
	Number     string            `json:"number,omitempty"`
	Pages      string            `json:"pages,omitempty"`
	Remarks    string            `json:"remarks,omitempty"`
	Other      map[string]string `json:"other,omitempty"`
	// Raw holds the published text when it is not the usual JSON-encoded object.
	Raw string `json:"raw,omitempty"`
}

// Document describes a file attached to a study. The client never downloads it.
type Document struct {
	Name        string  `json:"name"`
	Description string  `json:"description,omitempty"`
	MimeType    string  `json:"mime_type,omitempty"`
	SizeBytes   *int64  `json:"size_bytes,omitempty"`
	Version     string  `json:"version,omitempty"`
	UpdatedAt   *string `json:"updated_at,omitempty"`
	URL         string  `json:"url,omitempty"`
}

// Survey is one normalized CIS study. DatePublished is nil when CIS stores a placeholder.
type Survey struct {
	Code           string        `json:"code"`
	Title          string        `json:"title"`
	Summary        string        `json:"summary,omitempty"`
	DatePublished  *string       `json:"date_published"`
	DatePreview    *string       `json:"date_preview,omitempty"`
	DateCreated    *string       `json:"date_created,omitempty"`
	Methodology    string        `json:"methodology,omitempty"`
	Country        string        `json:"country,omitempty"`
	SampleSize     *int64        `json:"sample_size,omitempty"`
	SampleMinAge   *int64        `json:"sample_min_age,omitempty"`
	SampleMaxAge   *int64        `json:"sample_max_age,omitempty"`
	NoMaxAge       bool          `json:"no_max_age,omitempty"`
	Authors        []string      `json:"authors,omitempty"`
	CommissionedBy []string      `json:"commissioned_by,omitempty"`
	Collections    []string      `json:"collections,omitempty"`
	SubjectIndexes []string      `json:"subject_indexes,omitempty"`
	Publications   []Publication `json:"publications,omitempty"`
	ExternalURLs   []string      `json:"external_urls,omitempty"`
	Documents      []Document    `json:"documents,omitempty"`
	Series         []Ref         `json:"series,omitempty"`
	URL            string        `json:"url,omitempty"`
	Score          *float64      `json:"score,omitempty"`
}

// Question is one normalized survey question.
type Question struct {
	Code       string   `json:"code"`
	SurveyCode string   `json:"survey_code"`
	Title      string   `json:"title"`
	Text       string   `json:"text,omitempty"`
	Survey     *Survey  `json:"survey,omitempty"`
	Score      *float64 `json:"score,omitempty"`
}

// Series is one normalized time series.
type Series struct {
	Code      string   `json:"code"`
	Title     string   `json:"title"`
	Summary   string   `json:"summary,omitempty"`
	Question  string   `json:"question,omitempty"`
	Sample    string   `json:"sample,omitempty"`
	Note      string   `json:"note,omitempty"`
	Points    *int64   `json:"points,omitempty"`
	DateStart *string  `json:"date_start,omitempty"`
	DateEnd   *string  `json:"date_end,omitempty"`
	Stages    []string `json:"stages,omitempty"`
	URL       string   `json:"url,omitempty"`
	Score     *float64 `json:"score,omitempty"`
}

// SurveysResult is one page of studies.
type SurveysResult struct {
	Criteria Criteria `json:"criteria"`
	Paging
	Surveys []Survey `json:"surveys"`
	Meta
}

// QuestionsResult is one page of questions.
type QuestionsResult struct {
	Criteria Criteria `json:"criteria"`
	Paging
	Questions []Question `json:"questions"`
	Meta
}

// SeriesResult is one page of time series.
type SeriesResult struct {
	Criteria Criteria `json:"criteria"`
	Paging
	Series []Series `json:"series"`
	Meta
}

// SurveyResult holds one study.
type SurveyResult struct {
	Survey Survey `json:"survey"`
	Meta
}

// QuestionResult holds one question.
type QuestionResult struct {
	Question Question `json:"question"`
	Meta
}

// SeriesDetailResult holds one time series.
type SeriesDetailResult struct {
	Series Series `json:"series"`
	Meta
}

// Vocabulary names one classification used by the catalogue.
type Vocabulary struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// Category is one vocabulary entry. The upstream tree is flattened in depth-first order;
// Level is 1 for top-level categories.
type Category struct {
	Code       string `json:"code"`
	Name       string `json:"name"`
	ParentCode string `json:"parent_code,omitempty"`
	Level      int    `json:"level"`
}

// TaxonomiesResult lists the vocabularies, or the categories of one of them.
type TaxonomiesResult struct {
	Vocabularies []Vocabulary `json:"vocabularies,omitzero"`
	Vocabulary   *Vocabulary  `json:"vocabulary,omitempty"`
	Contains     string       `json:"contains,omitempty"`
	TotalCount   int          `json:"total_count"`
	Returned     int          `json:"returned"`
	Categories   []Category   `json:"categories,omitzero"`
	Meta
}
