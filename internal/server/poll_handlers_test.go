package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/poll"
	"golang.org/x/time/rate"
)

// pollTestEnv points every seam at test doubles: an empty home, a clock inside
// the round, an old install, and a fake usage.radarhq.io.
func pollTestEnv(t *testing.T, upstream http.HandlerFunc) (*Server, *httptest.Server) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("RADAR_POLL", "")

	prevStore, prevURL, prevNow, prevInstalled, prevMode, prevDev, prevRate := pollStore, pollSubmitURL, pollNow, pollInstalled, pollMode, pollDevBuild, pollForwardRate
	t.Cleanup(func() {
		pollStore, pollSubmitURL, pollNow, pollInstalled, pollMode, pollDevBuild, pollForwardRate = prevStore, prevURL, prevNow, prevInstalled, prevMode, prevDev, prevRate
	})
	pollForwardRate = rate.NewLimiter(rate.Inf, 0)
	pollMode = func() k8s.DeploymentMode { return k8s.DeploymentModeLocal }
	pollDevBuild = func() bool { return false }

	now := time.Date(2027, 2, 1, 12, 0, 0, 0, time.UTC)
	pollStore = poll.NewStore(filepath.Join(home, ".radar", "poll.json"))
	pollNow = func() time.Time { return now }
	pollInstalled = func(string) time.Time { return now.Add(-60 * 24 * time.Hour) }

	var up *httptest.Server
	if upstream != nil {
		up = httptest.NewServer(upstream)
		t.Cleanup(up.Close)
		pollSubmitURL = up.URL
	}
	// A laptop Radar: one person, on a loopback address.
	return &Server{listenAddress: "localhost"}, up
}

// shareRadar makes s a Radar several people reach: an address others can
// reach, which is what the Docker image and the Helm chart's default do.
func shareRadar(s *Server) { s.listenAddress = "0.0.0.0" }

func pollPost(t *testing.T, s *Server, handler func(http.ResponseWriter, *http.Request), body string, mutate func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://localhost:9280/api/poll/submit", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://localhost:9280")
	if mutate != nil {
		mutate(req)
	}
	rec := httptest.NewRecorder()
	// Through the same middleware the router applies, so the cross-site cases
	// test the guard the route actually has.
	s.requireSameOrigin(http.HandlerFunc(handler)).ServeHTTP(rec, req)
	return rec
}

const validSubmission = `{"round":"2027-01","submissionId":"0123456789abcdef-0001","seq":3,"complete":true,"reached":"call","answers":{"clusters":{"choices":["one"]},"better":{"text":"faster topology"}}}`

func TestPollSubmitForwardsNormalizedAnonymousAnswers(t *testing.T) {
	var got pollUpstreamRequest
	s, _ := pollTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode upstream: %v", err)
		}
		w.Write([]byte(`{"answers":"ok","contact":"none"}`))
	})

	rec := pollPost(t, s, s.handlePollSubmit, validSubmission, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if got.Round != poll.Current.ID || got.SubmissionID != "0123456789abcdef-0001" {
		t.Fatalf("upstream got %+v", got)
	}
	if got.Reached != "call" {
		t.Fatalf("reached = %q, want call", got.Reached)
	}
	if got.Facts.Age != "1_6_months" || got.Facts.Mode != "local" || got.Facts.OS == "" {
		t.Fatalf("facts = %+v", got.Facts)
	}
	if got.Email != "" || got.WantsCall {
		t.Fatalf("contact fields sent without an email: %+v", got)
	}
	raw, _ := json.Marshal(got)
	for _, identifying := range []string{"install", "browser", "\"ip\"", "\"t\""} {
		if strings.Contains(string(raw), identifying) {
			t.Fatalf("upstream payload carries %s: %s", identifying, raw)
		}
	}
	if st := pollStore.Load(); st.SubmittedRound != poll.Current.ID {
		t.Fatalf("submission not recorded locally: %+v", st)
	}
}

