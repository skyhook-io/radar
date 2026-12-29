package logs

import (
	"encoding/json"
	"slices"
	"strings"
)

type structuredKind uint8

const (
	structuredNone structuredKind = iota
	structuredJSON
	structuredLogfmt
)

type textFieldRole uint8

const (
	fieldConsole textFieldRole = iota
	fieldStack
	fieldErr
	fieldMsg
)

type textField struct {
	role textFieldRole
	text string
}

// structuredRecord holds diagnostic fields extracted in a single pass over a
// JSON, CloudNativePG, or logfmt log line. Downstream stages read only this
// struct and never re-parse the raw line.
type structuredRecord struct {
	kind         structuredKind
	cnpgPostgres bool
	hintLevel    logLevel // fallback level from non-standard keys when UI-parity detectLogLevel returned unknown/none
	hintFatal    bool
	softFatal    bool // alert/crit (nginx, supervisord) that yields to emerg/FATAL/hard crashes

	msg            string
	err            string
	extraErr       string // secondary error / cause / shadowed stderr text inspected for fatal/DNS/OS signals
	stack          string
	signal         string
	extraCause     string // decoded text from secondary error / reason / detail for fallback excerpt anchoring
	hasRawErr      bool   // non-empty error/err/exception field present (even if non-string JSON)
	hasUnparsedErr bool   // non-empty error key whose value could not be decoded as text (e.g. JSON object)
	hasExtraCause  bool   // additional non-empty cause/reason/detail or secondary error field present
}

func (r *structuredRecord) recordExtraErr(text string) {
	r.hasExtraCause = true
	if text == "" || text == r.err || text == r.extraErr {
		return
	}
	if r.extraErr == "" {
		r.extraErr = text
	}
	if r.extraCause == "" {
		r.extraCause = text
	}
}

// parsedLine is the immutable Stage 1 representation of a single redacted log line.
type parsedLine struct {
	raw        string
	norm       normalizedLogLine
	payload    string // ANSI-stripped, up-to-2-timestamps-stripped, leading indent preserved
	body       string // trimmed payload
	level      detectedLogLevel
	structured structuredRecord
	workerKey  string
}

