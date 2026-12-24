package cis

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/AbrahamCete/cis-cli/internal/safe"
)

const dateLayout = "2006-01-02"

// catalogueStart precedes every real publication date: CIS was founded in 1963. Older dates
// (in practice, January 1900) are placeholders for an unknown date.
var catalogueStart = time.Date(1963, 1, 1, 0, 0, 0, 0, time.UTC)

// SearchOptions are the unvalidated criteria of a search.
type SearchOptions struct {
	Query    string
	Since    string
	Until    string
	Category string
	// Survey restricts questions to one study.
	Survey   string
	Sort     string
	Page     int
	PageSize int
}

// Sort fields per resource, limited to those verified against the live API.
var (
	surveySortFields   = []string{"datePublished", "dateBdeCreated", "code", "sampleSize", "title"}
	questionSortFields = []string{"datePublished", "code", "title"}
	seriesSortFields   = []string{"code", "title"}
)

// SurveySortFields lists the accepted sort fields for studies.
func SurveySortFields() []string { return slices.Clone(surveySortFields) }

// QuestionSortFields lists the accepted sort fields for questions.
func QuestionSortFields() []string { return slices.Clone(questionSortFields) }

// SeriesSortFields lists the accepted sort fields for time series.
func SeriesSortFields() []string { return slices.Clone(seriesSortFields) }

// VocabularyCodes lists the vocabularies published by the API.
func VocabularyCodes() []string {
	return []string{"surveyType", "interviewType", "scope", "universe", "subjectIndex",
		"collections", "order", "sex", "descriptors", "series"}
}

func invalid(format string, args ...any) error {
	return &ValidationError{Message: fmt.Sprintf(format, args...)}
}

// validateText checks a free-text argument that the caller did supply.
func validateText(name, val string) (string, error) {
	if !utf8.ValidString(val) {
		return "", invalid("%s must be valid UTF-8", name)
	}
	if safe.HasControlChars(val) {
		return "", invalid("%s must not contain control or formatting characters", name)
	}
	val = strings.TrimSpace(val)
	if utf8.RuneCountInString(val) > MaxTextLen {
		return "", invalid("%s exceeds the maximum length of %d characters", name, MaxTextLen)
	}
	if foldText(val) == "" {
		return "", invalid("%s must contain at least one letter or digit", name)
	}
	return val, nil
}

var unaccent = strings.NewReplacer("á", "a", "à", "a", "ä", "a", "â", "a", "é", "e", "è", "e", "ë", "e", "ê", "e",
	"í", "i", "ì", "i", "ï", "i", "î", "i", "ó", "o", "ò", "o", "ö", "o", "ô", "o",
	"ú", "u", "ù", "u", "ü", "u", "û", "u", "ñ", "n", "ç", "c")

// foldText normalizes text for accent-, case-, and punctuation-insensitive matching.
func foldText(s string) string {
	return strings.Join(strings.FieldsFunc(unaccent.Replace(strings.ToLower(s)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), " ")
}

var (
	reSurveyCode   = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z_-]{0,31}$`)
	reQuestionCode = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z_-]{0,31}/[0-9A-Za-z_-]{1,32}/[0-9A-Za-z_-]{1,32}$`)
	reSeriesCode   = regexp.MustCompile(`^[0-9A-Za-z]{1,16}(\.[0-9A-Za-z_-]{1,16}){0,9}$`)
	reCategoryCode = regexp.MustCompile(`^[0-9]{1,16}$`)
)

func validateCode(re *regexp.Regexp, name, example, raw string) (string, error) {
	code := strings.TrimSpace(raw)
	if safe.HasControlChars(raw) || !re.MatchString(code) {
		return "", invalid("%s must look like %s", name, example)
	}
	return code, nil
}

// ValidateSurveyCode checks a study code such as 3544.
func ValidateSurveyCode(raw string) (string, error) {
	return validateCode(reSurveyCode, "survey code", "3544", raw)
}

// ValidateQuestionCode checks a <survey>/<panel>/<sequence> question code.
func ValidateQuestionCode(raw string) (string, error) {
	return validateCode(reQuestionCode, "question code", "2135/0/0055", raw)
}

// ValidateSeriesCode checks a time series code such as B.2.01.05.004.
func ValidateSeriesCode(raw string) (string, error) {
	return validateCode(reSeriesCode, "series code", "B.2.01.05.004", raw)
}

