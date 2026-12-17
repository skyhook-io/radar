package context

import (
	"math/rand"
	"reflect"
	"regexp"
	"regexp/syntax"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// The literal pre-check and the base64 byte scan only skip work: the output
// must equal running every pattern and the base64 regexp, on realistic lines
// and on random text built from the patterns' own fragments.

var base64RunReference = regexp.MustCompile(`[A-Za-z0-9+/=]{50,}`)

func checkRedactionUnchanged(t *testing.T, in string) {
	t.Helper()
	for _, set := range [][]secretPattern{freeTextSecretPatterns, highConfidenceSecretPatterns} {
		if fast, full := applyPatternsChecked(in, set, true), applyPatternsChecked(in, set, false); fast != full {
			t.Fatalf("pre-check changed the output for %q:\nwith:    %q\nwithout: %q", in, fast, full)
		}
	}
	got, want := base64Runs(in), base64RunReference.FindAllStringIndex(in, -1)
	if len(got) != 0 || len(want) != 0 {
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("base64Runs(%q) = %v, regexp finds %v", in, got, want)
		}
	}
}

var precheckFragments = []string{
	"sk-", "ant-", "proj-", "ghp_", "gho_", "ghs_", "github_pat_", "AKIA", "ASIA", "eyJ", ".", "xoxb-", "xapp-",
	"hooks.slack.com/services/", "sk_live_", "rk_test_", "whsec_", "$2y$", "$apr1$", "-----BEGIN RSA PRIVATE KEY-----",
	"-----END RSA PRIVATE KEY-----", "password", "PASSWORD", "Passwd", "passphrase", "DB_PASS", "MYSQL_PWD", "API_SECRET",
	"TOKEN", "API_KEY", "PRIVATEKEY", "aws_secret_access_key", "Authorization: Basic ", "proxy-authorization=", "bearer ",
	"postgres://", "docker://", "user:", "@", "=", ":", "\"", "'", " ", "\t", "\n", "\r\n", "\\n", "[", "]", "_", "-",
	"/", "+", "==", "[REDACTED]", "sha256:", "containerd://", "true", "FALSE",
	"K", "\u212a", "\u017f", "é", "ſecret", "to\u212aen", "BEARER", "Bearer",
}

// precheckCorpus holds a matching input for every pattern and every literal
// alternative, and the case-folding traps: Go's (?i) matches the long s (ſ)
// as s, which strings.ToLower keeps, so only the non-ASCII bypass finds
// paſſword. Values are built from parts so secret scanners do not flag them.
var precheckCorpus = func() []string {
	alnum := func(n int) string { return strings.Repeat("Ab1x", n/4+1)[:n] }
	upper := func(n int) string { return strings.Repeat("AB12", n/4+1)[:n] }
	corpus := []string{
		testPrivateKey,
		"sk-" + "ant-api03-" + alnum(24),
		"sk-" + "proj-" + alnum(24), "sk-" + "svcacct-" + alnum(24), "sk-" + "admin-" + alnum(24),
		"sk-" + alnum(24),
		"gh" + "p_" + alnum(36), "gh" + "o_" + alnum(36), "gh" + "s_" + alnum(36),
		"github" + "_pat_" + alnum(30),
		"AK" + "IA" + upper(16), "AS" + "IA" + upper(16),
		"bearer " + alnum(24), "BEARER " + alnum(24), "Bearer " + alnum(24),
		"xo" + "xa-" + alnum(12), "xo" + "xb-" + alnum(12), "xo" + "xp-" + alnum(12),
		"xo" + "xo-" + alnum(12), "xo" + "xs-" + alnum(12), "xo" + "xr-" + alnum(12),
		"xa" + "pp-" + alnum(12),
		"https://hooks.slack.com/" + "services/T0/B0/" + alnum(12),
		"sk_" + "live_" + alnum(20), "sk_" + "test_" + alnum(20), "rk_" + "live_" + alnum(20), "rk_" + "test_" + alnum(20),
		"wh" + "sec_" + alnum(24),
		"eyJ" + alnum(10) + ".eyJ" + alnum(10) + "." + alnum(10),
		"aws_secret_access_key=" + upper(40), "AWSSECRETACCESSKEY: " + upper(40),
		"password=hunter2", "PASSWD: hunter2", "passphrase=hunter2",
		"password:\n  supersecret123", "passwd:\n  hunter22", "PASSPHRASE:\n  hunter22",
		"$apr1$" + alnum(10), "$2a$" + alnum(10), "$2b$" + alnum(10), "$2y$" + alnum(10), "$5$" + alnum(10), "$6$" + alnum(10),
		"DB_PASS=hunter2", "MYSQL_PWD=hunter2", "API_SECRET=hunter2", "API_TOKEN=hunter2", "STRIPE_API_KEY=hunter2",
		"postgres://app:hunter2@db.internal:5432/orders",
		"Authorization: Basic dXNlcjpwYXNz", "AUTHORIZATION: BASIC dXNlcjpwYXNz", "proxy-authorization=basic dXNlcjpwYXNz",
		"pa\u017f\u017fword=hunter2", "pa\u017f\u017fword:\n  supersecret123", "aws_\u017fecret_access_key=" + upper(40),
	}
	return append(corpus, benchmarkLogLines...)
}()

