// searches Github for World of Warcraft addons and writes a catalogue of them
// as CSV or JSON.
//
// a Github token in `ADDONS_CATALOGUE_GITHUB_TOKEN` is required to scrape.
package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"syscall"

	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lmittmann/tint"
	"github.com/santhosh-tekuri/jsonschema/v5"
	"github.com/snabb/httpreaderat"
	flag "github.com/spf13/pflag"
	"github.com/tidwall/gjson"

	bufra "github.com/avvmoto/buf-readerat"
)

var APP_VERSION = "unreleased" // modified at release with `-ldflags "-X main.APP_VERSION=X.X.X"`
var APP_LOC = "https://github.com/ogri-la/github-wow-addon-catalogue-go"

var CACHE_DURATION = 24              // hours. how long cached files should live for generally.
var CACHE_DURATION_SEARCH = 2        // hours. how long cached *search* files should live for.
var CACHE_DURATION_ZIP = -1          // hours. how long cached zipfile entries should live for.
var CACHE_DURATION_RELEASE_JSON = -1 // hours. how long cached release.json entries should live for.

// prevents issuing the same warning multiple times when a repository appears
// in the results of more than one search query.
var WARNED = map[string]bool{}

var API_URL = "https://api.github.com"

// we know the latest release is broken, try the previous one instead.
var REPO_EXCEPTIONS = map[string]bool{
	"TimothyLuke/GSE-Advanced-Macro-Compiler": true, // 2024-06-07, latest release missing assets
}

// projects that do their release over several Github releases.
// this leads to their data flipflopping about.
var REPO_MULTI_RELEASE = map[string]bool{
	"Mortalknight/GW2_UI":                  true,
	"Nevcairiel/GatherMate2":               true,
	"Nevcairiel/Inventorian":               true,
	"Witnesscm/NDui_Plus":                  true,
	"siweia/NDui":                          true,
	"Wutname1/SpartanUI":                   true,
	"xod-wow/LiteBag":                      true, // beta releases missing classic
	"michaelnpsp/Grid2":                    true, // stable releases get the full set, the multiple beta releases get partial assets
	"nebularg/PitBull4":                    true,
	"casualshammy/NameplateCooldowns":      true,
	"Slothpala/RaidFrameSettings":          true, // betas missing release
	"MarcLF/AuctionBuddy":                  true,
	"Syiana/SUI":                           true, // looks like releases have been disabled, but still available at /releases, weird.
	"MotherGinger/RecklessAbandon-Classic": true,
	"sfmict/CursorMod":                     true,
	"sfmict/HidingBar":                     true,
	"valkyrnstudios/RankSentinel":          true, // sometimes cata, sometimes not
	"TorelTwiddler/CanIMogIt":              true,
	"Gogo1951/Open-Sesame":                 true,
	"Gogo1951/TFTB":                        true,

	// these guys are breaking up their releases across multiple github releases,
	// but they're actually doing something good! they're keeping their last major version updated.
	// I'd like to accommodate this somehow. group releases by major version, nolib, game track?
	"1onar/KeyUI": false,
}

var KNOWN_DUPLICATE_LIST = [][]string{
	// Dominos bundles Masque_Dominos
	{"tullamods/Dominos", "SFX-WoW/Masque_Dominos"},
	// RealUI bundles Masque
	{"RealUI/RealUI", "SFX-WoW/Masque"},
	// XiconQoo/RETabBinder is a backport of AcidWeb/RETabBinder
	// - https://github.com/XiconQoo/RETabBinder/issues/1
	{"XiconQoo/RETabBinder", "AcidWeb/RETabBinder"},
}

// case insensitive repository prefixes
var REPO_BLACKLIST = map[string]bool{
	"foo/":                      true, // dummy, for unit tests
	"layday/wow-addon-template": true, // template

	// mine
	"WOWRainbowUI/RainbowUI-Retail":    true, // addon bundle, very large, incorrect filestructure
	"WOWRainbowUI/RainbowUI-Era":       true, // addon bundle, very large, incorrect filestructure
	"Expensify/App":                    true, // not an addon, not sure how it made it into list but I noticed it when it disappeared from list
	"badjoke-lab/xrpl-lending-monitor": true, // not an addon

	// layday's blacklist
	//"ogri-la/elvui":                            true, // Mirror
	//"ogri-la/tukui":                            true, // Mirror
	"alchem1ster/AddOns-Update-Tool":           true, // Not an add-on
	"alchem1ster/AddOnsFixer":                  true, // Not an add-on
	"Aviana/":                                  true,
	"BilboTheGreedy/Azerite":                   true, // Not an add-on
	"blazer404/TargetCharmsRe":                 true, // Fork
	"Centias/BankItems":                        true, // Fork
	"DaMitchell/HelloWorld":                    true, // Dummy add-on
	"dratr/BattlePetCount":                     true, // Fork
	"gorilla-devs/":                            true, // Minecraft stuff
	"HappyRot/AddOns":                          true, // Compilation
	"hippuli/":                                 true, // Fork galore
	"JsMacros/":                                true, // Minecraft stuff
	"juraj-hrivnak/Underdog":                   true, // Minecraft stuff
	"kamoo1/Kamoo-s-TSM-App":                   true, // Not an add-on
	"Kirri777/WorldQuestsList":                 true, // Fork
	"leatrix/*":                                true, // 2025-01-27: releases removed
	"livepeer/":                                true, // Minecraft stuff
	"lowlee/MikScrollingBattleText":            true, // Fork
	"lowlee/MSBTOptions":                       true, // Fork
	"MikeD89/KarazhanChess":                    true, // Hijacking BigWigs' TOC IDs, probably by accident
	"Oppzippy/HuokanGoldLogger":                true, // Archived
	"pinged-eu/wow-addon-helloworld":           true, // Dummy add-on
	"rePublic-Studios/rPLauncher":              true, // Minecraft stuff
	"smashedr/MethodAltManager":                true, // Fork
	"szjunklol/Accountant":                     true, // Fork
	"unix/curseforge-release":                  true, // Template
	"unrealshape/AddOns":                       true, // Add-on compilation
	"vicitafirea/InterfaceColors-Addon":        true, // Custom client add-on
	"vicitafirea/TimeOfDayIndicator-AddOn":     true, // Custom client add-on
	"vicitafirea/TurtleHardcoreMessages-AddOn": true, // Custom client add-on
	"vicitafirea/WarcraftUI-UpperBar-AddOn":    true, // Custom client add-on
	"wagyourtail/JsMacros":                     true, // More Minecraft stuff
	"WowUp/WowUp":                              true, // Not an add-on
	"ynazar1/Arh":                              true, // Fork
}

type SubCommand = string

const (
	ScrapeSubCommand             SubCommand = "scrape"
	FindDuplicatesSubCommand     SubCommand = "find-duplicates"
	DumpReleaseDotJsonSubCommand SubCommand = "dump-release-dot-json"
	CacheStatsSubCommand         SubCommand = "cache-stats"
	CachePruneSubCommand         SubCommand = "cache-prune"
)

var KNOWN_SUBCOMMANDS = []SubCommand{
	ScrapeSubCommand,
	FindDuplicatesSubCommand,
	DumpReleaseDotJsonSubCommand,
	CacheStatsSubCommand,
	CachePruneSubCommand,
}

type FindDuplicatesCommand struct {
	InputFileList []string
}

type ScrapeCommand struct {
	InputFileList       []string
	OutputFileList      []string
	SkipSearch          bool           // don't search github, just use input files
	UseExpiredCache     bool           // use cached data, even if it's expired
	FilterPattern       string         // a regex to be applied to `project.FullName`
	FilterPatternRegexp *regexp.Regexp // the compiled form of `FilterPattern`
}

type CachePruneCommand struct {
	Delete     bool   // actually delete files when True
	DeleteFlag string // raw flag value for validation
}

type Flags struct {
	SubCommand            SubCommand // cli subcommand, e.g. 'scrape'
	LogLevel              slog.Level
	ScrapeCommand         ScrapeCommand         // cli args for the 'scrape' command
	FindDuplicatesCommand FindDuplicatesCommand // cli args for the 'find-duplicates' command
	CachePruneCommand     CachePruneCommand     // cli args for the 'cache-prune' command
}

// global state, see `STATE`
type State struct {
	CWD         string             // Current Working Directory
	GithubToken string             // Github credentials, pulled from ENV
	Client      *http.Client       // shared HTTP client for persistent connections
	Schema      *jsonschema.Schema // validates release.json files
	SchemaDoc   any                // `Schema` as unmarshalled JSON, for describing violations
	Flags       Flags
	RunStart    time.Time // time app started
	RateGate    *RateGate // Github rate limits, shared by every request
	Cache       CacheCounters
}

var STATE *State

// limits concurrent network requests. far below the 100 Github allows.
var HTTPSem = make(chan int, 10)

func take_http_token() {
	HTTPSem <- 1
}

func release_http_token() {
	<-HTTPSem
}

// type alias for the WoW 'flavor'.
type Flavor = string

// "For avoidance of doubt, these are all the file name formats presently supported on all clients and the order that each client will attempt to load them in currently.
// On the wiki we're recommending that people use a single specific suffix for each client for overall consistency, which corresponds to the first file in each sub-list below and is the format used by Blizzard."
// - https://github.com/Stanzilla/WoWUIBugs/issues/68#issuecomment-889431675
// - https://wowpedia.fandom.com/wiki/TOC_format
const (
	MainlineFlavor Flavor = "mainline"
	VanillaFlavor  Flavor = "vanilla"
	ForeverFlavor  Flavor = "forever"
	TBCFlavor      Flavor = "tbc"
	WrathFlavor    Flavor = "wrath"
	CataFlavor     Flavor = "cata"
	MistsFlavor    Flavor = "mists"
)

// all known flavours.
var FLAVOR_LIST = []Flavor{
	MainlineFlavor, VanillaFlavor, ForeverFlavor, TBCFlavor, WrathFlavor, CataFlavor, MistsFlavor,
}

// mapping of alias => canonical flavour
var FLAVOR_ALIAS_MAP = map[string]Flavor{
	"classic": VanillaFlavor,
	"camelot": ForeverFlavor, // WoW: Forever's internal codename and .toc suffix
	"bcc":     TBCFlavor,
	"wotlk":   WrathFlavor,
	"wotlkc":  WrathFlavor,
}

// for sorting output
var FLAVOR_WEIGHTS = map[Flavor]int{
	MainlineFlavor: 0,
	VanillaFlavor:  1,
	ForeverFlavor:  2,
	TBCFlavor:      3,
	WrathFlavor:    4,
	CataFlavor:     5,
	MistsFlavor:    6,
}

// interface value ranges, inclusive, that take precedence over `INTERFACE_RANGES`.
// WoW: Forever reports a 1.x interface value (1.60.1 => 16001) but is not vanilla.
var INTERFACE_SUBRANGES = []struct {
	Min    int
	Max    int
	Flavor Flavor
}{
	{1_60_00, 1_99_99, ForeverFlavor},
}

var INTERFACE_RANGES = map[int]Flavor{
	1_00_00:  VanillaFlavor,
	2_00_00:  TBCFlavor,
	3_00_00:  WrathFlavor,
	4_00_00:  CataFlavor,
	5_00_00:  MistsFlavor,
	6_00_00:  MainlineFlavor,
	7_00_00:  MainlineFlavor,
	8_00_00:  MainlineFlavor,
	9_00_00:  MainlineFlavor,
	10_00_00: MainlineFlavor,
	11_00_00: MainlineFlavor,
	12_00_00: MainlineFlavor,
}

// returns the canonical name of `flavor`, resolving an alias such as
// "classic" to "vanilla". a flavor that is not an alias is returned as is.
func canonical_flavor(flavor Flavor) Flavor {
	actual_flavor, is_alias := FLAVOR_ALIAS_MAP[strings.ToLower(flavor)]
	if is_alias {
		return actual_flavor
	}
	return flavor
}

// returns a single list of unique, sorted, `Flavor` strings.
func unique_sorted_flavor_list(fll ...[]Flavor) []Flavor {
	flavor_list := flatten(fll...)
	for i, flavor := range flavor_list {
		flavor_list[i] = canonical_flavor(flavor)
	}
	flavor_list = unique(flavor_list)
	sort.Slice(flavor_list, func(i, j int) bool {
		return FLAVOR_WEIGHTS[flavor_list[i]] < FLAVOR_WEIGHTS[flavor_list[j]]
	})
	return flavor_list
}

// a Github search result.
// different types of search return different types of information,
// this captures a common subset.
type GithubRepo struct {
	ID           int               `json:"id"`
	Name         string            `json:"name"`      // "AdiBags"
	FullName     string            `json:"full_name"` // "AdiAddons/AdiBags"
	URL          string            `json:"html_url"`  // "https://github/AdiAddons/AdiBags"
	Description  string            `json:"description"`
	ProjectIDMap map[string]string `json:"project-id-map,omitempty"` // {"x-wowi-id": "foobar", ...}
}

// reads a csv `row` and returns a `GithubRepo`.
// the row must have the columns of `ProjectCSVHeader`, in order.
// the remaining columns are read by `project_from_csv_row`.
// exits the program when the 'id' column is not an integer.
func repo_from_csv_row(row []string) GithubRepo {
	id, err := strconv.Atoi(row[0])
	if err != nil {
		slog.Error("failed to convert 'id' value in CSV to an integer", "row", row, "val", row[0], "error", err)
		fatal()
	}

	project_id_map := map[string]string{}
	if row[7] != "" {
		project_id_map["x-curse-project-id"] = row[7]
	}
	if row[8] != "" {
		project_id_map["x-wago-id"] = row[8]
	}
	if row[9] != "" {
		project_id_map["x-wowi-id"] = row[9]
	}

	return GithubRepo{
		ID:          id,
		Name:        row[1],
		FullName:    row[2],
		URL:         row[3],
		Description: row[4],
		// 5 last-updated
		// 6 flavors
		ProjectIDMap: project_id_map,
	}
}

// an entry's game flavor, as it appears in a `release.json` file.
type ReleaseJsonEntryMetadata struct {
	Flavor    Flavor `json:"flavor"`
	Interface int    `json:"interface"`
}

// a single downloadable asset listed in a `release.json` file.
// `Filename` names an asset of the same Github release.
type ReleaseJsonEntry struct {
	Name     string                     `json:"name"`
	Filename string                     `json:"filename"`
	NoLib    bool                       `json:"nolib"`
	Metadata []ReleaseJsonEntryMetadata `json:"metadata"`
}

// a `release.json` file.
type ReleaseDotJson struct {
	ReleaseJsonEntryList []ReleaseJsonEntry `json:"releases"`
}

// a single schema violation in a `release.json` file.
// an unexpected or missing property is one violation per property name.
type ReleaseDotJsonViolation struct {
	Location string `json:"location"` // JSON pointer to the value, "/releases/0/metadata/2/flavor"
	Keyword  string `json:"keyword"`  // the schema keyword that failed, "enum", "additionalProperties", "required"
	Value    any    `json:"value"`    // the offending value, or the property name for "additionalProperties" and "required"
	Message  string `json:"message"`
}

// a `release.json` file that cannot be parsed or fails validation.
// `Violations` is empty when the file is not valid JSON.
type ReleaseDotJsonError struct {
	Violations []ReleaseDotJsonViolation
	Err        error
}

func (e *ReleaseDotJsonError) Error() string {
	return e.Err.Error()
}

func (e *ReleaseDotJsonError) Unwrap() error {
	return e.Err
}

// a Github release whose `release.json` file cannot be parsed or fails validation.
// the file is ignored and the release's .zip assets are inspected instead.
// written to a report to measure the use of values the specification does not support.
type ReleaseDotJsonFailure struct {
	Repo       string                    `json:"repo"`
	Release    string                    `json:"release"`
	URL        string                    `json:"url"`
	Message    string                    `json:"error"`
	Violations []ReleaseDotJsonViolation `json:"violations"`
}

// a Github release has many assets.
type GithubReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	ContentType        string `json:"content_type"`
	DownloadCount      int    `json:"download_count"`
	Size               int    `json:"size"` // bytes
}