// ValidateVocabulary returns the canonical spelling of a vocabulary code.
func ValidateVocabulary(raw string) (string, error) {
	for _, v := range VocabularyCodes() {
		if strings.EqualFold(v, strings.TrimSpace(raw)) {
			return v, nil
		}
	}
	return "", invalid("vocabulary must be one of: %s", strings.Join(VocabularyCodes(), ", "))
}

func parseDate(name, raw string) (time.Time, error) {
	d, err := time.Parse(dateLayout, raw)
	if err != nil {
		return d, invalid("%s must be a calendar date in YYYY-MM-DD format", name)
	}
	if d.Before(catalogueStart) {
		return d, invalid("%s must be 1963-01-01 or later; CIS has no earlier studies", name)
	}
	// An upper bound is sent as the next day, which must still have a four-digit year.
	if d.AddDate(0, 0, 1).Year() > 9999 {
		return d, invalid("%s must be 9999-12-30 or earlier", name)
	}
	return d, nil
}

// validateSort returns the sort expression sent upstream, always with an explicit direction.
func validateSort(raw string, fields []string) (string, error) {
	field, dir, hasDir := strings.Cut(raw, ":")
	if !hasDir {
		dir = "asc"
	}
	if !slices.Contains(fields, field) || (dir != "asc" && dir != "desc") {
		return "", invalid("sort must be one of %s, optionally followed by :asc or :desc", strings.Join(fields, ", "))
	}
	return field + ":" + dir, nil
}

func isOperator(word string) bool { return word == "AND" || word == "OR" || word == "NOT" }

// checkQuerySyntax rejects expressions the API cannot parse. CIS answers those with HTTP 200
// and zero results, which would look like a genuine empty search.
func checkQuerySyntax(q string) error {
	depth, quoted, escaped := 0, false, false
	// prev is the previous token: an operator, "(", or "" for anything else.
	prev, word := "", ""
	endWord := func() error {
		w := word
		word = ""
		switch {
		case w == "":
			return nil
		case !isOperator(w):
			prev = ""
			return nil
		case isOperator(prev) && (w != "NOT" || prev == "NOT"):
			return invalid("query has two boolean operators in a row: %s %s", prev, w)
		case prev == "(" && w != "NOT":
			return invalid("a group in the query must not start with a boolean operator")
		}
		prev = w
		return nil
	}
	for _, r := range q {
		if !quoted && !escaped && (unicode.IsSpace(r) || r == '(' || r == ')' || r == '"') {
			if err := endWord(); err != nil {
				return err
			}
		}
		switch {
		case escaped:
			escaped = false
			word += string(r)
		case r == '\\':
			escaped = true
			word += string(r)
		case r == '"':
			quoted = !quoted
			prev = ""
		case quoted:
		case r == '(':
			depth++
			prev = "("
		case r == ')':
			depth--
			switch {
			case depth < 0:
				return invalid("query has an unmatched closing parenthesis")
			case prev == "(":
				return invalid("query has an empty group: ()")
			case isOperator(prev):
				return invalid("a group in the query must not end with a boolean operator")
			}
			prev = ""
		case !unicode.IsSpace(r):
			word += string(r)
		}
	}
	if err := endWord(); err != nil {
		return err
	}
	switch {
	case quoted:
		return invalid("query has an unmatched double quote")
	case depth > 0:
		return invalid("query has an unmatched opening parenthesis")
	case escaped:
		return invalid("query must not end with a backslash")
	}
	words := strings.Fields(q)
	first, last := words[0], words[len(words)-1]
	if first == "AND" || first == "OR" || last == "AND" || last == "OR" || last == "NOT" {
		return invalid("query must not start or end with a boolean operator")
	}
	return nil
}

// hasSpecialSyntax reports whether a query uses syntax that CIS may fail to interpret, in which
// case it returns zero results instead of an error.
func hasSpecialSyntax(q string) bool {
	return strings.ContainsAny(q, `():[]{}^~*?\/!&|`) || slices.ContainsFunc(strings.Fields(q), isOperator)
}

