package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	kgzip "github.com/klauspost/compress/gzip"
	"github.com/skyhook-io/radar/internal/podlogs"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	maxVeleroCompressedBytes = 16 << 20
	maxVeleroDecodedBytes    = 64 << 20
	maxVeleroLogLineBytes    = 64 << 10
	// The saved file has no page to keep responsive, so it takes longer lines.
	maxVeleroLogFileLineBytes = 1 << 20
	maxVeleroArtifactRows     = 5000
	// Bounds the log text one response carries; the row cap alone would allow
	// 5,000 lines of up to 64 KiB each.
	maxVeleroLogResponseBytes = 8 << 20
)

var (
	errVeleroCompressedLimit = errors.New("Velero compressed size limit reached")
	errVeleroDecodedLimit    = errors.New("Velero decoded size limit reached")
	errVeleroLineLimit       = errors.New("Velero log line limit reached")
)

// Unlike LimitReader's EOF, this distinguishes a complete file from a prefix.
type veleroLimitReader struct {
	reader     io.Reader
	remaining  int64
	limitError error
}

func (r *veleroLimitReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.remaining == 0 {
		var probe [1]byte
		n, err := r.reader.Read(probe[:])
		if n > 0 {
			return 0, r.limitError
		}
		return 0, err
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.reader.Read(p)
	r.remaining -= int64(n)
	return n, err
}

type veleroContentItem struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Action    string `json:"action,omitempty"`
}

type veleroContentGroup struct {
	Kind    string              `json:"kind"`
	Count   int                 `json:"count"`
	Matched int                 `json:"matched"`
	Items   []veleroContentItem `json:"items"`
}

type veleroRunContents struct {
	Groups     []veleroContentGroup `json:"groups"`
	Total      int                  `json:"total"`
	Matched    int                  `json:"matched"`
	Namespaces []string             `json:"namespaces"`
	Actions    map[string]int       `json:"actions"`
	Truncated  bool                 `json:"truncated"`
}

type veleroContentsFilter struct{ query, action, namespace, kind string }

// POST creates a DownloadRequest; run access, namespace pin and caller identity
// are enforced by openVeleroRun, just as for messages.
func (s *Server) handleVeleroRunContents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filter := veleroContentsFilter{query: strings.ToLower(q.Get("q")), action: q.Get("action"), namespace: q.Get("namespace"), kind: q.Get("resourceKind")}
	if filter.action != "" && !veleroRestoreAction(filter.action) {
		s.writeError(w, http.StatusBadRequest, "action must be created, updated, skipped, warned or failed")
		return
	}
	run, ok := s.openVeleroRun(w, r, "contents")
	if !ok {
		return
	}
	restore := run.kind == "Restore"
	warnedOnly := restore && veleroRestoreSettledWithoutErrors(run.object)
	result, failure := s.downloadVeleroRunArtifact(r.Context(), run, "contents", "ResourceList", maxVeleroCompressedBytes, maxVeleroDecodedBytes, func(reader io.Reader) (any, error) {
		return decodeVeleroContents(reader, restore, filter, warnedOnly)
	})
	if failure != nil {
		s.writeError(w, failure.status, failure.message)
		return
	}
	s.writeJSON(w, result)
}

// The resource list's own vocabulary is created, updated, skipped and failed.
// warned is Radar's reading of a "failed" entry (see
// veleroRestoreSettledWithoutErrors).
func veleroRestoreAction(action string) bool {
	switch action {
	case "created", "updated", "skipped", "failed", "warned":
		return true
	}
	return false
}

// veleroRestoreSettledWithoutErrors reports a Restore in a terminal phase whose
// status counts no errors. Velero records an item it did not explicitly
// create, update or skip as failed once any warning or error was reported for
// it (pkg/restore/restore.go restoreItem's deferred status, v1.18.2), so on
// such a restore every "failed" entry was reported only with warnings. While a
// restore runs its counts still grow, and with any error the entries cannot be
// told apart, so the list then stands as Velero wrote it.
func veleroRestoreSettledWithoutErrors(restore *unstructured.Unstructured) bool {
	if restore == nil {
		return false
	}
	phase, _, _ := unstructured.NestedString(restore.Object, "status", "phase")
	switch phase {
	case "Completed", "PartiallyFailed", "Failed", "FailedValidation":
	default:
		return false
	}
	// Velero omits a zero count.
	errs, found, err := unstructured.NestedInt64(restore.Object, "status", "errors")
	return err == nil && (!found || errs == 0)
}

