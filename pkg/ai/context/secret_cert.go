package context

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"strings"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"

	"github.com/skyhook-io/radar/pkg/topology"
)

const (
	// maxSecretCertInputBytes bounds how many bytes of tls.crt are scanned before
	// PEM decoding, preventing excessive work on oversized Secret payloads.
	maxSecretCertInputBytes = 64 << 10
	// maxSecretCertChainLen caps the number of certificates returned from tls.crt.
	maxSecretCertChainLen = 5
	// maxSecretCertSANs caps SAN entries per certificate entry.
	maxSecretCertSANs = 20
	// maxSecretCertOrgs caps subject organization entries per certificate.
	maxSecretCertOrgs = 5
	// maxSecretCertStringBytes caps untrusted author-controlled X.509 text fields
	// (subject, issuer, organizations, SANs, serial, keyType) sent to an LLM.
	maxSecretCertStringBytes = 256
	// maxSecretCertInfoBytes is the hard serialized JSON size cap for certificateInfo.
	maxSecretCertInfoBytes = 4 << 10
)

var (
	pemBeginSpaced = []byte("BEGIN ")
	pemEndSpaced   = []byte("END ")
	pemDashPrefix  = []byte("-")
	pemHeaderColon = []byte(":")
)

type secretCertInfo struct {
	Certificates     []secretCertEntry `json:"certificates,omitempty"`
	UnreadableBlocks int               `json:"unreadableBlocks,omitempty"`
	Truncated        bool              `json:"truncated,omitempty"`
	Error            string            `json:"error,omitempty"`
}

type secretCertEntry struct {
	Subject       string   `json:"subject"`
	Issuer        string   `json:"issuer"`
	Organizations []string `json:"organizations,omitempty"`
	SANs          []string `json:"sans,omitempty"`
	SANsOmitted   int      `json:"sansOmitted,omitempty"`
	KeyType       string   `json:"keyType,omitempty"`
	SerialNumber  string   `json:"serialNumber,omitempty"`
	NotBefore     string   `json:"notBefore"`
	NotAfter      string   `json:"notAfter"`
	DaysLeft      int      `json:"daysLeft"`
	Expired       bool     `json:"expired,omitempty"`
}

// AttachSecretCertificateInfo adds bounded, public X.509 certificate metadata
// from tls.crt to a minified Secret detail map for kubernetes.io/tls Secrets.
// Only single-object authorized GET paths should call this after enforcing
// Secret RBAC and detail-ceiling checks; list and search paths keep Secret rows
// minimal. It never reads tls.key, other Secret keys, or StringData, and never
// echoes raw PEM/DER bytes or parser error text.
func AttachSecretCertificateInfo(detail map[string]any, secret *corev1.Secret) {
	attachSecretCertificateInfoAt(detail, secret, time.Now())
}

func attachSecretCertificateInfoAt(detail map[string]any, secret *corev1.Secret, now time.Time) {
	if detail == nil || secret == nil || secret.Type != corev1.SecretTypeTLS {
		return
	}
	info := parseTLSSecretCertificateInfo(secret.Data, now)
	if v := jsonValue(info); v != nil {
		detail["certificateInfo"] = v
	}
}

func parseTLSSecretCertificateInfo(data map[string][]byte, now time.Time) secretCertInfo {
	raw, exists := data[corev1.TLSCertKey]
	if !exists {
		return secretCertInfo{Error: "tls.crt key is missing"}
	}
	if len(raw) == 0 {
		return secretCertInfo{Error: "tls.crt is empty"}
	}

	inputTruncated := false
	scan := raw
	if len(scan) > maxSecretCertInputBytes {
		scan = scan[:maxSecretCertInputBytes]
		// Align the cutoff to a complete newline so a split END CERTIFICATE line
		// cannot look valid when trailing bytes beyond the cap would invalidate it.
		if nl := bytes.LastIndexByte(scan, '\n'); nl >= 0 {
			scan = scan[:nl+1]
		} else {
			scan = nil
		}
		inputTruncated = true
	}

	parsed := parseBoundedCertChain(scan, now, inputTruncated)
	if !parsed.leafParsed || len(parsed.entries) == 0 {
		if parsed.firstBlockInvalid {
			return secretCertInfo{Error: "tls.crt does not start with a valid X.509 PEM certificate"}
		}
		if inputTruncated {
			return secretCertInfo{Error: "tls.crt exceeds inspection size limit"}
		}
		return secretCertInfo{Error: "tls.crt does not start with a valid X.509 PEM certificate"}
	}

	info := secretCertInfo{
		Certificates:     parsed.entries,
		UnreadableBlocks: parsed.unreadableBlocks,
		Truncated:        inputTruncated || parsed.truncated,
	}
	return fitSecretCertInfoBudget(info)
}

