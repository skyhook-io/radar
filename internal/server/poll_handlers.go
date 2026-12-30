package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/mail"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/poll"
	"github.com/skyhook-io/radar/internal/version"
	"golang.org/x/time/rate"
)

// Room for every free-text answer at its 2,000-character limit in any script
// (up to 4 bytes a character), plus the choices and JSON around them.
const maxPollSubmitBytes = 64 << 10

// One send per step, so a response never needs more than a few dozen; the cap
// only rejects nonsense.
const maxPollSeq = 10_000

// Test seams.
var (
	pollStore     = poll.NewStore(poll.DefaultPath())
	pollSubmitURL = "https://usage.radarhq.io/poll"
	pollNow       = time.Now
	pollInstalled = pollInstallTime
	pollMode      = deploymentMode
	pollDevBuild  = version.IsDevelopmentBuild
)

// One person's poll sends a step at a time. These bound what a shared Radar
// will forward, whoever reaches it: at most four sends in flight, and about
// one a second once a burst of a few people's polls is spent.
var (
	pollForwardSlots = make(chan struct{}, 4)
	pollForwardRate  = rate.NewLimiter(rate.Every(time.Second), 30)
)

var pollSubmissionID = regexp.MustCompile(`^[A-Za-z0-9-]{16,64}$`)

func pollDisabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("RADAR_POLL"))) {
	case "off", "false", "0", "no":
		return true
	}
	return false
}

func (s *Server) pollInputs() poll.Inputs {
	mode := pollMode()
	star := readStarJSON()
	var starPrompted time.Time
	if star.PromptedAt != "" {
		starPrompted, _ = time.Parse(time.RFC3339, star.PromptedAt)
	}
	in := poll.Inputs{
		Now:            pollNow(),
		Round:          poll.Current,
		Disabled:       pollDisabled(),
		DevBuild:       pollDevBuild(),
		CloudMode:      mode == k8s.DeploymentModeCloud,
		TunnelSet:      s.cloudConnectCfg.CloudTunnelConfigured,
		Mode:           string(mode),
		Shared:         s.pollShared(),
		InstalledAt:    pollInstalled(pollInstallMode(mode)),
		StarPromptedAt: starPrompted,
	}
	if !in.Shared {
		in.State = pollStore.Load()
	}
	return in
}

// pollShared is usageShared, read through the poll's mode seam.
func (s *Server) pollShared() bool { return s.sharedIn(pollMode()) }

// pollContactAllowed reports whether this Radar may pass on an email for a
// call. A shared Radar without sign-in would let anyone who can reach it
// send contact details in someone else's name, so it never does.
func (s *Server) pollContactAllowed() bool {
	return !s.pollShared() || s.authConfig.Enabled()
}

// pollInstallTime is when this Radar was installed. In a cluster that is only
// the Deployment's creation time: the pod's home directory is recreated on
// every restart, so its age would make an old install look new. The lookup
// is cached once per process and not tied to a request, so a cancelled
// request can't cache "unknown".
func pollInstallTime(mode string) time.Time {
	if mode == "in-cluster" {
		if ts := k8s.InstalledAt(context.Background()); ts > 0 {
			return time.Unix(ts, 0)
		}
		return time.Time{}
	}
	return version.InstalledAt(context.Background(), mode)
}

func pollInstallMode(mode k8s.DeploymentMode) string {
	if mode == k8s.DeploymentModeInCluster {
		return "in-cluster"
	}
	return "local"
}

type pollStatusResponse struct {
	Eligible bool   `json:"eligible"`
	Reason   string `json:"reason,omitempty"`
	Round    string `json:"round"`
	Mode     string `json:"mode"`
	// ContactAllowed says whether the poll may offer a call, which needs an email.
	ContactAllowed bool `json:"contactAllowed"`
}

func (s *Server) handlePollStatus(w http.ResponseWriter, r *http.Request) {
	in := s.pollInputs()
	eligible, reason := poll.Eligible(in)
	s.writeJSON(w, pollStatusResponse{Eligible: eligible, Reason: reason, Round: in.Round.ID, Mode: in.Mode, ContactAllowed: s.pollContactAllowed()})
}

// pollMutationAllowed guards the three writes. requireSameOrigin already
// keeps a cross-site page from sending answers, or silencing the poll, on the
// user's behalf.
func (s *Server) pollMutationAllowed(w http.ResponseWriter, r *http.Request) bool {
	if pollDisabled() || pollDevBuild() || pollMode() == k8s.DeploymentModeCloud || s.cloudConnectCfg.CloudTunnelConfigured {
		s.writeError(w, http.StatusNotFound, "the poll is not available here")
		return false
	}
	if !pollNow().Before(poll.Current.EndsAt) {
		s.writeError(w, http.StatusGone, "This poll has closed.")
		return false
	}
	return true
}

