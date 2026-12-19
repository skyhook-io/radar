package context

import (
	"strings"
	"testing"
)

func TestRedactJSON(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"fields stay in their order", `{"z":1,"password":"hunter2","a":[true,null,1.50]}`, `{"z":1,"password":"[REDACTED]","a":[true,null,1.50]}`},
		{"nothing to hide", `{ "b": "<ok>", "a": 12345678901234567890 }`, `{ "b": "<ok>", "a": 12345678901234567890 }`},
		{"data of a Secret", `{"kind":"Secret","data":{"user":"YWRtaW4="}}`, `{"kind":"Secret","data":{"user":"[REDACTED]"}}`},
		{"text", `level=error password=hunter2`, `level=error password=[REDACTED]`},
		{"two documents", `{"password":"hunter2"} {"password":"hunter3"}`, `{"password":"[REDACTED]"} {"password":"[REDACTED]"}`},
		{"a field that only sounds secret", `{"hits":[{"matched":[{"token":"nginx"}]}],"token":"nginx-1"}`, `{"hits":[{"matched":[{"token":"nginx"}]}],"token":"[REDACTED]"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(RedactJSON([]byte(tc.in), "hits.matched.token")); got != tc.want {
				t.Errorf("got  %s\nwant %s", got, tc.want)
			}
		})
	}
}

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