var (
	diagMsgKeys        = []string{"msg", "message", "event", "body", "short_message"}
	diagErrKeys        = []string{"error", "err", "exception"}
	diagErrAliasKeys   = []string{"error.message", "error_message"}
	diagExtraCauseKeys = []string{"reason", "detail"}
	diagStackKeys      = []string{"exc_info", "traceback", "stack", "stacktrace", "stack_trace", "stderr"}
	diagSignalKeys     = []string{"signal", "sig"}

	// Case-insensitive severity hint keys consulted only when detectLogLevel
	// returned unknown/none (keeps Go<->TS log_level.go parity untouched).
	hintPrimaryKeys = map[string]bool{
		"level": true, "loglevel": true, "levelname": true, "level_name": true,
		"lvl": true, "severity": true, "severitytext": true, "severity_text": true,
	}
	hintSecondaryKeys = map[string]bool{
		"priority": true, "status": true,
	}
	mongoSeverityMap = map[string]struct {
		level logLevel
		fatal bool
	}{
		"F": {logLevelError, true},
		"E": {logLevelError, false},
		"W": {logLevelWarn, false},
		"I": {logLevelInfo, false},
		"D": {logLevelDebug, false},
	}

	logfmtEscapedWhitespace = strings.NewReplacer(`\\`, `\`, `\n`, "\n", `\r`, "\r", `\t`, "\t")
)

// parseLine runs Stage 1 once per log line: timestamp/ANSI normalization,
// authoritative UI-parity severity detection, single-pass structured field
// extraction, and worker-prefix extraction.
func parseLine(raw string) parsedLine {
	p := parsedLine{
		raw:  raw,
		norm: normalizeLogLine(raw),
	}
	p.payload, p.body = prepareLogPayload(raw, p.norm)
	if p.body == "" {
		return p
	}
	if p.body[0] == '(' {
		p.workerKey = extractWorkerKey(p.payload, p.body)
	}

	// Decode JSON at most once and share the map between detectLogLevel and
	// structured diagnostic field extraction.
	var jsonObj map[string]json.RawMessage
	if len(p.body) >= 2 && p.body[0] == '{' && p.body[len(p.body)-1] == '}' {
		jsonObj, _ = decodeTopLevelJSON(p.body)
	}
	p.level = detectLogLevelBodyWithJSON(p.body, jsonObj)
	if jsonObj != nil {
		p.structured = extractJSONRecord(jsonObj, p.level)
	} else if p.level.Source == logLevelSourceStructured || looksLikeLeadingLogfmt(p.body, p.level) {
		p.structured = extractLogfmtRecord(p.body, p.level)
	}
	if p.level.Source == logLevelSourceHeader && isSoftFatalHeader(p.body, p.level) {
		p.structured.softFatal = true
	}
	return p
}

// effectiveLevel returns the resolved diagnostic severity after incorporating
// structured hints and non-empty structured error fields. Authoritative logger
// headers (`logLevelSourceHeader`) are never overridden by trailing key=value pairs.
func (p parsedLine) effectiveLevel() detectedLogLevel {
	eff := p.level
	if p.structured.kind == structuredNone || eff.Source == logLevelSourceHeader {
		return eff
	}
	if eff.Level == logLevelUnknown || eff.Source != logLevelSourceStructured {
		if p.structured.hintLevel != "" && p.structured.hintLevel != logLevelUnknown {
			eff.Level = p.structured.hintLevel
			eff.Fatal = p.structured.hintFatal
			eff.Source = logLevelSourceStructured
		} else if p.structured.hasRawErr {
			eff.Level = logLevelError
			eff.Source = logLevelSourceStructured
		} else if eff.Source == logLevelSourceStructured && eff.Level == logLevelUnknown {
			if kw, ok := detectKeywordLevel(p.body); ok {
				eff = kw
			}
		}
	}
	return eff
}

// fieldsForInspection returns the ordered text fields Stage 2 detectors inspect.
// Structured records expose their decoded diagnostic fields (stack, err, msg)
// so detectors stay format-agnostic; console lines expose the single body.
func (p parsedLine) fieldsForInspection() []textField {
	if p.structured.kind == structuredNone {
		if p.body == "" {
			return nil
		}
		return []textField{{role: fieldConsole, text: p.body}}
	}
	fields := make([]textField, 0, 4)
	if p.structured.stack != "" {
		fields = append(fields, textField{role: fieldStack, text: p.structured.stack})
	}
	if p.structured.err != "" {
		fields = append(fields, textField{role: fieldErr, text: p.structured.err})
	}
	if p.structured.extraErr != "" {
		fields = append(fields, textField{role: fieldErr, text: p.structured.extraErr})
	}
	if p.structured.msg != "" {
		fields = append(fields, textField{role: fieldMsg, text: p.structured.msg})
	}
	if len(fields) == 0 && p.body != "" {
		fields = append(fields, textField{role: fieldConsole, text: p.body})
	}
	return fields
}

func prepareLogPayload(raw string, firstNorm normalizedLogLine) (payload, body string) {
	clean := strings.TrimPrefix(stripANSI(raw), "\ufeff")
	trimmed := strings.TrimSpace(clean)
	if trimmed == "" {
		return "", ""
	}
	// Strip up to two outer timestamps while preserving any leading indentation
	// that follows the timestamp (needed by Python traceback/destructor tracking).
	// Reuse firstNorm when the raw line had no ANSI/BOM/leading-space changes.
	cur := clean
	if firstNorm.hasTimestamp && clean == raw {
		prefix := strings.Trim(strings.TrimSpace(raw[:len(raw)-len(firstNorm.key)]), "[]")
		if hasValidTimestampOffset(prefix) && strings.TrimSpace(firstNorm.key) != "" {
			cur = firstNorm.key
			// Check at most one nested timestamp (only if next non-space char can start one).
			t := strings.TrimSpace(cur)
			if len(t) > 0 && ((t[0] >= '0' && t[0] <= '9') || t[0] == '[') {
				if norm2 := normalizeLogLine(t); norm2.hasTimestamp {
					prefix2 := strings.Trim(strings.TrimSpace(t[:len(t)-len(norm2.key)]), "[]")
					if hasValidTimestampOffset(prefix2) && strings.TrimSpace(norm2.key) != "" {
						cur = norm2.key
					}
				}
			}
		}
		return cur, strings.TrimSpace(cur)
	}
	for range 2 {
		t := strings.TrimSpace(cur)
		if len(t) == 0 || !((t[0] >= '0' && t[0] <= '9') || t[0] == '[') {
			break
		}
		norm := normalizeLogLine(t)
		if !norm.hasTimestamp {
			break
		}
		prefix := strings.Trim(strings.TrimSpace(t[:len(t)-len(norm.key)]), "[]")
		if !hasValidTimestampOffset(prefix) {
			break
		}
		if strings.TrimSpace(norm.key) == "" {
			break
		}
		cur = norm.key
	}
	return cur, strings.TrimSpace(cur)
}

func extractJSONRecord(obj map[string]json.RawMessage, detected detectedLogLevel) structuredRecord {
	rec := structuredRecord{
		kind:         structuredJSON,
		cnpgPostgres: detected.CNPGPostgres,
	}

	// CloudNativePG postgres record: pull message/detail from nested record object.
	if detected.CNPGPostgres {
		rec.msg = detected.StructuredMsg
		if recRaw := obj["record"]; len(recRaw) > 0 && recRaw[0] == '{' {
			var pgRec map[string]json.RawMessage
			if json.Unmarshal(recRaw, &pgRec) == nil {
				if detail, ok := decodeJSONString(pgRec["detail"]); ok && detail != "" {
					rec.err = detail
				}
			}
		}
		return rec
	}

	// Extract severity hints only when detectLogLevel did not already resolve
	// a concrete structured level, and check soft-fatal only when Fatal is set.
	if detected.Source != logLevelSourceStructured || detected.Level == logLevelUnknown || detected.Fatal {
		extractJSONSeverityHints(obj, detected, &rec)
	}

	// Extract primary diagnostic text fields from top-level object, falling back
	// to common wrapper containers (`fields`, `attr`) when absent at top level.
	// Collect alias (`error.message`/`error_message`) and `cause` candidates across
	// all containers and promote them to rec.err only after primary diagErrKeys
	// finish so top-level aliases/causes never shadow nested `fields.err`/`attr.error`.
	effLevel := detected.Level
	if effLevel == logLevelUnknown && rec.hintLevel != "" {
		effLevel = rec.hintLevel
	}
	var errAliasCandidate, causeCandidate string
	extractJSONTextFields(obj, &rec, &errAliasCandidate, &causeCandidate)
	if rec.err == "" || rec.stack == "" || rec.msg == "" || !rec.hasExtraCause || errAliasCandidate == "" || causeCandidate == "" {
		for _, wrapperKey := range []string{"fields", "attr"} {
			if raw := obj[wrapperKey]; len(raw) > 0 && raw[0] == '{' {
				var nested map[string]json.RawMessage
				if json.Unmarshal(raw, &nested) == nil {
					extractJSONTextFields(nested, &rec, &errAliasCandidate, &causeCandidate)
				}
			}
		}
	}
	if errAliasCandidate != "" {
		if rec.err == "" {
			rec.err = errAliasCandidate
		} else if errAliasCandidate != rec.err {
			rec.recordExtraErr(errAliasCandidate)
		}
	}
	if causeCandidate != "" {
		if rec.err == "" && effLevel == logLevelError {
			rec.err = causeCandidate
		} else if causeCandidate != rec.err {
			rec.recordExtraErr(causeCandidate)
		}
	}
	return rec
}

type hintLevelChoice struct {
	level     logLevel
	fatal     bool
	softFatal bool
}

type hintLevelSelector struct {
	chosen      hintLevelChoice
	hasChosen   bool
	fallback    hintLevelChoice
	hasFallback bool
}

func (s *hintLevelSelector) consider(raw any) {
	if s.hasChosen || raw == nil {
		return
	}
	lvl, fatal, numeric, ok := normalizeLogLevelValue(raw)
	if !ok {
		return
	}
	c := hintLevelChoice{level: lvl, fatal: fatal, softFatal: isSoftFatalValue(raw)}
	if !numeric && lvl != logLevelUnknown {
		s.chosen = c
		s.hasChosen = true
		return
	}
	if !s.hasFallback {
		s.fallback = c
		s.hasFallback = true
	}
}

func (s *hintLevelSelector) result() (hintLevelChoice, bool) {
	if s.hasChosen {
		return s.chosen, true
	}
	if s.hasFallback {
		return s.fallback, true
	}
	return hintLevelChoice{}, false
}

func extractJSONSeverityHints(obj map[string]json.RawMessage, detected detectedLogLevel, rec *structuredRecord) {
	// Determine soft-fatal solely from the winning canonical level field when
	// detectLogLevel already resolved a structured fatal level.
	if detected.Source == logLevelSourceStructured && detected.Level != logLevelUnknown {
		if detected.Fatal {
			var canonSel hintLevelSelector
			for _, key := range jsonLevelFieldKeys {
				if raw := obj[key]; len(raw) > 0 {
					canonSel.consider(decodeJSONScalar(raw))
				}
			}
			if picked, ok := canonSel.result(); ok {
				rec.softFatal = picked.softFatal
			}
		}
		return
	}

	// Sort object keys so hint precedence is 100% deterministic across runs.
	keys := make([]string, 0, len(obj))
	for k := range obj {
		low := strings.ToLower(k)
		if hintPrimaryKeys[low] || hintSecondaryKeys[low] {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)

	var primary, secondary hintLevelSelector
	for _, k := range keys {
		low := strings.ToLower(k)
		raw := obj[k]
		if hintPrimaryKeys[low] {
			primary.consider(decodeJSONScalar(raw))
		} else if hintSecondaryKeys[low] {
			// For status/priority, only accept recognized textual levels (skip numeric HTTP codes).
			if s, ok := decodeJSONString(raw); ok {
				lvl, _, numeric, okNorm := normalizeLogLevelValue(s)
				if okNorm && !numeric && lvl != logLevelUnknown && !strings.EqualFold(strings.TrimSpace(s), "alert") {
					secondary.consider(s)
				}
			}
		}
	}
	if picked, ok := primary.result(); ok {
		rec.hintLevel = picked.level
		rec.hintFatal = picked.fatal
		rec.softFatal = picked.softFatal
		return
	}
	if picked, ok := secondary.result(); ok {
		rec.hintLevel = picked.level
		rec.hintFatal = picked.fatal
		rec.softFatal = picked.softFatal
		return
	}
	// MongoDB structured logs use short key "s": "F"|"E"|"W"|"I"|"D1".."D5".
	if s, ok := decodeJSONString(obj["s"]); ok && len(s) >= 1 && len(s) <= 2 {
		key := strings.ToUpper(s[:1])
		if mapped, exists := mongoSeverityMap[key]; exists {
			if key != "D" || len(s) == 1 || (s[1] >= '1' && s[1] <= '5') {
				rec.hintLevel = mapped.level
				rec.hintFatal = mapped.fatal
			}
		}
	}
}

func extractJSONTextFields(obj map[string]json.RawMessage, rec *structuredRecord, errAliasCandidate, causeCandidate *string) {
	if rec.msg == "" {
		for _, k := range diagMsgKeys {
			if text := decodeJSONText(obj[k]); text != "" {
				rec.msg = text
				break
			}
		}
	}
	for _, k := range diagErrKeys {
		raw := obj[k]
		if len(raw) == 0 || !isNonEmptyJSONErrorRaw(raw) {
			continue
		}
		rec.hasRawErr = true
		text, objHasExtra := decodeJSONErrorFieldWithExtra(raw)
		if objHasExtra {
			rec.hasExtraCause = true
		}
		if text != "" && !isEmptyErrorSentinel(text) {
			if rec.err == "" {
				rec.err = text
			} else if text != rec.err {
				rec.recordExtraErr(text)
			}
		} else {
			rec.hasUnparsedErr = true
		}
	}
	for _, k := range diagErrAliasKeys {
		raw := obj[k]
		if len(raw) == 0 || !isNonEmptyJSONErrorRaw(raw) {
			continue
		}
		rec.hasRawErr = true
		text, objHasExtra := decodeJSONErrorFieldWithExtra(raw)
		if objHasExtra {
			rec.hasExtraCause = true
		}
		if text != "" && !isEmptyErrorSentinel(text) {
			if *errAliasCandidate == "" {
				*errAliasCandidate = text
			} else if text != *errAliasCandidate {
				rec.recordExtraErr(text)
			}
		} else {
			rec.hasUnparsedErr = true
		}
	}
	if causeRaw := obj["cause"]; len(causeRaw) > 0 && isNonEmptyJSONErrorRaw(causeRaw) {
		causeText, objHasExtra := decodeJSONErrorFieldWithExtra(causeRaw)
		if objHasExtra {
			rec.hasExtraCause = true
		}
		if causeText == "" || (isEmptyErrorSentinel(causeText) && causeRaw[0] == '{') {
			rec.hasUnparsedErr = true
		} else if !isEmptyErrorSentinel(causeText) {
			if *causeCandidate == "" {
				*causeCandidate = causeText
			} else if causeText != *causeCandidate {
				rec.recordExtraErr(causeText)
			}
		}
	}
	for _, k := range diagExtraCauseKeys {
		raw := obj[k]
		if len(raw) == 0 || !isNonEmptyJSONErrorRaw(raw) {
			continue
		}
		text := decodeJSONErrorField(raw)
		if text == "" || !isEmptyErrorSentinel(text) || raw[0] == '{' {
			rec.hasExtraCause = true
			if text != "" && !isEmptyErrorSentinel(text) && rec.extraCause == "" {
				rec.extraCause = text
			}
		}
	}
	if rec.stack == "" {
		for _, k := range diagStackKeys {
			if text := decodeJSONText(obj[k]); text != "" {
				rec.stack = text
				break
			}
		}
	}
	// Preserve subprocess `stderr` even when a higher-priority Go `stacktrace`
	// already populated `rec.stack`, so zap stacktrace fields never hide stderr.
	if stderrText := decodeJSONText(obj["stderr"]); stderrText != "" && !isEmptyErrorSentinel(stderrText) && stderrText != rec.stack {
		rec.recordExtraErr(stderrText)
	}
	if rec.signal == "" {
		for _, k := range diagSignalKeys {
			raw := obj[k]
			if s, ok := decodeJSONString(raw); ok && s != "" {
				rec.signal = strings.TrimSpace(s)
				break
			}
			if n, ok := decodeJSONIntSignal(raw); ok {
				rec.signal = n
				break
			}
		}
	}
}

func decodeJSONIntSignal(raw json.RawMessage) (string, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || len(trimmed) > 3 || trimmed[0] < '1' || trimmed[0] > '9' {
		return "", false
	}
	for i := 1; i < len(trimmed); i++ {
		if trimmed[i] < '0' || trimmed[i] > '9' {
			return "", false
		}
	}
	return trimmed, true
}

func decodeJSONText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		s, _ := decodeJSONString(raw)
		return strings.TrimSpace(s)
	}
	if raw[0] == '[' {
		var items []string
		if json.Unmarshal(raw, &items) == nil && len(items) > 0 {
			return strings.TrimSpace(strings.Join(items, "\n"))
		}
	}
	return ""
}

func decodeJSONErrorField(raw json.RawMessage) string {
	text, _ := decodeJSONErrorFieldWithExtra(raw)
	return text
}

func decodeJSONErrorFieldWithExtra(raw json.RawMessage) (string, bool) {
	if text := decodeJSONText(raw); text != "" {
		return text, false
	}
	if len(raw) > 0 && raw[0] == '{' {
		var nested map[string]json.RawMessage
		if json.Unmarshal(raw, &nested) == nil {
			pickedKey := ""
			pickedText := ""
			for _, k := range []string{"message", "msg", "error", "err", "detail"} {
				if text := decodeJSONText(nested[k]); text != "" {
					pickedKey = k
					pickedText = text
					break
				}
			}
			hasExtra := false
			for k, v := range nested {
				if k == pickedKey {
					continue
				}
				if isNonEmptyJSONErrorRaw(v) {
					hasExtra = true
					break
				}
			}
			return pickedText, hasExtra
		}
	}
	return "", false
}

func isNonEmptyJSONErrorRaw(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	switch s {
	case "", "null", "false", "0", `""`, "[]", "{}":
		return false
	}
	if s[0] == '"' {
		decoded, ok := decodeJSONString(raw)
		return ok && !isEmptyErrorSentinel(decoded)
	}
	return true
}

func isEmptyErrorSentinel(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "null", "nil", "<nil>", "none", "false", "0", "-", "ok", "n/a", "[]", "{}":
		return true
	}
	return false
}

func isSoftFatalValue(raw any) bool {
	s, ok := raw.(string)
	if !ok {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "alert", "crit":
		return true
	}
	return false
}

func isSoftFatalHeader(body string, detected detectedLogLevel) bool {
	if detected.Source != logLevelSourceHeader || !detected.Fatal {
		return false
	}
	head := body[:runePrefixBytes(body, logHeaderWindow)]
	low := strings.ToLower(head)
	// Nginx `[alert]`/`[crit]` and supervisord `CRIT` are non-terminal compared
	// to `[emerg]` / `FATAL` / hard process crashes.
	if strings.Contains(low, "[alert]") || strings.Contains(low, "[crit]") || strings.Contains(head, " CRIT ") || strings.HasPrefix(head, "CRIT ") {
		return !strings.Contains(low, "[emerg]") && !strings.Contains(low, "fatal") && !strings.Contains(low, "panic")
	}
	return false
}

// looksLikeLeadingLogfmt reports whether body genuinely begins as a logfmt
// record (unquoted `key=value` token at index 0, no logger header or worker
// prefix, and at least two pairs). Prevents console lines containing incidental
// `pid=5051` or `level=debug` tokens from being misparsed as logfmt.
func looksLikeLeadingLogfmt(body string, detected detectedLogLevel) bool {
	if detected.Source == logLevelSourceHeader || len(body) < 3 {
		return false
	}
	c := body[0]
	if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_') {
		return false
	}
	// First token must be key=value (no space or colon before `=`).
	eq := strings.IndexAny(body, " \t=:")
	if eq <= 0 || body[eq] != '=' {
		return false
	}
	masked := maskQuotedSpans(body)
	pairs := 0
	forEachLogfmtPair(body, masked, len(body), func(_, _, _, _, _, _ int) {
		pairs++
	})
	return pairs >= 2
}

func extractLogfmtRecord(body string, detected detectedLogLevel) structuredRecord {
	rec := structuredRecord{kind: structuredLogfmt}
	masked := maskQuotedSpans(body)
	msgPrio := len(diagMsgKeys)
	errPrio := len(diagErrKeys)
	stackPrio := len(diagStackKeys)
	sigPrio := len(diagSignalKeys)

	var hintSel hintLevelSelector
	forEachLogfmtPair(body, masked, len(body), func(_, _, keyStart, keyEnd, valStart, valEnd int) {
		key := body[keyStart:keyEnd]
		lowKey := strings.ToLower(key)
		rawVal := body[valStart:valEnd]
		val := decodeLogfmtFieldValue(rawVal)

		if logfmtLevelKeys[key] || hintPrimaryKeys[lowKey] {
			hintSel.consider(val)
			return
		}
		if p := keyPriority(lowKey, diagMsgKeys); p >= 0 && p < msgPrio && val != "" {
			rec.msg = val
			msgPrio = p
		} else if p := keyPriority(lowKey, diagErrKeys); p >= 0 {
			if !isEmptyErrorSentinel(val) {
				rec.hasRawErr = true
				if p < errPrio {
					prev := rec.err
					rec.err = val
					errPrio = p
					if prev != "" && prev != val {
						rec.recordExtraErr(prev)
					}
				} else if val != rec.err {
					rec.recordExtraErr(val)
				}
			}
		} else if keyPriority(lowKey, diagErrAliasKeys) >= 0 {
			if !isEmptyErrorSentinel(val) {
				rec.hasRawErr = true
				if rec.err == "" {
					rec.err = val
				} else if rec.err != val {
					rec.recordExtraErr(val)
				}
			}
		} else if p := keyPriority(lowKey, diagStackKeys); p >= 0 && val != "" {
			if p < stackPrio {
				prev := rec.stack
				rec.stack = val
				stackPrio = p
				if lowKey != "stderr" && prev != "" && prev != val && !isEmptyErrorSentinel(prev) {
					rec.recordExtraErr(prev)
				}
			} else if lowKey == "stderr" && !isEmptyErrorSentinel(val) && val != rec.stack {
				rec.recordExtraErr(val)
			}
		} else if p := keyPriority(lowKey, diagSignalKeys); p >= 0 && p < sigPrio && val != "" {
			rec.signal = val
			sigPrio = p
		} else if lowKey == "cause" && val != "" && !isEmptyErrorSentinel(val) {
			rec.recordExtraErr(val)
		} else if (lowKey == "reason" || lowKey == "detail") && val != "" && !isEmptyErrorSentinel(val) {
			rec.hasExtraCause = true
			if rec.extraCause == "" {
				rec.extraCause = val
			}
		}
	})
	if picked, ok := hintSel.result(); ok {
		rec.hintLevel = picked.level
		rec.hintFatal = picked.fatal
		rec.softFatal = picked.softFatal
	}
	return rec
}

func decodeLogfmtFieldValue(raw string) string {
	val := unquoteLogfmtValue(raw)
	if strings.ContainsRune(val, '\\') {
		val = logfmtEscapedWhitespace.Replace(val)
	}
	return strings.TrimSpace(val)
}
