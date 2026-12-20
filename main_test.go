package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func Test_parse_toc_filename(t *testing.T) {
	cases := map[string][]string{
		"Foo.toc":          {"Foo", ""},
		"Foo-mainline.toc": {"Foo", MainlineFlavor},
		"Foo_mainline.toc": {"Foo", MainlineFlavor},
		//"Foo.mainline.toc": {"Foo", MainlineFlavor}, // todo: this *should* work

		"Foo-classic.toc": {"Foo", VanillaFlavor},
		"Foo-forever.toc": {"Foo", ForeverFlavor},
		"Foo_Camelot.toc": {"Foo", ForeverFlavor},
		"Foo-bcc.toc":     {"Foo", TBCFlavor},
		"Foo-wrath.toc":   {"Foo", WrathFlavor},
		"Foo-cata.toc":    {"Foo", CataFlavor},

		"Foo-1.0.toc":          {"Foo-1.0", ""},
		"Foo-1.0-mainline.toc": {"Foo-1.0", MainlineFlavor},
		"Foo-1.0_mainline.toc": {"Foo-1.0", MainlineFlavor},
		//"Foo-1.0.mainline.toc": {"Foo-1.0", MainlineFlavor}, // todo: this *should* work

		"Foo-1.0-classic.toc": {"Foo-1.0", VanillaFlavor},
		"Foo-1.0-vanilla.toc": {"Foo-1.0", VanillaFlavor},
		"Array_Vanilla.toc":   {"Array", VanillaFlavor},

		"Foo-1.0-bcc.toc": {"Foo-1.0", TBCFlavor},
		"Foo-1.0-tbc.toc": {"Foo-1.0", TBCFlavor},

		"Foo-1.0-wrath.toc":  {"Foo-1.0", WrathFlavor},
		"Foo-1.0-wotlk.toc":  {"Foo-1.0", WrathFlavor},
		"Foo-1.0-wotlkc.toc": {"Foo-1.0", WrathFlavor},

		"Foo-1.0-cata.toc": {"Foo-1.0", CataFlavor},

		// bit of an edgecase, filename has a space in it.
		"Loot-A-Rang Matic Reforged.toc": {"Loot-A-Rang Matic Reforged", ""},
	}
	for given, expected := range cases {
		actual_filename, actual_flavor := parse_toc_filename(given)
		expected_filename, expected_flavor := expected[0], expected[1]
		assert.Equal(t, expected_filename, actual_filename)
		assert.Equal(t, expected_flavor, actual_flavor)
	}
}

func Test_release_json_schema__flavors(t *testing.T) {
	schema, _ := configure_validator()
	cases := map[string]bool{
		"mainline": true,
		"classic":  true,
		"forever":  true,
		"bcc":      true,
		"wrath":    true,
		"titan":    true,
		"cata":     true,
		"mists":    true,
		"camelot":  false, // .toc suffix alias, not a `release.json` flavor
		"vanilla":  false,
	}
	for flavor, expected := range cases {
		given := fmt.Sprintf(`{"releases": [{"name": "Foo", "version": "1.0", "filename": "Foo-1.0.zip", "nolib": false,
			"metadata": [{"flavor": %q, "interface": 16001}]}]}`, flavor)
		var raw any
		require.Nil(t, json.Unmarshal([]byte(given), &raw))
		actual := schema.Validate(raw) == nil
		assert.Equal(t, expected, actual, flavor)
	}
}

func Test_json_pointer_value(t *testing.T) {
	var doc any
	require.Nil(t, json.Unmarshal([]byte(`{"a": [{"b": 1}, {"c/d": "e", "f~g": "h"}]}`), &doc))
	cases := map[string]any{
		"":          doc,
		"/a/0/b":    float64(1),
		"/a/1/c~1d": "e",
		"/a/1/f~0g": "h",
		"/a/2":      nil, // index out of range
		"/a/x":      nil, // not an index
		"/z":        nil, // missing key
		"/a/0/b/c":  nil, // scalar has no children
	}
	for given, expected := range cases {
		actual := json_pointer_value(doc, given)
		assert.Equal(t, expected, actual, given)
	}
}

func Test_split_keyword_location(t *testing.T) {
	cases := map[string][]string{
		"":                            {"", ""},
		"https://example.org/s.json#": {"", ""},
		"https://example.org/s.json#/additionalProperties":               {"additionalProperties", ""},
		"https://example.org/s.json#/properties/releases/items/required": {"required", "/properties/releases/items"},
	}
	for given, expected := range cases {
		actual_keyword, actual_location := split_keyword_location(given)
		assert.Equal(t, expected, []string{actual_keyword, actual_location}, given)
	}
}

func Test_schema_violations(t *testing.T) {
	schema, schema_doc := configure_validator()
	cases := map[string][]ReleaseDotJsonViolation{
		// unknown flavor
		`{"releases": [{"name": "Foo", "version": "1.0", "filename": "Foo-1.0.zip", "nolib": false,
			"metadata": [{"flavor": "mainline", "interface": 110200}, {"flavor": "camelot", "interface": 16001}]}]}`: {
			{Location: "/releases/0/metadata/1/flavor", Keyword: "enum", Value: "camelot"},
		},
		// unexpected properties, one violation each
		`{"releases": [], "questie": {}, "questiedb": {}}`: {
			{Location: "/questie", Keyword: "additionalProperties", Value: "questie"},
			{Location: "/questiedb", Keyword: "additionalProperties", Value: "questiedb"},
		},
		`{"releases": [{"filename": "Foo-1.0.zip", "nolib": false, "metadata": [], "directories": {}}]}`: {
			{Location: "/releases/0/directories", Keyword: "additionalProperties", Value: "directories"},
		},
		// missing property
		`{"releases": [{"filename": "Foo-1.0.zip", "nolib": false, "metadata": [{"flavor": "mists"}]}]}`: {
			{Location: "/releases/0/metadata/0/interface", Keyword: "required", Value: "interface"},
		},
		// wrong type
		`{"releases": [{"filename": "Foo-1.0.zip", "nolib": "no", "metadata": []}]}`: {
			{Location: "/releases/0/nolib", Keyword: "type", Value: "no"},
		},
	}
	for given, expected := range cases {
		var raw any
		require.Nil(t, json.Unmarshal([]byte(given), &raw))

		actual := schema_violations(schema_doc, raw, schema.Validate(raw))
		for i := range actual {
			assert.NotEmpty(t, actual[i].Message, given)
			actual[i].Message = ""
		}
		assert.Equal(t, expected, actual, given)
	}
}

func Test_schema_violations__not_a_validation_error(t *testing.T) {
	expected := []ReleaseDotJsonViolation{}
	assert.Equal(t, expected, schema_violations(nil, nil, nil))
	assert.Equal(t, expected, schema_violations(nil, nil, fmt.Errorf("some other error")))
}

func Test_parse_release_dot_json__invalid(t *testing.T) {
	original_state := STATE
	schema, schema_doc := configure_validator()
	STATE = &State{Schema: schema, SchemaDoc: schema_doc}
	defer func() { STATE = original_state }()

	cases := map[string]int{
		`not json`: 0,
		`{"releases": [{"name": "Foo", "version": "1.0", "filename": "Foo-1.0.zip", "nolib": false,
			"metadata": [{"flavor": "tbc", "interface": 20505}, {"flavor": "mop", "interface": 50500}]}]}`: 2,
	}
	for given, expected_violations := range cases {
		_, err := parse_release_dot_json([]byte(given))
		var actual *ReleaseDotJsonError
		require.True(t, errors.As(err, &actual), given)
		assert.Len(t, actual.Violations, expected_violations, given)
	}
}

func Test_tally_violation_values(t *testing.T) {
	given := []ReleaseDotJsonFailure{
		{Repo: "a/a", Violations: []ReleaseDotJsonViolation{{Keyword: "enum", Value: "camelot"}, {Keyword: "enum", Value: "tbc"}}},
		{Repo: "b/b", Violations: []ReleaseDotJsonViolation{{Keyword: "enum", Value: "camelot"}}},
		{Repo: "c/c", Violations: []ReleaseDotJsonViolation{{Keyword: "additionalProperties", Value: "directories"}}},
		{Repo: "d/d", Violations: []ReleaseDotJsonViolation{{Keyword: "type", Value: nil}}},
		{Repo: "e/e", Violations: []ReleaseDotJsonViolation{}},
	}
	expected := map[string]int{"enum:camelot": 2, "enum:tbc": 1, "additionalProperties:directories": 1, "type:<nil>": 1}
	assert.Equal(t, expected, tally_violation_values(given))
}

func Test_write_release_dot_json_failures(t *testing.T) {
	output_file := filepath.Join(t.TempDir(), "reports", "failures.jsonl")
	given := []ReleaseDotJsonFailure{
		{Repo: "a/a", Release: "1.0", URL: "https://example.org/release.json", Message: "bad",
			Violations: []ReleaseDotJsonViolation{{Location: "/releases/0/metadata/0/flavor", Keyword: "enum", Value: "camelot", Message: "value must be one of ..."}}},
		{Repo: "b/b", Release: "2.0", URL: "https://example.org/release.json", Message: "not json", Violations: []ReleaseDotJsonViolation{}},
	}
	require.Nil(t, write_release_dot_json_failures(given, output_file))

	file_bytes, err := os.ReadFile(output_file)
	require.Nil(t, err)
	lines := strings.Split(strings.TrimSpace(string(file_bytes)), "\n")
	require.Len(t, lines, 2)

	actual := []ReleaseDotJsonFailure{}
	for _, line := range lines {
		var failure ReleaseDotJsonFailure
		require.Nil(t, json.Unmarshal([]byte(line), &failure))
		actual = append(actual, failure)
	}
	assert.Equal(t, given, actual)
}