// a Github repository has many releases.
type GithubRelease struct {
	Name            string               `json:"name"` // "2.2.2"
	AssetList       []GithubReleaseAsset `json:"assets"`
	PublishedAtDate time.Time            `json:"published_at"`
}

// result of scraping a repository
type Project struct {
	GithubRepo
	UpdatedDate    time.Time      `json:"updated-date"`
	FlavorList     []Flavor       `json:"flavor-list"`
	HasReleaseJSON bool           `json:"has-release-json"`
	LastSeenDate   *time.Time     `json:"last-seen-date,omitempty"`
	Downloads      int            `json:"downloads"`
	ReleaseCount   int            `json:"release-count"`
	ZipSizeMap     map[Flavor]int `json:"zip-size-map,omitempty"` // bytes, JSON output only
}

// returns the CSV column names, in order.
// `project_to_csv_row` and `repo_from_csv_row` both depend on this order.
func ProjectCSVHeader() []string {
	return []string{
		"id",
		"name",
		"full_name",
		"url",
		"description",
		"last_updated",
		"flavors",
		"curse_id",
		"wago_id",
		"wowi_id",
		"has_release_json",
		"last_seen",
		"downloads",
		"release_count",
	}
}

// returns the `Project` `p` as a csv row,
// with the columns of `ProjectCSVHeader`, in order.
// a nil `LastSeenDate` is written as an empty cell.
func project_to_csv_row(p Project) []string {
	last_seen := ""
	if p.LastSeenDate != nil {
		last_seen = p.LastSeenDate.Format(time.RFC3339)
	}

	return []string{
		strconv.Itoa(p.ID),
		p.Name,
		p.FullName,
		p.URL,
		p.Description,
		p.UpdatedDate.Format(time.RFC3339),
		strings.Join(p.FlavorList, ","),
		p.ProjectIDMap["x-curse-project-id"],
		p.ProjectIDMap["x-wago-id"],
		p.ProjectIDMap["x-wowi-id"],
		title_case(fmt.Sprintf("%v", p.HasReleaseJSON)),
		last_seen,
		strconv.Itoa(p.Downloads),
		strconv.Itoa(p.ReleaseCount),
	}
}

// reads a csv `row` and returns the `Project` it describes, the reverse of
// `project_to_csv_row`.
// the 'downloads' and 'release_count' columns are optional, as other
// catalogues may not have them. an unreadable date or number is left as its
// zero value. flavors are given their canonical names.
// exits the program when the 'id' column is not an integer.
func project_from_csv_row(row []string) Project {
	project := Project{GithubRepo: repo_from_csv_row(row), FlavorList: []Flavor{}}
	if updated_date, err := time.Parse(time.RFC3339, row[5]); err == nil {
		project.UpdatedDate = updated_date
	}
	if row[6] != "" {
		project.FlavorList = unique_sorted_flavor_list(strings.Split(row[6], ","))
	}
	if len(row) > 11 {
		project.HasReleaseJSON = strings.EqualFold(row[10], "true")
		if last_seen, err := time.Parse(time.RFC3339, row[11]); err == nil {
			project.LastSeenDate = &last_seen
		}
	}
	if len(row) > 13 {
		project.Downloads, _ = strconv.Atoi(row[12])
		project.ReleaseCount, _ = strconv.Atoi(row[13])
	}
	return project
}

// convenience wrapper around a `http.Response`.
type ResponseWrapper struct {
	*http.Response
	Bytes []byte
	Text  string
}

// --- http utils

// logs whether the HTTP request's underlying TCP connection was re-used.
func trace_context() context.Context {
	client_tracer := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			slog.Debug("HTTP connection reuse", "reused", info.Reused, "remote", info.Conn.RemoteAddr())
		},
	}
	return httptrace.WithClientTrace(context.Background(), client_tracer)
}

// --- caching

// how requests were answered during a run, summed across goroutines.
// `Hits` were served from a valid entry without a network request.
// `Revalidated` were stale entries the server confirmed unchanged with `304`.
// `Fetched` were answered by the network with anything other than `304`,
// so the sum of the three is the number of non-`.zip` requests.
type CacheCounters struct {
	Hits        atomic.Int64
	Revalidated atomic.Int64
	Fetched     atomic.Int64
}

// returns a path to the cache directory.
func cache_dir() string {
	return filepath.Join(STATE.CWD, "output") // "/current/working/dir/output"
}

// returns a path to the given `cache_key`.
func cache_path(cache_key string) string {
	return filepath.Join(cache_dir(), cache_key) // "/current/working/dir/output/711f20df1f76da140218e51445a6fc47"
}

// acquires an exclusive lock on the given file descriptor,
// preventing file from being read/written while we're writing to it.
// blocks until the lock is acquired.
func lock_file(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX)
}

// releases the lock on the given file descriptor.
func unlock_file(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
}

// returns a list of cache keys found in the cache directory.
// each key in list can be read with `read_cache_key`.
func cache_entry_list() []string {
	empty_response := []string{}
	dir_entry_list, err := os.ReadDir(cache_dir())
	if err != nil {
		slog.Error("failed to list cache directory", "error", err)
		return empty_response
	}
	file_list := []string{}
	for _, dir_entry := range dir_entry_list {
		if !dir_entry.IsDir() {
			file_list = append(file_list, dir_entry.Name())
		}
	}
	return file_list
}

// creates a key that is unique to the given `req` URL (including query parameters),
// hashed to an MD5 string and prefixed, suffixed.
// the result can be safely used as a filename.
func make_cache_key(req *http.Request) string {
	// inconsistent case and url params etc will cause cache misses
	key := req.URL.String()
	md5sum := md5.Sum([]byte(key))
	cache_key := hex.EncodeToString(md5sum[:]) // fb9f36f59023fbb3681a895823ae9ba0
	if strings.HasPrefix(req.URL.Path, "/search") {
		return cache_key + "-search" // fb9f36f59023fbb3681a895823ae9ba0-search
	}
	if strings.HasSuffix(req.URL.Path, ".zip") {
		return cache_key + "-zip"
	}
	if strings.HasSuffix(req.URL.Path, "/release.json") {
		return cache_key + "-release.json"
	}
	return cache_key
}

// reads the cached response as if it were the result of `httputil.Dumpresponse`,
// a status code, followed by a series of headers, followed by the response body.
func read_cache_entry(cache_key string) (*http.Response, error) {
	fh, err := os.Open(cache_path(cache_key))
	if err != nil {
		return nil, err
	}
	return http.ReadResponse(bufio.NewReader(fh), nil)
}

// zipfile caches are JSON maps of zipfile-entry-filenames => base64-encoded-bytes.
// todo: remove zipped_file_filter
func read_zip_cache_entry(zip_cache_key string, zipped_file_filter func(string) bool) (map[string][]byte, error) {
	empty_response := map[string][]byte{}

	data, err := os.ReadFile(cache_path(zip_cache_key))
	if err != nil {
		return empty_response, err
	}

	cached_zip_file_contents := map[string]string{}
	err = json.Unmarshal(data, &cached_zip_file_contents)
	if err != nil {
		return empty_response, err
	}

	result := map[string][]byte{}
	//placeholder := []byte{0x66, 0xFC, 0x72}
	for zipfile_entry_filename, zipfile_entry_encoded_bytes := range cached_zip_file_contents {
		decoded_bytes, err := base64.StdEncoding.DecodeString(zipfile_entry_encoded_bytes)
		if err != nil {
			return empty_response, err
		}

		if zipped_file_filter(zipfile_entry_filename) {
			result[zipfile_entry_filename] = decoded_bytes
		}
	}

	return result, nil
}

// writes `zip_file_contents` to the cache under `zip_cache_key`,
// as a JSON map of zipfile-entry-filename => base64-encoded-bytes.
// takes an exclusive lock, so concurrent writers wait rather than interleave.
func write_zip_cache_entry(zip_cache_key string, zip_file_contents map[string][]byte) error {
	cached_zip_file_contents := map[string]string{}

	for zipfile_entry, zipfile_entry_bytes := range zip_file_contents {
		cached_zip_file_contents[zipfile_entry] = base64.StdEncoding.EncodeToString(zipfile_entry_bytes)
	}

	json_data, err := json.Marshal(cached_zip_file_contents)
	if err != nil {
		return err
	}

	cache_file_path := cache_path(zip_cache_key)
	fh, err := os.Create(cache_file_path)
	if err != nil {
		return err
	}
	defer fh.Close()

	err = lock_file(fh)
	if err != nil {
		return fmt.Errorf("failed to lock cache file %s: %w", cache_file_path, err)
	}
	defer unlock_file(fh)

	_, err = fh.Write(json_data)
	if err != nil {
		return fmt.Errorf("failed to write to cache file %s: %w", cache_file_path, err)
	}

	return nil
}

// deletes a cache entry from the cache directory using the given `cache_key`.
func remove_cache_entry(cache_key string) error {
	return os.Remove(cache_path(cache_key))
}

// returns true if the given `path` hasn't been modified for a certain duration.
// different paths have different durations.
// assumes `path` exists.
// returns `true` when an error occurs stat'ing `path`.
func cache_expired(path string) bool {
	if STATE.Flags.ScrapeCommand.UseExpiredCache {
		return false
	}

	bits := strings.Split(filepath.Base(path), "-")
	suffix := ""
	if len(bits) == 2 {
		suffix = bits[1]
	}

	var cache_duration_hrs int
	switch suffix {
	case "search":
		cache_duration_hrs = CACHE_DURATION_SEARCH
	case "zip":
		cache_duration_hrs = CACHE_DURATION_ZIP
	case "release.json":
		cache_duration_hrs = CACHE_DURATION_RELEASE_JSON
	default:
		cache_duration_hrs = CACHE_DURATION
	}

	if cache_duration_hrs == -1 {
		return false // cache at given `path` never expires
	}

	stat, err := os.Stat(path)
	if err != nil {
		slog.Warn("failed to stat cache file, assuming missing/bad cache file", "cache-path", path, "expired", true)
		return true
	}

	diff := STATE.RunStart.Sub(stat.ModTime())
	hours := int(math.Floor(diff.Hours()))
	return hours >= cache_duration_hrs
}

// reads the body of `resp` and puts it back, so the caller can still read it.
func peek_body(resp *http.Response) []byte {
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		slog.Debug("failed to read response body", "url", resp.Request.URL, "error", err)
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	return body
}

// a `http.RoundTripper` that sends requests over the network.
// a request waits until Github's rate limits allow it and holds one of the
// `HTTPSem` slots while it is sent. the response updates the shared rate
// limits. the refusal that begins or lengthens a pause is logged with the
// body Github gave for it; refusals of requests already in flight are
// counted and reported when the pause ends.
type LimitedRequest struct{}

func (x LimitedRequest) RoundTrip(req *http.Request) (*http.Response, error) {
	resource := resource_of(req.URL)

	// a pause that begins while this request queues for a slot holds it back
	// too. without this every queued request is sent into the same refusal.
	for {
		STATE.RateGate.wait(resource)
		take_http_token()
		if !STATE.RateGate.paused(resource) {
			break
		}
		release_http_token()
	}

	resp, err := http.DefaultTransport.RoundTrip(req)
	release_http_token()
	if err != nil {
		return resp, err
	}

	header_resource := resp.Header.Get("X-RateLimit-Resource")
	if header_resource != "" && header_resource != resource {
		slog.Debug("rate-limit resource differs from the one expected", "url", req.URL, "expected", resource, "actual", header_resource)
	}

	event := STATE.RateGate.observe(resource, resp.StatusCode, resp.Header)
	if event.kind == LimitNone {
		return resp, nil
	}

	attrs := []any{
		"resource", resource,
		"kind", event.kind,
		"retry-in", event.pause.Round(time.Second),
		"retry-at", event.until.Format("15:04:05"),
		"url", req.URL,
		"response", resp.StatusCode,
		rate_limit_attrs(resp.Header),
		"body", truncate(string(peek_body(resp)), 256),
	}
	switch {
	case !event.extended:
		slog.Debug("rate limited, part of the current pause", attrs...)
	case event.capped:
		slog.Warn("rate limited, unusually long pause capped", attrs...)
	case event.kind == LimitSecondary:
		slog.Warn("secondary rate limit, backing off", attrs...)
	default:
		slog.Info("rate limited", attrs...)
	}
	return resp, nil
}

// attempts per url in `github_download_with_retries_and_backoff` and
// `RetryingRequest`.
// enough for the secondary rate-limit backoff to reach its cap.
var RETRY_ATTEMPTS = 6

// pause after an unsuccessful response that is not a rate limit, such as a 5xx.
var RETRY_PAUSE = 10 * time.Second

// returns `true` when a response with `status` may succeed if sent again.
func is_retryable(status int) bool {
	return status == http.StatusTooManyRequests || status >= 500
}

// a `http.RoundTripper` that sends a request through `LimitedRequest`, and
// sends it again after a pause when the response is a 429 or a 5xx, up to
// `RETRY_ATTEMPTS` times. the pause is `Retry-After` when given, otherwise
// `RETRY_PAUSE`. the last response is returned whatever its status.
// for requests without a body only, as a body cannot be sent twice.
type RetryingRequest struct{}

func (x RetryingRequest) RoundTrip(req *http.Request) (*http.Response, error) {
	for attempt := 1; ; attempt++ {
		resp, err := LimitedRequest{}.RoundTrip(req)
		if err != nil || !is_retryable(resp.StatusCode) || attempt == RETRY_ATTEMPTS {
			return resp, err
		}
		pause := RETRY_PAUSE
		if seconds, ok := header_int(resp.Header, "Retry-After"); ok {
			pause = time.Duration(seconds) * time.Second
		}
		slog.Debug("unsuccessful response, waiting and trying again", "url", req.URL, "response", resp.StatusCode, "attempt", attempt, "pause", pause)
		resp.Body.Close()
		time.Sleep(pause)
	}
}

// returns the header that asks the server to confirm `cached` is unchanged:
// `If-None-Match` with the cached `ETag`, exactly as the server sent it.
// returns `false` when `cached` has no `ETag`.
func revalidation_header(cached *http.Response) (string, string, bool) {
	etag := cached.Header.Get("ETag")
	if etag == "" {
		return "", "", false
	}
	return "If-None-Match", etag, true
}

// a `http.RoundTripper` that caches responses to disk.
type FileCachingRequest struct{}

