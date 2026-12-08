package exitcode

import (
	"bufio"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// readmeRow is one `| `N` | meaning | retry |` row of README's exit-code table.
var readmeRow = regexp.MustCompile("^\\| `(\\d+)` \\|(.*)\\|(.*)\\|$")

type readmeEntry struct {
	code    int
	meaning string
	retry   string
}

// readmeExitCodes returns the rows of the table under README's
// "### Exit codes" heading, in order.
func readmeExitCodes(t *testing.T) []readmeEntry {
	t.Helper()
	f, err := os.Open("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	var rows []readmeEntry
	inSection := false
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "#") {
			inSection = line == "### Exit codes"
			continue
		}
		if !inSection {
			continue
		}
		m := readmeRow.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		code, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, readmeEntry{code: code, meaning: strings.TrimSpace(m[2]), retry: strings.TrimSpace(m[3])})
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return rows
}

// TestExitCodeTableMatchesREADME keeps README's exit-code table in step with
// Table(): the same codes in the same order, "Later" in the Retry? column on
// exactly the rows worth retrying, and the retry row's text the same as
// Table()'s, Markdown backticks aside.
func TestExitCodeTableMatchesREADME(t *testing.T) {
	rows := readmeExitCodes(t)
	table := Table()
	if len(rows) != len(table) {
		t.Fatalf("README has %d exit-code rows, Table() has %d: %+v", len(rows), len(table), rows)
	}
	for i, e := range table {
		row := rows[i]
		if row.code != e.Code {
			t.Errorf("README row %d: code %d, want %d", i, row.code, e.Code)
			continue
		}
		if (row.retry == "Later") != e.Retry {
			t.Errorf("README code %d: Retry? = %q, want \"Later\" only on retryable codes", row.code, row.retry)
		}
		if e.Retry && strings.ReplaceAll(row.meaning, "`", "") != e.Meaning {
			t.Errorf("README code %d meaning =\n  %q\nwant Table()'s\n  %q", row.code, row.meaning, e.Meaning)
		}
	}
}