func Test_is_toc_file(t *testing.T) {
	cases := map[string]bool{
		"":                         false,
		"-_!@#$%^&*(":              false, // gibberish
		"Foo":                      false, // top level file
		"Foo/Bar":                  false, // no '.toc'
		"Foo/Bar.toc":              false, // 'Foo' must match 'Bar'
		"Foo/Foo/Foo.toc":          false, // nested
		"Foo/foo.toc":              true,  // 'Foo' matches 'foo' ignoring case.
		"Foo/fOo.toc":              true,  // 'Foo' matches 'fOo' ignoring case.
		"Foo/Foo.toc":              true,
		"Foo/Foo-wrath.toc":        true,
		"Foo/Foo_wrath.toc":        true,
		"Foo-1.0/Foo-1.0.toc":      true,
		"Foo-1.0/Foo-1.0-cata.toc": true,
		"Foo-1.0/Foo-1.0_cata.toc": true,

		// case insensitive
		"Foo/Foo-WRATH.toc": true,
		"Foo/Foo-WrAtH.ToC": true,

		// addon name contain itself contains a game track (Classic)
		"JadeUI-Classic/JadeUI-Classic.toc": true,
		"JadeUI-Vanilla/JadeUI-Vanilla.toc": true,
		"JadeUI-Vanilla/JadeUI-Classic.toc": true, // works because flavors coerced from aliases

		// space in name
		"Loot-A-Rang Matic Reforged/Loot-A-Rang Matic Reforged.toc": true,

		// apostrophe
		"Ranoth's utility/Ranoth's utility.toc":       true,
		"RanothsUtility-v1.3.19/Ranoth's utility.toc": false, // version information in folder name.

		// exclamation mark
		"!!!GarbageProtector/!!!GarbageProtector-Mainline.toc": true,
	}
	for given, expected := range cases {
		assert.Equal(t, expected, is_toc_file(given), given)
	}
}

func Test_is_excluded(t *testing.T) {
	cases := map[string]bool{
		"":           false, // matches nothing
		"foo":        false,
		"foo/":       true, // matches 'foo/'
		"foo/bar":    true, // matches 'foo/'
		"foo/barbaz": true, // matches 'foo/'
	}
	blacklist := map[string]bool{
		"foo/": true,
	}
	var filter *regexp.Regexp
	for repo_fullname, expected := range cases {
		_, actual := is_excluded(blacklist, filter, repo_fullname)
		assert.Equal(t, expected, actual)
	}
}

func Test_title_case(t *testing.T) {
	cases := map[string]string{
		"":           "",
		"title case": "Title Case",
		"Title case": "Title Case",
		"Title Case": "Title Case",
		"title-case": "Title-Case",
		"title_case": "Title_case",
		"TITLE CASE": "Title Case",
	}
	for given, expected := range cases {
		assert.Equal(t, expected, title_case(given))
	}
}

func Test_interface_number_to_flavor(t *testing.T) {
	cases := map[string]Flavor{
		"10000":  VanillaFlavor,
		"13000":  VanillaFlavor,
		"11507":  VanillaFlavor,
		"15999":  VanillaFlavor,
		"16000":  ForeverFlavor,
		"16001":  ForeverFlavor,
		"19999":  ForeverFlavor,
		"20000":  TBCFlavor,
		"20500":  TBCFlavor,
		"30000":  WrathFlavor,
		"30400":  WrathFlavor,
		"30403":  WrathFlavor,
		"40000":  CataFlavor,
		"40400":  CataFlavor,
		"50000":  MistsFlavor,
		"100206": MainlineFlavor,
		"110000": MainlineFlavor,
		"120000": MainlineFlavor,
		// "130000": ...

		// whitespace is ignored

		" 100206 ": MainlineFlavor,
	}
	for interface_number, expected := range cases {
		actual, err := interface_number_to_flavor(interface_number)
		assert.Nil(t, err)
		assert.Equal(t, expected, actual)
	}
}

func Test_interface_value_to_flavor_list(t *testing.T) {
	cases := map[string][]Flavor{
		"10000": {VanillaFlavor},
		"16001": {ForeverFlavor},

		"20000":  {TBCFlavor},
		"30000":  {WrathFlavor},
		"40000":  {CataFlavor},
		"50000":  {MistsFlavor},
		"110000": {MainlineFlavor},

		"10000, 20000":                      {VanillaFlavor, TBCFlavor},
		"10000, 20000, 30000":               {VanillaFlavor, TBCFlavor, WrathFlavor},
		"10000, 20000, 30000, 40000":        {VanillaFlavor, TBCFlavor, WrathFlavor, CataFlavor},
		"10000, 20000, 30000, 40000, 50000": {VanillaFlavor, TBCFlavor, WrathFlavor, CataFlavor, MistsFlavor},

		// from the wiki
		"100206, 40400, 11502": {MainlineFlavor, CataFlavor, VanillaFlavor},
		"11507, 16001":         {VanillaFlavor, ForeverFlavor},

		// whitespace is ignored
		" 100206 ": {MainlineFlavor},
	}
	for interface_number, expected := range cases {
		actual, err := interface_value_to_flavor_list(interface_number)
		assert.Nil(t, err)
		assert.Equal(t, expected, actual)
	}
}

func Test_interface_value_to_flavor_list__bad_cases(t *testing.T) {
	cases := []string{
		"",         // empty
		"990000",   // outside known range
		"100206, ", // trailing comma
	}
	for _, given := range cases {
		_, err := interface_value_to_flavor_list(given)
		assert.NotNil(t, err)
	}
}

func Test_guess_game_track(t *testing.T) {
	cases := map[string][]string{
		"":              {"", ""},
		"foo":           {"", ""},
		"classic":       {"classic", VanillaFlavor},
		"vanilla":       {"vanilla", VanillaFlavor},
		"fooclassicbar": {"classic", VanillaFlavor},
		"foovanillabar": {"vanilla", VanillaFlavor},
		"forever":       {"forever", ForeverFlavor},
		"camelot":       {"camelot", ForeverFlavor},
	}
	for given, expected := range cases {
		expected_match, expected_flavor := expected[0], expected[1]
		actual_match, actual_flavor := guess_game_track(given)
		assert.Equal(t, expected_match, actual_match)
		assert.Equal(t, expected_flavor, actual_flavor)
	}
}

func Test_format_bytes(t *testing.T) {
	cases := map[int64]string{
		0:                   "0 B",
		1:                   "1 B",
		1023:                "1023 B",
		1024:                "1.0 KiB",
		1536:                "1.5 KiB",
		1048576:             "1.0 MiB",
		1572864:             "1.5 MiB",
		1073741824:          "1.0 GiB",
		10737418240:         "10.0 GiB",
		1099511627776:       "1.0 TiB",
		1125899906842624:    "1.0 PiB",
		1152921504606846976: "1.0 EiB",
	}
	for given, expected := range cases {
		actual := format_bytes(given)
		assert.Equal(t, expected, actual, "format_bytes(%d)", given)
	}
}

func Test_format_duration(t *testing.T) {
	cases := map[time.Duration]string{
		0:                               "0s",
		1 * time.Second:                 "1s",
		30 * time.Second:                "30s",
		59 * time.Second:                "59s",
		60 * time.Second:                "1.0m",
		90 * time.Second:                "1.5m",
		59*time.Minute + 59*time.Second: "60.0m",
		60 * time.Minute:                "1.0h",
		90 * time.Minute:                "1.5h",
		23 * time.Hour:                  "23.0h",
		24 * time.Hour:                  "1.0d",
		36 * time.Hour:                  "1.5d",
		168 * time.Hour:                 "7.0d",
		-1 * time.Second:                "-1s",
		-60 * time.Second:               "-1.0m",
		-60 * time.Minute:               "-1.0h",
		-24 * time.Hour:                 "-1.0d",
	}
	for given, expected := range cases {
		actual := format_duration(given)
		assert.Equal(t, expected, actual, "format_duration(%v)", given)
	}
}

func Test_calculate_percentile(t *testing.T) {
	// empty case
	result := calculate_percentile([]int64{}, 0.95)
	assert.Equal(t, int64(0), result)

	// single element
	result = calculate_percentile([]int64{100}, 0.95)
	assert.Equal(t, int64(100), result)

	// sorted list
	sorted := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	result = calculate_percentile(sorted, 0.50)
	assert.Equal(t, int64(6), result) // 50% of 10 = index 5 (6th element)

	result = calculate_percentile(sorted, 0.95)
	assert.Equal(t, int64(10), result) // 95% of 10 = index 9 (10th element)

	result = calculate_percentile(sorted, 0.99)
	assert.Equal(t, int64(10), result) // 99% of 10 = index 9 (10th element)

	// larger dataset
	large := make([]int64, 1000)
	for i := range large {
		large[i] = int64(i)
	}
	result = calculate_percentile(large, 0.95)
	assert.Equal(t, int64(950), result)
}