// serves `req` from the cache when a valid entry exists, otherwise makes the
// request and caches a successful response.
// a stale entry with an `ETag` is revalidated: the request carries
// `If-None-Match`, and a `304` serves the stale entry and makes it valid
// for a full lifetime again. the caller never sees a `304`.
// .zip requests bypass this entirely, see `read_zip_cache_entry`.
// redirects are followed and the final response is stored under the cache key
// of the original request.
// a failure to cache is not a failure to request: the response is still
// returned and the problem is logged.
func (x FileCachingRequest) RoundTrip(req *http.Request) (*http.Response, error) {

	// don't handle zip files at all,
	// their caching is handled differently.
	// see: `read_zip_cache_entry` and `write_zip_cache_entry`.
	if strings.HasSuffix(req.URL.String(), ".zip") {
		return LimitedRequest{}.RoundTrip(req)
	}

	cache_key := make_cache_key(req)    // "711f20df1f76da140218e51445a6fc47"
	cache_path := cache_path(cache_key) // "/current/working/dir/output/711f20df1f76da140218e51445a6fc47"
	cached_resp, err := read_cache_entry(cache_key)
	if err == nil && !cache_expired(cache_path) {
		// a cache entry was found and it's still valid, use that.
		slog.Debug("HTTP GET cache HIT", "url", req.URL, "cache-path", cache_path)
		STATE.Cache.Hits.Add(1)
		return cached_resp, nil
	}
	slog.Debug("HTTP GET cache MISS", "url", req.URL, "cache-path", cache_path, "error", err)

	// a stale entry is kept: the server may confirm it is still current.
	stale_resp := cached_resp
	if err != nil {
		stale_resp = nil
	}
	if stale_resp != nil {
		if name, val, ok := revalidation_header(stale_resp); ok {
			// a round tripper must not modify the request it was given.
			req = req.Clone(req.Context())
			req.Header.Set(name, val)
		}
	}

	resp, err := LimitedRequest{}.RoundTrip(req)
	if err != nil {
		// do not cache error responses
		slog.Error("error with transport", "url", req.URL)
		return resp, err
	}

	if resp.StatusCode == http.StatusNotModified && stale_resp != nil {
		// the server confirmed the stale entry is current.
		resp.Body.Close()
		now := time.Now()
		err = os.Chtimes(cache_path, now, now)
		if err != nil {
			slog.Warn("failed to renew cache entry, it will be revalidated again", "cache-path", cache_path, "error", err)
		}
		slog.Debug("HTTP GET cache revalidated", "url", req.URL, "cache-path", cache_path)
		STATE.Cache.Revalidated.Add(1)
		return stale_resp, nil
	}
	STATE.Cache.Fetched.Add(1)

	if resp.StatusCode == 301 || resp.StatusCode == 302 {
		// we've been redirected to another location.
		// follow the redirect and save it's response under the original cache key.
		// .zip files bypass caching so this should only affect `release.json` files.
		new_url, err := resp.Location()
		if err != nil {
			slog.Error("error with redirect request, no location given", "resp", resp)
			return resp, err
		}
		slog.Debug("request redirected", "requested-url", req.URL, "redirected-to", new_url)

		// make another request, update the `resp`, cache as normal.
		// this allows us to cache regular file like `release.json`.

		// but what happens when the redirect is also redirected?
		// the `client` below isn't attached to this `RoundTrip` transport,
		// so it will keep following redirects, each one sent by `LimitedRequest`.
		// the downside is it will probably create a new connection.
		resp.Body.Close()
		client := http.Client{Transport: LimitedRequest{}}
		resp, err = client.Get(new_url.String())
		if err != nil {
			slog.Error("error with transport handling redirect", "requested-url", req.URL, "redirected-to", new_url, "error", err)
			return resp, err
		}
	}

	if resp.StatusCode > 299 {
		// non-2xx response, skip cache
		slog.Debug("request unsuccessful, skipping cache", "code", resp.StatusCode, "body", string(peek_body(resp)))
		return resp, nil
	}

	fh, err := os.Create(cache_path)
	if err != nil {
		slog.Warn("failed to open cache file for writing", "error", err)
		return resp, nil
	}
	defer fh.Close()

	err = lock_file(fh)
	if err != nil {
		slog.Warn("failed to lock cache file for writing", "cache-path", cache_path, "error", err)
		return resp, nil
	}
	defer unlock_file(fh)

	dumped_bytes, err := httputil.DumpResponse(resp, true)
	if err != nil {
		slog.Warn("failed to dump response to bytes", "error", err)
		return resp, nil
	}

	_, err = fh.Write(dumped_bytes)
	if err != nil {
		slog.Warn("failed to write all bytes in response to cache file", "error", err)
		return resp, nil
	}

	cached_resp, err = read_cache_entry(cache_key)
	if err != nil {
		slog.Warn("failed to read cache file", "error", err)
		return resp, nil
	}
	return cached_resp, nil
}

func user_agent() string {
	return fmt.Sprintf("github-wow-addon-catalogue-go/%v (%v)", APP_VERSION, APP_LOC)
}

// fetches `url` with a GET request, adding each of `headers` to the request.
// the response body is read into memory in full and the response is cached,
// so this is not suitable for large files. see `download_zip` for those.
// a non-2xx response is not an error, inspect `StatusCode` on the result.
func download(url string, headers map[string]string) (ResponseWrapper, error) {
	slog.Debug("HTTP GET", "url", url)
	empty_response := ResponseWrapper{}

	// ---

	req, err := http.NewRequestWithContext(trace_context(), http.MethodGet, url, nil)
	if err != nil {
		return empty_response, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("User-Agent", user_agent())

	for header, header_val := range headers {
		req.Header.Set(header, header_val)
	}

	// ---

	client := STATE.Client
	resp, err := client.Do(req)
	if err != nil {
		return empty_response, fmt.Errorf("failed to fetch '%s': %w", url, err)
	}
	defer resp.Body.Close()

	// ---

	content_bytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return empty_response, fmt.Errorf("failed to read response body: %w", err)
	}

	return ResponseWrapper{
		Response: resp,
		Bytes:    content_bytes,
		Text:     string(content_bytes),
	}, nil
}

// just like `download` but adds an 'authorization' header to the request.
// requests to the API also name the API version and media type.
func github_download(url string) (ResponseWrapper, error) {
	headers := map[string]string{
		"Authorization": "token " + STATE.GithubToken,
	}
	if is_api_url(url) {
		headers["Accept"] = "application/vnd.github+json"
		headers["X-GitHub-Api-Version"] = GITHUB_API_VERSION
	}
	return download(url, headers)
}

// the most bytes read from the start of each matching file in a zip.
// a .toc file's metadata is at its top, and QuestieDB ships .toc files of
// 76 MB that would otherwise be downloaded and cached whole.
var ZIP_ENTRY_MAX_BYTES int64 = 64 * 1024

// returns a map of zipped-filename => uncompressed-bytes of files within a zipfile at `url`
// whose filenames match `zipped_file_filter`.
// only the matched entries are read, using HTTP range requests, so the whole
// zipfile is never downloaded. the remote server must support range requests.
// matched entries are cached and never expire.
func download_zip(url string, headers map[string]string, zipped_file_filter func(string) bool) (map[string][]byte, error) {

	slog.Debug("HTTP GET .zip", "url", url)

	empty_response := map[string][]byte{}

	req, err := http.NewRequestWithContext(trace_context(), http.MethodGet, url, nil)
	if err != nil {
		return empty_response, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("User-Agent", user_agent())

	for header, header_val := range headers {
		req.Header.Set(header, header_val)
	}

	// ---

	cache_key := make_cache_key(req)
	cached_zip_file, err := read_zip_cache_entry(cache_key, zipped_file_filter)
	if err == nil {
		slog.Debug("HTTP GET .zip cache HIT", "url", url, "cache-path", cache_path(cache_key))
		return cached_zip_file, nil
	}

	slog.Debug("HTTP GET .zip cache MISS", "url", url, "cache-path", cache_path(cache_key))

	// ---

	// zips bypass the response cache, see `read_zip_cache_entry`. reading one
	// takes many range requests, to Github and then to the host it redirects
	// to, and a single refused request fails the whole zip, so each is retried.
	client := &http.Client{Transport: RetryingRequest{}}

	// a 'readerat' is an implementation of the built-in Go interface `io.ReaderAt`,
	// that provides a means to jump around within the bytes of a remote file using
	// HTTP Range requests.
	http_readerat, err := httpreaderat.New(client, req, nil)
	if err != nil {
		return empty_response, fmt.Errorf("failed to create a HTTPReaderAt: %w", err)
	}

	// a 'buffered readerat' remembers the bytes read of a `io.ReaderAt` implementation,
	// reducing the number of future reads when the bytes have already been read..
	// in our case it's unlikely to be useful but it also doesn't hurt.
	buffer_size := 1024 * 1024 // 1MiB
	buffered_http_readerat := bufra.NewBufReaderAt(http_readerat, buffer_size)
	zip_rdr, err := zip.NewReader(buffered_http_readerat, http_readerat.Size())

	if err != nil {
		return empty_response, fmt.Errorf("failed to create a zip reader: %w", err)
	}

	file_bytes := map[string][]byte{}
	for _, zipped_file_entry := range zip_rdr.File {
		if zipped_file_filter(zipped_file_entry.Name) {
			slog.Debug("found zip file entry name match", "filename", zipped_file_entry.Name)

			fh, err := zipped_file_entry.Open()
			if err != nil {
				// this file is probably busted, stop trying to read it altogether.
				return empty_response, fmt.Errorf("failed to open zip file entry: %w", err)
			}
			defer fh.Close()

			bl, err := io.ReadAll(io.LimitReader(fh, ZIP_ENTRY_MAX_BYTES))
			if err != nil {
				// again, file is probably busted, abort.
				return empty_response, fmt.Errorf("failed to read zip file entry: %w", err)
			}

			file_bytes[zipped_file_entry.Name] = bl
		}
	}

	write_zip_cache_entry(cache_key, file_bytes)

	return file_bytes, nil
}

// just like `download_zip` but adds an 'authorization' header to the request.
// `url` is a release asset's download url on github.com, not the API, so the
// API's `Accept` and version headers are not sent.
func github_zip_download(url string, zipped_file_filter func(string) bool) (map[string][]byte, error) {
	headers := map[string]string{
		"Authorization": "token " + STATE.GithubToken,
	}
	return download_zip(url, headers, zipped_file_filter)
}

// the requested url does not exist on Github, or Github withholds it for
// legal reasons, such as a DMCA takedown.
var ErrNotFound = errors.New("not found")

// fetches `url` from Github, retrying up to `RETRY_ATTEMPTS` times.
// a rate-limited attempt is not paused here: the `RateGate` holds the next
// attempt back until Github allows it, so this call may block for minutes.
// a 404 or 451 returns `ErrNotFound` immediately and is not retried.
// unlike `download`, a non-2xx response after the final attempt is an error.
func github_download_with_retries_and_backoff(url string) (ResponseWrapper, error) {
	var resp ResponseWrapper
	var err error

	for i := 1; i <= RETRY_ATTEMPTS; i++ {
		resp, err = github_download(url)
		if err != nil {
			return ResponseWrapper{}, err
		}

		// both are permanent, a retry gets the same answer.
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnavailableForLegalReasons {
			return ResponseWrapper{}, ErrNotFound
		}

		if resp.StatusCode == 200 {
			return resp, nil
		}

		// already logged by `LimitedRequest`.
		if classify_limit(resp.StatusCode, resp.Header) != LimitNone {
			continue
		}

		slog.Warn("unsuccessful response from github, waiting and trying again", "url", url, "response", resp.StatusCode, "attempt", i, "body", truncate(resp.Text, 256))
		if i < RETRY_ATTEMPTS {
			time.Sleep(RETRY_PAUSE)
		}
	}

	slog.Error("failed to download url after a number of attempts", "url", url, "num-attempts", RETRY_ATTEMPTS, "last-resp", resp.StatusCode, rate_limit_attrs(resp.Header), "body", truncate(resp.Text, 256))
	return ResponseWrapper{}, errors.New("failed to download url: " + url)
}

// ---

// simplified .toc file parsing.
// keys are lowercased.
// does not handle duplicate keys, last key wins.
func parse_toc_file(filename string, toc_bytes []byte) (map[string]string, error) {
	slog.Info("parsing .toc", "filename", filename)

	toc_bytes, err := elide_bom(toc_bytes)
	if err != nil {
		slog.Warn("failed detecting/eliding BOM in toc file", "filename", filename, "error", err)
	}

	line_list := strings.Split(strings.ReplaceAll(string(toc_bytes), "\r\n", "\n"), "\n")
	interesting_lines := map[string]string{}
	for _, line := range line_list {
		if strings.HasPrefix(line, "##") {
			bits := strings.SplitN(line, ":", 2)
			if len(bits) != 2 {
				slog.Debug("ignoring line in .toc file, key has no value", "filename", filename, "line", line)
				continue
			}
			key, val := bits[0], bits[1]
			key = strings.TrimPrefix(key, "##") // "##Interface:", "## Interface:"
			key = strings.TrimSuffix(key, ":")  // "Interface", " Interface"
			key = strings.TrimSpace(key)        // "Interface"
			key = strings.ToLower(key)          // "interface"
			val = strings.TrimSpace(val)        // "100206"
			slog.Debug("toc", "key", key, "val", val, "filename", filename)
			interesting_lines[key] = val
		}
	}
	return interesting_lines, nil
}

// returns a regular expression that matches against any known flavor.
// ignores word boundaries.
func flavor_regexp() *regexp.Regexp {
	flavor_list := []string{}
	for _, flavor := range FLAVOR_LIST {
		flavor_list = append(flavor_list, string(flavor))
	}
	for flavor_alias := range FLAVOR_ALIAS_MAP {
		flavor_list = append(flavor_list, flavor_alias)
	}
	flavors := strings.Join(flavor_list, "|") // "mainline|wrath|somealias"
	pattern := fmt.Sprintf(`(?i)(?P<flavor>%s)`, flavors)
	return regexp.MustCompile(pattern)
}

// searches given string `v` for a game track.
// it's pretty unsophisticated, be careful.
// returns the flavor that was matched and it's canonical value.
func guess_game_track(v string) (string, Flavor) {
	matches := FLAVOR_REGEXP.FindStringSubmatch(v)

	if len(matches) == 2 {
		// "Foo-Vanilla" => [Foo-Vanilla Vanilla]
		flavor := strings.ToLower(matches[1])
		actual_flavor, is_alias := FLAVOR_ALIAS_MAP[flavor]
		if is_alias {
			return matches[1], actual_flavor
		}
		return matches[1], Flavor(flavor)
	}
	return "", ""
}

var FLAVOR_REGEXP = flavor_regexp()

// builds a regular expression to match .toc filenames and extract known flavors and aliases.
func toc_filename_regexp() *regexp.Regexp {
	flavor_list := []string{}
	for _, flavor := range FLAVOR_LIST {
		flavor_list = append(flavor_list, string(flavor))
	}
	for flavor_alias := range FLAVOR_ALIAS_MAP {
		flavor_list = append(flavor_list, flavor_alias)
	}
	flavors := strings.Join(flavor_list, "|") // "mainline|wrath|somealias"
	pattern := fmt.Sprintf(`(?i)^(?P<name>[\w!'-_. ]+?)(?:[-_](?P<flavor>%s))?\.toc$`, flavors)
	return regexp.MustCompile(pattern)
}

var TOC_FILENAME_REGEXP = toc_filename_regexp()

// parses the given `filename`,
// extracting the filename sans extension and any flavors,
// returning a pair of (filename, flavor).
// matching is case insensitive and flavor, if any, are returned lowercase.
// when flavor is absent, the second value is empty.
// when filename cannot be parsed, both values are empty.
func parse_toc_filename(filename string) (string, Flavor) {
	matches := TOC_FILENAME_REGEXP.FindStringSubmatch(filename)
	if len(matches) == 2 {
		// "Bar.toc" => [Bar.toc Bar]
		return matches[1], ""
	}
	if len(matches) == 3 {
		// "Bar-wrath.toc" => [Bar-wrath.toc, Bar, wrath]
		flavor := strings.ToLower(matches[2])
		actual_flavor, is_alias := FLAVOR_ALIAS_MAP[flavor]
		if is_alias {
			return matches[1], actual_flavor
		}
		return matches[1], flavor
	}
	return "", ""
}

// parses the given `zip_file_entry` 'filename',
// that we expect to look like: 'AddonName/AddonName.toc' or 'AddonName/AddonName-flavor.toc',
// returning `true` when both the dirname and filename sans ext are equal
// and the flavor, if present, is valid.
func is_toc_file(zip_file_entry string) bool {
	// golang doesn't support backreferences, so we can't use ?P= to match previous captures:
	//   fmt.Sprintf(`^(?P<name>[^/]+)[/](?P=name)(?:[-_](?P<flavor>%s%s))?\.toc$`, ids, aliases)
	// instead we'll split on the first path delimiter and match against the rest of the path,
	// ensuring the prefix matches the 'name' capture group.
	bits := strings.SplitN(zip_file_entry, "/", 2)
	if len(bits) != 2 {
		return false
	}
	prefix, rest := bits[0], bits[1]             // "Bar/Bar.toc" => ["Bar", "Bar.toc"]
	filename, flavor := parse_toc_filename(rest) // "Bar.toc" => "Bar", "Bar-Wrath.toc" => "Bar", "wrath"
	slog.Debug("zip file entry", "name", zip_file_entry, "prefix", prefix, "rest", rest, "toc-match", filename, "flavor", flavor)
	if filename != "" {
		if prefix == filename {
			// perfect
			return true
		} else {
			if strings.EqualFold(prefix, filename) {
				// less perfect
				slog.Debug("mixed filename casing", "prefix", prefix, "filename", filename)
				return true
			}

			// edge cases: bundles, where a release contains multiple other addons but none it's own.
			// WOWRainbowUI/RainbowUI-Era
			// WOWRainbowUI/RainbowUI-Retail
			// won't fix

			// edge case: BetterZoneStats-v1.0/BetterZoneStats.toc
			// addon name has suffix '-v1.0' which doesn't match a .toc in `is_toc_file`.
			// improperly structured release, won't fix.

			// edge case: addon name contains flavour: "JadeUI-Classic/JadeUI-Classic.toc"
			// prefix: "JadeUI-Classic"
			// rest:   "JadeUI-Classic.toc"
			// filename: "JadeUI"
			// flavor: "classic"
			// shortcoming in my code, this hack helps
			prefix_match, prefix_flavor := guess_game_track(prefix)
			if prefix_match != "" && prefix_flavor == flavor {
				slog.Debug("edge case, addon name contains flavour", "name", zip_file_entry, "prefix", prefix, "rest", rest, "toc-match", filename, "flavor", flavor)
				return true
			}
		}
	}
	return false
}

// "30403" => "wrath"
func interface_number_to_flavor(interface_val string) (Flavor, error) {
	interface_int, err := strconv.Atoi(strings.TrimSpace(interface_val))
	if err != nil {
		return "", fmt.Errorf("failed to convert interface value to integer: %w", err)
	}

	for _, subrange := range INTERFACE_SUBRANGES {
		if interface_int >= subrange.Min && interface_int <= subrange.Max {
			return subrange.Flavor, nil
		}
	}

	idx := (interface_int / 1_00_00) * 1_00_00 // 12345 => 1 => 10000
	flavor, present := INTERFACE_RANGES[idx]
	if !present {
		return "", fmt.Errorf("interface value out of range: %d", interface_int)
	}
	return flavor, nil
}

// "100206, 40400, 11502" => [mainline, cata, vanilla]
func interface_value_to_flavor_list(interface_val string) ([]Flavor, error) {
	empty_response := []Flavor{}
	flavor_list := []Flavor{}
	for bit := range strings.SplitSeq(interface_val, ",") {
		flavor, err := interface_number_to_flavor(bit)
		if err != nil {
			// one (possibly all) values are bad. fail noisily.
			return empty_response, err
		}
		flavor_list = append(flavor_list, flavor)
	}
	return flavor_list, nil
}

// returns the project IDs in the .toc files `toc_file_map` of the zip file at
// `asset_url`, keyed by .toc field name.
func project_ids_from_toc_files(asset_url string, toc_file_map map[string][]byte) (map[string]string, error) {
	empty_response := map[string]string{}

	if len(toc_file_map) == 0 {
		slog.Debug("no .toc files found in .zip asset while extracting project ids", "url", asset_url)
	}

	project_id_list := []string{
		"x-curse-project-id",
		"x-wago-id",
		"x-wowi-id",
	}

	// so! what happens when an addon bundles another addon and we have multiple .toc files? which one is the correct one?
	// for example, `tullamods/Dominos` bundles `SFX-WoW/Masque_Dominos`.
	// we don't know :(
	// we can split the IDs we find into more and less likely and
	// we can issue a warning if we're still uncertain and stuck with multiple sets of IDs,
	// but ultimately we can't know.

	asset_name := regexp.MustCompile(`[\W_-]`).Split(filepath.Base(asset_url), 2)[0] // note: this only captures 'bar' in 'foo-bar.zip'
	keyval_idx := map[string]map[string]int{}
	project_id_map := map[string]string{}
	uncertain_project_id_map := map[string]string{}

	// shortest .toc filename first, as a bundled addon's .toc is usually the
	// main addon's name with a suffix: "GatherMate.toc" before
	// "GatherMate_Data.toc". the first .toc to give an ID wins, so the result
	// does not depend on map order.
	zipfile_entry_list := slices.SortedFunc(maps.Keys(toc_file_map), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(filepath.Base(a)), len(filepath.Base(b))), strings.Compare(a, b))
	})

	var project_id_map_ptr map[string]string
	for _, zipfile_entry := range zipfile_entry_list {
		toc_bytes := toc_file_map[zipfile_entry]
		// temporary, remove once cache cleaned up
		if !is_toc_file(zipfile_entry) {
			continue
		}

		filename := filepath.Base(zipfile_entry)
		if !strings.HasPrefix(filename, asset_name) {
			project_id_map_ptr = uncertain_project_id_map
		} else {
			project_id_map_ptr = project_id_map
		}

		keyvals, err := parse_toc_file(zipfile_entry, toc_bytes)
		if err != nil {
			return empty_response, fmt.Errorf("failed to parse .toc contents: %w", err)
		}
		for _, key := range project_id_list {
			val, present := keyvals[key]
			if present && val != "" && val != "0" {
				if _, id_set := project_id_map_ptr[key]; !id_set {
					project_id_map_ptr[key] = val
				}
				_, id_present := keyval_idx[key]
				if !id_present {
					keyval_idx[key] = map[string]int{}
				}
				keyval_idx[key][val] += 1
			}
		}
	}

	if len(project_id_map) > 0 {
		return project_id_map, nil
	}

	// issue a warning if we captured ID values from a .toc file that wasn't prefixed with the asset's filename,
	// and there are multiple distinct values for any one ID.
	// for example, if there are two wago IDs.
	if len(uncertain_project_id_map) > 0 && len(toc_file_map) > 1 {
		for _, pid := range project_id_list {
			if len(keyval_idx[pid]) > 1 {
				slog.Warn("project IDs for this project may not be correct", "id-idx", keyval_idx, "prefix", asset_name, "url", asset_url)
				break
			}
		}
	}

	return uncertain_project_id_map, nil
}

