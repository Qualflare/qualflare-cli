// Package factory registers all supported parsers and detects test frameworks from file content.
package factory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"qualflare-cli/internal/core/domain"
	"qualflare-cli/internal/core/ports"

	// API parsers
	"qualflare-cli/internal/adapters/parsers/api/k6"
	"qualflare-cli/internal/adapters/parsers/api/newman"

	// BDD parsers
	"qualflare-cli/internal/adapters/parsers/bdd/cucumber"
	"qualflare-cli/internal/adapters/parsers/bdd/karate"

	// E2E / Mobile parsers
	"qualflare-cli/internal/adapters/parsers/e2e/cypress"
	"qualflare-cli/internal/adapters/parsers/e2e/espresso"
	"qualflare-cli/internal/adapters/parsers/e2e/maestro"
	"qualflare-cli/internal/adapters/parsers/e2e/playwright"
	"qualflare-cli/internal/adapters/parsers/e2e/selenium"
	"qualflare-cli/internal/adapters/parsers/e2e/testcafe"
	"qualflare-cli/internal/adapters/parsers/e2e/xctest"

	// Generic parsers
	"qualflare-cli/internal/adapters/parsers/generic/allure"
	"qualflare-cli/internal/adapters/parsers/generic/ctrf"
	"qualflare-cli/internal/adapters/parsers/generic/junit"

	// Native Qualflare JSON parser (sharded-CI merge workflow)
	"qualflare-cli/internal/adapters/parsers/native/qualflare"

	// Security parsers
	"qualflare-cli/internal/adapters/parsers/security/snyk"
	"qualflare-cli/internal/adapters/parsers/security/sonarqube"
	"qualflare-cli/internal/adapters/parsers/security/trivy"
	"qualflare-cli/internal/adapters/parsers/security/zap"

	// Unit test parsers
	"qualflare-cli/internal/adapters/parsers/unit/flutter"
	"qualflare-cli/internal/adapters/parsers/unit/golang"
	"qualflare-cli/internal/adapters/parsers/unit/jest"
	"qualflare-cli/internal/adapters/parsers/unit/mocha"
	"qualflare-cli/internal/adapters/parsers/unit/phpunit"
	"qualflare-cli/internal/adapters/parsers/unit/pytest"
	"qualflare-cli/internal/adapters/parsers/unit/rspec"
	"qualflare-cli/internal/adapters/parsers/unit/testng"
)

// ParserFactory manages parser registration and detection
type ParserFactory struct {
	parsers map[domain.Framework]ports.Parser
}

// NewParserFactory creates a new parser factory with all registered parsers
func NewParserFactory() *ParserFactory {
	f := &ParserFactory{
		parsers: make(map[domain.Framework]ports.Parser),
	}

	// Generic (JUnit-compatible) Parsers
	f.RegisterParser(junit.New())
	f.RegisterParser(ctrf.New())
	f.RegisterParser(allure.New())

	// Native Qualflare JSON (sharded-CI merge workflow)
	f.RegisterParser(qualflare.New())

	// Unit Testing Parsers
	f.RegisterParser(pytest.New())
	f.RegisterParser(golang.New())
	f.RegisterParser(flutter.New())
	f.RegisterParser(jest.New())
	// Vitest emits Jest-compatible JSON, so the Jest parser serves both. The
	// map is keyed by GetFramework(), which can only name one slug, so the
	// alias is registered directly — without it `--format vitest` fails with
	// "unsupported framework" even though the enum accepts the value.
	f.parsers[domain.FrameworkVitest] = jest.New()
	// Detox drives Jest as its test runner, so a Detox report IS a Jest
	// report at the file-format level: --format detox must resolve to the
	// same parser, same reasoning as the Vitest alias above.
	f.parsers[domain.FrameworkDetox] = jest.New()
	// @qualflare/webdriverio and @qualflare/appium write qualflare-json, so
	// --format webdriverio/appium resolve to the native parser. WebdriverIO's
	// own JUnit or Allure output is a different format: --format junit.
	f.parsers[domain.FrameworkWebdriverIO] = qualflare.New()
	f.parsers[domain.FrameworkAppium] = qualflare.New()
	f.RegisterParser(mocha.New())
	f.RegisterParser(rspec.New())
	f.RegisterParser(phpunit.New())
	f.RegisterParser(testng.New())

	// BDD Parsers
	f.RegisterParser(cucumber.New())
	f.RegisterParser(karate.New())

	// UI/E2E / Mobile Testing Parsers
	f.RegisterParser(playwright.New())
	f.RegisterParser(cypress.New())
	f.RegisterParser(selenium.New())
	f.RegisterParser(testcafe.New())
	f.RegisterParser(maestro.New())
	f.RegisterParser(xctest.New())
	f.RegisterParser(espresso.New())

	// API Testing Parsers
	f.RegisterParser(newman.New())
	f.RegisterParser(k6.New())

	// Security Testing Parsers
	f.RegisterParser(zap.New())
	f.RegisterParser(trivy.New())
	f.RegisterParser(snyk.New())
	f.RegisterParser(sonarqube.New())

	return f
}

