# cis-cli

Read-only command line tool and MCP server for the open data catalogue of Spain's
**Centro de Investigaciones Sociológicas** (CIS). Written in Go with no external dependencies.

It finds about 2,600 sociological studies, 176,000 survey questions, and 3,900 time series,
plus the vocabularies that classify them.

> **Catalogue metadata only.** The CIS API publishes no percentages, results, or microdata.
> Those sit behind `/ws/*`, which the site's `robots.txt` closes to automated clients, so this
> tool never calls it. It also never downloads the documents it lists. Open the `url` of a
> study to read its results.

## Install

```bash
CGO_ENABLED=0 go build -o cis ./cmd/cis   # Go 1.24 or later
```

Tagged releases carry binaries for Linux, macOS, and Windows (`amd64` and `arm64`).

## Use

```bash
cis surveys                                        # newest studies
cis surveys --query '"intención de voto"' --since 2024-01-01 --human
cis survey 3544                                    # one study, its documents and series
cis questions --survey 3544 --page-size 100        # every question of one study
cis questions --query '+vivienda +alquiler'
cis question 2135/0/0055
cis series --query vivienda
cis series-get B.2.01.05.004
cis taxonomies                                     # list the vocabularies
cis taxonomies scope --contains málaga             # find a category code...
cis surveys --category 8000049                     # ...and filter by it
```

Output is JSON; `--human` prints sanitized text. `cis help <command>` lists every flag. A flag
value that starts with `--` needs an equals sign: `--query=--text`.

| Exit code | Meaning |
|---:|---|
| `0` | Success |
| `1` | Upstream, network, response-shape, or output error |
| `2` | Validation, flag, or configuration error |
| `3` | Unknown survey, question, or series code |

### Searching

| Write | To get |
|---|---|
| `vivienda alquiler` | Either word: CIS joins words with **OR** |
| `+vivienda +alquiler` | Both words |
| `"índice de confianza"` | The exact phrase |
| `barómetro -enero` | The first word without the second |
| `barom*` | A prefix |

A sort without a direction is ascending. Without `--sort`, results come by relevance when there
is a query. Otherwise studies come by publication date, newest first; questions by the creation
date of their study, newest first; and series, or the questions of one study, by code.

`--since` and `--until` mean different things in each search:

- `cis surveys` uses the **publication date** of the study.
- `cis questions` uses the **creation date** of the study's record at CIS (`date_created`), which
  can be months earlier. The question search offers no other date. To find questions by publication
  date, search the studies first and then use `--survey`.

## How CIS data is corrected

These behaviors were observed on the live API on 2026-12-25. The `notes` field of a result reports
the ones that change how it should be read.

| CIS behavior | What the tool does |
|---|---|
| About 1,200 studies have a publication date in January 1900 | Reports `date_published: null`; the date filters of `surveys` exclude those studies |
| In the question search, `datePublished` holds the study's creation date | Says so in the help and in `notes` |
| A bare end date means midnight, which drops that day | `--until` includes the whole day (UTC) |
| Only the first 10,000 matches can be paged; beyond that CIS reports zero matches | Rejects such pages and notes how many matches are unreachable |
| A page past the end repeats the last rows | Returns no rows |
| Queries it cannot parse return zero results | Rejects unbalanced quotes or parentheses, empty groups, and dangling or adjacent operators |
| Most `field:value` searches, such as `title:vivienda`, return zero results; `code:3544` works | Explains an empty result when the query has operators or special syntax |
| The CIS firewall answers 403 to some groups, such as `(a OR b) AND c` | Suggests the equivalent `+(a b) +c` |
| `sampleMaxAge: 999` means no upper limit | Reports `no_max_age: true` |
| `sampleMinAge: 999` cannot be a real age | Omits both ages |
| Sample size and ages are all `0`, apparently because they were not recorded | Omits all three and adds a note |
| `publications` holds JSON encoded as text; `externalURL` holds `"[]"` | Decodes both |
| `score` is constant without a query | Omits it |

A 404 counts as "not found" (exit `3`) only when CIS itself answers that the record is unknown.
Any other 404, including the one CIS sends for an endpoint that does not exist, is an upstream error.

## MCP server

```json
{ "command": "cis", "args": ["mcp"] }
```

| Tool | Purpose |
|---|---|
| `cis_search_surveys` | Search studies by text, date, and category |
| `cis_get_survey` | One study with its documents and series |
| `cis_search_questions` | Search question wording, or list the questions of one study |
| `cis_search_series` | Search time series |
| `cis_list_taxonomies` | List vocabularies, or find category codes |

All tools are annotated as read-only, non-destructive, idempotent, and open-world. The server
speaks JSON-RPC 2.0 over stdio and requires the full handshake: `initialize` with
`capabilities`, `clientInfo.name`, and `clientInfo.version`, then `notifications/initialized`.

Limits: 2 MiB per frame in each direction, 8 MiB of queued output, 1 MiB of queued input,
1,024-byte request ids, JSON depth 64, 16 calls in flight, and 30 seconds per call.

## Network behavior

- Sends `User-Agent: cis-cli/0.1 (+https://github.com/AbrahamCete/cis-cli)`, with no key or cookies.
- CIS allows **60 requests per minute**. A 429 is never retried; its `Retry-After` is reported.
- Only a 503 is retried: once, and only if `Retry-After` is absent or at most 5 seconds.
- Follows a redirect only if it repeats the same origin, method, path, and query.
- Reads at most 16 MiB per response (4 MiB and 50,000 categories for taxonomies), and rejects duplicate JSON keys and invalid text.
- Removes URLs, cookies, and credentials from error messages.
- `CIS_BASE_URL` redirects requests to a local test server. Only `localhost`, `127.0.0.1`, and
  `[::1]` are accepted; any other value, including a blank one, stops with exit code `2`.

## Data source and reuse

**Origen de los datos: Centro de Investigaciones Sociológicas.**

The [CIS legal notice](https://www.cis.es/en/legal-notice) allows commercial and non-commercial
reuse under Ley 37/2007 and Real Decreto 1495/2011. Reusers must cite the source and the date of
the last update. The API has no catalogue-level update date, so cite the dates of each record and
the `retrieved_at` value of the response. Every result carries this information in `source`.

This project is independent and is not affiliated with or endorsed by CIS.

## Development

```bash
gofmt -l . && go vet ./...
go test -race -cover -count=1 ./...
CIS_LIVE=1 go test -v -count=1 -run TestLive ./...   # calls www.cis.es
```

## License

[MIT](LICENSE). Copyright (c) 2026 AbrahamCete.