// downloads a file asset from a Github release,
// extracts any .toc files from within it,
// parsing their contents,
// and returning a map of any project-ids to their values.
// for example: {"x-wowi-id": "1234", ...}
func extract_project_ids_from_toc_files(asset_url string) (map[string]string, error) {
	toc_file_map, err := github_zip_download(asset_url, is_toc_file)
	if err != nil {
		return map[string]string{}, fmt.Errorf("failed to process remote zip file: %w", err)
	}
	return project_ids_from_toc_files(asset_url, toc_file_map)
}

// sums up all download counts from all assets across all releases.
func calculate_total_downloads(releases []GithubRelease) int {
	total := 0
	for _, release := range releases {
		for _, asset := range release.AssetList {
			total += asset.DownloadCount
		}
	}
	return total
}

// returns the number of releases.
func count_releases(releases []GithubRelease) int {
	return len(releases)
}

// returns the game flavors of the .toc files `toc_file_map` of the zip file
// at `asset_url`, from the filenames of flavor-specific .toc files such as
// "Foo/Foo_Mists.toc", and from the interface versions inside folder-name
// .toc files such as "Foo/Foo.toc".
// a game client loads a folder's flavor-specific .toc in place of its
// folder-name .toc, so an invalid interface version in a folder-name .toc is
// tolerated when its folder has a flavor-specific .toc. it is still invalid.
// Questie uses an interface version of "00000" this way.
// returns `ErrInvalidTocFile` when a folder-name .toc with no flavor-specific
// .toc beside it has a missing or invalid interface version.
func game_flavors_from_toc_files(asset_url string, toc_file_map map[string][]byte) ([]Flavor, error) {
	flavor_list := []Flavor{}
	if len(toc_file_map) == 0 {
		slog.Debug("no .toc files found in .zip asset while extracting game flavors", "url", asset_url)
	}

	// sets of folders, keyed by the folder's path in the zip.
	flavor_specific_dir_set := map[string]bool{}
	invalid_dir_idx := map[string]error{}

	for _, toc_filename := range slices.Sorted(maps.Keys(toc_file_map)) {
		// todo: remove this once cache cleaned up
		if !is_toc_file(toc_filename) {
			continue
		}
		dir := path.Dir(toc_filename)

		_, flavor := parse_toc_filename(toc_filename)
		if flavor != "" {
			slog.Debug("found flavor in .toc filename, not inspecting .toc contents", "flavor", flavor, "url", asset_url)
			flavor_list = append(flavor_list, flavor)
			flavor_specific_dir_set[dir] = true
			continue
		}

		// folder-name .toc, parse the toc contents
		slog.Debug("flavorless .toc file, inspecting .toc contents for flavor", "url", asset_url)
		invalid := func(err error) {
			invalid_dir_idx[dir] = fmt.Errorf("%w: %s in %s: %w", ErrInvalidTocFile, toc_filename, asset_url, err)
		}
		keyvals, err := parse_toc_file(toc_filename, toc_file_map[toc_filename])
		if err != nil {
			invalid(err)
			continue
		}
		interface_value, present := keyvals["interface"]
		if !present {
			invalid(errors.New("no 'interface' value"))
			continue
		}
		flavors, err := interface_value_to_flavor_list(interface_value)
		if err != nil {
			invalid(err)
			continue
		}
		slog.Debug("found flavor(s) in .toc file contents", "flavor", flavors)
		flavor_list = append(flavor_list, flavors...)
	}

	for _, dir := range slices.Sorted(maps.Keys(invalid_dir_idx)) {
		if !flavor_specific_dir_set[dir] {
			return []Flavor{}, invalid_dir_idx[dir]
		}
		slog.Debug("tolerating invalid folder-name .toc, its folder has a flavor-specific .toc", "url", asset_url, "error", invalid_dir_idx[dir])
	}
	return flavor_list, nil
}

// returns the game flavors of the zip file `asset`, see
// `game_flavors_from_toc_files`.
// returns an error when the zip cannot be downloaded or read, rather than no
// flavors, so a failed download is not mistaken for an addon with no flavors.
func extract_game_flavors_from_zip(asset GithubReleaseAsset) ([]Flavor, error) {
	toc_file_map, err := github_zip_download(asset.BrowserDownloadURL, is_toc_file)
	if err != nil {
		return []Flavor{}, fmt.Errorf("failed to process remote zip file %s: %w", asset.BrowserDownloadURL, err)
	}
	return game_flavors_from_toc_files(asset.BrowserDownloadURL, toc_file_map)
}

// a zip file asset and the game flavors it supports.
type flavored_zip struct {
	flavor_list []Flavor
	size        int // bytes
	nolib       bool
}

// returns the size of the zip serving each flavor in `zip_list`, keyed by
// canonical flavor like `unique_sorted_flavor_list`.
// a zip that bundles its libraries is preferred over a 'nolib' zip of the same
// flavor, otherwise the earliest zip in `zip_list` wins.
func zip_size_map(zip_list []flavored_zip) map[Flavor]int {
	size_map := map[Flavor]int{}
	for _, nolib := range []bool{false, true} {
		for _, candidate := range zip_list {
			if candidate.nolib != nolib {
				continue
			}
			for _, flavor := range candidate.flavor_list {
				flavor = canonical_flavor(flavor)
				if _, present := size_map[flavor]; !present {
					size_map[flavor] = candidate.size
				}
			}
		}
	}
	return size_map
}

// returns the value in `doc` at the JSON pointer `pointer`, or nil when absent.
// `doc` is JSON unmarshalled into an `any`.
// "" => doc, "/releases/0/name" => doc["releases"][0]["name"]
func json_pointer_value(doc any, pointer string) any {
	if pointer == "" {
		return doc
	}
	node := doc
	for token := range strings.SplitSeq(strings.TrimPrefix(pointer, "/"), "/") {
		token = strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
		switch typed_node := node.(type) {
		case map[string]any:
			val, present := typed_node[token]
			if !present {
				return nil
			}
			node = val
		case []any:
			idx, err := strconv.Atoi(token)
			if err != nil || idx < 0 || idx >= len(typed_node) {
				return nil
			}
			node = typed_node[idx]
		default:
			return nil
		}
	}
	return node
}

// returns the keyword and the JSON pointer to the schema object holding it.
// "https://example.org/schema.json#/properties/releases/items/additionalProperties" => "additionalProperties", "/properties/releases/items"
func split_keyword_location(absolute_keyword_location string) (string, string) {
	_, fragment, _ := strings.Cut(absolute_keyword_location, "#")
	idx := strings.LastIndex(fragment, "/")
	if idx == -1 {
		return fragment, ""
	}
	return fragment[idx+1:], fragment[:idx]
}

// returns the keys of `v` as a set, or an empty set when `v` is not a JSON object.
func key_set(v any) map[string]bool {
	set := map[string]bool{}
	obj, is_obj := v.(map[string]any)
	if is_obj {
		for key := range obj {
			set[key] = true
		}
	}
	return set
}

// returns the strings in `v` as a set, or an empty set when `v` is not a JSON array.
func string_set(v any) map[string]bool {
	set := map[string]bool{}
	arr, is_arr := v.([]any)
	if is_arr {
		for _, item := range arr {
			str, is_str := item.(string)
			if is_str {
				set[str] = true
			}
		}
	}
	return set
}

// returns the members of `a` absent from `b`, sorted.
func set_difference(a, b map[string]bool) []string {
	diff := []string{}
	for key := range a {
		if !b[key] {
			diff = append(diff, key)
		}
	}
	slices.Sort(diff)
	return diff
}

// returns the property names at fault in an "additionalProperties" or "required" violation.
// `schema_node` is the schema object holding the keyword, `instance` the object that failed.
// returns an empty list for any other keyword.
func offending_property_names(keyword string, schema_node, instance any) []string {
	schema_obj, _ := schema_node.(map[string]any)
	switch keyword {
	case "additionalProperties":
		return set_difference(key_set(instance), key_set(schema_obj["properties"]))
	case "required":
		return set_difference(string_set(schema_obj["required"]), key_set(instance))
	}
	return []string{}
}

// returns `token` escaped for use in a JSON pointer.
func json_pointer_escape(token string) string {
	return strings.ReplaceAll(strings.ReplaceAll(token, "~", "~0"), "/", "~1")
}

// returns the most specific schema violations in `err` with their offending values from `raw`.
// `schema_doc` is the schema `err` came from, as unmarshalled JSON.
// returns an empty list when `err` is not a `*jsonschema.ValidationError`.
func schema_violations(schema_doc any, raw any, err error) []ReleaseDotJsonViolation {
	violation_list := []ReleaseDotJsonViolation{}
	var validation_err *jsonschema.ValidationError
	if !errors.As(err, &validation_err) {
		return violation_list
	}
	var walk func(*jsonschema.ValidationError)
	walk = func(ve *jsonschema.ValidationError) {
		if len(ve.Causes) == 0 {
			keyword, schema_location := split_keyword_location(ve.AbsoluteKeywordLocation)
			instance := json_pointer_value(raw, ve.InstanceLocation)
			name_list := offending_property_names(keyword, json_pointer_value(schema_doc, schema_location), instance)
			for _, name := range name_list {
				violation_list = append(violation_list, ReleaseDotJsonViolation{
					Location: ve.InstanceLocation + "/" + json_pointer_escape(name),
					Keyword:  keyword,
					Value:    name,
					Message:  ve.Message,
				})
			}
			if len(name_list) == 0 {
				violation_list = append(violation_list, ReleaseDotJsonViolation{
					Location: ve.InstanceLocation,
					Keyword:  keyword,
					Value:    instance,
					Message:  ve.Message,
				})
			}
			return
		}
		for _, cause := range ve.Causes {
			walk(cause)
		}
	}
	walk(validation_err)
	return violation_list
}

// returns the number of times each keyword and offending value appears in `failure_list`.
// keys are "keyword:value", "enum:camelot", an absent value is "<nil>".
func tally_violation_values(failure_list []ReleaseDotJsonFailure) map[string]int {
	tally := map[string]int{}
	for _, failure := range failure_list {
		for _, violation := range failure.Violations {
			tally[fmt.Sprintf("%s:%v", violation.Keyword, violation.Value)]++
		}
	}
	return tally
}

