// Package vulnintel holds the exploit intelligence that ranks scanner
// findings: CISA's Known Exploited Vulnerabilities catalog (KEV) and FIRST's
// Exploit Prediction Scoring System (EPSS). Radar doesn't download either
// feed. A Radar connected to Radar Cloud gets Radar Cloud's copy (see Store);
// any other Radar has none. It never decides that a CVE is "not exploited"
// when it holds no catalog.
package vulnintel

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Schema is the version of Radar Cloud's encoding this package reads.
const Schema = 1

// Size bounds for one copy, decompressed. Today's KEV encoding is under
// 1 MB and EPSS about 14 MB.
const (
	maxKEVBytes  = 16 << 20
	maxEPSSBytes = 64 << 20
)

// KEV is one catalog entry, as CISA publishes it.
type KEV struct {
	// DateAdded is when CISA added the CVE (YYYY-MM-DD).
	DateAdded string `json:"dateAdded"`
	// DueDate is the remediation date BOD 22-01 sets for federal agencies
	// (YYYY-MM-DD).
	DueDate string `json:"dueDate"`
	// RansomwareUse is "known" when CISA knows of ransomware campaigns using
	// it, else "unknown": CISA doesn't say a CVE is never used that way.
	RansomwareUse  string `json:"ransomwareUse"`
	RequiredAction string `json:"requiredAction,omitempty"`
	Name           string `json:"name,omitempty"`
}

// EPSS is one CVE's score: the probability of exploitation activity in the
// next 30 days, and the share of scored CVEs at or below it.
type EPSS struct {
	Score      float64 `json:"score"`
	Percentile float64 `json:"percentile"`
}

// KEVCatalog is a decoded catalog.
type KEVCatalog struct {
	// Version is CISA's catalogVersion, e.g. 2026.11.20.
	Version  string
	Released time.Time
	entries  map[string]KEV
}

// Len is how many CVEs the catalog lists.
func (c *KEVCatalog) Len() int { return len(c.entries) }

// Lookup returns a CVE's entry.
func (c *KEVCatalog) Lookup(id string) (KEV, bool) {
	if c == nil {
		return KEV{}, false
	}
	k, ok := c.entries[strings.ToUpper(strings.TrimSpace(id))]
	return k, ok
}

