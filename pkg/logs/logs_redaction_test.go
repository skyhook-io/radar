package logs

import (
	"strings"
	"testing"
)

// A pattern that the caller chose must not tell what a hidden value is, and a
// private key has several lines.
func TestLogsAreRedactedBeforeTheyAreFiltered(t *testing.T) {
	got, err := FilterLogsByPattern("start\nDB_PASSWORD=hunter2\n", "hunter2")
	if err != nil || len(got.Lines) != 0 || got.TotalLines != 2 {
		t.Errorf("the pattern matched a hidden value: %+v, %v", got, err)
	}
	body := strings.Repeat("MIIEpAIBAAKCAQEA7bq2VfRz", 2)
	key := "-----BEGIN RSA PRIVATE " + "KEY-----\n" + body + "\n" + body + "\n-----END RSA PRIVATE " + "KEY-----"
	for _, line := range FilterLogs("loading key\n" + key + "\ndone").Lines {
		if strings.Contains(line, "MIIEpAIB") {
			t.Errorf("a line of a private key came through: %s", line)
		}
	}
}

// Logs for agents can have the timestamp of Kubernetes before every line.
func TestLogsWithTimestampsHaveNoSecrets(t *testing.T) {
	for _, log := range []string{
		"env:\n- name: DB_PASSWORD\n  value: hunter2xyz\nready",
		"password:\n  hunter2xyz\nready",
		"apiVersion: v1\ndata:\n  foo: aHVudGVyMnh5eg==\nkind: Secret\nready",
		"kind: Secret\ndata:\n  foo: aHVudGVyMnh5eg==\nready",
		"\x1b[36mpassword=\x1b[0mhunter2xyz\nready",
	} {
		for _, timestamp := range []string{"", "2026-01-01T00:00:00.123456789Z "} {
			raw := timestamp + strings.ReplaceAll(log, "\n", "\n"+timestamp) + "\n"
			got, err := FilterLogsByPattern(raw, ".")
			if err != nil {
				t.Fatal(err)
			}
			all := strings.Join(got.Lines, "\n")
			if strings.Contains(all, "hunter2") || strings.Contains(all, "aHVud") || !strings.HasSuffix(all, timestamp+"ready") {
				t.Errorf("%q", all)
			}
		}
	}
}

func TestJSONLogLinesFiltered(t *testing.T) {
	for _, line := range []string{
		`{"level":"error","args":["redis-cli","-a","hunter2","PING"]}`,
		`{"level":"error","value":"hunter2","name":"DB_PASSWORD"}`,
		`{"level":"error","passwords":{"alice":"hunter2"}}`,
	} {
		log := "2026-11-08T03:46:34Z ready\n2026-11-08T03:46:35Z " + line + "\n"
		got, err := FilterLogsByPattern(log, "level")
		if err != nil || len(got.Lines) != 1 || strings.Contains(got.Lines[0], "hunter2") || !strings.Contains(got.Lines[0], `{"level":"error",`) {
			t.Errorf("%v %v", got.Lines, err)
		}
	}
}
