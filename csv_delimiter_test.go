package main

import (
	"encoding/csv"
	"slices"
	"strings"
	"testing"
)

// The output is separated by the character that was given, and the columns
// keep their names. A tab and a space used to be ignored, and a space, a
// letter or an empty value cut the names.
func TestCSVDelimiterSeparatesTheOutput(t *testing.T) {
	backend := mockBackend(t)
	// the name holds every delimiter but the tab, so it has to be quoted
	const name = "Up, e.g. é|;"
	list := writeServerList(t, listedServer{1, name, backend.URL, "empty.php"})
	columns := []string{"Timestamp", "Server Name", "Address", "Ping", "Jitter", "Download", "Upload", "Share", "IP"}

	for _, c := range []struct {
		name  string
		given string
		want  rune
	}{
		{"tab", "\t", '\t'},
		{"space", " ", ' '},
		{"letter", "e", 'e'},
		{"empty counts as not given", "", ','},
		// these came out right before
		{"comma", ",", ','},
		{"pipe", "|", '|'},
		{"not ASCII", "é", 'é'},
		{"first of two", ";|", ';'},
		{"after a space", " ;", ';'},
		{"line break counts as not given", "\r\n", ','},
	} {
		t.Run(c.name, func(t *testing.T) {
			// record reads what a run printed as a CSV reader would
			record := func(args ...string) []string {
				t.Helper()

				r := runCLI(t, append(args, "--csv-delimiter", c.given)...)
				if r.code != 0 {
					t.Fatalf("exit status %d, want 0, stderr:\n%s", r.code, r.stderr)
				}
				in := csv.NewReader(strings.NewReader(r.stdout))
				in.Comma = c.want
				records, err := in.ReadAll()
				if err != nil || len(records) != 1 {
					t.Fatalf("stdout = %q, want one record separated by %q: %v", r.stdout, c.want, err)
				}
				return records[0]
			}

			if got := record("--csv-header"); !slices.Equal(got, columns) {
				t.Errorf("columns = %q, want %q", got, columns)
			}
			row := record("--csv", "--local-json", list, "--server", "1", "--no-icmp", "--no-download", "--no-upload")
			if len(row) != len(columns) || row[1] != name || row[2] != backend.URL {
				t.Errorf("row = %q, want %d fields with the server %q and %s", row, len(columns), name, backend.URL)
			}
		})
	}
}