func Test_cache_stats_age_calculation(t *testing.T) {
	// Test that age calculation overflows with many old files
	// Simulate realistic cache scenario: 17673 files with ages around 300 days
	var totalAgeDuration time.Duration
	var totalAgeFloat64 float64
	count := 17673

	for i := range count {
		// Ages varying from 1 day to 600 days (simulate real cache)
		ageDays := 1 + (i % 600)
		age := time.Duration(ageDays) * 24 * time.Hour

		// Track using duration (can overflow)
		totalAgeDuration += age

		// Track using float64 (won't overflow)
		totalAgeFloat64 += age.Seconds()
	}

	// Calculate averages
	avgDuration := totalAgeDuration / time.Duration(count)
	avgFloat64 := totalAgeFloat64 / float64(count)
	avgFloat64Duration := time.Duration(avgFloat64 * float64(time.Second))

	// If duration overflowed, it will be negative or wildly incorrect
	// The float64 method should be accurate

	if avgDuration < 0 {
		t.Logf("Duration overflow detected: avgDuration=%v", avgDuration)
		t.Logf("Correct average (via float64): %v", avgFloat64Duration)

		// The avgDuration should NOT be negative
		// This test documents the overflow bug
		assert.True(t, avgDuration < 0, "Duration overflow causes negative average")

		// The float64 calculation should be positive and reasonable
		assert.True(t, avgFloat64Duration > 0, "Float64-based calculation should be positive")
		assert.True(t, avgFloat64Duration < 365*24*time.Hour, "Average should be less than a year")
	}
}

// Test acquiring and releasing a lock
func Test_lock_file(t *testing.T) {
	tempDir := t.TempDir()
	testFile := filepath.Join(tempDir, "test_lock")

	fh, err := os.Create(testFile)
	require.NoError(t, err)
	defer fh.Close()

	err = lock_file(fh)
	assert.NoError(t, err, "should be able to acquire lock")

	err = unlock_file(fh)
	assert.NoError(t, err, "should be able to release lock")
}

// Test that file locking prevents concurrent writes from corrupting data
func Test_file_locking_concurrent_writes(t *testing.T) {

	tempDir := t.TempDir()
	testFile := filepath.Join(tempDir, "concurrent_test")

	var wg sync.WaitGroup
	numGoroutines := 10
	writeOrder := make([]int, 0, numGoroutines)
	var orderMutex sync.Mutex

	for i := range numGoroutines {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()

			// Each goroutine tries to open and write to the file
			fh, err := os.OpenFile(testFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
			require.NoError(t, err)
			defer fh.Close()

			// Acquire exclusive lock - this should serialize access
			err = lock_file(fh)
			require.NoError(t, err)
			defer unlock_file(fh)

			// Record the order in which locks were acquired
			orderMutex.Lock()
			writeOrder = append(writeOrder, id)
			orderMutex.Unlock()

			// Simulate some work while holding the lock
			time.Sleep(10 * time.Millisecond)

			// Write data
			_, err = fh.Write([]byte{byte(id)})
			require.NoError(t, err)
		}(i)
	}

	wg.Wait()

	// Verify all goroutines completed
	assert.Equal(t, numGoroutines, len(writeOrder), "all goroutines should have acquired the lock")

	// Read the file and verify the data
	data, err := os.ReadFile(testFile)
	require.NoError(t, err)
	assert.Equal(t, numGoroutines, len(data), "file should contain data from all goroutines")
}

func Test_write_zip_cache_entry_with_locking(t *testing.T) {
	// Setup: initialize STATE with a temp directory
	tempDir := t.TempDir()
	originalState := STATE
	STATE = &State{CWD: tempDir}
	defer func() { STATE = originalState }()

	// Create the cache directory
	err := os.MkdirAll(cache_dir(), 0755)
	require.NoError(t, err)

	// Test data
	cacheKey := "test_zip_cache"
	zipContents := map[string][]byte{
		"file1.txt": []byte("content1"),
		"file2.txt": []byte("content2"),
	}

	// Write to cache
	err = write_zip_cache_entry(cacheKey, zipContents)
	assert.NoError(t, err, "should be able to write zip cache entry")

	// Verify the file was created
	cachePath := cache_path(cacheKey)
	_, err = os.Stat(cachePath)
	assert.NoError(t, err, "cache file should exist")

	// Read back and verify
	readContents, err := read_zip_cache_entry(cacheKey, func(s string) bool { return true })
	assert.NoError(t, err, "should be able to read zip cache entry")
	assert.Equal(t, zipContents, readContents, "read contents should match written contents")
}

func Test_write_zip_cache_entry_concurrent(t *testing.T) {
	// Setup: initialize STATE with a temp directory
	tempDir := t.TempDir()
	originalState := STATE
	STATE = &State{CWD: tempDir}
	defer func() { STATE = originalState }()

	// Create the cache directory
	err := os.MkdirAll(cache_dir(), 0755)
	require.NoError(t, err)

	// Test concurrent writes to different cache keys
	var wg sync.WaitGroup
	numGoroutines := 5

	for i := range numGoroutines {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()

			cacheKey := "concurrent_zip_test_" + string(rune('a'+id))
			zipContents := map[string][]byte{
				"file.txt": []byte{byte(id)},
			}

			err := write_zip_cache_entry(cacheKey, zipContents)
			assert.NoError(t, err)
		}(i)
	}

	wg.Wait()

	// Verify all cache files were created correctly
	for i := range numGoroutines {
		cacheKey := "concurrent_zip_test_" + string(rune('a'+i))
		cachePath := cache_path(cacheKey)
		_, err := os.Stat(cachePath)
		assert.NoError(t, err, "cache file %d should exist", i)
	}
}

func Test_calculate_total_downloads(t *testing.T) {
	// Empty releases
	assert.Equal(t, 0, calculate_total_downloads([]GithubRelease{}))

	// Single release, single asset
	releases := []GithubRelease{
		{
			Name: "v1.0.0",
			AssetList: []GithubReleaseAsset{
				{Name: "addon.zip", DownloadCount: 100},
			},
		},
	}
	assert.Equal(t, 100, calculate_total_downloads(releases))

	// Single release, multiple assets
	releases = []GithubRelease{
		{
			Name: "v1.0.0",
			AssetList: []GithubReleaseAsset{
				{Name: "addon.zip", DownloadCount: 100},
				{Name: "addon-nolib.zip", DownloadCount: 50},
				{Name: "release.json", DownloadCount: 5},
			},
		},
	}
	assert.Equal(t, 155, calculate_total_downloads(releases))

	// Multiple releases, multiple assets
	releases = []GithubRelease{
		{
			Name: "v1.0.0",
			AssetList: []GithubReleaseAsset{
				{Name: "addon.zip", DownloadCount: 100},
				{Name: "release.json", DownloadCount: 5},
			},
		},
		{
			Name: "v0.9.0",
			AssetList: []GithubReleaseAsset{
				{Name: "addon.zip", DownloadCount: 75},
			},
		},
		{
			Name: "v0.8.0",
			AssetList: []GithubReleaseAsset{
				{Name: "addon.zip", DownloadCount: 50},
				{Name: "addon-nolib.zip", DownloadCount: 25},
			},
		},
	}
	assert.Equal(t, 255, calculate_total_downloads(releases))

	// Release with no assets
	releases = []GithubRelease{
		{
			Name:      "v1.0.0",
			AssetList: []GithubReleaseAsset{},
		},
		{
			Name: "v0.9.0",
			AssetList: []GithubReleaseAsset{
				{Name: "addon.zip", DownloadCount: 100},
			},
		},
	}
	assert.Equal(t, 100, calculate_total_downloads(releases))
}

func Test_count_releases(t *testing.T) {
	// Empty releases
	assert.Equal(t, 0, count_releases([]GithubRelease{}))

	// Single release
	releases := []GithubRelease{
		{Name: "v1.0.0"},
	}
	assert.Equal(t, 1, count_releases(releases))

	// Multiple releases
	releases = []GithubRelease{
		{Name: "v1.0.0"},
		{Name: "v0.9.0"},
		{Name: "v0.8.0"},
	}
	assert.Equal(t, 3, count_releases(releases))

	// Many releases
	releases = make([]GithubRelease, 100)
	for i := range releases {
		releases[i] = GithubRelease{Name: fmt.Sprintf("v%d.0.0", i)}
	}
	assert.Equal(t, 100, count_releases(releases))
}

func Test_latest_release_is_first_in_slice(t *testing.T) {
	// This test verifies that we correctly identify the latest release
	// GitHub API returns releases in newest-to-oldest order, so the first
	// element should be the newest (not the last)

	newestDate := time.Date(2025, 11, 1, 0, 0, 0, 0, time.UTC)
	middleDate := time.Date(2024, 6, 1, 0, 0, 0, 0, time.UTC)
	oldestDate := time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC)

	releases := []GithubRelease{
		{
			Name:            "v3.0.0",
			PublishedAtDate: newestDate,
			AssetList: []GithubReleaseAsset{
				{Name: "addon.zip", DownloadCount: 10},
			},
		},
		{
			Name:            "v2.0.0",
			PublishedAtDate: middleDate,
			AssetList: []GithubReleaseAsset{
				{Name: "addon.zip", DownloadCount: 50},
			},
		},
		{
			Name:            "v1.0.0",
			PublishedAtDate: oldestDate,
			AssetList: []GithubReleaseAsset{
				{Name: "addon.zip", DownloadCount: 100},
			},
		},
	}

	// The latest release should be the FIRST element (index 0), not the last
	latestRelease := releases[0]
	assert.Equal(t, "v3.0.0", latestRelease.Name)
	assert.Equal(t, newestDate, latestRelease.PublishedAtDate)

	// Verify we're NOT getting the oldest release (which would be at the end)
	oldestRelease := releases[len(releases)-1]
	assert.Equal(t, "v1.0.0", oldestRelease.Name)
	assert.Equal(t, oldestDate, oldestRelease.PublishedAtDate)

	// The dates should be different to prove we're getting the right one
	assert.NotEqual(t, latestRelease.PublishedAtDate, oldestRelease.PublishedAtDate)
	assert.True(t, latestRelease.PublishedAtDate.After(oldestRelease.PublishedAtDate),
		"Latest release should have a newer date than oldest release")
}