// RegisterParser registers a parser for a framework
func (f *ParserFactory) RegisterParser(parser ports.Parser) {
	f.parsers[parser.GetFramework()] = parser
}

// GetParser returns a parser for the specified framework
func (f *ParserFactory) GetParser(framework domain.Framework) (ports.Parser, error) {
	parser, exists := f.parsers[framework]
	if !exists {
		return nil, fmt.Errorf("unsupported framework: %s", framework)
	}
	return parser, nil
}

// GetSupportedFrameworks returns all supported frameworks
func (f *ParserFactory) GetSupportedFrameworks() []domain.Framework {
	frameworks := make([]domain.Framework, 0, len(f.parsers))
	for framework := range f.parsers {
		frameworks = append(frameworks, framework)
	}
	return frameworks
}

// isASCIILetter reports whether b is an ASCII letter.
func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

// hasWordToken reports whether token occurs in s delimited by non-letter
// boundaries (string start/end or any non-letter byte). Used to anchor weak
// filename tokens like "go"/"python"/"feature" so they don't match inside
// unrelated words ("django", "cargo", "pythonista"). BUG-31.
func hasWordToken(s, token string) bool {
	for from := 0; ; {
		i := strings.Index(s[from:], token)
		if i < 0 {
			return false
		}
		i += from
		beforeOK := i == 0 || !isASCIILetter(s[i-1])
		end := i + len(token)
		afterOK := end == len(s) || !isASCIILetter(s[end])
		if beforeOK && afterOK {
			return true
		}
		from = i + 1
	}
}