// usesImplicitOR reports whether two or more optional terms are joined only by spaces.
func usesImplicitOR(q string) bool {
	optional, quoted, inTerm, skip := 0, false, false, false
	var word strings.Builder
	flush := func() bool {
		if !inTerm {
			return true
		}
		w := word.String()
		word.Reset()
		inTerm = false
		switch {
		case w == "AND" || w == "OR" || w == "&&" || w == "||":
			return false
		case w == "NOT":
			skip = true
		case skip:
			skip = false
		case !strings.ContainsAny(w[:1], "+-!"):
			optional++
		}
		return true
	}
	for _, r := range q {
		if r == '"' {
			quoted = !quoted
		}
		if unicode.IsSpace(r) && !quoted {
			if !flush() {
				return false
			}
			continue
		}
		inTerm = true
		word.WriteRune(r)
	}
	return flush() && optional > 1
}

// searchRequest is the JSON body of a search.
type searchRequest struct {
	Search   string `json:"search,omitempty"`
	Filter   string `json:"filter,omitempty"`
	Sort     string `json:"sort,omitempty"`
	Page     int    `json:"page"`
	PageSize int    `json:"pageSize"`
}

type searchPlan struct {
	criteria Criteria
	body     searchRequest
	notes    []string
}

func (p *searchPlan) filtersByDate() bool { return p.criteria.Since != "" || p.criteria.Until != "" }

// planSearch validates every criterion before any network I/O and builds the request.
func planSearch(o SearchOptions, sortFields []string, defaultSort string) (*searchPlan, error) {
	p := &searchPlan{}
	if o.PageSize < 1 || o.PageSize > MaxPageSize {
		return nil, invalid("page size must be between 1 and %d", MaxPageSize)
	}
	if o.Page < 1 {
		return nil, invalid("page must be 1 or greater")
	}
	if o.Page > (MaxReachable-1)/o.PageSize+1 {
		return nil, invalid("CIS serves only the first %d matches: with page size %d the last page is %d; narrow the search instead",
			MaxReachable, o.PageSize, (MaxReachable-1)/o.PageSize+1)
	}
	p.body.Page, p.body.PageSize = o.Page, o.PageSize

	var err error
	if o.Query != "" {
		if o.Query, err = validateText("query", o.Query); err != nil {
			return nil, err
		}
		if err := checkQuerySyntax(o.Query); err != nil {
			return nil, err
		}
		if usesImplicitOR(o.Query) {
			p.notes = append(p.notes, `CIS joins separate words with OR, so total_count includes partial matches; use +word for required words or "..." for an exact phrase.`)
		}
		p.criteria.Query, p.body.Search = o.Query, o.Query
	}

	var filters []string
	if o.Since != "" || o.Until != "" {
		since, until := catalogueStart, time.Time{}
		if o.Since != "" {
			if since, err = parseDate("since", o.Since); err != nil {
				return nil, err
			}
		}
		// The lower bound is always sent: it keeps the 1900 placeholders out of the results.
		filters = append(filters, "datePublished ge "+since.Format(time.RFC3339))
		if o.Until != "" {
			if until, err = parseDate("until", o.Until); err != nil {
				return nil, err
			}
			if until.Before(since) {
				return nil, invalid("until must not be earlier than since")
			}
			// CIS reads a bare date as midnight, so the whole last day needs an open upper bound.
			filters = append(filters, "datePublished lt "+until.AddDate(0, 0, 1).Format(time.RFC3339))
		}
		p.criteria.Since, p.criteria.Until = o.Since, o.Until
	}
	if o.Category != "" {
		code, err := validateCode(reCategoryCode, "category", "8000001 (see the taxonomies command)", o.Category)
		if err != nil {
			return nil, err
		}
		filters = append(filters, "taxonomies eq '"+code+"'")
		p.criteria.Category = code
	}
	if o.Survey != "" {
		code, err := ValidateSurveyCode(o.Survey)
		if err != nil {
			return nil, err
		}
		filters = append(filters, "startswith(code,'"+code+"/')")
		p.criteria.Survey = code
	}
	p.body.Filter = strings.Join(filters, " and ")

	switch {
	case o.Sort != "":
		if p.body.Sort, err = validateSort(o.Sort, sortFields); err != nil {
			return nil, err
		}
		p.criteria.Sort = p.body.Sort
	case o.Query != "":
		p.criteria.Sort = "relevance"
	default:
		p.criteria.Sort, p.body.Sort = defaultSort, defaultSort
	}
	return p, nil
}

// ParseStrictInt parses an unsigned ASCII base-10 integer (no sign, whitespace, or underscores).
func ParseStrictInt(s string) (int, error) {
	if s == "" || strings.Trim(s, "0123456789") != "" {
		return 0, errors.New("must be a non-negative base-10 integer")
	}
	return strconv.Atoi(s)
}