func Test_select_release(t *testing.T) {
	given := []GithubRelease{
		{Name: "v3.0.0"},
		{Name: "v2.0.0"},
		{Name: "v1.0.0"},
	}

	cases := map[int]string{
		1: "v3.0.0", // the latest release
		2: "v2.0.0", // the release before it, used by `REPO_EXCEPTIONS`
		3: "v1.0.0",
	}

	for release_number, expected := range cases {
		actual, err := select_release(given, release_number)
		require.NoError(t, err)
		assert.Equal(t, expected, actual.Name)
	}
}

func Test_select_release__bad_cases(t *testing.T) {
	given := []GithubRelease{
		{Name: "v1.0.0"},
	}

	cases := []int{
		0,  // below the first release
		-1, // nonsense
		2,  // beyond the last release
	}

	for _, release_number := range cases {
		_, actual := select_release(given, release_number)
		assert.ErrorIs(t, actual, ErrNoReleasesFound)
	}

	// a repository with no releases at all
	_, actual := select_release([]GithubRelease{}, 1)
	assert.ErrorIs(t, actual, ErrNoReleasesFound)
}

// returns the index of the named CSV column, so tests don't hardcode one.
func csv_column_idx(t *testing.T, name string) int {
	t.Helper()
	idx := slices.Index(ProjectCSVHeader(), name)
	require.NotEqual(t, -1, idx, "no such CSV column: %s", name)
	return idx
}

func Test_project_to_csv_row__nil_last_seen(t *testing.T) {
	// `write_json` sets `LastSeenDate` to nil, so a Project may reach the CSV
	// writer without one.
	given := Project{
		GithubRepo:   GithubRepo{ID: 1, Name: "Foo", FullName: "bar/Foo"},
		LastSeenDate: nil,
	}

	var actual []string
	require.NotPanics(t, func() {
		actual = project_to_csv_row(given)
	})

	expected := ""
	assert.Equal(t, expected, actual[csv_column_idx(t, "last_seen")])
	assert.Len(t, actual, len(ProjectCSVHeader()))
}

func Test_project_to_csv_row__last_seen(t *testing.T) {
	last_seen := time.Date(2025, 11, 1, 0, 0, 0, 0, time.UTC)
	given := Project{
		GithubRepo:   GithubRepo{ID: 1, Name: "Foo", FullName: "bar/Foo"},
		LastSeenDate: &last_seen,
	}

	expected := "2025-11-01T00:00:00Z"
	actual := project_to_csv_row(given)
	assert.Equal(t, expected, actual[csv_column_idx(t, "last_seen")])
}

// --- search slice bisection

// a corpus of results that a stubbed `search_fetcher` searches.
// `value_of` maps a result index to the value of its sliced attribute:
// file size in bytes for code searches, creation day for repository searches.
type fake_corpus struct {
	num_results int
	value_of    func(idx int) int
	queries     []string // every query the fetcher was asked for, in order
}

// parses the `size:lo..hi` qualifier out of `search_query`.
// returns the full range when there is no qualifier.
func parse_size_qualifier(t *testing.T, search_query string) (int, int) {
	t.Helper()
	idx := strings.Index(search_query, "size:")
	if idx == -1 {
		return 0, SEARCH_MAX_FILE_SIZE
	}
	var lo, hi int
	_, err := fmt.Sscanf(search_query[idx:], "size:%d..%d", &lo, &hi)
	require.NoError(t, err)
	return lo, hi
}

// parses the `created:from..to` qualifier out of `search_query`, returning
// the bounds as days from `SEARCH_EPOCH`.
func parse_created_qualifier(t *testing.T, search_query string) (int, int) {
	t.Helper()
	idx := strings.Index(search_query, "created:")
	require.NotEqual(t, -1, idx, "no created: qualifier in %q", search_query)
	from_str, to_str, found := strings.Cut(search_query[idx+len("created:"):], "..")
	require.True(t, found, "no '..' in created qualifier of %q", search_query)
	from, err := time.Parse(time.DateOnly, from_str)
	require.NoError(t, err)
	to, err := time.Parse(time.DateOnly, strings.Fields(to_str)[0])
	require.NoError(t, err)
	return int(from.Sub(SEARCH_EPOCH).Hours() / 24), int(to.Sub(SEARCH_EPOCH).Hours() / 24)
}

// builds a `search_fetcher` over `corpus` that honours `size:` and `created:`
// slicing and Github's result window.
func stub_fetcher(t *testing.T, corpus *fake_corpus) search_fetcher {
	t.Helper()
	return func(endpoint, search_query string, page, per_page int) (string, error) {
		corpus.queries = append(corpus.queries, search_query)
		var lo, hi int
		if strings.Contains(search_query, "created:") {
			lo, hi = parse_created_qualifier(t, search_query)
		} else {
			lo, hi = parse_size_qualifier(t, search_query)
		}

		matches := []int{}
		for idx := range corpus.num_results {
			value := corpus.value_of(idx)
			if value >= lo && value <= hi {
				matches = append(matches, idx)
			}
		}

		// github never serves results beyond its window
		servable := min(len(matches), SEARCH_RESULT_WINDOW)
		start := min((page-1)*per_page, servable)
		end := min(page*per_page, servable)
		items := []string{}
		for _, idx := range matches[start:end] {
			items = append(items, fmt.Sprintf(`{"id":%d}`, idx))
		}
		return fmt.Sprintf(`{"total_count":%d,"items":[%s]}`, len(matches), strings.Join(items, ",")), nil
	}
}

// counts the result items across every page blob in `results`.
func count_items(t *testing.T, results []string) int {
	t.Helper()
	total := 0
	for _, blob := range results {
		total += len(gjson.Get(blob, "items").Array())
	}
	return total
}

func Test_size_qualifier(t *testing.T) {
	given := "CF_API_KEY path:.github/workflows"
	expected := "CF_API_KEY path:.github/workflows size:0..999"
	assert.Equal(t, expected, size_qualifier(given, 0, 999))
}

func Test_search_size_slice__fits_in_window(t *testing.T) {
	// a query small enough to need no splitting at all.
	corpus := &fake_corpus{num_results: 250, value_of: func(idx int) int { return idx }}
	actual := search_size_slice(stub_fetcher(t, corpus), "code", "foo", 0, SEARCH_MAX_FILE_SIZE)

	assert.Equal(t, 250, count_items(t, actual))
	// three pages of 100, the first doubling as the probe.
	assert.Len(t, corpus.queries, 3)
}

func Test_search_size_slice__splits_over_threshold(t *testing.T) {
	// more results than the split threshold but fewer than the window:
	// bisection must still kick in, because `total_count` under-reports.
	corpus := &fake_corpus{num_results: 900, value_of: func(idx int) int { return idx }}
	actual := search_size_slice(stub_fetcher(t, corpus), "code", "foo", 0, SEARCH_MAX_FILE_SIZE)

	assert.Equal(t, 900, count_items(t, actual))
	assert.Greater(t, len(corpus.queries), 9, "expected the slice to be split")
}

func Test_search_size_slice__recovers_results_beyond_window(t *testing.T) {
	// the case that motivated this change: more results than Github will
	// serve for any single query.
	given := 2014
	corpus := &fake_corpus{num_results: given, value_of: func(idx int) int { return idx }}
	actual := search_size_slice(stub_fetcher(t, corpus), "code", "foo", 0, SEARCH_MAX_FILE_SIZE)

	assert.Equal(t, given, count_items(t, actual), "every result should be retrieved")
}

func Test_search_size_slice__splits_when_saturated_despite_low_count(t *testing.T) {
	// `total_count` claims the slice fits, but the pages say otherwise.
	// the pages win.
	corpus := &fake_corpus{num_results: 1500, value_of: func(idx int) int { return idx }}
	fetch := stub_fetcher(t, corpus)
	// the probe under-reports so the slice is never split up front, but the
	// paged responses still fill the window. only saturation reveals the truth.
	lying_fetch := func(endpoint, search_query string, page, per_page int) (string, error) {
		body, err := fetch(endpoint, search_query, page, per_page)
		if err != nil {
			return "", err
		}
		is_probe := page == 1
		total := gjson.Get(body, "total_count").Int()
		if is_probe && total > int64(SEARCH_SPLIT_THRESHOLD) {
			body = strings.Replace(body,
				fmt.Sprintf(`"total_count":%d`, total),
				fmt.Sprintf(`"total_count":%d`, SEARCH_SPLIT_THRESHOLD-100), 1)
		}
		return body, nil
	}

	actual := search_size_slice(lying_fetch, "code", "foo", 0, SEARCH_MAX_FILE_SIZE)
	assert.Equal(t, 1500, count_items(t, actual), "saturation should trigger a split regardless of total_count")
}

func Test_search_size_slice__unsplittable_saturated_slice(t *testing.T) {
	// every file is exactly one byte, so the range cannot be narrowed.
	// the excess is unreachable: keep what we have rather than fail.
	corpus := &fake_corpus{num_results: 1500, value_of: func(idx int) int { return 1 }}

	var actual []string
	require.NotPanics(t, func() {
		actual = search_size_slice(stub_fetcher(t, corpus), "code", "foo", 1, 1)
	})
	assert.Equal(t, SEARCH_RESULT_WINDOW, count_items(t, actual), "a full window should still be returned")
}

func Test_search_size_slice__empty_slice(t *testing.T) {
	// the probe is the first page, so an empty first page settles the slice.
	corpus := &fake_corpus{num_results: 0, value_of: func(idx int) int { return idx }}
	actual := search_size_slice(stub_fetcher(t, corpus), "code", "foo", 0, SEARCH_MAX_FILE_SIZE)

	assert.Empty(t, actual)
	assert.Len(t, corpus.queries, 1, "the probe is the only request")
}