type boundedCertChainResult struct {
	entries           []secretCertEntry
	leafParsed        bool
	firstBlockInvalid bool
	unreadableBlocks  int
	truncated         bool
}

// parseBoundedCertChain segments tls.crt into PEM-like blocks and validates
// each with encoding/pem.Decode so Go's stdlib decoder authoritatively decides
// block validity. Any invalid leading content or malformed first block fails
// closed instead of promoting a later CA to serving leaf. Valid non-CERTIFICATE
// blocks (such as a PRIVATE KEY in a combined PEM) are skipped without leaking
// their contents. Non-leaf unreadable blocks are counted once each.
func parseBoundedCertChain(data []byte, now time.Time, inputTruncated bool) boundedCertChainResult {
	var res boundedCertChainResult
	rest := data
	for len(rest) > 0 {
		seg, next, hasFooter := nextPEMSegment(rest)
		if len(seg) == 0 {
			break
		}
		rest = next

		// If the 64 KiB cap cut off the final block before its footer, treat it
		// as truncation rather than a malformed block.
		if !hasFooter && inputTruncated && len(rest) == 0 {
			res.truncated = true
			break
		}

		block, rem := pem.Decode(seg)
		if block != nil && len(bytes.TrimSpace(rem)) > 0 {
			block = nil
		}
		if block == nil {
			if !res.leafParsed {
				res.firstBlockInvalid = true
				return res
			}
			res.unreadableBlocks++
			continue
		}
		if block.Type != "CERTIFICATE" {
			// Reject malformed certificate-like block types (e.g. extra spaces
			// like " CERTIFICATE") instead of silently skipping them like keys.
			if strings.Contains(strings.ToUpper(block.Type), "CERTIFICATE") || strings.TrimSpace(block.Type) != block.Type {
				if !res.leafParsed {
					res.firstBlockInvalid = true
					return res
				}
				res.unreadableBlocks++
			}
			// Valid non-certificate PEM block (e.g. PRIVATE KEY): skip safely.
			continue
		}
		if len(res.entries) >= maxSecretCertChainLen {
			res.truncated = true
			return res
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			if !res.leafParsed {
				res.firstBlockInvalid = true
				return res
			}
			res.unreadableBlocks++
			continue
		}
		res.leafParsed = true
		entry, entryTruncated := projectSecretCertEntry(cert, now)
		res.entries = append(res.entries, entry)
		res.truncated = res.truncated || entryTruncated
	}
	return res
}

// nextPEMSegment slices the next non-blank PEM-like block from data, ending
// inclusively at the first footer line or exclusively before a subsequent
// opener line. Base64 lines never start with '-' or contain spaces, so they
// never false-match opener/footer detection.
func nextPEMSegment(data []byte) (segment, rest []byte, hasFooter bool) {
	offset := 0
	for line := range bytes.Lines(data) {
		if len(bytes.TrimSpace(line)) > 0 {
			break
		}
		offset += len(line)
	}
	data = data[offset:]
	if len(data) == 0 {
		return nil, nil, false
	}

	end := 0
	lineIdx := 0
	for line := range bytes.Lines(data) {
		trimmed := bytes.TrimSpace(line)
		if lineIdx > 0 && isPEMOpenerLine(trimmed) {
			return data[:end], data[end:], false
		}
		end += len(line)
		if isPEMFooterLine(trimmed) {
			return data[:end], data[end:], true
		}
		lineIdx++
	}
	return data, nil, false
}

func isPEMOpenerLine(trimmed []byte) bool {
	hasDash := bytes.HasPrefix(trimmed, pemDashPrefix)
	return bytes.HasPrefix(bytes.TrimLeft(trimmed, "-"), pemBeginSpaced) &&
		(hasDash || !bytes.Contains(trimmed, pemHeaderColon))
}

func isPEMFooterLine(trimmed []byte) bool {
	hasDash := bytes.HasPrefix(trimmed, pemDashPrefix)
	return bytes.HasPrefix(bytes.TrimLeft(trimmed, "-"), pemEndSpaced) &&
		(hasDash || !bytes.Contains(trimmed, pemHeaderColon))
}