// DetectFramework attempts to detect the framework from a filename
func (f *ParserFactory) DetectFramework(filename string) (domain.Framework, error) {
	ext := strings.ToLower(filepath.Ext(filename))
	base := strings.ToLower(filepath.Base(filename))

	// An Allure results directory is recognised by what is in it, not by its
	// name: adapters write wherever they are told (allure-results, build/...,
	// target/allure-results), so a name rule would miss most of them.
	if allure.IsResultsDir(filename) {
		return domain.FrameworkAllure, nil
	}

	// Ahead of the name rules: a bundle is named after the app or scheme, which
	// may contain a tool's name ("ZapierUITests.xcresult" is not a ZAP report).
	if xctest.IsResultBundle(filename) {
		return domain.FrameworkXCTest, nil
	}

	// Try to detect based on filename patterns
	switch {
	// CTRF is an interchange format, so files are routinely named after BOTH the
	// producing tool and the format ("ctrf-playwright.json",
	// "playwright-ctrf.json"). Checked first so the ctrf token wins: the content
	// really is CTRF, not native Playwright JSON, and routing it to the
	// Playwright parser would fail on a document that is perfectly valid.
	case strings.Contains(base, "ctrf"):
		return domain.FrameworkCTRF, nil

	// Security tools
	case strings.Contains(base, "trivy"):
		return domain.FrameworkTrivy, nil
	case strings.Contains(base, "snyk"):
		return domain.FrameworkSnyk, nil
	case strings.Contains(base, "zap") || strings.Contains(base, "owasp"):
		return domain.FrameworkZAP, nil
	case strings.Contains(base, "sonar"):
		return domain.FrameworkSonarQube, nil

	// UI/E2E / Mobile tools
	case strings.Contains(base, "playwright"):
		return domain.FrameworkPlaywright, nil
	case strings.Contains(base, "cypress") || strings.Contains(base, "mochawesome"):
		return domain.FrameworkCypress, nil
	case strings.Contains(base, "testcafe"):
		return domain.FrameworkTestCafe, nil
	// Ahead of Selenium: "webdriverio" contains "webdriver", so a WebdriverIO
	// file would otherwise be routed to the Selenium parser. Filename rules are
	// only the fallback when content detection fails, and an extension the
	// chosen parser cannot read is refused with a --format hint.
	case strings.Contains(base, "webdriverio") || hasWordToken(base, "wdio"):
		return domain.FrameworkWebdriverIO, nil
	case strings.Contains(base, "appium"):
		return domain.FrameworkAppium, nil
	case strings.Contains(base, "selenium") || strings.Contains(base, "webdriver"):
		return domain.FrameworkSelenium, nil
	case strings.Contains(base, "maestro"):
		return domain.FrameworkMaestro, nil
	case strings.Contains(base, "xctest") || strings.Contains(base, "xcresult"):
		return domain.FrameworkXCTest, nil
	case strings.Contains(base, "espresso"):
		return domain.FrameworkEspresso, nil
	// Flutter reports are NDJSON, so content detection normally decides; this
	// is the fallback for a file named after the tool. After the bundle rules so
	// "flutter_ios.xcresult" stays XCTest.
	case strings.Contains(base, "flutter"):
		return domain.FrameworkFlutter, nil

	// API tools
	case strings.Contains(base, "newman") || strings.Contains(base, "postman"):
		return domain.FrameworkNewman, nil
	case strings.Contains(base, "k6"):
		return domain.FrameworkK6, nil
	case strings.Contains(base, "karate"):
		return domain.FrameworkKarate, nil

	// BDD
	// BUG-31: "feature" anchored so it doesn't match inside larger words.
	case strings.Contains(base, "cucumber") || hasWordToken(base, "feature"):
		return domain.FrameworkCucumber, nil

	// Unit testing
	case strings.Contains(base, "jest"):
		return domain.FrameworkJest, nil
	case strings.Contains(base, "mocha"):
		return domain.FrameworkMocha, nil
	case strings.Contains(base, "rspec"):
		return domain.FrameworkRSpec, nil
	case strings.Contains(base, "phpunit"):
		return domain.FrameworkPHPUnit, nil
	case strings.Contains(base, "testng"):
		return domain.FrameworkTestNG, nil
	// BUG-31: "python" anchored so it doesn't match inside larger words.
	case strings.Contains(base, "pytest") || hasWordToken(base, "python"):
		return domain.FrameworkPython, nil
	// BUG-31: "go" is too weak as a bare substring (it matches "django",
	// "cargo", "algo"…). Detect Go via the explicit "go-test" name, the
	// go-test ".out" extension, or a word-boundary-anchored "go" token.
	case strings.Contains(base, "go-test") || ext == ".out" || (hasWordToken(base, "go") && ext == ".json"):
		return domain.FrameworkGolang, nil

	// Default based on extension
	case ext == ".xml":
		return domain.FrameworkJUnit, nil
	case ext == ".json":
		return "", fmt.Errorf("unable to detect framework for JSON file: %s. Please specify the framework with --format", filename)
	}

	return "", fmt.Errorf("unable to detect framework for file: %s", filename)
}