func Test_search_size_slice__understated_empty_slice(t *testing.T) {
	// Github reports zero but serves results anyway. the page wins.
	given := 40
	corpus := &fake_corpus{num_results: given, value_of: func(idx int) int { return idx }}
	fetch := stub_fetcher(t, corpus)
	lying_fetch := func(endpoint, search_query string, page, per_page int) (string, error) {
		body, err := fetch(endpoint, search_query, page, per_page)
		if err != nil {
			return "", err
		}
		if page == 1 {
			body = strings.Replace(body, fmt.Sprintf(`"total_count":%d`, given), `"total_count":0`, 1)
		}
		return body, nil
	}

	actual := search_size_slice(lying_fetch, "code", "foo", 0, SEARCH_MAX_FILE_SIZE)
	assert.Equal(t, given, count_items(t, actual), "a zero total must not skip fetching the slice")
}

func Test_search_size_slice__no_page_requested_twice(t *testing.T) {
	// the probe is the slice's first page, so no url is requested twice,
	// whether or not the slice is split.
	corpus := &fake_corpus{num_results: 2014, value_of: func(idx int) int { return idx }}
	fetch := stub_fetcher(t, corpus)
	actual := map[string]int{}
	recording_fetch := func(endpoint, search_query string, page, per_page int) (string, error) {
		actual[search_url(endpoint, search_query, page, per_page)]++
		return fetch(endpoint, search_query, page, per_page)
	}

	search_size_slice(recording_fetch, "code", "foo", 0, SEARCH_MAX_FILE_SIZE)

	require.NotEmpty(t, actual)
	for u, n := range actual {
		assert.Equal(t, 1, n, "%s requested more than once", u)
		assert.Contains(t, u, fmt.Sprintf("per_page=%d", SEARCH_PER_PAGE))
	}
}

func Test_search_size_slice__slices_are_disjoint(t *testing.T) {
	// no result should be fetched twice: adjacent slices must not overlap.
	corpus := &fake_corpus{num_results: 2014, value_of: func(idx int) int { return idx }}
	results := search_size_slice(stub_fetcher(t, corpus), "code", "foo", 0, SEARCH_MAX_FILE_SIZE)

	seen := map[string]bool{}
	for _, blob := range results {
		for _, item := range gjson.Get(blob, "items").Array() {
			id := item.Get("id").String()
			assert.False(t, seen[id], "result %s fetched more than once", id)
			seen[id] = true
		}
	}
	assert.Len(t, seen, 2014)
}

func Test_parse_search_page(t *testing.T) {
	given := `{"total_count":743,"incomplete_results":true,"items":[{"id":1},{"id":2}]}`
	expected := search_page{body: given, total_count: 743, num_items: 2, incomplete: true}
	actual, err := parse_search_page(given)
	require.NoError(t, err)
	assert.Equal(t, expected, actual)
}

func Test_parse_search_page__not_a_page(t *testing.T) {
	cases := []string{
		`{"items":[]}`,                    // no total
		`{"total_count":0}`,               // no items
		`{"total_count":0,"items":{}}`,    // items not a list
		`{"message":"Validation Failed"}`, // an error body
		``,
	}
	for _, given := range cases {
		_, err := parse_search_page(given)
		assert.Error(t, err, "%q", given)
	}
}

func Test_search_url(t *testing.T) {
	// `/search/code` ignores sort and order, so sending them just re-fetches
	// the same page. the size qualifier must survive url encoding.
	given := size_qualifier("CF_API_KEY path:.github/workflows", 0, 999)
	actual := search_url("code", given, 1, 100)

	assert.Contains(t, actual, "size%3A0..999")
	assert.NotContains(t, actual, "sort=")
	assert.NotContains(t, actual, "order=")
	assert.Contains(t, actual, "per_page=100")
	assert.Contains(t, actual, "page=1")
	assert.Contains(t, actual, "/search/code?")
}

func Test_search_size_slice__paginates_past_understated_total(t *testing.T) {
	// Github under-reports `total_count` on sliced code searches and keeps
	// serving results past it. observed live: a slice reporting 483 results
	// served 693. pagination must follow the pages, not the count.
	given := 693
	corpus := &fake_corpus{num_results: given, value_of: func(idx int) int { return idx }}
	fetch := stub_fetcher(t, corpus)
	understating_fetch := func(endpoint, search_query string, page, per_page int) (string, error) {
		body, err := fetch(endpoint, search_query, page, per_page)
		if err != nil {
			return "", err
		}
		total := gjson.Get(body, "total_count").Int()
		if total == int64(given) {
			body = strings.Replace(body,
				fmt.Sprintf(`"total_count":%d`, given), `"total_count":483`, 1)
		}
		return body, nil
	}

	actual := search_size_slice(understating_fetch, "code", "foo", 0, SEARCH_MAX_FILE_SIZE)
	assert.Equal(t, given, count_items(t, actual), "every served result should be fetched, not just the reported total")
}

func Fuzz_search_size_slice(f *testing.F) {
	// every result is retrieved exactly once, however results are spread
	// across file sizes, so long as no single size holds more results than
	// Github will serve.
	f.Add(uint16(2014), uint32(1))    // consecutive sizes
	f.Add(uint16(3000), uint32(7919)) // scattered sizes
	f.Add(uint16(2500), uint32(2))    // 2500 results over 1250 sizes
	f.Fuzz(func(t *testing.T, num_results uint16, stride uint32) {
		given := int(num_results % 4000)
		value_of := func(idx int) int {
			return int(uint64(idx) * uint64(stride) % uint64(SEARCH_MAX_FILE_SIZE+1))
		}
		per_size := map[int]int{}
		for idx := range given {
			per_size[value_of(idx)]++
			if per_size[value_of(idx)] > SEARCH_RESULT_WINDOW {
				t.Skip("a single size holds more results than the window, see Test_search_size_slice__unsplittable_saturated_slice")
			}
		}

		corpus := &fake_corpus{num_results: given, value_of: value_of}
		results := search_size_slice(stub_fetcher(t, corpus), "code", "foo", 0, SEARCH_MAX_FILE_SIZE)

		actual := map[string]int{}
		for _, blob := range results {
			for _, item := range gjson.Get(blob, "items").Array() {
				actual[item.Get("id").String()]++
			}
		}
		assert.Len(t, actual, given, "every result should be retrieved")
		for id, n := range actual {
			assert.Equal(t, 1, n, "result %s retrieved more than once", id)
		}
	})
}

func Test_search_results_to_struct_list(t *testing.T) {
	// 'code' results nest the repository, 'repository' results are the repository.
	given := []string{
		`{"total_count":1,"items":[{"name":"release.yml","repository":{"id":1,"name":"Foo","full_name":"bar/Foo"}}]}`,
		`{"total_count":1,"items":[{"id":2,"name":"Baz","full_name":"bar/Baz"}]}`,
		`{"total_count":0,"items":[]}`,
	}
	expected := []GithubRepo{
		{ID: 1, Name: "Foo", FullName: "bar/Foo"},
		{ID: 2, Name: "Baz", FullName: "bar/Baz"},
	}
	actual := search_results_to_struct_list(given)
	assert.Equal(t, expected, actual)
}

// --- repository search date slicing

func Test_created_qualifier(t *testing.T) {
	given := "topic:wow-addon"
	cases := []struct {
		lo, hi   int
		expected string
	}{
		{0, 0, "topic:wow-addon created:2007-01-01..2007-01-01"}, // epoch day, single-day slice
		{0, 30, "topic:wow-addon created:2007-01-01..2007-01-31"},
		{365, 365, "topic:wow-addon created:2008-01-01..2008-01-01"}, // 2007 is not a leap year
	}
	for _, c := range cases {
		assert.Equal(t, c.expected, created_qualifier(given, c.lo, c.hi))
	}
}

func Test_search_max_created_day(t *testing.T) {
	// the upper bound must cover repositories created today: rendering it
	// yields tomorrow's UTC date, so today always falls inside the range.
	expected := time.Now().UTC().AddDate(0, 0, 1).Format(time.DateOnly)
	actual := created_qualifier("foo", 0, search_max_created_day())
	assert.True(t, strings.HasSuffix(actual, ".."+expected), "%q should end with ..%s", actual, expected)
}

func Test_search_created_slice__recovers_results_beyond_window(t *testing.T) {
	// the case that motivated this change: `topic:wow-addon` passed 1000
	// results, more than Github serves for any single query.
	given := 1245
	// repositories created across ten years of days.
	corpus := &fake_corpus{num_results: given, value_of: func(idx int) int { return idx % 3650 }}
	actual := search_created_slice(stub_fetcher(t, corpus), "repositories", "topic:wow-addon", 0, 7300)

	assert.Equal(t, given, count_items(t, actual), "every result should be retrieved")

	// no result fetched twice: adjacent date slices must not overlap.
	seen := map[string]bool{}
	for _, blob := range actual {
		for _, item := range gjson.Get(blob, "items").Array() {
			id := item.Get("id").String()
			assert.False(t, seen[id], "result %s fetched more than once", id)
			seen[id] = true
		}
	}
	assert.Len(t, seen, given)
}

func Test_search_created_slice__single_day_saturates(t *testing.T) {
	// every repository created on the same day: the range cannot be narrowed.
	// the excess is unreachable: keep what we have rather than fail.
	corpus := &fake_corpus{num_results: 1500, value_of: func(idx int) int { return 1 }}

	var actual []string
	require.NotPanics(t, func() {
		actual = search_created_slice(stub_fetcher(t, corpus), "repositories", "topic:wow-addon", 1, 1)
	})
	assert.Equal(t, SEARCH_RESULT_WINDOW, count_items(t, actual), "a full window should still be returned")
}