func TestPollSubmitRefusals(t *testing.T) {
	var calls atomic.Int32
	s, _ := pollTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"answers":"ok","contact":"none"}`))
	})

	cases := []struct {
		name   string
		body   string
		mutate func(*http.Request)
		want   int
	}{
		{"cross-site fetch", validSubmission, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, http.StatusForbidden},
		{"hostile origin", validSubmission, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, http.StatusForbidden},
		{"text/plain body", validSubmission, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, http.StatusUnsupportedMediaType},
		{"over the size cap", `{"round":"2027-01","submissionId":"0123456789abcdef-0001","seq":1,"answers":{"better":{"text":"` + strings.Repeat("a", 65<<10) + `"}}}`, nil, http.StatusRequestEntityTooLarge},
		{"bad submission id", `{"round":"2027-01","submissionId":"x","seq":1,"answers":{}}`, nil, http.StatusBadRequest},
		{"no step number", `{"round":"2027-01","submissionId":"0123456789abcdef-0001","answers":{}}`, nil, http.StatusBadRequest},
		{"unknown question", `{"round":"2027-01","submissionId":"0123456789abcdef-0001","seq":1,"answers":{"q99":{"choices":["a"]}}}`, nil, http.StatusBadRequest},
		{"call without email", `{"round":"2027-01","submissionId":"0123456789abcdef-0001","seq":1,"complete":true,"answers":{},"wantsCall":true}`, nil, http.StatusBadRequest},
		{"malformed email", `{"round":"2027-01","submissionId":"0123456789abcdef-0001","seq":1,"complete":true,"answers":{},"email":"Sam <sam@example.com>"}`, nil, http.StatusBadRequest},
		{"email before finishing", `{"round":"2027-01","submissionId":"0123456789abcdef-0001","seq":1,"answers":{},"email":"sam@example.com"}`, nil, http.StatusBadRequest},
		{"email without a call", `{"round":"2027-01","submissionId":"0123456789abcdef-0001","seq":1,"complete":true,"answers":{},"email":"sam@example.com"}`, nil, http.StatusBadRequest},
		{"another round", `{"round":"2026-01","submissionId":"0123456789abcdef-0001","seq":1,"answers":{}}`, nil, http.StatusGone},
		{"unknown screen", `{"round":"2027-01","submissionId":"0123456789abcdef-0001","seq":1,"answers":{},"reached":"prod-db"}`, nil, http.StatusBadRequest},
		{"unknown field", `{"round":"2027-01","submissionId":"0123456789abcdef-0001","seq":1,"answers":{},"installId":"x"}`, nil, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := pollPost(t, s, s.handlePollSubmit, tc.body, tc.mutate)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatalf("refused submissions reached upstream %d times", calls.Load())
	}
}

func TestPollSubmitUpstreamOutcomes(t *testing.T) {
	cases := []struct {
		name     string
		upstream http.HandlerFunc
		want     int
	}{
		{"round closed upstream", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusGone) }, http.StatusGone},
		{"upstream error", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }, http.StatusServiceUnavailable},
		{"upstream garbage", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`<html>`)) }, http.StatusServiceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := pollTestEnv(t, tc.upstream)
			rec := pollPost(t, s, s.handlePollSubmit, validSubmission, nil)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.want, rec.Body)
			}
			if st := pollStore.Load(); st.SubmittedRound != "" {
				t.Fatal("failed submission recorded as submitted")
			}
		})
	}
}

func TestPollSubmitContactOnlySkipsAnswers(t *testing.T) {
	var got pollUpstreamRequest
	s, _ := pollTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		json.Unmarshal(body, &got)
		w.Write([]byte(`{"answers":"skipped","contact":"ok"}`))
	})
	body := `{"round":"2027-01","submissionId":"0123456789abcdef-0001","answers":{"q99":{"choices":["ignored"]}},"email":"sam@example.com","wantsCall":true,"contactOnly":true}`
	rec := pollPost(t, s, s.handlePollSubmit, body, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if !got.ContactOnly || got.Answers != nil || got.Email != "sam@example.com" || !got.WantsCall {
		t.Fatalf("upstream got %+v", got)
	}
}

func TestPollStatusHidesFromTunnelRuns(t *testing.T) {
	s, _ := pollTestEnv(t, nil)
	s.cloudConnectCfg.CloudTunnelConfigured = true
	rec := httptest.NewRecorder()
	s.handlePollStatus(rec, httptest.NewRequest(http.MethodGet, "/api/poll", nil))
	var resp pollStatusResponse
	json.NewDecoder(rec.Body).Decode(&resp)
	if resp.Eligible || resp.Reason != "cloud" {
		t.Fatalf("status = %+v, want ineligible for a --cloud-url run", resp)
	}
	if rec := pollPost(t, s, s.handlePollShown, `{}`, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("shown on a tunnel run = %d, want 404", rec.Code)
	}
}

func TestPollSharedRadarKeepsNoServerState(t *testing.T) {
	s, _ := pollTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		var got pollUpstreamRequest
		json.NewDecoder(r.Body).Decode(&got)
		if got.Facts.Method != "helm" || got.Facts.Mode != "in-cluster" {
			t.Errorf("in-cluster facts = %+v", got.Facts)
		}
		w.Write([]byte(`{"answers":"ok","contact":"none"}`))
	})
	shareRadar(s)
	pollMode = func() k8s.DeploymentMode { return k8s.DeploymentModeInCluster }
	if rec := pollPost(t, s, s.handlePollDismiss, `{"kind":"never"}`, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("dismiss = %d: %s", rec.Code, rec.Body)
	}
	if rec := pollPost(t, s, s.handlePollShown, `{}`, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("shown = %d: %s", rec.Code, rec.Body)
	}
	if rec := pollPost(t, s, s.handlePollSubmit, validSubmission, nil); rec.Code != http.StatusOK {
		t.Fatalf("submit = %d: %s", rec.Code, rec.Body)
	}
	if st := pollStore.Load(); st != (poll.State{}) {
		t.Fatalf("a shared Radar wrote state every viewer would share: %+v", st)
	}
}

// A shared Radar offers the poll whatever its usage-reporting setting: usage
// stats and the poll are separate things. RADAR_POLL=off is the off switch.
func TestPollSharedRadarAsksRegardlessOfUsageReporting(t *testing.T) {
	s, _ := pollTestEnv(t, nil)
	shareRadar(s)
	rec := httptest.NewRecorder()
	s.handlePollStatus(rec, httptest.NewRequest(http.MethodGet, "/api/poll", nil))
	var resp pollStatusResponse
	json.NewDecoder(rec.Body).Decode(&resp)
	if !resp.Eligible {
		t.Fatalf("status = %+v, want eligible on a shared Radar", resp)
	}
}

// Anyone who can reach a shared Radar without sign-in could send contact
// details in someone else's name, so it never passes an email on.
func TestPollSharedRadarWithoutSignInSendsNoEmail(t *testing.T) {
	var calls atomic.Int32
	s, _ := pollTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"answers":"ok","contact":"none"}`))
	})
	shareRadar(s)

	rec := httptest.NewRecorder()
	s.handlePollStatus(rec, httptest.NewRequest(http.MethodGet, "/api/poll", nil))
	var resp pollStatusResponse
	json.NewDecoder(rec.Body).Decode(&resp)
	if !resp.Eligible || resp.ContactAllowed {
		t.Fatalf("status = %+v, want eligible without contact", resp)
	}
	withEmail := `{"round":"2027-01","submissionId":"0123456789abcdef-0001","seq":3,"complete":true,"answers":{},"email":"sam@example.com","wantsCall":true}`
	if rec := pollPost(t, s, s.handlePollSubmit, withEmail, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("email from a shared Radar without sign-in = %d, want 403", rec.Code)
	}
	if calls.Load() != 0 {
		t.Fatal("the refused email reached upstream")
	}
	if rec := pollPost(t, s, s.handlePollSubmit, validSubmission, nil); rec.Code != http.StatusOK {
		t.Fatalf("anonymous answers = %d, want 200", rec.Code)
	}

	s.authConfig.Mode = "proxy"
	rec = httptest.NewRecorder()
	s.handlePollStatus(rec, httptest.NewRequest(http.MethodGet, "/api/poll", nil))
	json.NewDecoder(rec.Body).Decode(&resp)
	if !resp.ContactAllowed {
		t.Fatal("a shared Radar behind sign-in should offer the call")
	}
	if rec := pollPost(t, s, s.handlePollSubmit, withEmail, nil); rec.Code != http.StatusOK {
		t.Fatalf("email behind sign-in = %d, want 200: %s", rec.Code, rec.Body)
	}
}

