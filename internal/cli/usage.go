package cli

const rootUsage = `cis - Read-only CLI and MCP server for the open data catalogue of Spain's
Centro de Investigaciones Sociológicas (CIS)

Finds studies, survey questions, and time series. The CIS API publishes catalogue
metadata only: no percentages, results, or microdata.

Usage:
  cis <command> [flags]

Commands:
  surveys             Search studies
  survey <code>       Show one study with its documents and time series
  questions           Search survey questions, or list those of one study
  question <code>     Show one question with its study
  series              Search time series
  series-get <code>   Show one time series
  taxonomies [name]   List vocabularies, or the categories of one of them
  mcp                 Run the read-only MCP server over stdio
  version             Print version information
  help [command]      Show help for a command

Output is JSON; add --human for text. A flag value that starts with -- needs an equals
sign, as in --query=--text.

Environment:
  CIS_BASE_URL        Loopback-only origin override for local testing
                      (localhost, 127.0.0.1, ::1)

Exit codes:
  0  Success
  1  Upstream, network, response-shape, or output error
  2  Validation, flag, or configuration error
  3  Unknown survey, question, or series code

Origen de los datos: Centro de Investigaciones Sociológicas
Legal notice: https://www.cis.es/en/legal-notice
`

const queryHelp = `
Queries: separate words are joined with OR. Use +word for a required word, -word to
exclude one, word* for a prefix, and "..." for an exact phrase.
CIS serves only the first 10,000 matches of any search.
`

const pagingFlags = `  --category <code>    Only this category (codes: cis taxonomies <name>)
  --page <n>           Page number (default 1)
  --page-size <n>      Results per page, 1..100 (default 20)
  --human              Print sanitized text instead of JSON
`

const dateFlags = `  --since <date>       Published on or after YYYY-MM-DD (UTC)
  --until <date>       Published on or before YYYY-MM-DD (UTC)
`

const datesHelp = `
Date filters exclude the many older studies whose publication date CIS does not
publish (shown as null).
`

const questionDateFlags = `  --since <date>       Study created on or after YYYY-MM-DD (UTC)
  --until <date>       Study created on or before YYYY-MM-DD (UTC)
`

const questionDatesHelp = `
For questions, --since, --until, and datePublished use the creation date of the study's
record at CIS, not its publication date, which can be months later. To search by
publication date, use cis surveys and then --survey.
`

const surveysUsage = `Usage: cis surveys [flags]

Search CIS studies. Without flags, lists the most recent ones.

Flags:
  --query <text>       Search text
` + dateFlags + `  --sort <field[:dir]> datePublished, dateBdeCreated, code, sampleSize, or title,
                       with :asc (default) or :desc. Without --sort: relevance
                       when --query is given, otherwise newest first
` + pagingFlags + queryHelp + datesHelp

const surveyUsage = `Usage: cis survey [--human] <code>

Show one study by code (for example, 3544), with its attached documents (links only;
nothing is downloaded), derived publications, and time series.
`

const questionsUsage = `Usage: cis questions [flags]

Search survey questions, or list the questions of one study with --survey.

Flags:
  --query <text>       Search text
  --survey <code>      Only questions of this study
` + questionDateFlags + `  --sort <field[:dir]> datePublished, code, or title, with :asc (default) or :desc.
                       Without --sort: relevance when --query is given, code with
                       --survey, otherwise most recently created study first
` + pagingFlags + queryHelp + questionDatesHelp

const questionUsage = `Usage: cis question [--human] <code>

Show one question by its <survey>/<panel>/<sequence> code (for example, 2135/0/0055),
with the study it belongs to.
`

const seriesUsage = `Usage: cis series [flags]

Search CIS time series.

Flags:
  --query <text>       Search text
  --sort <field[:dir]> code or title, with :asc (default) or :desc. Without --sort:
                       relevance when --query is given, otherwise by code
` + pagingFlags + queryHelp

const seriesGetUsage = `Usage: cis series-get [--human] <code>

Show one time series by code (for example, B.2.01.05.004).
`

const taxonomiesUsage = `Usage: cis taxonomies [--contains <text>] [--human] [vocabulary]

List the CIS vocabularies, or the categories of one of them: surveyType,
interviewType, scope, universe, subjectIndex, collections, order, sex, descriptors,
or series. Category codes work with --category in the searches.

Flags:
  --contains <text>    Only categories whose name contains this text, ignoring case
                       and accents (requires a vocabulary)
  --human              Print sanitized text instead of JSON
`

const versionUsage = `Usage: cis version [--human]

Print version information.
`

const mcpUsage = `Usage: cis mcp

Run the read-only MCP server (JSON-RPC 2.0) over stdin and stdout. Tools:
cis_search_surveys, cis_get_survey, cis_search_questions, cis_search_series, and
cis_list_taxonomies.
`