// DecodeKEV reads Radar Cloud's KEV encoding:
// {"schema":1,"version":…,"released":…,"entries":{"CVE-…":KEV}}.
func DecodeKEV(r io.Reader) (*KEVCatalog, error) {
	body, err := readCapped(r, maxKEVBytes)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Schema   int            `json:"schema"`
		Version  string         `json:"version"`
		Released time.Time      `json:"released"`
		Entries  map[string]KEV `json:"entries"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, fmt.Errorf("KEV catalog: %w", err)
	}
	if doc.Schema != Schema {
		return nil, fmt.Errorf("KEV catalog: schema %d, this Radar reads %d", doc.Schema, Schema)
	}
	c := &KEVCatalog{Version: doc.Version, Released: doc.Released, entries: make(map[string]KEV, len(doc.Entries))}
	for id, k := range doc.Entries {
		if id = strings.ToUpper(strings.TrimSpace(id)); id != "" {
			c.entries[id] = k
		}
	}
	if len(c.entries) == 0 {
		return nil, errors.New("KEV catalog lists no vulnerabilities")
	}
	return c, nil
}

// epssEntry packs one score: about 400,000 CVEs are scored, so a map of
// strings would cost tens of MB.
type epssEntry struct {
	key        uint64
	score, pct float32
}

// EPSSScores is a decoded daily score set.
type EPSSScores struct {
	ModelVersion string
	ScoreDate    time.Time
	entries      []epssEntry
}

// Len is how many CVEs are scored.
func (s *EPSSScores) Len() int { return len(s.entries) }

// Lookup returns a CVE's score. Only CVE IDs are scored; a GHSA or distro
// advisory ID has none.
func (s *EPSSScores) Lookup(id string) (EPSS, bool) {
	if s == nil {
		return EPSS{}, false
	}
	key, ok := cveKey(id)
	if !ok {
		return EPSS{}, false
	}
	i, found := slices.BinarySearchFunc(s.entries, key, func(e epssEntry, k uint64) int {
		switch {
		case e.key < k:
			return -1
		case e.key > k:
			return 1
		}
		return 0
	})
	if !found {
		return EPSS{}, false
	}
	e := s.entries[i]
	return EPSS{Score: round5(e.score), Percentile: round5(e.pct)}, true
}

// round5 undoes float32's noise: scores carry five decimals.
func round5(f float32) float64 {
	v, _ := strconv.ParseFloat(strconv.FormatFloat(float64(f), 'f', 5, 32), 64)
	return v
}

// cveKey packs CVE-YYYY-NNNN into one number.
func cveKey(id string) (uint64, bool) {
	id = strings.ToUpper(strings.TrimSpace(id))
	rest, ok := strings.CutPrefix(id, "CVE-")
	if !ok {
		return 0, false
	}
	year, num, ok := strings.Cut(rest, "-")
	if !ok || len(year) != 4 {
		return 0, false
	}
	y, err := strconv.ParseUint(year, 10, 16)
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseUint(num, 10, 40)
	if err != nil {
		return 0, false
	}
	return y<<40 | n, true
}

// DecodeEPSS reads Radar Cloud's EPSS encoding: a
// "#schema:1,model_version:…,score_date:YYYY-MM-DD" line, then one
// "CVE-…,score,percentile" row per CVE.
func DecodeEPSS(r io.Reader) (*EPSSScores, error) {
	body, err := readCapped(r, maxEPSSBytes)
	if err != nil {
		return nil, err
	}
	line, rest, _ := bytes.Cut(body, []byte("\n"))
	if !bytes.HasPrefix(line, []byte("#")) {
		return nil, errors.New("EPSS scores: missing the schema line")
	}
	s := &EPSSScores{}
	schema := 0
	for _, part := range strings.Split(strings.TrimPrefix(strings.TrimSpace(string(line)), "#"), ",") {
		k, v, _ := strings.Cut(part, ":")
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "schema":
			schema, _ = strconv.Atoi(v)
		case "model_version":
			s.ModelVersion = v
		case "score_date":
			s.ScoreDate, _ = time.Parse(time.DateOnly, v)
		}
	}
	if schema != Schema {
		return nil, fmt.Errorf("EPSS scores: schema %d, this Radar reads %d", schema, Schema)
	}
	s.entries = make([]epssEntry, 0, bytes.Count(rest, []byte("\n"))+1)
	sc := bufio.NewScanner(bytes.NewReader(rest))
	for sc.Scan() {
		id, nums, ok := strings.Cut(sc.Text(), ",")
		if !ok {
			continue
		}
		scoreText, pctText, ok := strings.Cut(nums, ",")
		if !ok {
			continue
		}
		key, ok := cveKey(id)
		if !ok {
			continue
		}
		score, err1 := strconv.ParseFloat(strings.TrimSpace(scoreText), 32)
		pct, err2 := strconv.ParseFloat(strings.TrimSpace(pctText), 32)
		// Both are probabilities; NaN fails the comparisons too.
		if err1 != nil || err2 != nil || !(score >= 0 && score <= 1) || !(pct >= 0 && pct <= 1) {
			continue
		}
		s.entries = append(s.entries, epssEntry{key: key, score: float32(score), pct: float32(pct)})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("EPSS scores: %w", err)
	}
	if len(s.entries) == 0 {
		return nil, errors.New("EPSS scores: the file scores no CVEs")
	}
	// Radar Cloud sends rows sorted; sort anyway so a lookup can't miss.
	// Stable, so of a CVE listed twice the first row wins.
	slices.SortStableFunc(s.entries, func(a, b epssEntry) int {
		switch {
		case a.key < b.key:
			return -1
		case a.key > b.key:
			return 1
		}
		return 0
	})
	s.entries = slices.CompactFunc(s.entries, func(a, b epssEntry) bool { return a.key == b.key })
	s.entries = slices.Clip(s.entries)
	return s, nil
}

func readCapped(r io.Reader, n int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, n+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > n {
		return nil, fmt.Errorf("copy is over %d MB", n>>20)
	}
	return body, nil
}
