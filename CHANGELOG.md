# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- Warnings and errors are also written to `./output/reports/log-YYYY-MM-DD.jsonl`, whatever `--log-level` is
- JSON output includes `zip-size-map`, the size in bytes of the zip serving each flavor

### Changed

- Github's rate limits are now tracked per resource, a refusal pausing every request to that resource together
  - secondary rate limits honour `Retry-After`, otherwise backing off exponentially from 60 seconds
  - requests are spaced to the remaining budget rather than spending it in a burst
- Concurrent requests to Github are limited to 10, down from 50, and now include `.zip` downloads
- Search slices are probed with their first page of results, saving a request per slice
- Searches Github stops early are logged as a warning, as results may be missing
- API requests carry Github's recommended `Accept` and `X-GitHub-Api-Version` headers
- Requests refused by Github are attempted 6 times, up from 5
- Expired cache entries are revalidated, so unchanged responses no longer spend the hourly API budget
- An invalid `release.json` no longer excludes its addon, the `.zip` assets are inspected instead
  - the failure is still written to the `release.json` failure report
- Addons with no game flavors, or a `.toc` file with a missing or invalid interface version, are excluded
  - an invalid folder-name `.toc` is tolerated beside flavor-specific `.toc` files, which game clients load instead
- Only the first 64 KiB of each `.toc` file in a zip is read
- Repositories sharing a name but not an ID are de-duplicated, keeping the highest ID
- An addon that fails because a request or download failed keeps its previous entry, rather than being dropped

### Fixed

- Scraping no longer aborts when code searches hit Github's secondary rate limit
- Exhausting the hourly API budget now waits for the reset, rather than skipping repositories after five minutes
- Refused requests log the response body and rate-limit headers Github sent, previously discarded
- Repositories Github withholds for legal reasons (`451`) are requested once, not 6 times
- Project IDs no longer vary between runs when an addon's `.toc` files disagree
- Zip downloads retry requests refused with `429` or a server error
  - partial responses are no longer stored in the response cache

## [2.0.0] - 2026-09-27

### Added

- Download counts and release counts are now captured for each addon
  - available as `downloads` and `release-count` in JSON, and as two new columns appended to CSV output
- `cache-stats` subcommand, reporting cache size and age statistics broken down by entry type
- `cache-prune` subcommand, removing expired cache entries. Runs as a dry-run unless `--delete=true` is given
- `find-duplicates` subcommand, reporting addons that share a project ID across different owners
- `dump-release-dot-json` subcommand, emitting cached `release.json` files for the `release.json-validator` project
- Support for the Mists of Pandaria game flavour
- Support for the WoW: Forever game flavour, restoring 285 addons whose `release.json` used `forever`
  - `_Camelot.toc` files and interface values from `16000` are recognised as `forever`
- Addons excluded for an invalid `release.json` are recorded in a report under `output/reports/`
  - each entry names the offending values, to measure what is used in the wild but not supported
- Repositories whose latest release is unusable can now fall back to the release before it
- A warning is issued when an addon's project IDs cannot be determined with confidence
- `manage.sh` for building, testing, linting and releasing, replacing `update.sh`
- `debug.sh` for inspecting individual addons

### Changed

- **BREAKING:** all functionality now sits behind subcommands
  - scraping is no longer the default, `./github-wow-addon-catalogue` becomes `./github-wow-addon-catalogue scrape`
- Search queries with more than 1000 results are now partitioned into slices, retrieving every result
  - code searches are sliced by matched file size, repository searches by repository creation date
  - previously such queries were silently truncated at 1000 results per ordering
- Concurrent requests to Github are limited to 50, and the wait after being throttled has increased to 60 seconds
- Cache writes now take an exclusive file lock, so concurrent runs no longer corrupt entries
- `release.json` schema updated to the 1-0-3 specification, which requires an `interface` value and adds `forever`
- An invalid `release.json` is logged as a WARN, not an ERROR, as the fault lies with the addon
- Dependencies updated and the Go toolchain raised to 1.26
- Doc comments audited across the codebase, correcting several that no longer matched their code

### Fixed

- Addons whose latest release is broken are no longer skipped entirely, reviving the repository exceptions list
- Writing CSV no longer panics when an addon has no last-seen date
- A repository that no longer exists is skipped with a WARN, not an ERROR
- `previous-addons.csv` is fetched from this project's catalogue, not the retired Python project's
- Project IDs with a value of `0` are ignored, as several addons set this by mistake
- The `X-RateLimit-Reset` header is now read correctly outside of search results
- Around 200 addons that sat past Github's 1000-result search window are restored to the catalogue

### Removed

- The `sort`/`order` search permutation passes: deprecated by Github, ignored on code search, replaced by slicing

## [1.0.0] - 2024-05-05

### Added

- Initial release. Searches Github for World of Warcraft addons and writes a catalogue as CSV or JSON
- Addon metadata is read from `release.json` files, falling back to the `.toc` files inside release assets
- Game flavours are detected from `.toc` filenames and interface versions, with aliases normalised
- Results from previous runs can be supplied with `--in` to build upon, and `--filter` limits a run to matching addons
- HTTP responses are cached to disk, with `--use-expired-cache` to reuse entries past their expiry
- Repository blacklist, excluding forks, templates, addon bundles and projects that are not addons