// parses `release_dot_json_bytes` into a `ReleaseDotJson`.
// the bytes are validated against the `release.json` schema first, so a
// well-formed but invalid file is an error.
// flavor aliases are not resolved here, they are normalised before output.
// errors are a `*ReleaseDotJsonError`.
func parse_release_dot_json(release_dot_json_bytes []byte) (*ReleaseDotJson, error) {

	var raw any
	err := json.Unmarshal(release_dot_json_bytes, &raw)
	if err != nil {
		return nil, &ReleaseDotJsonError{
			Violations: []ReleaseDotJsonViolation{},
			Err:        fmt.Errorf("failed to unmarshal release.json bytes into a generic struct for validation: %w", err),
		}
	}

	err = STATE.Schema.Validate(raw)
	if err != nil {
		// future: error data is rich, can something nicer be emitted?
		slog.Debug("failed to validate", "raw", raw, "error", err)
		return nil, &ReleaseDotJsonError{
			Violations: schema_violations(STATE.SchemaDoc, raw, err),
			Err:        fmt.Errorf("release.json file failed to validate against schema: %w", err),
		}
	}

	// data is valid, unmarshal to a ReleaseJson

	var release_dot_json ReleaseDotJson
	err = json.Unmarshal(release_dot_json_bytes, &release_dot_json)
	if err != nil {
		return nil, &ReleaseDotJsonError{
			Violations: []ReleaseDotJsonViolation{},
			Err:        fmt.Errorf("failed to parse release.json as JSON: %w", err),
		}
	}

	// coerce game flavor values
	// works but is unnecessary. flavors pulled from the release.json are normalised before output.
	/*
		for i, entry := range release_dot_json.ReleaseJsonEntryList {
			for j, meta := range entry.Metadata {
				actual_flavor, is_alias := FLAVOR_ALIAS_MAP[meta.Flavor]
				if is_alias {
					meta.Flavor = actual_flavor
				}
				release_dot_json.ReleaseJsonEntryList[i].Metadata[j] = meta
			}
			release_dot_json.ReleaseJsonEntryList[i] = entry
		}
	*/

	// ... anything else?

	return &release_dot_json, nil
}

// ---

var ErrNoReleasesFound = fmt.Errorf("does not use Github releases")
var ErrNoReleaseCandidateFound = fmt.Errorf("failed to find a release.json file or a downloadable addon from the assets")

// the release's .zip assets support no game flavor, usually because they
// contain no .toc files and are not addons.
var ErrNoFlavorsFound = errors.New("no game flavors found")

// a .toc file has a missing or invalid value the game needs, such as its
// interface version. the addon is excluded until its author fixes it.
var ErrInvalidTocFile = errors.New("invalid .toc file")

// the repository does not exist on Github: deleted, made private, renamed
// without a redirect or withheld for legal reasons. distinct from `ErrNotFound`, which any missing url
// yields, so a vanished repository can be told apart from a missing asset.
var ErrRepoNotFound = errors.New("repository not found")

// fetches every page of releases for the repository `full_name`,
// newest release first, as Github orders them.
// stops after 100 pages of 100 releases and returns what it has.
func fetch_all_releases_pages(full_name string) ([]GithubRelease, error) {
	all_releases := []GithubRelease{}

	// we can't affect the ordering but (at time of writing) of ~1890 addons:
	// 150 addons > 100  releases
	//  58 addons > 200  releases
	//  32 addons > 300  releases
	//  20 addons > 400  releases
	//  12 addons > 500  releases
	//   9 addons > 600  releases
	//   8 addons > 700  releases
	//   6 addons > 800  releases
	//   3 addons > 900  releases
	//   2 addons > 1000 releases
	per_page := 100
	page := 1

	for {
		releases_url := API_URL + fmt.Sprintf("/repos/%s/releases?page=%d&per_page=%d", full_name, page, per_page)

		resp, err := github_download_with_retries_and_backoff(releases_url)
		if err != nil {
			return nil, fmt.Errorf("failed to download repository release listing (page %d): %w", page, err)
		}

		var release_list []GithubRelease
		err = json.Unmarshal([]byte(resp.Text), &release_list)
		if err != nil {
			return nil, fmt.Errorf("failed to parse repository release listing as JSON (page %d): %w", page, err)
		}

		if len(release_list) == 0 {
			break
		}

		all_releases = append(all_releases, release_list...)

		// a short page is the last page
		if len(release_list) < per_page {
			break
		}

		if page == 100 {
			// 100 * 100 = 10,000 releases
			// max at time of writing is 1.5k
			break
		}

		page++
	}

	return all_releases, nil
}

// returns the release in `release_list` at `release_number`,
// counting back from the most recent: 1 is the latest release, 2 the one
// before it. Github returns releases newest-first and that order is preserved.
// returns `ErrNoReleasesFound` when `release_list` holds fewer than
// `release_number` releases, or when `release_number` is below 1.
func select_release(release_list []GithubRelease, release_number int) (GithubRelease, error) {
	if release_number < 1 || release_number > len(release_list) {
		return GithubRelease{}, ErrNoReleasesFound
	}
	return release_list[release_number-1], nil
}

// scrapes the repository `repo` and returns it as a `Project`.
// game flavors and project IDs come from the `release.json` in the selected
// release, or from the .toc files inside its .zip assets when there is no
// `release.json`.
// download and release counts cover every release, not just the selected one.
// `release_number` selects which release to inspect, counting back from the
// most recent: 1 is the latest release, 2 the one before it. use a later
// release when the latest one is known to be broken, see `REPO_EXCEPTIONS`.
// returns `ErrRepoNotFound` when the repository no longer exists,
// `ErrNoReleasesFound` when it has no releases or fewer than
// `release_number` of them, and `ErrNoReleaseCandidateFound` when the
// selected release has nothing to inspect.
// a repository that cannot be parsed is excluded from the catalogue, so these
// errors are expected rather than exceptional.
// a `*ReleaseDotJsonFailure` is returned, with or without an error, when the
// release's `release.json` cannot be parsed or fails validation.
func parse_repo(repo GithubRepo, release_number int) (Project, *ReleaseDotJsonFailure, error) {
	slog.Info("parsing repo", "repo", repo.FullName)

	var empty_response Project

	all_releases, err := fetch_all_releases_pages(repo.FullName)
	if err != nil {
		// a 404 on the release listing means the repository itself is gone.
		// a repository with releases disabled or none published returns an
		// empty listing, not a 404.
		if errors.Is(err, ErrNotFound) {
			return empty_response, nil, ErrRepoNotFound
		}
		return empty_response, nil, fmt.Errorf("failed to fetch releases: %w", err)
	}

	if len(all_releases) == 0 {
		return empty_response, nil, ErrNoReleasesFound
	}

	total_downloads := calculate_total_downloads(all_releases)
	release_count := count_releases(all_releases)
	slog.Debug("calculated statistics", "repo", repo.FullName, "downloads", total_downloads, "releases", release_count)

	github_release, err := select_release(all_releases, release_number)
	if err != nil {
		return empty_response, nil, err
	}

	// an invalid `release.json` is reported and then ignored, as many are an
	// unrelated file of the same name. the .zip assets are inspected instead.
	var release_dot_json *ReleaseDotJson
	var failure *ReleaseDotJsonFailure
	for _, asset := range github_release.AssetList {
		if asset.Name == "release.json" {
			asset_resp, err := github_download_with_retries_and_backoff(asset.BrowserDownloadURL)
			if err != nil {
				return empty_response, nil, fmt.Errorf("failed to download release.json: %w", err)
			}

			release_dot_json, err = parse_release_dot_json(asset_resp.Bytes)
			if err != nil {
				release_dot_json = nil
				failure = &ReleaseDotJsonFailure{
					Repo:       repo.FullName,
					Release:    github_release.Name,
					URL:        asset.BrowserDownloadURL,
					Message:    err.Error(),
					Violations: []ReleaseDotJsonViolation{},
				}
				if release_dot_json_err, ok := errors.AsType[*ReleaseDotJsonError](err); ok {
					failure.Violations = release_dot_json_err.Violations
				}
			}

			break
		}
	}

	flavor_list := []Flavor{}
	zip_list := []flavored_zip{}
	project_id_map := map[string]string{}

	if release_dot_json != nil {
		slog.Debug("release.json found", "repo", repo.FullName, "release", github_release.Name)

		// ensure at least one release in 'releases' is available
		for _, entry := range release_dot_json.ReleaseJsonEntryList {
			entry_flavor_list := []Flavor{}
			for _, metadata := range entry.Metadata {
				entry_flavor_list = append(entry_flavor_list, metadata.Flavor)
			}
			flavor_list = append(flavor_list, entry_flavor_list...)

			// an entry whose file is not an asset of the release has no size.
			asset_idx := slices.IndexFunc(github_release.AssetList, func(asset GithubReleaseAsset) bool {
				return asset.Name == entry.Filename
			})
			if asset_idx != -1 {
				zip_list = append(zip_list, flavored_zip{entry_flavor_list, github_release.AssetList[asset_idx].Size, entry.NoLib})
			}
		}

		// find the matching asset
		// see `2072/Decursive` for a release.json using multiple releases
		first_release_dot_json_entry := release_dot_json.ReleaseJsonEntryList[0]
		for _, asset := range github_release.AssetList {
			if asset.Name == first_release_dot_json_entry.Filename {
				project_id_map, err = extract_project_ids_from_toc_files(asset.BrowserDownloadURL)
				if err != nil {
					slog.Error("failed to extract project ids from release.json", "error", err)
				}
				break
			}
		}

	} else {

		// there is no release.json file,
		// look for .zip assets instead and try our luck.
		slog.Debug("no release.json found in latest release, looking for .zip file assets instead", "repo", repo.FullName)
		zip_file_asset_list := []GithubReleaseAsset{}
		for _, asset := range github_release.AssetList {
			if asset.ContentType == "application/zip" || asset.ContentType == "application/x-zip-compressed" {
				if strings.HasSuffix(asset.Name, ".zip") {
					zip_file_asset_list = append(zip_file_asset_list, asset)
				}
			}
		}

		if len(zip_file_asset_list) == 0 {
			return empty_response, failure, ErrNoReleaseCandidateFound
		}

		for _, asset := range zip_file_asset_list {
			asset_flavor_list, err := extract_game_flavors_from_zip(asset)
			if err != nil {
				return empty_response, failure, err
			}
			flavor_list = append(flavor_list, asset_flavor_list...)
			zip_list = append(zip_list, flavored_zip{asset_flavor_list, asset.Size, false})
		}

		for _, asset := range zip_file_asset_list {
			project_id_map, err = extract_project_ids_from_toc_files(asset.BrowserDownloadURL)
			if err != nil {
				slog.Error("failed to extract project ids", "error", err)
			}
			if len(project_id_map) != 0 {
				break
			}
		}
	}

	repo.ProjectIDMap = project_id_map
	flavor_list = unique_sorted_flavor_list(flavor_list)
	if len(flavor_list) == 0 {
		return empty_response, failure, ErrNoFlavorsFound
	}

	slog.Debug("found flavors", "flavor-list", flavor_list, "repo", repo.FullName)

	project := Project{
		GithubRepo:     repo,
		UpdatedDate:    github_release.PublishedAtDate,
		FlavorList:     flavor_list,
		HasReleaseJSON: release_dot_json != nil,
		LastSeenDate:   &STATE.RunStart,
		Downloads:      total_downloads,
		ReleaseCount:   release_count,
		ZipSizeMap:     zip_size_map(zip_list),
	}
	return project, failure, nil
}

// returns the repository of each project in `project_list`.
func repo_list_of(project_list []Project) []GithubRepo {
	repo_list := []GithubRepo{}
	for _, project := range project_list {
		repo_list = append(repo_list, project.GithubRepo)
	}
	return repo_list
}

// returns the projects in `project_list` that may stand in for a repository
// that fails to parse for a reason of this program's, such as a failed
// download, keyed by repository ID.
// a project qualifies when it has game flavors and an updated date. when
// several share an ID, the one seen most recently wins, then the later one.
func carried_project_idx(project_list []Project) map[int]Project {
	last_seen := func(project Project) time.Time {
		if project.LastSeenDate == nil {
			return time.Time{}
		}
		return *project.LastSeenDate
	}
	project_idx := map[int]Project{}
	for _, project := range project_list {
		if len(project.FlavorList) == 0 || project.UpdatedDate.IsZero() {
			continue
		}
		existing, present := project_idx[project.ID]
		if !present || !last_seen(project).Before(last_seen(existing)) {
			project_idx[project.ID] = project
		}
	}
	return project_idx
}

// parses many `GithubRepo` structs in to a list of `Project` structs.
// `GithubRepo` structs that fail to parse are excluded from the final list,
// except when the failure is this program's, such as a failed download, and
// `carried_idx` has a previous entry for the repository. that entry is kept.
// also returns every `release.json` failure found.
func parse_repo_list(repo_list []GithubRepo, carried_idx map[int]Project) ([]Project, []ReleaseDotJsonFailure) {
	var wg sync.WaitGroup
	project_chan := make(chan Project, 10)

	var failure_lock sync.Mutex
	failure_list := []ReleaseDotJsonFailure{}

	// the addon's own data is at fault, not this program.
	parse_repo_reporting_failures := func(repo GithubRepo, release_number int) (Project, error) {
		project, failure, err := parse_repo(repo, release_number)
		if failure != nil {
			slog.Warn("invalid release.json, inspecting .zip assets instead", "repo", repo.FullName, "url", failure.URL, "violations", failure.Violations, "error", failure.Message)
			failure_lock.Lock()
			failure_list = append(failure_list, *failure)
			failure_lock.Unlock()
		}
		return project, err
	}

	for _, repo := range repo_list {
		wg.Go(func() {
			project, err := parse_repo_reporting_failures(repo, 1)
			if err != nil {

				// the latest release is known to be broken,
				// try the one before it instead.
				if errors.Is(err, ErrNoReleaseCandidateFound) {
					_, is_awkward := REPO_EXCEPTIONS[repo.FullName]
					if is_awkward {
						project, err = parse_repo_reporting_failures(repo, 2)
					}
				}

				// we may have tried again. if there is still an error, fail as usual.
				if err != nil {
					if errors.Is(err, ErrNoReleasesFound) || errors.Is(err, ErrNoReleaseCandidateFound) {
						slog.Info("undownloadable addon, skipping", "repo", repo.FullName, "error", err)
						return
					}
					// the addon's own data is at fault. its author will find it.
					if errors.Is(err, ErrNoFlavorsFound) || errors.Is(err, ErrInvalidTocFile) {
						slog.Info("unusable addon, skipping", "repo", repo.FullName, "error", err)
						return
					}
					// input files carry repositories that have since been
					// deleted, renamed or made private. nothing to action.
					if errors.Is(err, ErrRepoNotFound) {
						slog.Warn("repository not found, skipping", "repo", repo.FullName)
						return
					}
					// the failure is this program's, such as a failed download.
					// the addon still exists, so its previous entry is kept.
					if carried, present := carried_idx[repo.ID]; present {
						slog.Warn("failed to parse addon, keeping its previous entry", "repo", repo.FullName, "last-seen", carried.LastSeenDate, "error", err)
						project_id_map := carried.ProjectIDMap
						carried.GithubRepo = repo
						carried.ProjectIDMap = project_id_map
						project_chan <- carried
						return
					}
					slog.Error("error parsing GithubRepo into a Project, skipping", "repo", repo.FullName, "error", err)
					return
				}
			}
			project_chan <- project
		})
	}

	// close the chan when everything is done
	go func() {
		wg.Wait()
		close(project_chan)
	}()

	// accumulate the results while waiting for the channel to close.
	project_list := []Project{}
	for v := range project_chan {
		project_list = append(project_list, v)
	}

	// `wg.Wait` has returned once `project_chan` is closed and drained.
	slices.SortFunc(failure_list, func(a, b ReleaseDotJsonFailure) int {
		return strings.Compare(a.Repo, b.Repo)
	})
	return project_list, failure_list
}

// Github serves at most `SEARCH_RESULT_WINDOW` results per query, however many
// results the query actually has. Searches get past this by splitting a query
// into disjoint slices, each with its own window: `size:` for code searches,
// `created:` for repository searches.
var SEARCH_RESULT_WINDOW = 1000

// results per page of search results, the most Github allows.
var SEARCH_PER_PAGE = 100