// Every literal of every pattern is the only literal of that pattern in
// some corpus input the pattern matches, so dropping or narrowing any one
// literal makes TestRedactionPrecheckIsExact fail.
func TestPrecheckCorpusCoversEveryLiteral(t *testing.T) {
	patterns := append([]secretPattern{credentialURLPattern, basicAuthHeaderPattern}, freeTextSecretPatterns...)
	for _, p := range patterns {
		for _, fold := range []bool{false, true} {
			literals := p.literals
			if fold {
				literals = p.foldLiterals
			}
			for _, lit := range literals {
				covered := false
				for _, in := range append(append([]string{}, precheckCorpus...), generatedSamples...) {
					haystack := in
					if fold {
						haystack = strings.ToLower(in)
					}
					if !p.re.MatchString(in) || !strings.Contains(haystack, lit) {
						continue
					}
					alone := true
					for _, other := range literals {
						if other != lit && strings.Contains(haystack, other) {
							alone = false
						}
					}
					if alone {
						covered = true
						break
					}
				}
				if !covered {
					t.Errorf("no corpus input matches %s with %q as its only literal", p.re, lit)
				}
			}
		}
	}
	for _, trap := range []string{"pa\u017f\u017fword=hunter2", "aws_\u017fecret_access_key=" + strings.Repeat("AB12", 10)} {
		if RedactSecrets(trap) == trap {
			t.Errorf("RedactSecrets(%q) redacted nothing", trap)
		}
	}
}

// writeSample appends a random string that re matches, choosing every
// alternative, optional part and repeat count at random. A case-folded
// literal takes any rune of its fold orbit, so ſ stands for s and the
// Kelvin sign for k. Anchors and \b are not enforced; callers check the
// sample matches.
func writeSample(rng *rand.Rand, re *syntax.Regexp, b *strings.Builder) {
	switch re.Op {
	case syntax.OpLiteral:
		for _, r := range re.Rune {
			if re.Flags&syntax.FoldCase != 0 {
				orbit := []rune{r}
				for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
					orbit = append(orbit, f)
				}
				r = orbit[rng.Intn(len(orbit))]
			}
			b.WriteRune(r)
		}
	case syntax.OpCharClass:
		b.WriteRune(sampleClassRune(rng, re.Rune))
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		b.WriteByte(byte(' ' + rng.Intn(95)))
	case syntax.OpCapture:
		writeSample(rng, re.Sub[0], b)
	case syntax.OpConcat:
		for _, sub := range re.Sub {
			writeSample(rng, sub, b)
		}
	case syntax.OpAlternate:
		writeSample(rng, re.Sub[rng.Intn(len(re.Sub))], b)
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest, syntax.OpRepeat:
		lo, hi := 0, 3
		switch re.Op {
		case syntax.OpPlus:
			lo, hi = 1, 3
		case syntax.OpQuest:
			hi = 1
		case syntax.OpRepeat:
			lo, hi = re.Min, re.Min+3
			if re.Max >= 0 && re.Max < hi {
				hi = re.Max
			}
		}
		for range lo + rng.Intn(hi-lo+1) {
			writeSample(rng, re.Sub[0], b)
		}
	}
}

// sampleClassRune picks a rune from a class, mostly printable ASCII so
// samples look like text, sometimes any valid rune the class holds.
func sampleClassRune(rng *rand.Rand, ranges []rune) rune {
	var ascii []rune
	for i := 0; i < len(ranges); i += 2 {
		for r := max(ranges[i], '\t'); r <= min(ranges[i+1], '~'); r++ {
			if r == '\t' || r == '\n' || r >= ' ' {
				ascii = append(ascii, r)
			}
		}
	}
	if len(ascii) > 0 && rng.Intn(10) != 0 {
		return ascii[rng.Intn(len(ascii))]
	}
	for {
		i := 2 * rng.Intn(len(ranges)/2)
		lo, hi := ranges[i], min(ranges[i+1], unicode.MaxRune)
		if r := lo + rune(rng.Int63n(int64(hi-lo+1))); utf8.ValidRune(r) {
			return r
		}
	}
}

var precheckedPatterns = append([]secretPattern{credentialURLPattern, basicAuthHeaderPattern}, freeTextSecretPatterns...)

// generatedSamples holds, for every pattern, random strings it matches,
// some placed among other text.
var generatedSamples = func() []string {
	rng := rand.New(rand.NewSource(2))
	contexts := []string{"", " ", "x=", "\n", "\"", "é ", "["}
	var samples []string
	for _, p := range precheckedPatterns {
		re, err := syntax.Parse(p.re.String(), syntax.Perl)
		if err != nil {
			panic(err)
		}
		for range 400 {
			var b strings.Builder
			b.WriteString(contexts[rng.Intn(len(contexts))])
			writeSample(rng, re, &b)
			b.WriteString(contexts[rng.Intn(len(contexts))])
			samples = append(samples, b.String())
		}
	}
	return samples
}()

