package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// A run whose output could not be written, such as to a full disk, does not
// pass for a success. A file opened for reading refuses every write.
func TestLostOutputFailsTheRun(t *testing.T) {
	list := writeServerList(t, listedServer{1, "Up", mockBackend(t).URL, "empty.php"})
	measure := []string{"--local-json", list, "--server", "1", "--no-icmp", "--no-download", "--no-upload"}

	for _, args := range [][]string{
		{"--help"},
		{"--version"},
		{"--csv-header"},
		{"--local-json", list, "--list"},
		append([]string{"--json"}, measure...),
		append([]string{"--json-stream"}, measure...),
		append([]string{"--csv"}, measure...),
		append([]string{"--simple"}, measure...),
	} {
		t.Run(args[0], func(t *testing.T) {
			readOnly, err := os.Open(list)
			if err != nil {
				t.Fatal(err)
			}
			defer readOnly.Close()

			var stderr bytes.Buffer
			cmd := exec.Command(os.Args[0], args...)
			cmd.Env = append(os.Environ(), runMainEnv+"=1")
			cmd.Stdout = readOnly
			cmd.Stderr = &stderr
			err = cmd.Run()

			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
				t.Errorf("the run ended with %v, want exit status 1", err)
			}
			if n := strings.Count(stderr.String(), "Terminated due to error: cannot write the output: "); n != 1 {
				t.Errorf("the reason is on stderr %d times, want once:\n%s", n, stderr.String())
			}
		})
	}
}

// A report that cannot be generated is no success either. The CSV writer
// refuses a quote as the delimiter.
func TestUnusableDelimiterFailsTheRun(t *testing.T) {
	list := writeServerList(t, listedServer{1, "Up", mockBackend(t).URL, "empty.php"})

	for _, args := range [][]string{
		{"--csv-header"},
		{"--csv", "--local-json", list, "--server", "1", "--no-icmp", "--no-download", "--no-upload"},
	} {
		t.Run(args[0], func(t *testing.T) {
			r := runCLI(t, append(args, "--csv-delimiter", `"`)...)

			if r.code != 1 || r.stdout != "" {
				t.Errorf("exit status %d and stdout %q, want 1 and nothing", r.code, r.stdout)
			}
			if msg, want := r.failure(t), "csv: invalid field or comment delimiter"; msg != want {
				t.Errorf("error = %q, want %q", msg, want)
			}
		})
	}
}