func decodeVeleroContents(reader io.Reader, restore bool, filter veleroContentsFilter, warnedOnly bool) (any, error) {
	out := veleroRunContents{Groups: []veleroContentGroup{}, Namespaces: []string{}, Actions: map[string]int{}}
	namespaces := map[string]bool{}
	dec := json.NewDecoder(reader)
	start, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if start != json.Delim('{') {
		return nil, errNotAResultsFile
	}
	rows := 0
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		kind, ok := key.(string)
		if !ok || !strings.Contains(kind, "/") {
			return nil, errNotAResultsFile
		}
		start, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if start != json.Delim('[') {
			return nil, errNotAResultsFile
		}
		group := veleroContentGroup{Kind: kind, Items: []veleroContentItem{}}
		for dec.More() {
			var raw string
			if err := dec.Decode(&raw); err != nil {
				return nil, err
			}
			item := veleroContentItem{}
			path := raw
			if restore && strings.HasSuffix(path, ")") {
				if at := strings.LastIndex(path, "("); at >= 0 {
					action := path[at+1 : len(path)-1]
					if veleroRestoreAction(action) {
						item.Action = action
						path = strings.TrimSpace(path[:at])
					}
				}
			}
			if ns, name, found := strings.Cut(path, "/"); found {
				item.Namespace, item.Name = ns, name
			} else {
				item.Name = path
			}
			if item.Namespace != "" {
				namespaces[item.Namespace] = true
			}
			if kind == "v1/Namespace" {
				namespaces[item.Name] = true
			}
			if warnedOnly && item.Action == "failed" {
				item.Action = "warned"
			}
			group.Count++
			out.Total++
			if item.Action != "" {
				out.Actions[item.Action]++
			}
			if filter.action != "" && filter.action != item.Action {
				continue
			}
			if filter.namespace != "" && filter.namespace != item.Namespace && !(kind == "v1/Namespace" && filter.namespace == item.Name) {
				continue
			}
			if filter.kind != "" && filter.kind != kind {
				continue
			}
			if filter.query != "" && !strings.Contains(strings.ToLower(kind+" "+raw), filter.query) {
				continue
			}

			group.Matched++
			out.Matched++
			if rows < maxVeleroArtifactRows {
				group.Items = append(group.Items, item)
				rows++
			} else {
				out.Truncated = true
			}
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		out.Groups = append(out.Groups, group)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			err = errNotAResultsFile
		}
		return nil, err
	}
	for namespace := range namespaces {
		out.Namespaces = append(out.Namespaces, namespace)
	}
	sort.Strings(out.Namespaces)
	sort.Slice(out.Groups, func(i, j int) bool { return out.Groups[i].Kind < out.Groups[j].Kind })
	return out, nil
}

type veleroLogLine struct {
	Number int    `json:"number"`
	Level  string `json:"level"`
	Text   string `json:"text"`
}

type veleroRunLog struct {
	Lines        []veleroLogLine `json:"lines"`
	Counts       map[string]int  `json:"counts"`
	Matched      int             `json:"matched"`
	Truncated    bool            `json:"truncated"`
	Partial      bool            `json:"partial"`
	DecodedBytes int64           `json:"decodedBytes"`
	Limit        string          `json:"limit,omitempty"`
	// Levels are the levels the lines were selected from; with levels=auto,
	// the selection the server made.
	Levels []string `json:"levels"`
}

var veleroLogLevels = []string{"error", "warning", "info", "debug", "other"}

// levels=auto returns errors and warnings when the log has any and every
// line otherwise, so a view opening on "problems, else everything" needs one
// download rather than two.
func (s *Server) handleVeleroRunLog(w http.ResponseWriter, r *http.Request) {
	levels := map[string]bool{}
	requested := "error,warning"
	if r.URL.Query().Has("levels") {
		requested = r.URL.Query().Get("levels")
	}
	auto := requested == "auto"
	if !auto {
		for _, level := range strings.Split(requested, ",") {
			if !slices.Contains(veleroLogLevels, level) {
				s.writeError(w, http.StatusBadRequest, "levels must be auto, or error, warning, info, debug or other")
				return
			}
			levels[level] = true
		}
	}
	s.handleVeleroRunArtifact(w, r, "log", "Log", maxVeleroCompressedBytes, maxVeleroDecodedBytes, func(reader io.Reader) (any, error) {
		return decodeVeleroLog(reader, levels, strings.ToLower(r.URL.Query().Get("q")), auto)
	})
}