// a slice reporting more results than this is split rather than fetched.
// far below `SEARCH_RESULT_WINDOW` because Github under-reports `total_count`
// on sliced code searches: a slice reporting 483 was observed serving 693.
// saturation is what actually decides a split, this only avoids the wasted
// pages of an obviously oversized slice.
var SEARCH_SPLIT_THRESHOLD = 500

// upper bound of the initial `size:` slice, in bytes.
// Github's code search only indexes files smaller than 384 KB, so the empty
// range above it is never probed.
var SEARCH_MAX_FILE_SIZE = 384*1024 - 1

// the day repository search slicing starts from, before Github's first
// repository. `created:` slice bounds are counted in days from here.
var SEARCH_EPOCH = time.Date(2007, 1, 1, 0, 0, 0, 0, time.UTC)

// fetches one page of search results.
// separates the bisection logic from the network so it can be tested.
type search_fetcher func(endpoint, search_query string, page, per_page int) (string, error)

// one page of search results, as Github serves it.
// `body` is kept whole for `search_results_to_struct_list`.
type search_page struct {
	body        string
	total_count int  // an estimate on `/search/code`, see `SEARCH_SPLIT_THRESHOLD`
	num_items   int  // a page short of `SEARCH_PER_PAGE` is the last page
	incomplete  bool // Github stopped the search early, results may be missing
}

// reads the page of search results `body`.
// returns an error when `body` lacks the 'total_count' or 'items' fields
// Github always sends, as it is not a page of search results.
func parse_search_page(body string) (search_page, error) {
	fields := gjson.GetMany(body, "total_count", "items", "incomplete_results")
	total_count, items, incomplete := fields[0], fields[1], fields[2]
	if !total_count.Exists() || !items.IsArray() {
		return search_page{}, errors.New("expected fields 'total_count' and 'items' not found")
	}
	return search_page{
		body:        body,
		total_count: int(total_count.Int()),
		num_items:   len(items.Array()),
		incomplete:  incomplete.Bool(),
	}, nil
}

// renders the inclusive range `lo..hi` as a search qualifier on
// `search_query`. the only point where size slicing and date slicing differ:
// everything else in the bisection is range-agnostic.
type slice_qualifier func(search_query string, lo, hi int) string

// adds a `size:lo..hi` qualifier to `search_query`, bounding results to files
// of that many bytes. bounds are inclusive.
// ranges are used rather than the `size:>=n` form, which the API rejects once
// url encoded.
func size_qualifier(search_query string, lo, hi int) string {
	return fmt.Sprintf("%s size:%d..%d", search_query, lo, hi)
}

// adds a `created:lo..hi` qualifier to `search_query`, bounding results to
// repositories created between those days. `lo` and `hi` are days counted
// from `SEARCH_EPOCH`, inclusive. Github evaluates the dates in UTC.
func created_qualifier(search_query string, lo, hi int) string {
	from := SEARCH_EPOCH.AddDate(0, 0, lo).Format(time.DateOnly)
	to := SEARCH_EPOCH.AddDate(0, 0, hi).Format(time.DateOnly)
	return fmt.Sprintf("%s created:%s..%s", search_query, from, to)
}

// the day after today in UTC, as days from `SEARCH_EPOCH`.
// the upper bound of repository search slicing. one day past today because
// Github evaluates `created:` in UTC and the local clock may sit either side
// of the UTC date boundary.
func search_max_created_day() int {
	return int(time.Now().UTC().AddDate(0, 0, 1).Sub(SEARCH_EPOCH).Hours() / 24)
}

// builds the url for one page of search results.
// `sort` and `order` are deliberately absent: `/search/code` ignores them and
// slicing makes them unnecessary on `/search/repositories`.
func search_url(endpoint, search_query string, page, per_page int) string {
	return API_URL + fmt.Sprintf("/search/%s?q=%s&per_page=%d&page=%d", endpoint, url.QueryEscape(search_query), per_page, page)
}

// fetches one page of results from Github.
func github_search_fetcher(endpoint, search_query string, page, per_page int) (string, error) {
	resp, err := github_download_with_retries_and_backoff(search_url(endpoint, search_query, page, per_page))
	if err != nil {
		return "", err
	}
	return resp.Text, nil
}

// fetches page `page` of `search_query`.
// exits the program when the page cannot be fetched or read, because a partial
// catalogue looks like addons have been removed.
func fetch_page(fetch search_fetcher, endpoint, search_query string, page int) search_page {
	body, err := fetch(endpoint, search_query, page, SEARCH_PER_PAGE)
	if err != nil {
		slog.Error("error requesting search results", "endpoint", endpoint, "query", search_query, "page", page, "error", err)
		fatal()
	}
	result, err := parse_search_page(body)
	if err != nil {
		slog.Error("error reading search results", "endpoint", endpoint, "query", search_query, "page", page, "error", err, "body", truncate(body, 256))
		fatal()
	}
	if result.incomplete {
		slog.Warn("Github timed out the search, results may be missing", "endpoint", endpoint, "query", search_query, "page", page)
	}
	return result
}

// fetches the pages of `search_query` that follow `first`, up to the limit of
// Github's result window, returning every page including `first` and whether
// the window was exhausted.
// an exhausted window means results are being missed and the query must be
// narrowed.
// pagination stops on a short page rather than on `total_count`: Github
// under-reports the total on sliced code searches, sometimes by 40% or more,
// and keeps serving results well past it.
func fetch_all_pages(fetch search_fetcher, endpoint, search_query string, first search_page) ([]string, bool) {
	max_page := SEARCH_RESULT_WINDOW / SEARCH_PER_PAGE
	results := []string{}
	current := first
	for page := 1; current.num_items > 0; page++ {
		results = append(results, current.body)
		if current.num_items < SEARCH_PER_PAGE {
			break
		}
		if page >= max_page {
			return results, true
		}
		current = fetch_page(fetch, endpoint, search_query, page+1)
	}
	return results, false
}

// fetches `search_query` restricted to the slice `lo` to `hi` of `qualify`'s
// range, splitting the range in half whenever a slice has more results than
// Github will serve. returns every page fetched across all slices.
// a slice that cannot be split any further and still fills the result window
// is logged at ERROR: its excess results are unreachable.
func search_slice(fetch search_fetcher, qualify slice_qualifier, endpoint, search_query string, lo, hi int) []string {
	sliced_query := qualify(search_query, lo, hi)

	// the first page is also a probe: an oversized slice is split at the cost
	// of one request rather than a full window of pages.
	// only an oversized total is acted on. an empty slice is settled by its
	// first page, which is believed over the count.
	first := fetch_page(fetch, endpoint, sliced_query, 1)
	if lo < hi && first.total_count > SEARCH_SPLIT_THRESHOLD {
		return split_slice(fetch, qualify, endpoint, search_query, lo, hi, first.total_count)
	}

	results, saturated := fetch_all_pages(fetch, endpoint, sliced_query, first)
	if !saturated {
		return results
	}

	// `total_count` said the slice would fit but it didn't.
	// trust the pages over the estimate.
	if lo < hi {
		return split_slice(fetch, qualify, endpoint, search_query, lo, hi, 0)
	}

	slog.Error("search results exceed Github's result window and the slice cannot be narrowed further, results are being missed", "query", sliced_query, "result-window", SEARCH_RESULT_WINDOW)
	return results
}

// splits the range `lo` to `hi` at its midpoint and searches each half.
// `total_count` is for logging only and may be zero when unknown.
func split_slice(fetch search_fetcher, qualify slice_qualifier, endpoint, search_query string, lo, hi, total_count int) []string {
	mid := lo + (hi-lo)/2
	slog.Debug("splitting search slice", "query", search_query, "from", lo, "to", hi, "at", mid, "total-results", total_count)
	results := search_slice(fetch, qualify, endpoint, search_query, lo, mid)
	return append(results, search_slice(fetch, qualify, endpoint, search_query, mid+1, hi)...)
}

// fetches `search_query` restricted to files of `lo` to `hi` bytes,
// bisecting the range to reach past Github's result window.
func search_size_slice(fetch search_fetcher, endpoint, search_query string, lo, hi int) []string {
	return search_slice(fetch, size_qualifier, endpoint, search_query, lo, hi)
}

// fetches `search_query` restricted to repositories created between days `lo`
// and `hi` from `SEARCH_EPOCH`, bisecting the range to reach past Github's
// result window.
func search_created_slice(fetch search_fetcher, endpoint, search_query string, lo, hi int) []string {
	return search_slice(fetch, created_qualifier, endpoint, search_query, lo, hi)
}

// searches Github and returns each page of results as a blob of JSON.
// `endpoint` must be "code" or "repositories".
// searches are partitioned to reach results beyond Github's result window:
// code searches by file size, repository searches by repository creation date.
// exits the program when a page cannot be fetched, because a partial catalogue
// looks like addons have been removed.
func search_github(endpoint string, search_query string) []string {
	slog.Info("searching for repositories", "query", search_query)
	switch endpoint {
	case "code":
		return search_size_slice(github_search_fetcher, endpoint, search_query, 0, SEARCH_MAX_FILE_SIZE)
	case "repositories":
		return search_created_slice(github_search_fetcher, endpoint, search_query, 0, search_max_created_day())
	}
	slog.Error("unsupported endpoint", "endpoint", endpoint, "supported-endpoints", []string{"code", "repositories"})
	fatal()
	return nil
}

// converts a single search result item from a single page of results to a `GithubRepo` struct.
// `search_result` is either a 'code' result or a 'repository' result,
// the two types have different sets of available fields.
func search_result_to_struct(search_result string) (GithubRepo, error) {
	var repo GithubRepo

	// 'code' result, nested value, many missing fields
	repo_field := gjson.Get(search_result, "repository")
	if repo_field.Exists() {
		err := json.Unmarshal([]byte(repo_field.Raw), &repo)
		if err != nil {
			return GithubRepo{}, fmt.Errorf("failed to unmarshal 'code' search result: %w", err)
		}
		return repo, nil
	}

	// 'repository' result
	err := json.Unmarshal([]byte(search_result), &repo)
	if err != nil {
		return GithubRepo{}, fmt.Errorf("failed to unmarshal 'repository' search result: %w", err)
	}
	return repo, nil
}

// converts every item in the pages of search results `page_list` to a
// `GithubRepo` struct.
// exits the program on an item that is not a repository, because a partial
// catalogue looks like addons have been removed.
func search_results_to_struct_list(page_list []string) []GithubRepo {
	results := []GithubRepo{}
	for _, page := range page_list {
		for _, item := range gjson.Get(page, "items").Array() {
			github_repo, err := search_result_to_struct(item.Raw)
			if err == nil && github_repo.Name == "" {
				err = errors.New("search result has no repository name")
			}
			if err != nil {
				slog.Error("bad search result", "search-result", item.Raw, "error", err)
				fatal()
			}
			results = append(results, github_repo)
		}
	}
	return results
}

// a repository may be excluded because it is on a blacklist,
// or because it doesn't match a user provided `filter`.
func is_excluded(blacklist map[string]bool, filter *regexp.Regexp, repo_fullname string) (string, bool) {

	// first, check repo against any given regexp.
	if filter != nil {
		// if the repo name doesn't match the filter pattern, the repo is excluded.
		if !filter.MatchString(repo_fullname) {
			return filter.String(), true
		}
	}

	// then, check against the blacklist
	repo_fullname_lower := strings.ToLower(repo_fullname)
	for prefix := range blacklist {
		prefix_lower := strings.ToLower(prefix) // wasteful, I know
		if strings.HasPrefix(repo_fullname_lower, prefix_lower) {
			return prefix, true
		}
	}
	return "", false
}

// returns a predicate that reports whether a repository is excluded,
// suitable for the `filter_fn` of `read_input_file_list`.
func is_excluded_fn(blacklist map[string]bool, filter *regexp.Regexp) func(GithubRepo) bool {
	return func(repo GithubRepo) bool {
		_, b := is_excluded(blacklist, filter, repo.FullName)
		return b
	}
}

// searches Github for addon repositories, returning them in search order.
// a repository found by more than one search appears once per search:
// `unique_repo_list` keeps the last.
func get_projects(filter *regexp.Regexp) []GithubRepo {
	search_list := [][]string{
		// order is important.
		// 'repositories' results carry more fields than 'code' results and must
		// come last, so they replace 'code' results in `unique_repo_list`.
		// note! as of 2024-04-07 API search results differ from WEB search results,
		// with fewer results and notable absences.
		{"code", "path:.github/workflows bigwigsmods packager"},
		{"code", "path:.github/workflows CF_API_KEY"},
		//{"code", "user:curseforge-mirror"}, // github.com/curseforge-mirror
		{"code", "path:.github/workflows WOWI_API_TOKEN"},
		{"repositories", "topic:wow-addon"},
		{"repositories", "topic:world-of-warcraft-addon"},
		{"repositories", "topic:warcraft-addon"},
		{"repositories", "topics:>2 topic:world-of-warcraft topic:addon"},
	}

	// note: no real savings with async here, Github throttles searches heavily

	repo_list := []GithubRepo{}
	for _, pair := range search_list {
		endpoint, query := pair[0], pair[1]
		search_results := search_github(endpoint, query)
		for _, repo := range search_results_to_struct_list(search_results) {
			pattern, excluded := is_excluded(REPO_BLACKLIST, filter, repo.FullName)
			if !excluded {
				repo_list = append(repo_list, repo)
				continue
			}
			if !WARNED[repo.FullName] {
				slog.Debug("repository ignored", "repo", repo.FullName, "pattern", pattern)
				WARNED[repo.FullName] = true
			}
		}
	}
	return repo_list
}

// --- json i/o

// write a list of Projects as a JSON array to the given `output_file`,
// or to stdout if `output_file` is empty.
// JSON output is used for diffing and may not contain all the data present in CSV output.
func write_json(project_list []Project, output_file string) {
	modified_project_list := []Project{}
	for _, p := range project_list {
		p.LastSeenDate = nil
		modified_project_list = append(modified_project_list, p)
	}

	bytes, err := json.MarshalIndent(modified_project_list, "", "\t")
	if err != nil {
		slog.Error("failed to marshal project list to JSON", "error", err)
		fatal()
	}

	if output_file == "" {
		fmt.Println(string(bytes))
		return
	}

	err = os.WriteFile(output_file, bytes, 0644)
	if err != nil {
		slog.Error("failed to write JSON to file", "output-file", output_file, "error", err)
		fatal()
	}
}

