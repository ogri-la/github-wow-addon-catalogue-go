# github-search

## Purpose

Discovers World of Warcraft addon repositories on GitHub by searching workflow file contents and repository topics, retrieving every match even when a query's total exceeds GitHub's 1000-result pagination window.

## Requirements

### Requirement: Code searches retrieve every result

Code searches SHALL retrieve every result of a query, including queries whose totals exceed GitHub's 1000-result pagination window, by partitioning the query into disjoint file-size slices (`size:lo..hi`, bytes, inclusive) and fetching each slice independently.

#### Scenario: Query total is within the split threshold

- **WHEN** a code search query has at most the split threshold of results
- **THEN** all results are fetched with plain pagination and no further slicing occurs

#### Scenario: Query total is between the split threshold and the window

- **WHEN** a code search query has more results than the split threshold but at most 1000
- **THEN** the query is split and every result is retrieved across the slices

#### Scenario: Query total exceeds the window

- **WHEN** a code search query has more than 1000 results
- **THEN** the query is split into disjoint size slices, each fully paginated, and the union of the slices contains every result of the unsliced query

#### Scenario: A slice itself exceeds the window

- **WHEN** a size slice spans more than one byte value and returns 10 full pages
- **THEN** the slice is bisected and both halves are fetched in its place

### Requirement: Reported totals are treated as estimates

The system SHALL NOT rely on GitHub's `total_count` for completeness decisions, because sliced code-search queries under-report it and continue serving results past the reported total. Code-search pagination MUST continue until a page returns fewer results than requested, and saturation MUST be detected from the fetched pages themselves.

#### Scenario: Under-reported slice

- **WHEN** a slice claims fewer than 1000 results but pagination returns 10 full pages
- **THEN** the slice is treated as saturated and split, regardless of the claimed total

#### Scenario: Results served past the reported total

- **WHEN** a slice reports fewer results than it actually serves
- **THEN** pagination continues until a short page is returned, and every served result is retrieved

### Requirement: Unsplittable saturated slice is an error

A slice spanning a single byte value that still saturates the pagination window cannot be subdivided; results are then genuinely unreachable. The system SHALL log this at ERROR level, identifying the query and slice, and continue with the results it has.

#### Scenario: Single-value slice saturates

- **WHEN** a slice with `lo == hi` returns 10 full pages
- **THEN** an ERROR is logged naming the query and slice, and processing continues with the fetched results

### Requirement: Code searches do not use sort or order parameters

Code search requests SHALL NOT carry `sort` or `order` parameters: `/search/code` ignores them, so permuting them re-fetches identical pages and wastes rate-limited requests.

#### Scenario: Fetching a code search page

- **WHEN** any code search page is requested
- **THEN** the request URL contains no `sort` or `order` parameter

### Requirement: Repository searches retrieve every result

Repository searches SHALL retrieve every result of a query, including queries whose totals exceed GitHub's 1000-result pagination window, by partitioning the query into disjoint repository-creation-date slices (`created:YYYY-MM-DD..YYYY-MM-DD`, inclusive) and fetching each slice independently. Repository search requests SHALL NOT carry `sort` or `order` parameters.

#### Scenario: Query total is within the split threshold

- **WHEN** a repository search query has at most the split threshold of results
- **THEN** all results are fetched with plain pagination and no further slicing occurs

#### Scenario: Query total is between the split threshold and the window

- **WHEN** a repository search query has more results than the split threshold but at most 1000
- **THEN** the query is split and every result is retrieved across the slices

#### Scenario: Query total exceeds the window

- **WHEN** a repository search query has more than 1000 results
- **THEN** the query is split into disjoint date slices, each fully paginated, and the union of the slices contains every result of the unsliced query

#### Scenario: A slice itself exceeds the window

- **WHEN** a date slice spans more than one day and returns 10 full pages
- **THEN** the slice is bisected and both halves are fetched in its place

#### Scenario: Repositories created on the day the search runs

- **WHEN** a matching repository was created on the day the search runs
- **THEN** some date slice includes that day and the repository is retrieved

#### Scenario: Single-day slice saturates

- **WHEN** a slice spanning a single day returns 10 full pages
- **THEN** an ERROR is logged naming the query and slice, and processing continues with the fetched results

#### Scenario: Fetching a repository search page

- **WHEN** any repository search page is requested
- **THEN** the request URL contains no `sort` or `order` parameter

### Requirement: Slice probes cost no extra request

A search slice's size SHALL be checked by fetching its first page at the full page size, not with a smaller probe request. When the slice is not split, that first page SHALL be used as the slice's first page of results and SHALL NOT be requested a second time.

#### Scenario: Slice within the split threshold

- **WHEN** a slice's first page reports a total at or below the split threshold
- **THEN** exactly one request is made for that slice's first page

#### Scenario: Slice over the split threshold

- **WHEN** a slice's first page reports a total above the split threshold
- **THEN** the slice is split with no further requests for that slice

#### Scenario: Probe request shape

- **WHEN** a slice is probed
- **THEN** the request uses the same page size as every other page of results

### Requirement: Search pages are validated

Every page of search results SHALL contain the `total_count` and `items` fields. A page without them SHALL stop the program, because a partial catalogue looks like addons have been removed. A page that GitHub marks with `incomplete_results` SHALL be logged at WARN, naming the query and page.

#### Scenario: Malformed page

- **WHEN** a search page has no `items` field
- **THEN** an ERROR is logged and the program exits

#### Scenario: Timed-out search

- **WHEN** a search page has `incomplete_results` set to true
- **THEN** a WARN is logged naming the query and page, and processing continues