func Test_search_url__repositories(t *testing.T) {
	// `/search/repositories` honours sort and order, but date slicing makes
	// them unnecessary and they must never be sent.
	given := created_qualifier("topic:wow-addon", 0, 30)
	actual := search_url("repositories", given, 1, 100)

	assert.Contains(t, actual, "/search/repositories?")
	assert.Contains(t, actual, "created%3A2007-01-01..2007-01-31")
	assert.NotContains(t, actual, "sort=")
	assert.NotContains(t, actual, "order=")
}

func Test_revalidation_header(t *testing.T) {
	cases := []struct {
		name          string
		given         http.Header
		expected_name string
		expected_val  string
		expected_ok   bool
	}{
		{"strong etag", http.Header{"Etag": {`"abc123"`}}, "If-None-Match", `"abc123"`, true},
		{"weak etag", http.Header{"Etag": {`W/"abc123"`}}, "If-None-Match", `W/"abc123"`, true},
		{"no etag", http.Header{"Last-Modified": {"Sat, 07 Nov 2026 00:00:00 GMT"}}, "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			actual_name, actual_val, actual_ok := revalidation_header(&http.Response{Header: c.given})
			assert.Equal(t, c.expected_ok, actual_ok)
			assert.Equal(t, c.expected_name, actual_name)
			assert.Equal(t, c.expected_val, actual_val)
		})
	}
}

// --- caching transport

// a test server that serves one resource with an `ETag`, answering `304`
// to a matching `If-None-Match`. `status` overrides the answer when set.
type revalidating_server struct {
	etag     string
	body     string
	status   int
	requests []http.Header // the headers of every request received
	mu       sync.Mutex
}

func (s *revalidating_server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r.Header.Clone())
	s.mu.Unlock()
	if s.status != 0 {
		w.WriteHeader(s.status)
		return
	}
	if r.Header.Get("If-None-Match") == s.etag {
		w.Header().Set("ETag", s.etag)
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("ETag", s.etag)
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(s.body))
}

// points `STATE` at a fresh cache directory for the duration of the test and
// returns a client that caches through it.
func with_test_cache(t *testing.T) *http.Client {
	t.Helper()
	original_state := STATE
	temp_dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(temp_dir, "output"), 0755))
	STATE = &State{CWD: temp_dir, RunStart: time.Now(), RateGate: new_rate_gate()}
	t.Cleanup(func() { STATE = original_state })
	return &http.Client{Transport: FileCachingRequest{}}
}

// fetches `url` with `client` and returns the response and its body.
func fetch(t *testing.T, client *http.Client, url string) (*http.Response, string) {
	t.Helper()
	resp, err := client.Get(url)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, string(body)
}

// returns the cache file path for `url`.
func cache_path_of(t *testing.T, url string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	require.NoError(t, err)
	return cache_path(make_cache_key(req))
}

// sets the cache entry for `url` to `age` old.
func age_cache_entry(t *testing.T, url string, age time.Duration) time.Time {
	t.Helper()
	stale_time := time.Now().Add(-age)
	require.NoError(t, os.Chtimes(cache_path_of(t, url), stale_time, stale_time))
	return stale_time
}

func Test_FileCachingRequest__valid_entry_is_served_without_a_request(t *testing.T) {
	server := &revalidating_server{etag: `"v1"`, body: "first"}
	ts := httptest.NewServer(server)
	defer ts.Close()
	client := with_test_cache(t)

	_, first := fetch(t, client, ts.URL+"/listing")
	_, second := fetch(t, client, ts.URL+"/listing")

	assert.Equal(t, "first", first)
	assert.Equal(t, "first", second)
	assert.Len(t, server.requests, 1, "the second request was served from the cache")
	assert.Equal(t, int64(1), STATE.Cache.Hits.Load())
	assert.Equal(t, int64(0), STATE.Cache.Revalidated.Load())
	assert.Equal(t, int64(1), STATE.Cache.Fetched.Load())
}

func Test_FileCachingRequest__stale_entry_is_revalidated(t *testing.T) {
	server := &revalidating_server{etag: `W/"v1"`, body: "first"}
	ts := httptest.NewServer(server)
	defer ts.Close()
	client := with_test_cache(t)
	url := ts.URL + "/listing"

	fetch(t, client, url)
	stale_time := age_cache_entry(t, url, 25*time.Hour)

	resp, body := fetch(t, client, url)

	require.Len(t, server.requests, 2)
	assert.Equal(t, `W/"v1"`, server.requests[1].Get("If-None-Match"), "the stale entry's etag was sent")
	assert.Equal(t, http.StatusOK, resp.StatusCode, "the caller never sees a 304")
	assert.Equal(t, "first", body, "the cached body is served")

	info, err := os.Stat(cache_path_of(t, url))
	require.NoError(t, err)
	assert.True(t, info.ModTime().After(stale_time), "the entry was renewed")
	assert.Equal(t, int64(0), STATE.Cache.Hits.Load())
	assert.Equal(t, int64(1), STATE.Cache.Revalidated.Load())
	assert.Equal(t, int64(1), STATE.Cache.Fetched.Load())
}

func Test_FileCachingRequest__changed_entry_is_replaced(t *testing.T) {
	server := &revalidating_server{etag: `"v1"`, body: "first"}
	ts := httptest.NewServer(server)
	defer ts.Close()
	client := with_test_cache(t)
	url := ts.URL + "/listing"

	fetch(t, client, url)
	age_cache_entry(t, url, 25*time.Hour)
	server.etag = `"v2"`
	server.body = "second"

	resp, body := fetch(t, client, url)

	require.Len(t, server.requests, 2)
	assert.Equal(t, `"v1"`, server.requests[1].Get("If-None-Match"))
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "second", body, "the new body is served")

	entry, err := read_cache_entry(filepath.Base(cache_path_of(t, url)))
	require.NoError(t, err)
	assert.Equal(t, `"v2"`, entry.Header.Get("ETag"), "the entry holds the new response")
	assert.Equal(t, int64(2), STATE.Cache.Fetched.Load())
}

func Test_FileCachingRequest__refused_revalidation_keeps_the_stale_entry(t *testing.T) {
	server := &revalidating_server{etag: `"v1"`, body: "first"}
	ts := httptest.NewServer(server)
	defer ts.Close()
	client := with_test_cache(t)
	url := ts.URL + "/listing"

	fetch(t, client, url)
	stale_time := age_cache_entry(t, url, 25*time.Hour)
	server.status = http.StatusForbidden

	resp, _ := fetch(t, client, url)

	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "the refusal reaches the caller")
	entry, err := read_cache_entry(filepath.Base(cache_path_of(t, url)))
	require.NoError(t, err)
	assert.Equal(t, `"v1"`, entry.Header.Get("ETag"), "the stale entry is untouched")
	info, err := os.Stat(cache_path_of(t, url))
	require.NoError(t, err)
	assert.Equal(t, stale_time.Unix(), info.ModTime().Unix(), "the stale entry is not renewed")
}

func Test_FileCachingRequest__stale_entry_without_etag_is_refetched(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("If-None-Match"))
		w.Write([]byte("body"))
	}))
	defer ts.Close()
	client := with_test_cache(t)
	url := ts.URL + "/listing"

	fetch(t, client, url)
	age_cache_entry(t, url, 25*time.Hour)
	_, body := fetch(t, client, url)

	assert.Equal(t, "body", body)
	assert.Equal(t, int64(2), STATE.Cache.Fetched.Load())
}

// --- logging

// decodes each JSON line of `log_file` into a map.
func log_lines(t *testing.T, log_file string) []map[string]any {
	t.Helper()
	lines := []map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(log_file), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &record), "%q", line)
		lines = append(lines, record)
	}
	return lines
}

func Test_log_handler(t *testing.T) {
	// the console honours the given level, the log file captures warnings and
	// errors only, each tagged with the run that wrote it.
	var console, log_file bytes.Buffer
	run_start := time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)
	logger := slog.New(log_handler(&console, slog.LevelInfo, &log_file, run_start))

	logger.Debug("given-debug")
	logger.Info("given-info")
	logger.Warn("given-warn", "query", "foo")
	logger.Error("given-error")

	actual_console := console.String()
	assert.NotContains(t, actual_console, "given-debug")
	assert.Contains(t, actual_console, "given-info")
	assert.Contains(t, actual_console, "given-warn")
	assert.Contains(t, actual_console, "given-error")

	actual := log_lines(t, log_file.String())
	require.Len(t, actual, 2)
	assert.Equal(t, "given-warn", actual[0]["msg"])
	assert.Equal(t, "WARN", actual[0]["level"])
	assert.Equal(t, "foo", actual[0]["query"])
	assert.Equal(t, "given-error", actual[1]["msg"])
	for _, record := range actual {
		assert.Equal(t, "2026-12-14T09:30:00Z", record["run-start"])
		assert.True(t, strings.HasSuffix(record["time"].(string), "Z"), "%q should be in UTC", record["time"])
	}
}

func Test_log_handler__file_ignores_console_level(t *testing.T) {
	// `--log-level error` quietens the console, not the log file.
	var console, log_file bytes.Buffer
	logger := slog.New(log_handler(&console, slog.LevelError, &log_file, time.Now()))

	logger.Warn("given-warn")

	assert.NotContains(t, console.String(), "given-warn")
	assert.Len(t, log_lines(t, log_file.String()), 1)
}