// Each pattern is run only when its text holds one of its literals, so a
// pattern without any would never run.
func TestEveryPatternHasLiterals(t *testing.T) {
	for _, p := range precheckedPatterns {
		if len(p.literals)+len(p.foldLiterals) == 0 {
			t.Errorf("%s has no literals, so applyPatterns never runs it", p.re)
		}
	}
}

// The generator must produce matches, or the exactness test proves little.
func TestGeneratedSamplesMatch(t *testing.T) {
	for i, p := range precheckedPatterns {
		matched := 0
		for _, sample := range generatedSamples[400*i : 400*(i+1)] {
			if p.re.MatchString(sample) {
				matched++
			}
		}
		if matched < 200 {
			t.Errorf("only %d of 400 samples match %s", matched, p.re)
		}
	}
}

// A non-ASCII byte anywhere makes the text non-ASCII, so case-insensitive
// patterns run without the literal check (Go folds ſ to s, K to k).
func TestIsASCIIEveryPosition(t *testing.T) {
	for c := range 256 {
		if got := isASCII(string([]byte{'a', byte(c), 'a'})); got != (c < 0x80) {
			t.Errorf("isASCII with byte %#x = %v", c, got)
		}
	}
	for n := 1; n <= 24; n++ {
		if !isASCII(strings.Repeat("a", n)) {
			t.Errorf("isASCII(%d ASCII bytes) = false", n)
		}
		for i := range n {
			b := []byte(strings.Repeat("a", n))
			b[i] = 0x80
			if isASCII(string(b)) {
				t.Errorf("isASCII misses a non-ASCII byte at %d of %d", i, n)
			}
		}
	}
}

// Every byte value either joins a base64 run or ends it, as the regexp says.
func TestBase64RunsEveryByte(t *testing.T) {
	for c := range 256 {
		b := byte(c)
		checkRedactionUnchanged(t, strings.Repeat("A", 49)+string([]byte{b}))
		checkRedactionUnchanged(t, string([]byte{b})+strings.Repeat("A", 49))
		checkRedactionUnchanged(t, strings.Repeat("A", 25)+string([]byte{b})+strings.Repeat("A", 25))
	}
}

func TestRedactionPrecheckIsExact(t *testing.T) {
	for _, in := range generatedSamples {
		checkRedactionUnchanged(t, in)
	}
	for _, in := range precheckCorpus {
		checkRedactionUnchanged(t, in)
		// The same input after long ASCII text: the checks must read the
		// whole line, not a prefix.
		for _, n := range []int{31, 64, 127, 256, 1031} {
			checkRedactionUnchanged(t, strings.Repeat(" ", n)+in)
		}
	}
	rng := rand.New(rand.NewSource(1))
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/="
	for range 20000 {
		var b strings.Builder
		for range 1 + rng.Intn(12) {
			if rng.Intn(3) == 0 {
				for range 1 + rng.Intn(70) {
					b.WriteByte(alphabet[rng.Intn(len(alphabet))])
				}
			} else {
				b.WriteString(precheckFragments[rng.Intn(len(precheckFragments))])
			}
		}
		checkRedactionUnchanged(t, b.String())
	}
}

func FuzzRedactionPrecheckIsExact(f *testing.F) {
	for _, in := range precheckCorpus {
		f.Add(in)
	}
	f.Fuzz(checkRedactionUnchanged)
}

var benchmarkLogLines = []string{
	`2026-12-17T10:00:00.123Z INFO  http-server  GET /api/v1/orders?page=2&limit=50 200 12ms user=8f2c1a`,
	`{"level":"info","ts":1734430000.123,"caller":"worker/run.go:88","msg":"processed batch","batch":4182,"items":250,"duration":"1.2s"}`,
	`E1217 10:00:00.000000       1 reflector.go:150] k8s.io/client-go/informers/factory.go:134: Failed to watch *v1.Pod: the server could not find the requested resource`,
	`10.0.3.17 - - [17/Dec/2026:10:00:00 +0000] "POST /webhook HTTP/1.1" 202 0 "-" "GitHub-Hookshot/abc1234" 0.004`,
	`at com.example.billing.InvoiceService.process(InvoiceService.java:212) ~[billing-3.4.1.jar:3.4.1]`,
	`level=warn msg="retrying request" attempt=3 backoff=2s url=https://api.example.com/v2/items err="context deadline exceeded"`,
	`Connecting to postgres://app:s3cr3tpw@db.internal:5432/orders?sslmode=require`,
	`time="2026-12-17T10:00:00Z" level=error msg="auth failed" Authorization="Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"`,
}

func BenchmarkRedactSecretsLogLines(b *testing.B) {
	b.Run("RedactSecrets", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			for _, line := range benchmarkLogLines {
				RedactSecrets(line)
			}
		}
		b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*len(benchmarkLogLines)), "ns/line")
	})
	b.Run("every-pattern-and-regexp", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			for _, line := range benchmarkLogLines {
				base64RunReference.FindAllStringIndex(applyPatternsChecked(line, freeTextSecretPatterns, false), -1)
			}
		}
		b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*len(benchmarkLogLines)), "ns/line")
	})
}