func TestPollClosesAtItsEndDate(t *testing.T) {
	s, _ := pollTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("a closed round reached upstream")
	})
	pollNow = func() time.Time { return poll.Current.EndsAt }
	rec := httptest.NewRecorder()
	s.handlePollStatus(rec, httptest.NewRequest(http.MethodGet, "/api/poll", nil))
	var resp pollStatusResponse
	json.NewDecoder(rec.Body).Decode(&resp)
	if resp.Eligible || resp.Reason != "ended" {
		t.Fatalf("status = %+v, want ended", resp)
	}
	if rec := pollPost(t, s, s.handlePollSubmit, validSubmission, nil); rec.Code != http.StatusGone {
		t.Fatalf("submit after the end date = %d, want 410", rec.Code)
	}
}

func TestPollStatusRespectsOptOut(t *testing.T) {
	s, _ := pollTestEnv(t, nil)
	t.Setenv("RADAR_POLL", "off")
	rec := httptest.NewRecorder()
	s.handlePollStatus(rec, httptest.NewRequest(http.MethodGet, "/api/poll", nil))
	var resp pollStatusResponse
	json.NewDecoder(rec.Body).Decode(&resp)
	if resp.Eligible || resp.Reason != "disabled" {
		t.Fatalf("status = %+v", resp)
	}
	// A tab opened before the switch was flipped must not be able to send.
	if rec := pollPost(t, s, s.handlePollSubmit, validSubmission, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("submit with RADAR_POLL=off = %d, want 404", rec.Code)
	}
}