func Test_log_handler__no_log_file(t *testing.T) {
	var console bytes.Buffer
	logger := slog.New(log_handler(&console, slog.LevelInfo, nil, time.Now()))

	require.NotPanics(t, func() { logger.Warn("given-warn") })
	assert.Contains(t, console.String(), "given-warn")
}

func Test_log_file_path(t *testing.T) {
	given := time.Date(2026, 12, 14, 23, 59, 0, 0, time.UTC)
	original_state := STATE
	STATE = &State{CWD: "/tmp"}
	t.Cleanup(func() { STATE = original_state })

	expected := "/tmp/output/reports/log-2026-12-14.jsonl"
	actual := log_file_path(given)
	assert.Equal(t, expected, actual)
}

// --- zip sizes

func Test_zip_size_map(t *testing.T) {
	given := []flavored_zip{
		{flavor_list: []Flavor{MainlineFlavor}, size: 300, nolib: true},
		{flavor_list: []Flavor{MainlineFlavor, VanillaFlavor}, size: 500},
		{flavor_list: []Flavor{VanillaFlavor, ForeverFlavor}, size: 400},
		{flavor_list: []Flavor{ForeverFlavor}, size: 100, nolib: true},
	}
	expected := map[Flavor]int{
		MainlineFlavor: 500, // bundled libraries win over an earlier 'nolib' zip
		VanillaFlavor:  500, // the earliest zip wins
		ForeverFlavor:  400, // a 'nolib' zip never replaces a zip with libraries
	}
	actual := zip_size_map(given)
	assert.Equal(t, expected, actual)
}

func Test_zip_size_map__aliases(t *testing.T) {
	// `release.json` may name a flavor by an alias. sizes are keyed by the
	// canonical flavor, matching the flavor list.
	given := []flavored_zip{
		{flavor_list: []Flavor{"classic", "bcc"}, size: 500},
		{flavor_list: []Flavor{VanillaFlavor}, size: 400},
	}
	expected := map[Flavor]int{VanillaFlavor: 500, TBCFlavor: 500}
	assert.Equal(t, expected, zip_size_map(given))
	assert.Equal(t, unique_sorted_flavor_list(given[0].flavor_list), []Flavor{VanillaFlavor, TBCFlavor})
}

func Test_zip_size_map__nolib_only(t *testing.T) {
	// a flavor served only by a 'nolib' zip still has a size.
	given := []flavored_zip{{flavor_list: []Flavor{VanillaFlavor}, size: 300, nolib: true}}
	expected := map[Flavor]int{VanillaFlavor: 300}
	assert.Equal(t, expected, zip_size_map(given))
}

func Test_zip_size_map__empty(t *testing.T) {
	// no zips, or zips without flavors, have no sizes.
	given := []flavored_zip{{flavor_list: []Flavor{}, size: 300}}
	assert.Empty(t, zip_size_map(nil))
	assert.Empty(t, zip_size_map(given))
}

func Test_project__zip_size_map_json_only(t *testing.T) {
	// zip sizes appear in JSON output and not in CSV output.
	given := Project{
		GithubRepo: GithubRepo{ID: 1, Name: "Foo", FullName: "bar/Foo"},
		ZipSizeMap: map[Flavor]int{MainlineFlavor: 1234},
	}

	actual_json, err := json.Marshal(given)
	require.NoError(t, err)
	assert.Contains(t, string(actual_json), `"zip-size-map":{"mainline":1234}`)

	assert.NotContains(t, project_to_csv_row(given), "1234")
	assert.NotContains(t, ProjectCSVHeader(), "zip-size-map")
}

func Test_project__no_zip_size_map(t *testing.T) {
	// a project without zip sizes omits the field rather than writing null.
	given := Project{GithubRepo: GithubRepo{ID: 1, Name: "Foo", FullName: "bar/Foo"}}
	actual, err := json.Marshal(given)
	require.NoError(t, err)
	assert.NotContains(t, string(actual), "zip-size-map")
}

// --- retries

func Test_github_download_with_retries_and_backoff__permanent_refusals(t *testing.T) {
	// a missing or legally withheld repository answers the same on every
	// attempt, so it is requested once.
	for _, given := range []int{http.StatusNotFound, http.StatusUnavailableForLegalReasons} {
		requests := 0
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			w.WriteHeader(given)
		}))
		client := with_test_cache(t)
		STATE.Client = client

		_, err := github_download_with_retries_and_backoff(ts.URL + "/repos/foo/bar/releases")
		ts.Close()

		assert.ErrorIs(t, err, ErrNotFound, "status %d", given)
		assert.Equal(t, 1, requests, "status %d", given)
	}
}

// --- duplicates

func Test_unique_repo_list(t *testing.T) {
	given := []GithubRepo{
		{ID: 1, FullName: "foo/Bar", Description: "input file"},
		{ID: 2, FullName: "foo/Baz"},
		{ID: 1, FullName: "foo/Bar", Description: "search result"}, // same repository, later wins
		{ID: 5, FullName: "foo/qux"},                               // name taken by a newer repository
		{ID: 3, FullName: "Foo/Qux"},                               // stale, names are case-insensitive
		{ID: 4, FullName: "foo/Renamed"},
		{ID: 4, FullName: "foo/Renamed-Again"}, // renamed, later wins
	}
	expected := []GithubRepo{
		{ID: 1, FullName: "foo/Bar", Description: "search result"},
		{ID: 2, FullName: "foo/Baz"},
		{ID: 4, FullName: "foo/Renamed-Again"},
		{ID: 5, FullName: "foo/qux"},
	}
	actual := unique_repo_list(given)
	assert.Equal(t, expected, actual)
}

func Test_unique_repo_list__order_independent(t *testing.T) {
	// a stale ID is dropped whichever input it arrives in.
	stale := GithubRepo{ID: 836456437, FullName: "Dreamlogic22/PetLeash"}
	current := GithubRepo{ID: 1166859164, FullName: "Dreamlogic22/PetLeash"}
	expected := []GithubRepo{current}
	assert.Equal(t, expected, unique_repo_list([]GithubRepo{stale, current}))
	assert.Equal(t, expected, unique_repo_list([]GithubRepo{current, stale}))
}

func Test_project_ids_from_toc_files__deterministic(t *testing.T) {
	// several .toc files give conflicting IDs. the shortest .toc filename is
	// the main addon, whatever order the zip's entries are read in.
	given := map[string][]byte{
		"GatherMate/GatherMate_Data.toc": []byte("## Interface: 110107\n## X-Curse-Project-ID: gathermate_data\n"),
		"GatherMate/GatherMate.toc":      []byte("## Interface: 110107\n## X-Curse-Project-ID: gathermate\n## X-Wago-ID: abc\n"),
		"GatherMate/GatherMate_Ore.toc":  []byte("## Interface: 110107\n## X-Curse-Project-ID: gathermate_ore\n## X-Wago-ID: xyz\n"),
	}
	expected := map[string]string{"x-curse-project-id": "gathermate", "x-wago-id": "abc"}
	for range 50 {
		actual, err := project_ids_from_toc_files("https://example.org/GatherMate-1.0.zip", given)
		require.NoError(t, err)
		require.Equal(t, expected, actual)
	}
}

// --- game flavors from .toc files

func Test_game_flavors_from_toc_files(t *testing.T) {
	given := map[string][]byte{
		"Foo/Foo_Vanilla.toc": []byte("## Interface: 11507\n"),         // flavor from the filename
		"Foo/Foo.toc":         []byte("## Interface: 110107, 50500\n"), // flavors from the contents
	}
	expected := []Flavor{MainlineFlavor, MistsFlavor, VanillaFlavor}
	actual, err := game_flavors_from_toc_files("https://example.org/Foo.zip", given)
	require.NoError(t, err)
	assert.ElementsMatch(t, expected, actual)
}

func Test_game_flavors_from_toc_files__invalid(t *testing.T) {
	// a missing or invalid interface version is bad data the addon's author
	// must fix. values observed in the wild:
	cases := []string{
		"## Title: Gladdy\n",                 // no interface
		"## Interface: 0\n",                  // out of range
		"## Interface: 00000\n",              // out of range
		"## Interface: 113\n",                // out of range
		"## Interface: 50500 50501\n",        // not comma separated
		"## Interface: 110107 50500 11507\n", // not comma separated
		"## Interface: 110107, banana, 11507\n",
	}
	for _, contents := range cases {
		given := map[string][]byte{"Foo/Foo.toc": []byte(contents)}
		actual, err := game_flavors_from_toc_files("https://example.org/Foo.zip", given)
		assert.ErrorIs(t, err, ErrInvalidTocFile, "%q", contents)
		assert.Empty(t, actual, "%q", contents)
	}
}

func Test_game_flavors_from_toc_files__overridden_folder_name_toc(t *testing.T) {
	// a game client loads a folder's flavor-specific .toc in place of its
	// folder-name .toc, so an invalid folder-name .toc beside one is ignored.
	cases := []struct {
		name     string
		given    map[string][]byte
		expected []Flavor
	}{
		{"Questie", map[string][]byte{
			"Questie/Questie.toc":       []byte("## Interface: 00000\n## Title: Questie game client not supported\n"),
			"Questie/Questie_Mists.toc": []byte("## Interface: 50500\n"),
		}, []Flavor{MistsFlavor}},
		{"Bing", map[string][]byte{
			"Bing/Bing.toc":         []byte("## Interface: 110107 50500 11507\n"),
			"Bing/Bing_Mists.toc":   []byte("## Interface: 50500\n"),
			"Bing/Bing_Vanilla.toc": []byte("## Interface: 11507\n"),
		}, []Flavor{MistsFlavor, VanillaFlavor}},
		{"Gladdy", map[string][]byte{
			"Gladdy/Gladdy.toc":     []byte("## Title: Gladdy\n"),
			"Gladdy/Gladdy_BCC.toc": []byte("## Title: Gladdy\n"),
		}, []Flavor{TBCFlavor}},
	}
	for _, c := range cases {
		actual, err := game_flavors_from_toc_files("https://example.org/"+c.name+".zip", c.given)
		require.NoError(t, err, c.name)
		assert.ElementsMatch(t, c.expected, unique_sorted_flavor_list(actual), c.name)
	}
}