// DetectFrameworkFromContent attempts to detect the framework from file content
func (f *ParserFactory) DetectFrameworkFromContent(filename string, content []byte) (domain.Framework, error) {
	ext := strings.ToLower(filepath.Ext(filename))

	// Try content-based detection
	switch ext {
	case ".json", ".jsonl":
		framework, err := f.detectJSONFramework(content)
		if err == nil {
			return framework, nil
		}
	case ".xml":
		framework, err := f.detectXMLFramework(content)
		if err == nil {
			return framework, nil
		}
	}

	// Fall back to filename-based detection, but only trust it when the parser it
	// names can actually read this kind of file.
	//
	// The filename rules match a bare substring, so a native report directory's
	// `qualflare-maestro-<token>.json` matches the "maestro" rule -- and the
	// Maestro parser reads JUnit XML, so it fails with a bare `EOF` that says
	// nothing about what went wrong. Today content detection happens to catch
	// that file first; reordering these two, or one report shape the detectors
	// do not recognise, is all it would take.
	framework, err := f.DetectFramework(filename)
	if err != nil {
		return "", err
	}
	if parser, ok := f.parsers[framework]; ok && ext != "" {
		if exts := parser.SupportedFileExtensions(); len(exts) > 0 && !slices.Contains(exts, ext) {
			return "", fmt.Errorf(
				"cannot detect the framework for %s: its contents match no format this CLI knows, "+
					"and its name suggests %s, whose reports are %s. Pass --format to choose a parser explicitly",
				filename, framework, strings.Join(exts, "/"))
		}
	}
	return framework, nil
}

// ndjsonScanLimit bounds how much of a file detectNDJSONFramework looks at when
// searching for the first JSON object line.
const ndjsonScanLimit = 1 << 20