func TestPollDismissAndShownInterleave(t *testing.T) {
	s, _ := pollTestEnv(t, nil)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); pollPost(t, s, s.handlePollShown, `{}`, nil) }()
		go func() { defer wg.Done(); pollPost(t, s, s.handlePollDismiss, `{"kind":"never"}`, nil) }()
	}
	wg.Wait()
	st := pollStore.Load()
	if st.NeverAt.IsZero() || st.ShownAt.IsZero() {
		t.Fatalf("state after interleaving = %+v", st)
	}
	if rec := pollPost(t, s, s.handlePollDismiss, `{"kind":"later"}`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown kind = %d", rec.Code)
	}
}

func TestPollSubmitAcceptsLongAnswersInAnyScript(t *testing.T) {
	s, _ := pollTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"answers":"ok","contact":"none"}`))
	})
	long := strings.Repeat("集", poll.MaxTextRunes)
	body := `{"round":"2027-01","submissionId":"0123456789abcdef-0001","seq":9,"complete":true,"answers":{` +
		`"q1":{"choices":["other"],"text":"` + long + `"},` +
		`"better":{"text":"` + long + `"},` +
		`"cloud":{"choices":["looked"]},` +
		`"cloud_blocker":{"choices":["missing"],"text":"` + long + `"}}}`
	if rec := pollPost(t, s, s.handlePollSubmit, body, nil); rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}

// An unfinished response is forwarded as progress: same id, its step number,
// not complete, never an email, and this install is not marked as answered,
// so the card can come back after its quiet period.
func TestPollProgressIsForwardedButNotRecordedAsAnswered(t *testing.T) {
	var got []pollUpstreamRequest
	var mu sync.Mutex
	s, _ := pollTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		var one pollUpstreamRequest
		json.NewDecoder(r.Body).Decode(&one)
		mu.Lock()
		got = append(got, one)
		mu.Unlock()
		w.Write([]byte(`{"answers":"ok","contact":"none"}`))
	})
	first := `{"round":"2027-01","submissionId":"0123456789abcdef-0001","seq":1,"answers":{"clusters":{"choices":["one"]}}}`
	changed := `{"round":"2027-01","submissionId":"0123456789abcdef-0001","seq":2,"answers":{"clusters":{"choices":["four_ten"]}}}`
	for _, body := range []string{first, changed} {
		if rec := pollPost(t, s, s.handlePollSubmit, body, nil); rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
	}
	if len(got) != 2 || got[0].Complete || got[1].Complete || got[1].Seq != 2 || got[1].SubmissionID != got[0].SubmissionID {
		t.Fatalf("upstream got %+v", got)
	}
	if c := got[1].Answers["clusters"].Choices; len(c) != 1 || c[0] != "four_ten" {
		t.Fatalf("later step carries %v, want the changed answer", c)
	}
	if st := pollStore.Load(); st.SubmittedRound != "" {
		t.Fatalf("unfinished response recorded as answered: %+v", st)
	}
	if rec := pollPost(t, s, s.handlePollSubmit, validSubmission, nil); rec.Code != http.StatusOK {
		t.Fatalf("finish = %d: %s", rec.Code, rec.Body)
	}
	if len(got) != 3 || !got[2].Complete || pollStore.Load().SubmittedRound != poll.Current.ID {
		t.Fatalf("finish not forwarded as complete or not recorded: %+v", got[2])
	}
}

func TestPollSubmitIsRateLimited(t *testing.T) {
	var calls atomic.Int32
	s, _ := pollTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Write([]byte(`{"answers":"ok","contact":"none"}`))
	})
	pollForwardRate = rate.NewLimiter(rate.Every(time.Hour), 1)
	if rec := pollPost(t, s, s.handlePollSubmit, validSubmission, nil); rec.Code != http.StatusOK {
		t.Fatalf("first send = %d: %s", rec.Code, rec.Body)
	}
	if rec := pollPost(t, s, s.handlePollSubmit, validSubmission, nil); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("send over the rate = %d, want 429", rec.Code)
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", calls.Load())
	}
}

func TestPollSubmitNeverFollowsARedirect(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere.Add(1)
		w.Write([]byte(`{"answers":"ok","contact":"none"}`))
	}))
	t.Cleanup(other.Close)
	s, _ := pollTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	})
	if rec := pollPost(t, s, s.handlePollSubmit, validSubmission, nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("redirected send = %d, want 503", rec.Code)
	}
	if elsewhere.Load() != 0 {
		t.Fatal("answers followed the redirect to another host")
	}
}