// Consume whole logfmt values so level=error inside a quoted message is never
// mistaken for the line's level.
var veleroLogfmtPair = regexp.MustCompile(`(?:^|\s)([^\s=]+)=("(?:\\.|[^"\\])*"|[^\s]*)`)

func veleroLogLevel(line string) string {
	raw := ""
	if strings.HasPrefix(strings.TrimSpace(line), "{") {
		var record struct {
			Level string `json:"level"`
		}
		if json.Unmarshal([]byte(line), &record) == nil {
			raw = record.Level
		}
	} else {
		for _, pair := range veleroLogfmtPair.FindAllStringSubmatch(line, -1) {
			if pair[1] != "level" {
				continue
			}
			raw = pair[2]
			if strings.HasPrefix(raw, `"`) {
				raw, _ = strconv.Unquote(raw)
			}
			break
		}
	}
	switch strings.ToLower(raw) {
	case "error", "fatal", "panic":
		return "error"
	case "warn", "warning":
		return "warning"
	case "info":
		return "info"
	case "debug":
		return "debug"
	default:
		return "other"
	}
}

// veleroLogSelection collects the lines one level selection returns.
type veleroLogSelection struct {
	levels    map[string]bool
	lines     []veleroLogLine
	matched   int
	truncated bool
	returned  int
}

// add keeps the first matching lines that fit: once one does not, later
// lines are only counted, so the lines returned are always a prefix.
func (sel *veleroLogSelection) add(line veleroLogLine, query string) {
	if !sel.levels[line.Level] || (query != "" && !strings.Contains(strings.ToLower(line.Text), query)) {
		return
	}
	sel.matched++
	if !sel.truncated && len(sel.lines) < maxVeleroArtifactRows && sel.returned+len(line.Text) <= maxVeleroLogResponseBytes {
		sel.lines = append(sel.lines, line)
		sel.returned += len(line.Text)
	} else {
		sel.truncated = true
	}
}

func decodeVeleroLog(reader io.Reader, levels map[string]bool, query string, auto bool) (any, error) {
	out := veleroRunLog{Lines: []veleroLogLine{}, Counts: map[string]int{}}
	for _, level := range veleroLogLevels {
		out.Counts[level] = 0
	}
	selections := []*veleroLogSelection{{levels: levels}}
	if auto {
		every := map[string]bool{}
		for _, level := range veleroLogLevels {
			every[level] = true
		}
		selections = []*veleroLogSelection{{levels: map[string]bool{"error": true, "warning": true}}, {levels: every}}
	}
	number := 0
	var redactor podlogs.Redactor
	cut, err := scanVeleroLog(reader, maxVeleroLogLineBytes, func(text, ending string) {
		out.DecodedBytes += int64(len(text) + len(ending))
		number++
		text = redactor.Line(text)
		level := veleroLogLevel(text)
		out.Counts[level]++
		for _, sel := range selections {
			sel.add(veleroLogLine{Number: number, Level: level, Text: text}, query)
		}
	})
	if err != nil {
		return nil, err
	}
	out.Partial = cut != nil
	switch cut {
	case errVeleroLineLimit:
		out.Limit = "64 KiB line limit"
	case errVeleroCompressedLimit:
		out.Limit = "16 MiB compressed limit"
	case errVeleroDecodedLimit:
		out.Limit = "64 MiB decoded limit"
	}
	chosen := selections[0]
	if auto && out.Counts["error"]+out.Counts["warning"] == 0 {
		chosen = selections[1]
	}
	if len(chosen.lines) > 0 {
		out.Lines = chosen.lines
	}
	out.Matched, out.Truncated = chosen.matched, chosen.truncated
	for _, level := range veleroLogLevels {
		if chosen.levels[level] {
			out.Levels = append(out.Levels, level)
		}
	}
	return out, nil
}

// scanVeleroLog passes each line of a run's log to each, as its text and its
// line ending. It stops early at a limit, which it returns as cut: a line whose
// text is over maxLine, or the reader's own size limits. The line a limit falls
// in is not passed.
func scanVeleroLog(reader io.Reader, maxLine int, each func(text, ending string)) (cut, err error) {
	buf := bufio.NewReaderSize(reader, maxLine+2)
	for {
		line, err := buf.ReadSlice('\n')
		text := bytes.TrimSuffix(bytes.TrimSuffix(line, []byte{'\n'}), []byte{'\r'})
		switch {
		case errors.Is(err, bufio.ErrBufferFull) || len(text) > maxLine:
			return errVeleroLineLimit, nil
		case errors.Is(err, errVeleroCompressedLimit):
			return errVeleroCompressedLimit, nil
		case errors.Is(err, errVeleroDecodedLimit):
			return errVeleroDecodedLimit, nil
		case err != nil && err != io.EOF:
			return nil, err
		}
		if len(line) > 0 {
			each(string(text), string(line[len(text):]))
		}
		if err == io.EOF {
			return nil, nil
		}
	}
}