// detectNDJSONFramework detects the framework from newline-delimited JSON by
// classifying the FIRST object line only.
//
// One line is enough: the object-key registry that classifies a JSON document
// looks at top-level keys, and every record in an NDJSON stream shares a shape.
// Reading only the first also keeps this cheap on a large go-test log, which can
// run to tens of megabytes.
//
// Lines that are not a complete JSON object are skipped, but only within the
// first 1 MiB: `flutter test -v` on a device prints tool log lines ("[  +63 ms]
// executing: ...", sometimes a pretty-printed dump with a bare "{" line) ahead
// of the JSON stream. The first line that parses as an object is the one
// classified; if it is unknown the scan stops rather than hunting further.
//
// Deliberately no more permissive than the single-document path — it hands the
// parsed object to the same detectJSONObjectFramework registry, so NDJSON cannot
// match anything a single JSON object would not.
func (f *ParserFactory) detectNDJSONFramework(content []byte) (domain.Framework, error) {
	if len(content) > ndjsonScanLimit {
		content = content[:ndjsonScanLimit]
	}
	for len(content) > 0 {
		line := content
		if i := bytes.IndexByte(content, '\n'); i >= 0 {
			line, content = content[:i], content[i+1:]
		} else {
			content = nil
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var obj map[string]interface{}
		if err := json.Unmarshal(line, &obj); err != nil {
			// A lone "{" from a pretty-printed dump in the tool log is not a
			// record; keep looking.
			continue
		}
		return f.detectJSONObjectFramework(obj, false)
	}
	// No object line was found within the scan window.
	return "", errors.New("content is neither a JSON document nor NDJSON")
}

// detectJSONFramework detects the framework from JSON content
func (f *ParserFactory) detectJSONFramework(content []byte) (domain.Framework, error) {
	// Try to parse as JSON and look for characteristic keys
	var data interface{}
	if err := json.Unmarshal(content, &data); err != nil {
		// Not a single JSON document. `go test -json` emits NDJSON — one object
		// per line — so the whole-file unmarshal above always fails on it and
		// detection used to fall through to the filename, which knows "go-test"
		// and a bare "go" token but not "golang". The practical effect was that
		// `go test -json > results.json`, the form every Go project actually
		// produces, could not be detected at all and demanded --format golang.
		return f.detectNDJSONFramework(content)
	}

	switch v := data.(type) {
	case []interface{}:
		// Array of objects - check first element
		if len(v) > 0 {
			if obj, ok := v[0].(map[string]interface{}); ok {
				return f.detectJSONObjectFramework(obj, true)
			}
		}
	case map[string]interface{}:
		return f.detectJSONObjectFramework(v, false)
	}

	return "", errors.New("unable to detect framework from JSON content")
}

func hasKey(obj map[string]interface{}, key string) bool {
	_, ok := obj[key]
	return ok
}

func hasKeys(obj map[string]interface{}, keys ...string) bool {
	for _, k := range keys {
		if _, ok := obj[k]; !ok {
			return false
		}
	}
	return true
}

type jsonDetector struct {
	detect    func(obj map[string]interface{}, isArray bool) bool
	framework domain.Framework
	// array marks a detector as array-capable. BUG-10: when the JSON root is an
	// array, only array-capable detectors are consulted; object-only detectors
	// are skipped so a single unwrapped array element that happens to share an
	// object-only detector's keys ("stats"+"tests" → mocha) can't misroute.
	array bool
}

var jsonDetectors = []jsonDetector{
	// @qualflare/cypress's and @qualflare/cucumberjs's own Collect JSON
	// (their `outputFile` mode — see internal/adapters/parsers/native/
	// qualflare). Checked first: "framework"+"metadata"+"suites" together is
	// distinctive enough that ordering relative to the other detectors below
	// doesn't matter in practice, but leading with it keeps the sharded-CI
	// merge workflow's own format visually next to nothing it could ever be
	// confused with (Playwright's "config"+"suites" detector, in
	// particular, is the one entry here that also uses "suites").
	{func(obj map[string]interface{}, _ bool) bool {
		return hasKeys(obj, "framework", "metadata", "suites")
	}, domain.FrameworkQualflareJSON, false},
	// One Allure result (*-result.json): uuid + historyId + status + start + stop
	// together are carried by no other supported format.
	{func(obj map[string]interface{}, _ bool) bool { return allure.IsResultDocument(obj) }, domain.FrameworkAllure, false},
	{func(obj map[string]interface{}, _ bool) bool { return hasKey(obj, "testResults") }, domain.FrameworkJest, false},
	{func(obj map[string]interface{}, _ bool) bool { return hasKey(obj, "numTotalTests") }, domain.FrameworkJest, false},
	{func(obj map[string]interface{}, _ bool) bool { return hasKeys(obj, "config", "suites") }, domain.FrameworkPlaywright, false},
	// CTRF. Two shapes must both match:
	//
	//   current: {"reportFormat":"CTRF", "specVersion":"0.0.0", "results":{...}}
	//   legacy:  {"results":{"tool":{...},"summary":{...},"tests":[...]}}
	//
	// The legacy shape has no root-level discriminator at all -- results.tool +
	// results.summary + results.tests together ARE the discriminator -- and it
	// is what every published README and every reporter pinned to an older ctrf
	// release still emits, so it cannot be treated as an edge case.
	//
	// Ordered above the Cypress "stats"+"results" entry below. CTRF's root never
	// carries "stats" today, so they cannot both match; leading with this keeps
	// that true regardless of what a future producer adds.
	{func(obj map[string]interface{}, _ bool) bool { return isCTRF(obj) }, domain.FrameworkCTRF, false},
	{func(obj map[string]interface{}, _ bool) bool { return hasKeys(obj, "stats", "results") }, domain.FrameworkCypress, false},
	{func(obj map[string]interface{}, _ bool) bool { return hasKey(obj, "collection") }, domain.FrameworkNewman, false},
	{func(obj map[string]interface{}, _ bool) bool { return hasKeys(obj, "run", "collection") }, domain.FrameworkNewman, false},
	{func(obj map[string]interface{}, _ bool) bool { return hasKeys(obj, "metrics", "root_group") }, domain.FrameworkK6, false},
	{func(obj map[string]interface{}, _ bool) bool { return hasKeys(obj, "Results", "SchemaVersion") }, domain.FrameworkTrivy, false},
	{func(obj map[string]interface{}, _ bool) bool { return hasKey(obj, "Vulnerabilities") }, domain.FrameworkTrivy, false},
	{func(obj map[string]interface{}, _ bool) bool { return hasKeys(obj, "vulnerabilities", "projectName") }, domain.FrameworkSnyk, false},
	{func(obj map[string]interface{}, _ bool) bool { return hasKeys(obj, "site", "@version") }, domain.FrameworkZAP, false},
	{func(obj map[string]interface{}, _ bool) bool { return hasKeys(obj, "issues", "paging") }, domain.FrameworkSonarQube, false},
	{func(obj map[string]interface{}, _ bool) bool { return hasKeys(obj, "Action", "Package") }, domain.FrameworkGolang, false},
	// `flutter test --reporter json` / `--file-reporter json:<path>`: the
	// stream opens with {"protocolVersion":...,"type":"start",...}.
	{func(obj map[string]interface{}, _ bool) bool {
		return hasKeys(obj, "protocolVersion", "type") && obj["type"] == "start"
	}, domain.FrameworkFlutter, false},
	{func(obj map[string]interface{}, _ bool) bool { return hasKey(obj, "examples") }, domain.FrameworkRSpec, false},
	{func(obj map[string]interface{}, isArray bool) bool {
		return isArray && hasKeys(obj, "elements", "keyword")
	}, domain.FrameworkCucumber, true},
	{func(obj map[string]interface{}, isArray bool) bool { return isArray && hasKey(obj, "scenarioResults") }, domain.FrameworkKarate, true},
	{func(obj map[string]interface{}, _ bool) bool { return hasKey(obj, "fixtures") }, domain.FrameworkTestCafe, false},
	{func(obj map[string]interface{}, _ bool) bool { return hasKeys(obj, "stats", "tests") }, domain.FrameworkMocha, false},
}

// detectJSONObjectFramework detects framework from a JSON object's keys
func (f *ParserFactory) detectJSONObjectFramework(obj map[string]interface{}, isArray bool) (domain.Framework, error) {
	for _, d := range jsonDetectors {
		// BUG-10: array-rooted input may only match array-capable detectors, and
		// object-rooted input may only match object detectors. Without this an
		// array whose first element merely shares an object-only detector's keys
		// (e.g. "stats"+"tests" → mocha) would misroute.
		if d.array != isArray {
			continue
		}
		if d.detect(obj, isArray) {
			return d.framework, nil
		}
	}
	return "", errors.New("unable to detect framework from JSON object")
}

// detectXMLFramework detects the framework from XML content
func (f *ParserFactory) detectXMLFramework(content []byte) (domain.Framework, error) {
	// Look for root element
	content = bytes.TrimSpace(content)

	// Skip XML declaration
	if bytes.HasPrefix(content, []byte("<?xml")) {
		idx := bytes.Index(content, []byte("?>"))
		if idx > 0 {
			content = bytes.TrimSpace(content[idx+2:])
		}
	}

	// Check for common root elements
	if bytes.HasPrefix(content, []byte("<testsuite")) { // also matches <testsuites
		// Could be JUnit, pytest, or PHPUnit - default to JUnit
		// Check for pytest-specific attributes
		if bytes.Contains(content, []byte("pytest")) {
			return domain.FrameworkPython, nil
		}
		return domain.FrameworkJUnit, nil
	}

	// ZAP XML
	if bytes.HasPrefix(content, []byte("<OWASPZAPReport")) {
		return domain.FrameworkZAP, nil
	}

	return "", errors.New("unable to detect framework from XML content")
}

// isCTRF recognises a Common Test Report Format document from its root object.
//
// Nested inspection is fine here: jsonDetector.detect receives the fully decoded
// map, and the legacy shape has no root-level marker at all, so the nested trio
// is the only thing that can identify it.
func isCTRF(obj map[string]interface{}) bool {
	if v, ok := obj["reportFormat"].(string); ok && strings.EqualFold(v, "CTRF") {
		return true
	}
	results, ok := obj["results"].(map[string]interface{})
	if !ok {
		return false
	}
	// "tests" may legitimately be an empty array (a run with no tests), so
	// PRESENCE is the test, not non-emptiness.
	return hasKeys(results, "tool", "summary", "tests")
}
