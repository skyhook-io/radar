package cloud

import (
	"encoding/json"
	"errors"
	"log"
	"strconv"
	"sync"
	"time"
)

// Admission messages: after the tunnel opens, a Hub that holds new clusters
// until it has counted them tells Radar where the cluster stands, in WebSocket
// text frames carrying JSON:
//
//	{"type":"admission","decision":"pending"}
//	{"type":"admission","decision":"accepted"}
//	{"type":"admission","decision":"refused","reason":"vcpu_limit","max_vcpu":64,"cluster_vcpu":96.5}
//
// A Hub sends them only to a Radar that sent X-Radar-Admission-Messages: 1.
// After "refused" the Hub closes the tunnel; Radar also ends the session
// itself and dials again after admissionRetryInterval. A Hub that sends
// nothing leaves Radar joined as soon as the tunnel opens.

const admissionMessageType = "admission"

const (
	admissionPending  = "pending"
	admissionAccepted = "accepted"
	admissionRefused  = "refused"
)

// AdmissionReasonVCPULimit: admitting the cluster would take the Hub past the
// vCPU its license covers.
const AdmissionReasonVCPULimit = "vcpu_limit"

// admissionRetryInterval is how long Radar waits to dial again after a
// refusal. The cluster page promises it.
var admissionRetryInterval = 10 * time.Minute

type admissionMessage struct {
	Type        string   `json:"type"`
	Decision    string   `json:"decision"`
	Reason      string   `json:"reason,omitempty"`
	MaxVCPU     *float64 `json:"max_vcpu,omitempty"`
	ClusterVCPU *float64 `json:"cluster_vcpu,omitempty"`
}

var errAdmissionRefused = errors.New("the Hub did not admit this cluster")

// tunnelAdmission follows the admission messages of one tunnel session and
// sets the join status from them.
type tunnelAdmission struct {
	mu      sync.Mutex
	heard   bool
	pending bool
	refused bool
}

// connected marks the tunnel open. It sets JoinJoined unless an admission
// message already arrived: the Hub's first frame can be read before the dial
// returns.
func (a *tunnelAdmission) connected() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.heard {
		setJoinStatus(JoinStatus{Phase: JoinJoined})
	}
}

// stillPending reports a session that ended while the Hub was still counting
// the cluster: the Hub closes the tunnel when the count takes too long, and
// the page should keep saying the cluster is being checked, not connecting.
func (a *tunnelAdmission) stillPending() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pending
}

func (a *tunnelAdmission) wasRefused() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.refused
}

// handleText takes one text frame. It returns errAdmissionRefused after a
// refusal, which ends the session. Anything it doesn't recognise is ignored,
// so a Hub can add message types without breaking older Radars.
func (a *tunnelAdmission) handleText(data []byte) error {
	var msg admissionMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		log.Printf("[cloud] Ignored a Hub message that is not JSON: %v", err)
		return nil
	}
	if msg.Type != admissionMessageType {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	switch msg.Decision {
	case admissionPending:
		a.heard = true
		a.pending = true
		log.Printf("[cloud] Connected; the Hub is counting this cluster before admitting it")
		setJoinStatus(JoinStatus{Phase: JoinConnecting})
	case admissionAccepted:
		a.heard = true
		a.pending = false
		log.Printf("[cloud] The Hub admitted this cluster")
		setJoinStatus(JoinStatus{Phase: JoinJoined})
	case admissionRefused:
		a.heard = true
		a.pending = false
		a.refused = true
		reason := truncateRunes(sanitizeConnectErrorText(msg.Reason), 64)
		log.Printf("[cloud] The Hub refused this cluster: reason=%s%s. Trying again in %s", reason, vcpuLogFields(msg), admissionRetryInterval)
		setJoinStatus(admissionRefusedStatus(reason, msg))
		return errAdmissionRefused
	default:
		log.Printf("[cloud] Ignored an admission message with decision %q", truncateRunes(sanitizeConnectErrorText(msg.Decision), 64))
	}
	return nil
}

// admissionRefusedStatus shows a vCPU refusal as the plan or licence limit
// it is, and any other reason as an answer this Radar can't use; the log has
// the reason and numbers.
func admissionRefusedStatus(reason string, _ admissionMessage) JoinStatus {
	if reason == AdmissionReasonVCPULimit {
		return JoinStatus{Phase: JoinPlanLimit}
	}
	return refused(JoinRefusal(reason))
}

func vcpuLogFields(msg admissionMessage) string {
	var out string
	if msg.MaxVCPU != nil {
		out += " max_vcpu=" + FormatVCPU(*msg.MaxVCPU)
	}
	if msg.ClusterVCPU != nil {
		out += " cluster_vcpu=" + FormatVCPU(*msg.ClusterVCPU)
	}
	return out
}

// FormatVCPU writes a vCPU amount with at most one decimal: 64, 96.5.
func FormatVCPU(v float64) string {
	s := strconv.FormatFloat(v, 'f', 1, 64)
	if len(s) > 2 && s[len(s)-2:] == ".0" {
		s = s[:len(s)-2]
	}
	return s
}
