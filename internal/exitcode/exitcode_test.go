package exitcode

import "testing"

// TestExitCodeTable pins the documented exit codes: one row per code, in order,
// and only the transient class is worth retrying.
func TestExitCodeTable(t *testing.T) {
	if OK != 0 || Generic != 1 || Auth != 3 || Forbidden != 4 || NotFound != 5 || Transient != 7 {
		t.Fatalf("codes = %d %d %d %d %d %d, want 0 1 3 4 5 7", OK, Generic, Auth, Forbidden, NotFound, Transient)
	}

	want := []int{0, 1, 3, 4, 5, 7}
	table := Table()
	if len(table) != len(want) {
		t.Fatalf("Table() has %d rows, want %d", len(table), len(want))
	}
	for i, e := range table {
		if e.Code != want[i] {
			t.Errorf("row %d: code %d, want %d", i, e.Code, want[i])
		}
		if e.Meaning == "" {
			t.Errorf("row %d (code %d): empty meaning", i, e.Code)
		}
		if e.Retry != (e.Code == 7) {
			t.Errorf("row %d (code %d): Retry = %v, want %v", i, e.Code, e.Retry, e.Code == 7)
		}
	}
}