func projectSecretCertEntry(cert *x509.Certificate, now time.Time) (secretCertEntry, bool) {
	base := topology.NewCertificateInfo(cert, now)
	truncated := false

	subject, t := capUTF8String(base.Subject, maxSecretCertStringBytes)
	truncated = truncated || t
	issuer, t := capUTF8String(base.Issuer, maxSecretCertStringBytes)
	truncated = truncated || t
	keyType, t := capUTF8String(base.KeyType, maxSecretCertStringBytes)
	truncated = truncated || t
	serialNumber, t := capUTF8String(base.SerialNumber, maxSecretCertStringBytes)
	truncated = truncated || t

	var orgs []string
	if len(cert.Subject.Organization) > 0 {
		limit := len(cert.Subject.Organization)
		if limit > maxSecretCertOrgs {
			limit = maxSecretCertOrgs
			truncated = true
		}
		orgs = make([]string, 0, limit)
		for _, org := range cert.Subject.Organization[:limit] {
			capped, ot := capUTF8String(org, maxSecretCertStringBytes)
			truncated = truncated || ot
			orgs = append(orgs, capped)
		}
	}

	// Include DNS, IP (from base.SANs), sanitized URI (e.g. SPIFFE), and email SANs.
	allSANs := make([]string, 0, len(base.SANs)+len(cert.URIs)+len(cert.EmailAddresses))
	allSANs = append(allSANs, base.SANs...)
	droppedSANs := 0
	for _, u := range cert.URIs {
		if u == nil {
			continue
		}
		if u.Opaque != "" {
			// Opaque URIs like sip:user:pass@host store credentials in Opaque;
			// keep only credential-free URNs and count others as omitted.
			if !strings.EqualFold(u.Scheme, "urn") || strings.Contains(u.Opaque, "@") {
				droppedSANs++
				truncated = true
				continue
			}
		}
		clean := *u
		clean.User = nil
		clean.RawQuery = ""
		clean.ForceQuery = false
		clean.Fragment = ""
		allSANs = append(allSANs, clean.String())
	}
	allSANs = append(allSANs, cert.EmailAddresses...)

	var sans []string
	sansOmitted := droppedSANs
	if len(allSANs) > 0 {
		limit := len(allSANs)
		if limit > maxSecretCertSANs {
			sansOmitted += limit - maxSecretCertSANs
			limit = maxSecretCertSANs
			truncated = true
		}
		sans = make([]string, 0, limit)
		for _, san := range allSANs[:limit] {
			capped, st := capUTF8String(san, maxSecretCertStringBytes)
			truncated = truncated || st
			sans = append(sans, capped)
		}
	}

	return secretCertEntry{
		Subject:       subject,
		Issuer:        issuer,
		Organizations: orgs,
		SANs:          sans,
		SANsOmitted:   sansOmitted,
		KeyType:       keyType,
		SerialNumber:  serialNumber,
		NotBefore:     base.NotBefore,
		NotAfter:      base.NotAfter,
		DaysLeft:      base.DaysLeft,
		Expired:       base.Expired,
	}, truncated
}

func fitSecretCertInfoBudget(info secretCertInfo) secretCertInfo {
	raw, err := json.Marshal(info)
	if err == nil && len(raw) <= maxSecretCertInfoBytes {
		return info
	}
	info.Truncated = true
	for len(info.Certificates) > 1 {
		info.Certificates = info.Certificates[:len(info.Certificates)-1]
		if raw, err = json.Marshal(info); err == nil && len(raw) <= maxSecretCertInfoBytes {
			return info
		}
	}
	// Still over budget on a single leaf: trim tail SANs, organizations, then serial.
	if len(info.Certificates) == 1 {
		leaf := &info.Certificates[0]
		for len(leaf.SANs) > 0 {
			leaf.SANs = leaf.SANs[:len(leaf.SANs)-1]
			leaf.SANsOmitted++
			if raw, err = json.Marshal(info); err == nil && len(raw) <= maxSecretCertInfoBytes {
				return info
			}
		}
		for len(leaf.Organizations) > 0 {
			leaf.Organizations = leaf.Organizations[:len(leaf.Organizations)-1]
			if raw, err = json.Marshal(info); err == nil && len(raw) <= maxSecretCertInfoBytes {
				return info
			}
		}
		if leaf.SerialNumber != "" {
			leaf.SerialNumber = ""
			if raw, err = json.Marshal(info); err == nil && len(raw) <= maxSecretCertInfoBytes {
				return info
			}
		}
	}
	// Final hard-budget backstop (e.g. heavily JSON-escaped subject/issuer).
	if raw, err = json.Marshal(info); err != nil || len(raw) > maxSecretCertInfoBytes {
		return secretCertInfo{
			Error:     "tls.crt metadata exceeds response size limit",
			Truncated: true,
		}
	}
	return info
}

func capUTF8String(s string, maxBytes int) (string, bool) {
	if len(s) <= maxBytes {
		return s, false
	}
	// Back off to a valid UTF-8 rune boundary so the capped string plus "..."
	// stays strictly within maxBytes and never splits a multi-byte rune.
	cut := maxBytes - 3
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "...", true
}