// writes `failure_list` to `output_file`, one JSON object per line.
// creates the parent directory when missing.
func write_release_dot_json_failures(failure_list []ReleaseDotJsonFailure, output_file string) error {
	err := os.MkdirAll(filepath.Dir(output_file), 0755)
	if err != nil {
		return fmt.Errorf("failed to create report directory: %w", err)
	}
	var buf bytes.Buffer
	for _, failure := range failure_list {
		line, err := json.Marshal(failure)
		if err != nil {
			return fmt.Errorf("failed to marshal release.json failure: %w", err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	return os.WriteFile(output_file, buf.Bytes(), 0644)
}

// read a list of Projects from the given JSON file at `path`.
// not recommended. JSON output is used for diffing and may not contain all the data present in CSV output.
func read_json(path string) ([]Project, error) {
	var empty_response []Project
	fh, err := os.Open(path)
	if err != nil {
		return empty_response, fmt.Errorf("failed to open JSON file for reading: %w", err)
	}

	bytes, err := io.ReadAll(fh)
	if err != nil {
		return empty_response, fmt.Errorf("failed to read bytes in JSON file: %w", err)
	}

	project_list := []Project{}
	err = json.Unmarshal(bytes, &project_list)
	if err != nil {
		return empty_response, fmt.Errorf("failed to parse JSON in file: %w", err)
	}

	return project_list, nil
}

// --- csv i/o

// write a list of Projects as CSV to the given `output_file`,
// or to stdout if `output_file` is empty.
func write_csv(project_list []Project, output_file string) {
	output := os.Stdout
	if output_file != "" {
		fh, err := os.Create(output_file)
		if err != nil {
			slog.Error("failed to open file for writing CSV", "output-file", output_file, "error", err)
			fatal()
		}
		defer fh.Close()
		output = fh
	}

	writer := csv.NewWriter(output)
	writer.Write(ProjectCSVHeader())
	for _, project := range project_list {
		writer.Write(project_to_csv_row(project))
	}
	writer.Flush()
}

// read a list of `GithubRepo` structs from the given CSV file at `path`.
// note: a row is a complete `Project` but we use a `GithubRepo` instead as all inputs *must* be parsed.
// CSV structure follows original.
func read_csv(path string) ([]Project, error) {
	empty_response := []Project{}
	fh, err := os.Open(path)
	if err != nil {
		return empty_response, fmt.Errorf("failed to open input file: %w", err)
	}
	defer fh.Close()
	project_list := []Project{}
	rdr := csv.NewReader(fh)

	rdr.Read() // header

	row_list, err := rdr.ReadAll()
	if err != nil {
		return empty_response, fmt.Errorf("failed to read contents of input file: %w", err)
	}
	for _, row := range row_list {
		project_list = append(project_list, project_from_csv_row(row))
	}

	return project_list, nil
}

// bootstrap

// compiles the `release.json` schema used to validate release.json files.
// also returns the schema as unmarshalled JSON.
// the schema is read from `resources/release-json-schema.json`, relative to
// the working directory, so the program must run from its own directory.
// exits the program when the schema is missing or will not compile.
func configure_validator() (*jsonschema.Schema, any) {
	label := "release.json"

	compiler := jsonschema.NewCompiler()
	compiler.Draft = jsonschema.Draft4 // todo: either drop schema version or raise this one
	path := "resources/release-json-schema.json"

	file_bytes, err := os.ReadFile(path)
	if err != nil {
		slog.Error("failed to read the json schema", "path", path)
		fatal()
	}

	err = compiler.AddResource(label, bytes.NewReader(file_bytes))
	if err != nil {
		slog.Error("failed to add schema to compiler", "error", err)
		fatal()
	}
	schema, err := compiler.Compile(label)
	if err != nil {
		slog.Error("failed to compile schema", "error", err)
		fatal()
	}

	var schema_doc any
	err = json.Unmarshal(file_bytes, &schema_doc)
	if err != nil {
		slog.Error("failed to unmarshal schema", "error", err)
		fatal()
	}

	return schema, schema_doc
}

func usage() string {
	return "usage: ./github-wow-addon-catalogue <scrape|dump-release-dot-json|find-duplicates|cache-stats|cache-prune>"
}

// parses `arg_list` into a `Flags` struct, where the first item is the name of
// the running program and the second is the subcommand.
// input and output paths must exist and end in .csv or .json.
// exits the program on any bad argument, and also when `--help` or
// `--version` is given.
func read_flags(arg_list []string) Flags {
	app_flags := Flags{}
	var flagset *flag.FlagSet

	defaults := flag.NewFlagSet("github-wow-addon-catalogue", flag.ContinueOnError)
	help_ptr := defaults.BoolP("help", "h", false, "print this help and exit")
	version_ptr := defaults.BoolP("version", "V", false, "print program version and exit")
	log_level_label_ptr := defaults.String("log-level", "info", "verbosity level. one of: debug, info, warn, error")

	input_file_list := []string{}

	//

	scrape_cmd := ScrapeCommand{}
	scrape_flagset := flag.NewFlagSet("scrape", flag.ExitOnError)
	scrape_flagset.StringArrayVar(&input_file_list, "in", []string{}, "path to extant addons.csv file. input is merged with search results")
	scrape_flagset.StringArrayVar(&scrape_cmd.OutputFileList, "out", []string{}, "write results to file and not stdout")
	scrape_flagset.BoolVar(&scrape_cmd.SkipSearch, "skip-search", false, "don't search Github")
	scrape_flagset.BoolVar(&scrape_cmd.UseExpiredCache, "use-expired-cache", false, "ignore whether a cached file has expired")
	scrape_flagset.StringVar(&scrape_cmd.FilterPattern, "filter", "", "limit catalogue to addons matching regex")

	//

	dump_release_dot_json_flagset := flag.NewFlagSet("release.json-dump", flag.ExitOnError)

	//

	find_dupes_cmd := FindDuplicatesCommand{}
	dupes_flagset := flag.NewFlagSet("find-duplicates", flag.ExitOnError)
	dupes_flagset.StringArrayVar(&input_file_list, "in", []string{}, "path to extant addons.csv file")

	//

	cache_stats_flagset := flag.NewFlagSet("cache-stats", flag.ExitOnError)

	//

	cache_prune_cmd := CachePruneCommand{}
	cache_prune_flagset := flag.NewFlagSet("cache-prune", flag.ExitOnError)
	cache_prune_flagset.StringVar(&cache_prune_cmd.DeleteFlag, "delete", "", "actually delete files when set to 'true' (allowed values: true, false; default is dry-run)")

	//

	// first arg is always the name of the running app.
	// second arg should be the subcommand but could be -h or -V
	var subcommand string
	if len(arg_list) > 1 {
		subcommand = arg_list[1]
	}

	switch subcommand {
	case ScrapeSubCommand:
		flagset = scrape_flagset
		flagset.AddFlagSet(defaults)

	case DumpReleaseDotJsonSubCommand:
		flagset = dump_release_dot_json_flagset
		flagset.AddFlagSet(defaults)

	case FindDuplicatesSubCommand:
		flagset = dupes_flagset
		flagset.AddFlagSet(defaults)

	case CacheStatsSubCommand:
		flagset = cache_stats_flagset
		flagset.AddFlagSet(defaults)

	case CachePruneSubCommand:
		flagset = cache_prune_flagset
		flagset.AddFlagSet(defaults)

	default:
		flagset = defaults
	}

	flagset.Parse(arg_list)

	if help_ptr != nil && *help_ptr {
		fmt.Println(usage())
		flagset.PrintDefaults()
		os.Exit(0)
	}

	if version_ptr != nil && *version_ptr {
		fmt.Println(APP_VERSION)
		os.Exit(0)
	}

	if subcommand == "" || !slices.Contains(KNOWN_SUBCOMMANDS, subcommand) {
		fmt.Println(usage())
		flagset.PrintDefaults()
		fatal()
	}

	for _, input_file := range input_file_list {
		die(!path_exists(input_file), fmt.Sprintf("input path does not exist: %s", input_file))
		ext := filepath.Ext(input_file)
		die(ext == "", fmt.Sprintf("input path has no extension: %s", input_file_list))
		die(ext != ".csv" && ext != ".json", fmt.Sprintf("input path has unsupported extension: %s", ext))
	}
	scrape_cmd.InputFileList = input_file_list
	find_dupes_cmd.InputFileList = input_file_list

	for _, output_file := range scrape_cmd.OutputFileList {
		ext := filepath.Ext(output_file)
		die(ext == "", fmt.Sprintf("output path has no extension: %s", scrape_cmd.OutputFileList))
		die(ext != ".csv" && ext != ".json", fmt.Sprintf("output path has unsupported extension: %s", ext))
	}

	die(scrape_cmd.SkipSearch && len(scrape_cmd.InputFileList) == 0, "cannot skip search if no input files provided")

	if scrape_cmd.FilterPattern != "" {
		pattern, err := regexp.Compile(scrape_cmd.FilterPattern)
		if err != nil {
			slog.Error(fmt.Sprintf("filter could not be compiled to a regular expression: %v", err.Error()))
			fatal()
		}
		scrape_cmd.FilterPatternRegexp = pattern
	}

	// Validate cache-prune --delete flag
	if subcommand == CachePruneSubCommand && cache_prune_cmd.DeleteFlag != "" {
		switch cache_prune_cmd.DeleteFlag {
		case "true":
			cache_prune_cmd.Delete = true
		case "false":
			cache_prune_cmd.Delete = false
		default:
			die(true, fmt.Sprintf("--delete flag requires explicit value 'true' or 'false', got: %s", cache_prune_cmd.DeleteFlag))
		}
	}

	log_level_label_map := map[string]slog.Level{
		"debug": slog.LevelDebug,
		"info":  slog.LevelInfo,
		"warn":  slog.LevelWarn,
		"error": slog.LevelError,
	}
	log_level, present := log_level_label_map[*log_level_label_ptr]
	die(!present, fmt.Sprintf("unknown log level: %s", *log_level_label_ptr))
	app_flags.LogLevel = log_level

	//

	app_flags.SubCommand = subcommand
	app_flags.ScrapeCommand = scrape_cmd
	app_flags.FindDuplicatesCommand = find_dupes_cmd
	app_flags.CachePruneCommand = cache_prune_cmd

	return app_flags
}

// reads each path in `input_file_list` as CSV or JSON, chosen by file
// extension, and returns the projects found in all of them.
// `filter_fn` drops a repository when it returns `true`. a nil `filter_fn`
// keeps everything.
// an empty `input_file_list` is not an error.
func read_input_file_list(input_file_list []string, filter_fn func(GithubRepo) bool) ([]Project, error) {
	empty_response := []Project{}
	if len(input_file_list) == 0 {
		return empty_response, nil
	}

	slog.Info("reading addons from input file(s)", "path-list", input_file_list)
	input_repo_list := []Project{}
	for _, input_file := range input_file_list {
		ext := filepath.Ext(input_file)
		var repo_list []Project
		var err error

		switch ext {
		case ".csv":
			repo_list, err = read_csv(input_file)
		case ".json":
			repo_list, err = read_json(input_file)
		}
		if err != nil {
			return empty_response, err
		}
		slog.Info("found addons", "num", len(repo_list), "input-file", input_file, "filtered", STATE.Flags.ScrapeCommand.FilterPattern != "")
		input_repo_list = append(input_repo_list, repo_list...)
	}

	filtered_input_repo_list := []Project{}
	if filter_fn != nil {
		for _, repo := range input_repo_list {
			if !filter_fn(repo.GithubRepo) {
				filtered_input_repo_list = append(filtered_input_repo_list, repo)
			}
		}
	} else {
		filtered_input_repo_list = input_repo_list
	}

	// todo: validate

	slog.Info("final addons", "num", len(filtered_input_repo_list), "num-input-files", len(STATE.Flags.ScrapeCommand.InputFileList), "filtered", STATE.Flags.ScrapeCommand.FilterPattern != "")
	return filtered_input_repo_list, nil
}

// removes duplicate repositories from `github_repo_list`, returning the
// remainder sorted by full name.
// entries sharing an ID are the same repository: later entries override
// earlier ones, so search results override input file entries and a second
// input file overrides the first.
// entries sharing a full name but not an ID are a repository that was deleted
// and created again: the highest ID is the current one, the others are stale.
func unique_repo_list(github_repo_list []GithubRepo) []GithubRepo {
	id_idx := map[int]GithubRepo{}
	for _, repo := range github_repo_list {
		id_idx[repo.ID] = repo
	}

	// Github repository names are case-insensitive.
	name_idx := map[string]GithubRepo{}
	for _, repo := range id_idx {
		key := strings.ToLower(repo.FullName)
		existing, present := name_idx[key]
		if !present || repo.ID > existing.ID {
			name_idx[key] = repo
		}
	}

	unique_github_repo_list := slices.SortedFunc(maps.Values(name_idx), func(a, b GithubRepo) int {
		return strings.Compare(a.FullName, b.FullName)
	})
	slog.Info("de-duplicated addons", "num", len(github_repo_list), "unique", len(unique_github_repo_list))
	return unique_github_repo_list
}

// searches Github for addons, merges them with any input files, parses each
// one and writes the catalogue.
// writes to the paths given by `--out`, or to stdout as JSON when there are
// none.
// exits the program when the Github token is missing or an input file cannot
// be read.
func scrape() {
	if STATE.GithubToken == "" {
		slog.Error("Environment variable 'ADDONS_CATALOGUE_GITHUB_TOKEN' not set")
		fatal()
	}

	filter_fn := is_excluded_fn(REPO_BLACKLIST, STATE.Flags.ScrapeCommand.FilterPatternRegexp)
	input_project_list, err := read_input_file_list(STATE.Flags.ScrapeCommand.InputFileList, filter_fn)
	if err != nil {
		slog.Error("failed to read input file(s)", "error", err)
		fatal()
	}
	github_repo_list := repo_list_of(input_project_list)

	if !STATE.Flags.ScrapeCommand.SkipSearch {
		slog.Info("searching for addons")
		search_results := get_projects(STATE.Flags.ScrapeCommand.FilterPatternRegexp)
		slog.Info("search results", "num", len(search_results))
		github_repo_list = append(github_repo_list, search_results...)
	}

	github_repo_list = unique_repo_list(github_repo_list)

	slog.Info("parsing addons")
	project_list, failure_list := parse_repo_list(github_repo_list, carried_project_idx(input_project_list))
	slog.Info("addons parsed", "num", len(github_repo_list), "viable", len(project_list))

	failure_report := filepath.Join(report_dir(), fmt.Sprintf("release-json-failures-%s.jsonl", STATE.RunStart.Format("2006-01-02")))
	err = write_release_dot_json_failures(failure_list, failure_report)
	if err != nil {
		slog.Error("failed to write release.json failure report", "output-file", failure_report, "error", err)
	} else {
		slog.Info("release.json failures", "num", len(failure_list), "values", tally_violation_values(failure_list), "output-file", failure_report)
	}

	slices.SortFunc(project_list, func(a, b Project) int {
		return strings.Compare(a.FullName, b.FullName)
	})

	if len(STATE.Flags.ScrapeCommand.OutputFileList) > 0 {
		for _, output_file := range STATE.Flags.ScrapeCommand.OutputFileList {
			ext := filepath.Ext(output_file)
			switch ext {
			case ".csv":
				write_csv(project_list, output_file)
			case ".json":
				write_json(project_list, output_file)
			}
			slog.Info(fmt.Sprintf("wrote %s file", ext), "output-file", output_file)
		}
	} else {
		write_json(project_list, "")
	}

	slog.Info("cache use", "hits", STATE.Cache.Hits.Load(), "revalidated", STATE.Cache.Revalidated.Load(), "fetched", STATE.Cache.Fetched.Load())
}

// ---

// prints release.json files to stdout one per line.
// the output can be fed into the `ogri-la/release.json-validator` project.
func dump_release_dot_json() {
	jsonl := []map[string]any{}
	for _, cache_file := range cache_entry_list() {
		if strings.HasSuffix(cache_file, "-release.json") {
			resp, err := read_cache_entry(cache_file)
			if err != nil {
				slog.Warn("failed to reach cache file", "cache-file", cache_file, "error", err)
				continue
			}

			cache_file_bytes, err := io.ReadAll(resp.Body)
			if err != nil {
				slog.Warn("failed to read bytes of cache response", "cache-file", cache_file, "error", err)
				continue
			}

			// read json data into a simple struct
			var gen map[string]any
			err = json.Unmarshal(cache_file_bytes, &gen)
			if err != nil {
				slog.Warn("failed to unmarshal cached release.json bytes", "cache-file", cache_file, "error", err)
				continue
			}

			jsonl = append(jsonl, gen)
		}
	}

	for _, line := range jsonl {
		json_bytes, err := json.Marshal(line)
		if err != nil {
			slog.Warn("failed to marshal release.json data", "error", err)
			continue
		}
		fmt.Println(string(json_bytes))
	}
}

// ---

// find addons in input list of addons that share sources.
// a 'source' is a project ID like x-wowi-id or x-curse-project-id.
func find_duplicates() {
	input_project_list, err := read_input_file_list(STATE.Flags.FindDuplicatesCommand.InputFileList, nil)
	if err != nil {
		slog.Error("failed to read input files", "error", err)
		fatal()
	}
	github_repo_list := unique_repo_list(repo_list_of(input_project_list))

	idx := map[string][]GithubRepo{}
	for _, repo := range github_repo_list {
		for key, val := range repo.ProjectIDMap {
			if val == "0" {
				// edge case, several addons seem to just set this to zero. ignore.
				// even though this has been fixed higher up, it may still be introduced via outside addons.csv
				continue
			}

			idx_key := key + ": " + val // x-wago-id: 1234567
			grp, present := idx[idx_key]
			if !present {
				grp = []GithubRepo{}
			}
			grp = append(grp, repo)
			idx[idx_key] = grp
		}
	}

	for key, repo_list := range idx {
		if len(repo_list) < 2 {
			continue
		}

		repo_name_list := []string{}   // ["foo/bar", "bar/baz"]
		owner_idx := map[string]bool{} // {"foo": ..., "bar": ...}
		for _, repo := range repo_list {
			repo_name_list = append(repo_name_list, repo.FullName)
			owner, _, _ := strings.Cut(repo.FullName, "/") // ["foo/bar", "foo/baz"] => "foo"
			owner_idx[owner] = true
		}

		// ignore repo bundles that share the same owner
		if len(owner_idx) < 2 {
			continue
		}

		// ignore repo bundles that are known cases
		is_known_case := false
		for _, known_case := range KNOWN_DUPLICATE_LIST {
			if array_sorted_equal(repo_name_list, known_case) {
				is_known_case = true
				break
			}
		}
		if is_known_case {
			continue
		}

		fmt.Println(key)
		for i, repo := range repo_list {
			fmt.Printf("[%d] %s %v\n", i+1, repo.FullName, repo)
		}
		fmt.Println("---")
	}
}

// ---

type CacheFileStats struct {
	Count     int
	TotalSize int64
	MinSize   int64
	MaxSize   int64
	AvgSize   int64
	P95Size   int64
	MinAge    time.Duration
	MaxAge    time.Duration
	AvgAge    time.Duration
	Sizes     []int64         // for percentile calculation
	Ages      []time.Duration // for percentile calculation
}

// returns the value at `percentile` in `sorted_values`,
// where `percentile` is a fraction between 0 and 1.
// `sorted_values` must be sorted ascending, this is not checked.
// an empty `sorted_values` returns 0.
func calculate_percentile(sorted_values []int64, percentile float64) int64 {
	if len(sorted_values) == 0 {
		return 0
	}
	index := int(float64(len(sorted_values)) * percentile)
	if index >= len(sorted_values) {
		index = len(sorted_values) - 1
	}
	return sorted_values[index]
}

// prints size and age statistics for the cache to stdout,
// overall and then broken down by cache entry type.
func cache_stats() {
	cache_entries := cache_entry_list()
	if len(cache_entries) == 0 {
		fmt.Println("Cache is empty")
		return
	}

	stats_map := map[string]*CacheFileStats{
		"search":       {MinSize: math.MaxInt64, MinAge: time.Duration(math.MaxInt64), Sizes: []int64{}, Ages: []time.Duration{}},
		"zip":          {MinSize: math.MaxInt64, MinAge: time.Duration(math.MaxInt64), Sizes: []int64{}, Ages: []time.Duration{}},
		"release.json": {MinSize: math.MaxInt64, MinAge: time.Duration(math.MaxInt64), Sizes: []int64{}, Ages: []time.Duration{}},
		"other":        {MinSize: math.MaxInt64, MinAge: time.Duration(math.MaxInt64), Sizes: []int64{}, Ages: []time.Duration{}},
	}

	overall_stats := &CacheFileStats{
		MinSize: math.MaxInt64,
		MinAge:  time.Duration(math.MaxInt64),
		Sizes:   []int64{},
		Ages:    []time.Duration{},
	}

	for _, cache_file := range cache_entries {
		cache_file_path := cache_path(cache_file)
		info, err := os.Stat(cache_file_path)
		if err != nil {
			slog.Warn("failed to stat cache file", "cache-file", cache_file, "error", err)
			continue
		}

		var cache_type string
		if strings.HasSuffix(cache_file, "-search") {
			cache_type = "search"
		} else if strings.HasSuffix(cache_file, "-zip") {
			cache_type = "zip"
		} else if strings.HasSuffix(cache_file, "-release.json") {
			cache_type = "release.json"
		} else {
			cache_type = "other"
		}

		size := info.Size()
		age := STATE.RunStart.Sub(info.ModTime())

		// per-type
		stats := stats_map[cache_type]
		stats.Count++
		stats.TotalSize += size
		if size < stats.MinSize {
			stats.MinSize = size
		}
		if size > stats.MaxSize {
			stats.MaxSize = size
		}
		stats.Sizes = append(stats.Sizes, size)
		stats.Ages = append(stats.Ages, age)

		// running average: avg_new = avg_old + (value - avg_old) / n
		stats.AvgAge = stats.AvgAge + time.Duration((age.Nanoseconds()-stats.AvgAge.Nanoseconds())/int64(stats.Count))

		if age < stats.MinAge {
			stats.MinAge = age
		}
		if age > stats.MaxAge {
			stats.MaxAge = age
		}

		// overall
		overall_stats.Count++
		overall_stats.TotalSize += size
		if size < overall_stats.MinSize {
			overall_stats.MinSize = size
		}
		if size > overall_stats.MaxSize {
			overall_stats.MaxSize = size
		}
		overall_stats.Sizes = append(overall_stats.Sizes, size)
		overall_stats.Ages = append(overall_stats.Ages, age)

		// running average: avg_new = avg_old + (value - avg_old) / n
		overall_stats.AvgAge = overall_stats.AvgAge + time.Duration((age.Nanoseconds()-overall_stats.AvgAge.Nanoseconds())/int64(overall_stats.Count))

		if age < overall_stats.MinAge {
			overall_stats.MinAge = age
		}
		if age > overall_stats.MaxAge {
			overall_stats.MaxAge = age
		}
	}

	// calculate size averages and percentiles (age average computed incrementally)
	for _, stats := range stats_map {
		if stats.Count > 0 {
			stats.AvgSize = stats.TotalSize / int64(stats.Count)

			slices.Sort(stats.Sizes) // `calculate_percentile` needs sorted input
			stats.P95Size = calculate_percentile(stats.Sizes, 0.95)
		} else {
			stats.MinSize = 0
		}
	}

	if overall_stats.Count > 0 {
		overall_stats.AvgSize = overall_stats.TotalSize / int64(overall_stats.Count)

		slices.Sort(overall_stats.Sizes)
		overall_stats.P95Size = calculate_percentile(overall_stats.Sizes, 0.95)
	}

	fmt.Println("Cache Statistics")
	fmt.Println("================")
	fmt.Println()

	// overall
	fmt.Println("Overall:")
	fmt.Printf("  Files:       %d\n", overall_stats.Count)
	fmt.Printf("  Total Size:  %s (%d bytes)\n", format_bytes(overall_stats.TotalSize), overall_stats.TotalSize)
	fmt.Printf("  Min Size:    %s\n", format_bytes(overall_stats.MinSize))
	fmt.Printf("  Max Size:    %s\n", format_bytes(overall_stats.MaxSize))
	fmt.Printf("  Avg Size:    %s\n", format_bytes(overall_stats.AvgSize))
	fmt.Printf("  95th pct:    %s\n", format_bytes(overall_stats.P95Size))
	fmt.Printf("  Min Age:     %s\n", format_duration(overall_stats.MinAge))
	fmt.Printf("  Max Age:     %s\n", format_duration(overall_stats.MaxAge))
	fmt.Printf("  Avg Age:     %s\n", format_duration(overall_stats.AvgAge))
	fmt.Println()

	// per-type
	type_order := []string{"search", "release.json", "zip", "other"}
	for _, cache_type := range type_order {
		stats := stats_map[cache_type]
		if stats.Count == 0 {
			continue
		}

		fmt.Printf("%s:\n", title_case(cache_type))
		fmt.Printf("  Files:       %d\n", stats.Count)
		fmt.Printf("  Total Size:  %s (%d bytes)\n", format_bytes(stats.TotalSize), stats.TotalSize)
		fmt.Printf("  Min Size:    %s\n", format_bytes(stats.MinSize))
		fmt.Printf("  Max Size:    %s\n", format_bytes(stats.MaxSize))
		fmt.Printf("  Avg Size:    %s\n", format_bytes(stats.AvgSize))
		fmt.Printf("  95th pct:    %s\n", format_bytes(stats.P95Size))
		fmt.Printf("  Min Age:     %s\n", format_duration(stats.MinAge))
		fmt.Printf("  Max Age:     %s\n", format_duration(stats.MaxAge))
		fmt.Printf("  Avg Age:     %s\n", format_duration(stats.AvgAge))
		fmt.Println()
	}
}

func format_bytes(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(bytes)/float64(div), "KMGTPE"[exp])
}

func format_duration(d time.Duration) string {
	if d < 0 {
		return fmt.Sprintf("-%s", format_duration(-d))
	}
	if d < time.Minute {
		return fmt.Sprintf("%.0fs", d.Seconds())
	}
	if d < time.Hour {
		return fmt.Sprintf("%.1fm", d.Minutes())
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%.1fh", d.Hours())
	}
	return fmt.Sprintf("%.1fd", d.Hours()/24)
}

// ---

// removes expired cache files, using the expiry for each file's type.
// zero-byte files are removed whatever their age.
// entries that never expire are still removed once they reach 365 days,
// so the cache cannot grow without bound.
// reports what it would remove and removes nothing unless `--delete=true`
// is given.
func cache_prune() {
	cache_entries := cache_entry_list()
	if len(cache_entries) == 0 {
		fmt.Println("Cache is empty")
		return
	}

	dry_run := !STATE.Flags.CachePruneCommand.Delete
	max_age_days := 365 // cap "never expire" to 365 days

	if dry_run {
		fmt.Println("DRY RUN - files that would be deleted:")
		fmt.Println()
	} else {
		fmt.Println("Deleting expired cache files...")
		fmt.Println()
	}

	removed_count := 0
	removed_size := int64(0)
	kept_count := 0

	for _, cache_file := range cache_entries {
		cache_file_path := cache_path(cache_file)
		info, err := os.Stat(cache_file_path)
		if err != nil {
			slog.Warn("failed to stat cache file", "cache-file", cache_file, "error", err)
			continue
		}

		size := info.Size()
		age := STATE.RunStart.Sub(info.ModTime())

		if size == 0 {
			if dry_run {
				fmt.Printf("  %s (0 bytes, %s old) - zero-byte file\n", cache_file, format_duration(age))
			} else {
				err := remove_cache_entry(cache_file)
				if err != nil {
					slog.Warn("failed to remove cache file", "cache-file", cache_file, "error", err)
				} else {
					slog.Debug("removed zero-byte cache file", "cache-file", cache_file)
				}
			}
			removed_count++
			removed_size += size
			continue
		}

		// expiry
		var cache_type string
		var expiry_hours int

		bits := strings.Split(filepath.Base(cache_file_path), "-")
		suffix := ""
		if len(bits) == 2 {
			suffix = bits[1]
		}

		switch suffix {
		case "search":
			cache_type = "search"
			expiry_hours = CACHE_DURATION_SEARCH
		case "zip":
			cache_type = "zip"
			expiry_hours = CACHE_DURATION_ZIP
		case "release.json":
			cache_type = "release.json"
			expiry_hours = CACHE_DURATION_RELEASE_JSON
		default:
			cache_type = "other"
			expiry_hours = CACHE_DURATION
		}

		if expiry_hours == -1 {
			expiry_hours = max_age_days * 24
		}

		age_hours := int(math.Floor(age.Hours()))
		expired := age_hours >= expiry_hours

		if expired {
			if dry_run {
				fmt.Printf("  %s (%s, %s old, type: %s, expires: %dh)\n",
					cache_file, format_bytes(size), format_duration(age), cache_type, expiry_hours)
			} else {
				err := remove_cache_entry(cache_file)
				if err != nil {
					slog.Warn("failed to remove cache file", "cache-file", cache_file, "error", err)
				} else {
					slog.Debug("removed expired cache file", "cache-file", cache_file, "type", cache_type, "age", age)
				}
			}
			removed_count++
			removed_size += size
		} else {
			kept_count++
		}
	}

	fmt.Println()
	if dry_run {
		fmt.Printf("Would remove: %d files (%s)\n", removed_count, format_bytes(removed_size))
		fmt.Printf("Would keep:   %d files\n", kept_count)
		fmt.Println()
		fmt.Println("Run with --delete to actually delete these files")
	} else {
		fmt.Printf("Removed: %d files (%s)\n", removed_count, format_bytes(removed_size))
		fmt.Printf("Kept:    %d files\n", kept_count)
	}
}

// ---

// records at this level and above are also written to the log file,
// whatever `--log-level` is.
var LOG_FILE_LEVEL = slog.LevelWarn

// directory of the reports a run writes.
// a subdirectory of the cache directory, so cache commands do not treat a
// report as a cache entry.
func report_dir() string {
	return filepath.Join(cache_dir(), "reports")
}

// path of the log file for a run started at `run_start`.
// there is one file per day and each run appends to it.
func log_file_path(run_start time.Time) string {
	return filepath.Join(report_dir(), fmt.Sprintf("log-%s.jsonl", run_start.Format(time.DateOnly)))
}

// opens the log file at `path` for appending, creating it and its directory.
func open_log_file(path string) (*os.File, error) {
	err := os.MkdirAll(filepath.Dir(path), 0755)
	if err != nil {
		return nil, err
	}
	return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
}

// returns a handler that writes records at `level` and above to `console`,
// and records at `LOG_FILE_LEVEL` and above to `log_file` as JSON lines.
// each line in `log_file` carries `run_start`, so runs that share a file can
// be told apart. its times are in UTC, like `run_start` and the file name.
// a nil `log_file` writes to `console` only.
func log_handler(console io.Writer, level slog.Level, log_file io.Writer, run_start time.Time) slog.Handler {
	console_handler := tint.NewHandler(console, &tint.Options{Level: level})
	if log_file == nil {
		return console_handler
	}
	utc_time := func(groups []string, attr slog.Attr) slog.Attr {
		if attr.Value.Kind() == slog.KindTime {
			attr.Value = slog.TimeValue(attr.Value.Time().UTC())
		}
		return attr
	}
	file_options := &slog.HandlerOptions{Level: LOG_FILE_LEVEL, ReplaceAttr: utc_time}
	file_handler := slog.NewJSONHandler(log_file, file_options).
		WithAttrs([]slog.Attr{slog.Time("run-start", run_start.UTC())})
	return slog.NewMultiHandler(console_handler, file_handler)
}

// builds the global `State`, fixing the run start time that cache expiry is
// measured against.
// exits the program when the working directory or the schema cannot be read.
func init_state() *State {
	state := &State{
		RunStart: time.Now().UTC(),
	}

	cwd, err := os.Getwd()
	if err != nil {
		slog.Error("couldn't find the current working dir to set a writable location", "error", err)
		fatal()
	}
	state.CWD = cwd

	// attach a HTTP client to global state to reuse HTTP connections
	state.Client = &http.Client{}
	state.Client.Transport = &FileCachingRequest{}
	state.RateGate = new_rate_gate()

	state.Schema, state.SchemaDoc = configure_validator()

	return state
}

// builds the global `STATE` and configures logging.
// does nothing under test, so tests that need `STATE` must set it up
// themselves.
func init() {
	if is_testing() {
		return
	}

	STATE = init_state()
	STATE.Flags = read_flags(os.Args)

	// the log file is opened once and never closed: records are written
	// unbuffered, so nothing is lost when the program exits.
	var log_file io.Writer
	log_path := log_file_path(STATE.RunStart)
	fh, log_file_err := open_log_file(log_path)
	if log_file_err == nil {
		log_file = fh
	}
	slog.SetDefault(slog.New(log_handler(os.Stderr, STATE.Flags.LogLevel, log_file, STATE.RunStart)))
	if log_file_err != nil {
		slog.Warn("failed to open log file, warnings and errors are not being captured", "log-file", log_path, "error", log_file_err)
	}

	token, _ := os.LookupEnv("ADDONS_CATALOGUE_GITHUB_TOKEN")
	STATE.GithubToken = token
}

func main() {
	switch STATE.Flags.SubCommand {
	case ScrapeSubCommand:
		scrape()

	case DumpReleaseDotJsonSubCommand:
		dump_release_dot_json()

	case FindDuplicatesSubCommand:
		find_duplicates()

	case CacheStatsSubCommand:
		cache_stats()

	case CachePruneSubCommand:
		cache_prune()
	}
}
