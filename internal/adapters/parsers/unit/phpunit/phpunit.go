package phpunit

import (
	"encoding/xml"
	"io"
	"strconv"
	"time"

	"qualflare-cli/internal/adapters/parsers/base"
	"qualflare-cli/internal/core/domain"
)

// Parser parses PHPUnit XML output
type Parser struct{}

// PHPUnit XML structures (similar to JUnit but with some differences)
type TestSuites struct {
	XMLName    xml.Name    `xml:"testsuites"`
	TestCases  []TestCase  `xml:"testcase"` // Cases outside any suite (QF-255)
	TestSuites []TestSuite `xml:"testsuite"`
}

type TestSuite struct {
	XMLName    xml.Name    `xml:"testsuite"`
	Name       string      `xml:"name,attr"`
	File       string      `xml:"file,attr"`
	Tests      int         `xml:"tests,attr"`
	Assertions int         `xml:"assertions,attr"`
	Errors     int         `xml:"errors,attr"`
	Failures   int         `xml:"failures,attr"`
	Skipped    int         `xml:"skipped,attr"`
	Time       string      `xml:"time,attr"`
	TestCases  []TestCase  `xml:"testcase"`
	TestSuites []TestSuite `xml:"testsuite"` // Nested test suites
}

type TestCase struct {
	Name       string   `xml:"name,attr"`
	Class      string   `xml:"class,attr"`
	Classname  string   `xml:"classname,attr"`
	File       string   `xml:"file,attr"`
	Line       int      `xml:"line,attr"`
	Assertions int      `xml:"assertions,attr"`
	Time       string   `xml:"time,attr"`
	Failure    *Failure `xml:"failure,omitempty"`
	Error      *Error   `xml:"error,omitempty"`
	Skipped    *Skipped `xml:"skipped,omitempty"`
	SystemOut  string   `xml:"system-out,omitempty"`
	SystemErr  string   `xml:"system-err,omitempty"`
}

type Failure struct {
	Type    string `xml:"type,attr"`
	Message string `xml:",chardata"`
}

type Error struct {
	Type    string `xml:"type,attr"`
	Message string `xml:",chardata"`
}

type Skipped struct {
	Message string `xml:",chardata"`
}

// New creates a new PHPUnit parser
func New() *Parser {
	return &Parser{}
}

// Parse parses PHPUnit XML content
func (p *Parser) Parse(reader io.Reader) (*domain.Suite, error) {
	var testSuites TestSuites
	decoder := xml.NewDecoder(reader)

	if err := decoder.Decode(&testSuites); err != nil {
		// Try parsing as a single test suite
		if seeker, ok := reader.(io.Seeker); ok {
			if _, err := seeker.Seek(0, 0); err != nil {
				return nil, err
			}
		}

		var singleSuite TestSuite
		decoder = xml.NewDecoder(reader)
		if err := decoder.Decode(&singleSuite); err != nil {
			return nil, err
		}
		testSuites.TestSuites = []TestSuite{singleSuite}
	}

	suite := &domain.Suite{
		Name:      "PHPUnit Test Results",
		Category:  domain.FrameworkPHPUnit.GetCategory(),
		Timestamp: time.Now().UTC(),
		Cases:     make([]domain.Case, 0),
	}

	// Cases outside any suite have no suite time to add, so their own is summed.
	p.processSuites([]TestSuite{{TestCases: testSuites.TestCases}}, suite)
	for _, tc := range testSuites.TestCases {
		if duration, err := base.ParseDuration(tc.Time); err == nil {
			suite.Duration += duration
		}
	}

	// Process all test suites recursively
	p.processSuites(testSuites.TestSuites, suite)

	// Derive Passed/Failed/Skipped/Errors/TotalTests from the case statuses
	// rather than counting inline. The hand-rolled tally this replaces folded
	// StatusError into Failed and never incremented Errors, so a PHPUnit <error>
	// -- an exception or a risky test, not an assertion failure -- was reported
	// as a failure and the error count was always zero. It also silently dropped
	// StatusTimeout, StatusAborted and StatusPending, which are not produced here
	// today but would have gone uncounted entirely, leaving the buckets adding up
	// to less than TotalTests.
	suite.RecomputeCounts()

	return suite, nil
}

// processSuites recursively processes test suites
func (p *Parser) processSuites(suites []TestSuite, domainSuite *domain.Suite) {
	for _, s := range suites {
		// Process test cases in this suite
		for _, tc := range s.TestCases {
			testCase := p.convertTestCase(tc)
			domainSuite.Cases = append(domainSuite.Cases, testCase)
			// Assertions has no equivalent in RecomputeCounts -- it is a
			// PHPUnit-specific total, not a status rollup -- so it stays here.
			domainSuite.Assertions += tc.Assertions
		}

		// Parse duration
		if duration, err := base.ParseDuration(s.Time); err == nil {
			domainSuite.Duration += duration
		}

		// Process nested test suites
		if len(s.TestSuites) > 0 {
			p.processSuites(s.TestSuites, domainSuite)
		}
	}
}

// convertTestCase converts a PHPUnit test case to domain.Case
func (p *Parser) convertTestCase(tc TestCase) domain.Case {
	testCase := domain.Case{
		ID:        tc.Class + "::" + tc.Name,
		Name:      tc.Name,
		ClassName: base.CoalesceString(tc.Classname, tc.Class),
	}

	// Parse duration
	if duration, err := base.ParseDuration(tc.Time); err == nil {
		testCase.Duration = duration
	}

	// Determine status
	var errMsg, errType string
	switch {
	case tc.Failure != nil:
		testCase.Status = domain.StatusFailed
		errMsg = tc.Failure.Message
		errType = tc.Failure.Type
	case tc.Error != nil:
		testCase.Status = domain.StatusError
		errMsg = tc.Error.Message
		errType = tc.Error.Type
	case tc.Skipped != nil:
		testCase.Status = domain.StatusSkipped
		errMsg = tc.Skipped.Message
	default:
		testCase.Status = domain.StatusPassed
	}

	if errMsg != "" || errType != "" {
		testCase.Error = domain.FormatError(errMsg, "", errType)
	}

	// Add properties
	if tc.File != "" {
		testCase.Properties = map[string]string{
			"file": tc.File,
		}
		if tc.Line > 0 {
			testCase.Properties["line"] = strconv.Itoa(tc.Line)
		}
	}

	return testCase
}

// GetFramework returns the framework type
func (p *Parser) GetFramework() domain.Framework {
	return domain.FrameworkPHPUnit
}

// SupportedFileExtensions returns supported file extensions
func (p *Parser) SupportedFileExtensions() []string {
	return []string{".xml"}
}