// handlePollShown records that the card was actually rendered, which starts
// the 90-day quiet period. Only a Radar one person uses keeps this; on a
// shared Radar the browser does, so one viewer's showing never hides it from
// the rest.
func (s *Server) handlePollShown(w http.ResponseWriter, r *http.Request) {
	if !s.pollMutationAllowed(w, r) {
		return
	}
	if !s.pollShared() {
		if err := pollStore.Update(func(st *poll.State) { st.ShownAt = pollNow() }); err != nil {
			log.Printf("[poll] Failed to record showing: %v", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

type pollDismissRequest struct {
	Kind string `json:"kind"`
}

func (s *Server) handlePollDismiss(w http.ResponseWriter, r *http.Request) {
	if !s.pollMutationAllowed(w, r) {
		return
	}
	var req pollDismissRequest
	if err := decodeBoundedJSONBody(w, r, 1<<10, &req); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid dismiss request")
		return
	}
	if req.Kind != "snooze" && req.Kind != "never" {
		s.writeError(w, http.StatusBadRequest, `kind must be "snooze" or "never"`)
		return
	}
	if !s.pollShared() {
		err := pollStore.Update(func(st *poll.State) {
			st.ShownAt = pollNow()
			if req.Kind == "never" {
				st.NeverAt = pollNow()
			}
		})
		if err != nil {
			log.Printf("[poll] Failed to record dismissal: %v", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// pollSubmitRequest is sent as the person moves through the poll, not only at
// the end, so an unfinished response still counts. Every send carries all the
// answers so far under one submission id; the receiver keeps the one with the
// highest Seq, so a changed or skipped answer replaces the earlier one.
// Complete marks the last send, the only one that may carry an email.
type pollSubmitRequest struct {
	// Round is the round the tab showed; a mismatch means the round changed under it.
	Round        string                 `json:"round"`
	SubmissionID string                 `json:"submissionId"`
	Seq          int                    `json:"seq"`
	Complete     bool                   `json:"complete,omitempty"`
	Answers      map[string]poll.Answer `json:"answers"`
	// Reached is the furthest screen the person got to, so a screen left blank
	// can be told from one never seen.
	Reached   string `json:"reached,omitempty"`
	Email     string `json:"email,omitempty"`
	WantsCall bool   `json:"wantsCall,omitempty"`
	// ContactOnly resends just the email after the answers already landed.
	ContactOnly bool `json:"contactOnly,omitempty"`
}

type pollFacts struct {
	Version string `json:"version"`
	OS      string `json:"os"`
	Method  string `json:"method"`
	Mode    string `json:"mode"`
	Age     string `json:"age"`
}

type pollUpstreamRequest struct {
	Round        string                 `json:"round"`
	SubmissionID string                 `json:"submissionId"`
	Seq          int                    `json:"seq,omitempty"`
	Complete     bool                   `json:"complete,omitempty"`
	Answers      map[string]poll.Answer `json:"answers,omitempty"`
	Reached      string                 `json:"reached,omitempty"`
	Facts        pollFacts              `json:"facts"`
	Email        string                 `json:"email,omitempty"`
	WantsCall    bool                   `json:"wantsCall,omitempty"`
	ContactOnly  bool                   `json:"contactOnly,omitempty"`
}

// pollSubmitResponse reports the answers and the contact handoff separately,
// so the UI can say exactly which part didn't go through.
type pollSubmitResponse struct {
	Answers string `json:"answers"`
	Contact string `json:"contact"`
}

func (s *Server) handlePollSubmit(w http.ResponseWriter, r *http.Request) {
	if !s.pollMutationAllowed(w, r) {
		return
	}
	if ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || ct != "application/json" {
		s.writeError(w, http.StatusUnsupportedMediaType, "answers must be sent as JSON")
		return
	}
	var req pollSubmitRequest
	if err := decodeBoundedJSONBody(w, r, maxPollSubmitBytes, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.writeError(w, http.StatusRequestEntityTooLarge, "answers are too long to send")
			return
		}
		s.writeError(w, http.StatusBadRequest, "invalid answers: "+err.Error())
		return
	}
	if !pollSubmissionID.MatchString(req.SubmissionID) {
		s.writeError(w, http.StatusBadRequest, "invalid submission id")
		return
	}
	email := strings.TrimSpace(req.Email)
	if email != "" {
		addr, err := mail.ParseAddress(email)
		if err != nil || addr.Address != email || len(email) > 254 {
			s.writeError(w, http.StatusBadRequest, "that email address doesn't look right")
			return
		}
	}
	if !req.ContactOnly && (req.Seq < 1 || req.Seq > maxPollSeq) {
		s.writeError(w, http.StatusBadRequest, "invalid step")
		return
	}
	if (email != "" || req.WantsCall) && !req.Complete && !req.ContactOnly {
		s.writeError(w, http.StatusBadRequest, "an email is only sent with the finished answers")
		return
	}
	if req.Round != poll.Current.ID {
		s.writeError(w, http.StatusGone, "This poll has closed.")
		return
	}
	if req.Reached != "" && !poll.Current.HasScreen(req.Reached) {
		s.writeError(w, http.StatusBadRequest, "unknown screen")
		return
	}
	// An email is only ever sent to set up a call.
	if email != "" && !req.WantsCall {
		s.writeError(w, http.StatusBadRequest, "an email is only sent with a request for a call")
		return
	}
	if req.WantsCall && email == "" {
		s.writeError(w, http.StatusBadRequest, "add an email so we can set up the call")
		return
	}
	if req.ContactOnly && email == "" {
		s.writeError(w, http.StatusBadRequest, "nothing to resend without an email")
		return
	}
	if email != "" && !s.pollContactAllowed() {
		s.writeError(w, http.StatusForbidden, "a shared Radar without sign-in can't send contact details")
		return
	}

	mode := pollMode()
	round := poll.Current
	now := pollNow()
	var answers map[string]poll.Answer
	if !req.ContactOnly {
		normalized, err := round.Normalize(req.Answers)
		if err != nil {
			s.writeError(w, http.StatusBadRequest, "invalid answers: "+err.Error())
			return
		}
		answers = normalized
	}

	method := version.InstallMethodName()
	if mode == k8s.DeploymentModeInCluster {
		method = "helm"
	}
	upstream := pollUpstreamRequest{
		Round:        round.ID,
		SubmissionID: req.SubmissionID,
		Seq:          req.Seq,
		Complete:     req.Complete,
		Answers:      answers,
		Reached:      req.Reached,
		Facts: pollFacts{
			Version: version.Current,
			OS:      runtime.GOOS,
			Method:  method,
			Mode:    string(mode),
			Age:     poll.AgeBucket(now, pollInstalled(pollInstallMode(mode))),
		},
		Email:       email,
		WantsCall:   req.WantsCall,
		ContactOnly: req.ContactOnly,
	}

	select {
	case pollForwardSlots <- struct{}{}:
		defer func() { <-pollForwardSlots }()
	default:
		s.writeError(w, http.StatusTooManyRequests, "Too many answers are being sent right now. Try again in a moment.")
		return
	}
	if !pollForwardRate.Allow() {
		s.writeError(w, http.StatusTooManyRequests, "Too many answers are being sent right now. Try again in a moment.")
		return
	}
	status, resp, err := forwardPollSubmission(r.Context(), upstream)
	switch {
	case err != nil:
		log.Printf("[poll] Failed to send answers: %v", err)
		s.writeError(w, http.StatusServiceUnavailable, "Couldn't send your answers. Try again in a moment.")
		return
	case status == http.StatusGone:
		s.writeError(w, http.StatusGone, "This poll has closed.")
		return
	case status < 200 || status >= 300 || (!req.ContactOnly && resp.Answers != "ok"):
		log.Printf("[poll] Answers were not stored upstream (status %d, answers %q)", status, resp.Answers)
		s.writeError(w, http.StatusServiceUnavailable, "Couldn't send your answers. Try again in a moment.")
		return
	}

	if req.Complete && !req.ContactOnly && resp.Answers == "ok" && !s.pollShared() {
		if err := pollStore.Update(func(st *poll.State) {
			st.SubmittedRound = round.ID
			st.SubmittedAt = now
		}); err != nil {
			log.Printf("[poll] Failed to record submission: %v", err)
		}
	}
	s.writeJSON(w, resp)
}

// pollClient never follows a redirect: answers and an email go only to the
// address the docs name, never to wherever a redirect points.
var pollClient = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func forwardPollSubmission(ctx context.Context, body pollUpstreamRequest) (int, pollSubmitResponse, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, pollSubmitResponse{}, err
	}
	// Detached from the browser request: a closed tab mid-send should not
	// leave it unknown whether the answers landed.
	reqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, pollSubmitURL, bytes.NewReader(payload))
	if err != nil {
		return 0, pollSubmitResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", fmt.Sprintf("radar/%s", version.Current))
	res, err := pollClient.Do(req)
	if err != nil {
		return 0, pollSubmitResponse{}, err
	}
	defer res.Body.Close()
	var out pollSubmitResponse
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		data, err := io.ReadAll(io.LimitReader(res.Body, 4<<10))
		if err != nil {
			return 0, pollSubmitResponse{}, err
		}
		if err := json.Unmarshal(data, &out); err != nil || out.Answers == "" {
			return 0, pollSubmitResponse{}, fmt.Errorf("unexpected response from the poll service")
		}
	}
	return res.StatusCode, out, nil
}