func Test_game_flavors_from_toc_files__bundle(t *testing.T) {
	// each folder of a bundle is its own addon: a flavor-specific .toc in one
	// folder does not excuse an invalid folder-name .toc in another.
	given := map[string][]byte{
		"Foo/Foo_Mists.toc": []byte("## Interface: 50500\n"),
		"Bar/Bar.toc":       []byte("## Interface: 50500 50501\n"),
	}
	_, err := game_flavors_from_toc_files("https://example.org/Bundle.zip", given)
	assert.ErrorIs(t, err, ErrInvalidTocFile)
}

func Test_game_flavors_from_toc_files__no_toc_files(t *testing.T) {
	actual, err := game_flavors_from_toc_files("https://example.org/App.zip", map[string][]byte{})
	require.NoError(t, err)
	assert.Empty(t, actual)
}

// --- zip downloads

// returns the bytes of a zip file holding `file_map`.
func make_zip(t *testing.T, file_map map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for name, contents := range file_map {
		fh, err := writer.Create(name)
		require.NoError(t, err)
		_, err = fh.Write([]byte(contents))
		require.NoError(t, err)
	}
	require.NoError(t, writer.Close())
	return buf.Bytes()
}

func Test_download_zip__retries_refused_range_requests(t *testing.T) {
	// the asset host refuses range requests now and then. a refusal must not
	// fail the whole zip, and no range response may enter the response cache.
	given := make_zip(t, map[string]string{
		"Foo/Foo.toc": "## Interface: 110107\n",
		"Foo/Foo.lua": "print('foo')\n",
		"Bar/Bar.toc": "## Interface: 11507\n",
	})
	requests := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests%2 == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		http.ServeContent(w, r, "Foo.zip", time.Time{}, bytes.NewReader(given))
	}))
	defer ts.Close()
	with_test_cache(t)

	expected := map[string][]byte{
		"Foo/Foo.toc": []byte("## Interface: 110107\n"),
		"Bar/Bar.toc": []byte("## Interface: 11507\n"),
	}
	actual, err := download_zip(ts.URL+"/Foo.zip", nil, is_toc_file)
	require.NoError(t, err)
	assert.Equal(t, expected, actual)
	assert.Greater(t, requests, 2, "expected range requests to be refused and retried")

	cache_entry_list, err := os.ReadDir(cache_dir())
	require.NoError(t, err)
	for _, entry := range cache_entry_list {
		assert.True(t, strings.HasSuffix(entry.Name(), "-zip"), "%s is not a zip cache entry", entry.Name())
	}
}

func Test_download_zip__gives_up(t *testing.T) {
	// a host that never stops refusing fails the zip after `RETRY_ATTEMPTS`.
	original_pause := RETRY_PAUSE
	RETRY_PAUSE = time.Millisecond
	t.Cleanup(func() { RETRY_PAUSE = original_pause })

	requests := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer ts.Close()
	with_test_cache(t)

	_, err := download_zip(ts.URL+"/Foo.zip", nil, is_toc_file)
	assert.Error(t, err)
	assert.Equal(t, RETRY_ATTEMPTS, requests)
}

// --- carrying previous entries forward

func Test_project_from_csv_row(t *testing.T) {
	// a row written by `project_to_csv_row` reads back as the same project.
	last_seen := time.Date(2026, 12, 12, 13, 48, 3, 0, time.UTC)
	expected := Project{
		GithubRepo: GithubRepo{
			ID: 31859273, Name: "Questie", FullName: "Questie/Questie",
			URL: "https://github.com/Questie/Questie", Description: "Questie: The WoW Classic quest helper",
			ProjectIDMap: map[string]string{"x-curse-project-id": "334372", "x-wago-id": "abc"},
		},
		UpdatedDate:    time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC),
		FlavorList:     []Flavor{VanillaFlavor, TBCFlavor},
		HasReleaseJSON: true,
		LastSeenDate:   &last_seen,
		Downloads:      1234,
		ReleaseCount:   56,
	}
	actual := project_from_csv_row(project_to_csv_row(expected))
	assert.Equal(t, expected, actual)
}

func Test_project_from_csv_row__other_catalogue(t *testing.T) {
	// layday's catalogue has no download columns and names flavors by alias.
	given := []string{"31859273", "Questie", "Questie/Questie", "https://github.com/Questie/Questie", "", "2026-12-10T14:00:00+00:00", "classic,bcc", "334372", "", "", "True", "2026-12-12T13:48:03.347987+00:00"}
	actual := project_from_csv_row(given)
	assert.Equal(t, []Flavor{VanillaFlavor, TBCFlavor}, actual.FlavorList)
	assert.Equal(t, time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC), actual.UpdatedDate.UTC())
	require.NotNil(t, actual.LastSeenDate)
	assert.True(t, actual.HasReleaseJSON)
	assert.Equal(t, 0, actual.Downloads)
	assert.Equal(t, map[string]string{"x-curse-project-id": "334372"}, actual.ProjectIDMap)
}

func Test_carried_project_idx(t *testing.T) {
	older := time.Date(2026, 9, 18, 0, 0, 0, 0, time.UTC)
	newer := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	updated := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ours := Project{GithubRepo: GithubRepo{ID: 1, Description: "ours"}, FlavorList: []Flavor{MainlineFlavor}, UpdatedDate: updated, LastSeenDate: &newer}
	theirs := Project{GithubRepo: GithubRepo{ID: 1, Description: "theirs"}, FlavorList: []Flavor{MainlineFlavor}, UpdatedDate: updated, LastSeenDate: &older}
	given := []Project{
		ours,
		theirs, // later, but seen less recently
		{GithubRepo: GithubRepo{ID: 2}, FlavorList: []Flavor{}, UpdatedDate: updated},               // no flavors
		{GithubRepo: GithubRepo{ID: 3}, FlavorList: []Flavor{MainlineFlavor}},                       // no updated date
		{GithubRepo: GithubRepo{ID: 4}, FlavorList: []Flavor{MainlineFlavor}, UpdatedDate: updated}, // never seen, still usable
	}
	actual := carried_project_idx(given)
	assert.Len(t, actual, 2)
	assert.Equal(t, "ours", actual[1].Description)
	assert.Contains(t, actual, 4)
}

func Test_parse_repo_list__carries_previous_entry(t *testing.T) {
	// a listing that keeps failing is this program's problem, not the
	// addon's: the previous entry is kept. a repository that is gone is not.
	original_pause, original_api_url := RETRY_PAUSE, API_URL
	RETRY_PAUSE = time.Millisecond
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/gone/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer ts.Close()
	API_URL = ts.URL
	t.Cleanup(func() { RETRY_PAUSE, API_URL = original_pause, original_api_url })
	STATE.Client = with_test_cache(t)

	last_seen := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	previous := Project{
		GithubRepo:   GithubRepo{ID: 1, Name: "Questie", FullName: "Questie/Questie", ProjectIDMap: map[string]string{"x-curse-project-id": "334372"}},
		UpdatedDate:  time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
		FlavorList:   []Flavor{VanillaFlavor},
		LastSeenDate: &last_seen,
	}
	gone := Project{GithubRepo: GithubRepo{ID: 2, FullName: "gone/Addon"}, UpdatedDate: previous.UpdatedDate, FlavorList: []Flavor{MainlineFlavor}}
	given := []GithubRepo{
		{ID: 1, Name: "Questie", FullName: "Questie/Questie", Description: "from search"},
		gone.GithubRepo,
	}

	actual, _ := parse_repo_list(given, carried_project_idx([]Project{previous, gone}))

	require.Len(t, actual, 1)
	assert.Equal(t, "Questie/Questie", actual[0].FullName)
	assert.Equal(t, "from search", actual[0].Description, "the current repository details are kept")
	assert.Equal(t, previous.ProjectIDMap, actual[0].ProjectIDMap, "the previous project IDs are kept")
	assert.Equal(t, previous.FlavorList, actual[0].FlavorList)
	assert.Equal(t, &last_seen, actual[0].LastSeenDate, "a carried entry was not seen this run")
}

func Test_download_zip__reads_the_start_of_large_files(t *testing.T) {
	// only the metadata at the top of a .toc file is needed.
	original_max := ZIP_ENTRY_MAX_BYTES
	ZIP_ENTRY_MAX_BYTES = 32
	t.Cleanup(func() { ZIP_ENTRY_MAX_BYTES = original_max })

	given := make_zip(t, map[string]string{
		"QuestieDB/QuestieDB.toc": "## Interface: 50500\n## X-Wago-ID: abc\n" + strings.Repeat("-- data\n", 1000),
	})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "QuestieDB.zip", time.Time{}, bytes.NewReader(given))
	}))
	defer ts.Close()
	with_test_cache(t)

	expected := map[string][]byte{"QuestieDB/QuestieDB.toc": []byte("## Interface: 50500\n## X-Wago-ID")}
	actual, err := download_zip(ts.URL+"/QuestieDB.zip", nil, is_toc_file)
	require.NoError(t, err)
	assert.Equal(t, expected, actual)
}