// veleroLogFile is a run's log as a file, kept compressed in memory because a
// log can decode to 64 MiB.
type veleroLogFile struct {
	zipped bytes.Buffer
	size   int64
}

func decodeVeleroLogFile(reader io.Reader) (any, error) {
	file := &veleroLogFile{}
	zip := kgzip.NewWriter(&file.zipped)
	// A failed write is reported by Close.
	write := func(text string) {
		n, _ := io.WriteString(zip, text)
		file.size += int64(n)
	}
	lines := 0
	var redactor podlogs.Redactor
	cut, err := scanVeleroLog(reader, maxVeleroLogFileLineBytes, func(text, ending string) {
		lines++
		write(redactor.Line(text) + ending)
	})
	if err != nil {
		return nil, err
	}
	switch cut {
	case errVeleroLineLimit:
		write(fmt.Sprintf("--- Radar stopped here: line %d is longer than 1 MiB. That line and later ones are not in this file. ---\n", lines+1))
	case errVeleroCompressedLimit:
		write("--- Radar stopped here: this log is over 16 MiB compressed. Later lines are not in this file. ---\n")
	case errVeleroDecodedLimit:
		write("--- Radar stopped here: this log is over 64 MiB decoded. Later lines are not in this file. ---\n")
	}
	if err := zip.Close(); err != nil {
		return nil, err
	}
	return file, nil
}

// veleroLogFileSlots bounds how many log files this Radar holds in memory at a
// time. The server has no WriteTimeout: without a deadline of its own, a client
// that stops reading would keep its slot.
var (
	veleroLogFileSlots        = make(chan struct{}, 4)
	veleroLogFileSendDeadline = 2 * time.Minute
	veleroLogFileBodyDeadline = 5 * time.Second
)

// handleVeleroRunLogDownload saves a run's whole log, whatever the tab's
// filters, with the same secrets hidden. The file is complete before any of it
// is sent, so a failure is an error the page can show and never a short file.
func (s *Server) handleVeleroRunLogDownload(w http.ResponseWriter, r *http.Request) {
	run, ok := s.openVeleroRun(w, r, "log")
	if !ok {
		return
	}
	// net/http waits for the rest of a request body before it sends an answer,
	// so a client that announces one and never sends it would keep its slot. A
	// request without a body gets no read deadline: it would end r.Context().
	if r.ContentLength != 0 {
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Now().Add(veleroLogFileBodyDeadline))
		if _, err := io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, 4<<10)); err != nil {
			w.Header().Set("Connection", "close")
			s.writeError(w, http.StatusBadRequest, "This download takes no request body.")
			return
		}
		_ = rc.SetReadDeadline(time.Time{})
	}
	select {
	case veleroLogFileSlots <- struct{}{}:
		defer func() { <-veleroLogFileSlots }()
	default:
		s.writeError(w, http.StatusConflict, "This Radar is already preparing several Velero logs. Try again in a moment.")
		return
	}
	result, failure := s.downloadVeleroRunArtifact(r.Context(), run, "log", "Log", maxVeleroCompressedBytes, maxVeleroDecodedBytes, decodeVeleroLogFile)
	if failure != nil {
		s.writeError(w, failure.status, failure.message)
		return
	}
	file := result.(*veleroLogFile)
	text, err := kgzip.NewReader(&file.zipped)
	if err != nil {
		log.Printf("[velero] Failed to reopen the log of %s %s/%s: %v", run.kind, sanitizeForLog(run.namespace), sanitizeForLog(run.name), err)
		s.writeError(w, http.StatusInternalServerError, "could not prepare the log file")
		return
	}
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(veleroLogFileSendDeadline)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		log.Printf("[velero] Failed to set the log file's write deadline: %v", err)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", "velero-"+strings.ToLower(run.kind)+"-"+run.name+".log"))
	w.Header().Set("Content-Length", strconv.FormatInt(file.size, 10))
	w.Header().Set("Cache-Control", "no-store")
	if _, err := io.Copy(w, text); err != nil {
		log.Printf("[velero] Failed to send the log of %s %s/%s: %v", run.kind, sanitizeForLog(run.namespace), sanitizeForLog(run.name), err)
	}
}
