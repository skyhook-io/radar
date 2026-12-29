package logs

import (
	"regexp"
	"strings"
)

type diagnosticTier uint8

const (
	tierNone diagnosticTier = iota
	tierWarn
	tierError
	tierFatal
)

// fatalStrength ranks fatal signals on a single explicit scale.
// Within tierFatal, higher strength wins; ties break earliest-first so the
// originating root cause beats downstream secondary aborts or exit banners.
type fatalStrength uint8

const (
	fatalNone      fatalStrength = iota
	fatalBanner                  // generic shutdown banner ("FATAL shutting down", "Worker failed to boot")
	fatalException               // concrete exception class (RuntimeError:, KeyError:) or secondary abort (SIGABRT)
	fatalDeclared                // substantive FATAL/CRITICAL/EMERG/PANIC log line (non-banner, non-soft)
	fatalHard                    // hard process death (panic:, panicked at, fatal runtime error:, segfault, OOM, SIGSEGV/BUS/ILL/FPE, Exception in thread)
)

// lineEvidence is the unified Stage 2+3 diagnostic verdict for a single line.
// Classification, crash selection, DNS symptom detection, and CrashExcerpt all
// read this struct rather than re-running independent heuristics.
type lineEvidence struct {
	tier          diagnosticTier
	fatalStrength fatalStrength
	dnsSymptom    bool
	wrapper       bool   // delegation wrapper ("See root cause above"), Go "recovered panic", or app-exit/dependency cascade wrapper
	cascadeCause  bool   // dependency cascade wrapper that still quotes a substantive cause (loses to standalone errors, beats bare exit wrappers)
	teardown      bool   // pure graceful shutdown / SIGTERM receipt (consequence of pod termination, not root cause)
	bareHeader    bool   // bare "Traceback (most recent call last):"
	sourceEcho    bool   // Python traceback code echo (set by Stage 3 streamContext)
	destructor    bool   // Python __del__ teardown block (set by Stage 3 streamContext)
	weakRescue    bool   // size-bounded in render (INFO DNS rescue or trailing-window soft OS rescue)
	dnsOnlyRescue bool   // matched solely via INFO DNS rescue (keeps Fallback=true if no other match)
	anchor        string // exact sub-line/field that triggered fatal, OS error, or DNS (used by CrashExcerpt)
}

// evidenceRank is the single shared priority ladder used by both pre-cap
// crash selection and 50-row tiered rendering. Higher rank always wins.
type evidenceRank uint8

const (
	rankNone evidenceRank = iota
	rankSourceEcho
	rankTeardown
	rankWeakRescue
	rankBareHeader
	rankWarn
	rankWrapper
	rankCascadeCause
	rankError
	rankFatal
)

// rank maps a lineEvidence verdict to its unified priority bucket.
func (ev lineEvidence) rank() evidenceRank {
	if ev.destructor || ev.tier == tierNone {
		return rankNone
	}
	if ev.sourceEcho {
		return rankSourceEcho
	}
	if ev.bareHeader {
		return rankBareHeader
	}
	if ev.tier == tierFatal && !ev.wrapper {
		return rankFatal
	}
	if ev.teardown {
		return rankTeardown
	}
	if ev.weakRescue {
		return rankWeakRescue
	}
	if ev.tier == tierError {
		if ev.wrapper {
			if ev.cascadeCause {
				return rankCascadeCause
			}
			return rankWrapper
		}
		return rankError
	}
	if ev.tier == tierWarn {
		return rankWarn
	}
	return rankNone
}

var (
	// Unambiguous hard process-exit signals (rank: fatalHard). Bare "out of memory"
	// and "oom-kill" stay in level-gated OS rescue so advisory INFO lines (e.g.
	// vLLM "If you are running out of memory, consider...") never win as root cause.
	hardCrashPattern        = regexp.MustCompile(`(?i)\bpanic:(?:\s|$)|\bpanicked at\b|\bfatal(?:\s+runtime)?\s+error:|\bsegmentation fault\b|\bCUDA out of memory\b`)
	outOfMemoryErrorPattern = regexp.MustCompile(`\bOutOfMemoryError\b`)
	jvmThreadCrashPattern   = regexp.MustCompile(`\bException in thread\b`)
	nonAbortSignalPattern   = regexp.MustCompile(`(?i)(?:^|[^/\w])SIG(?:SEGV|BUS|ILL|FPE)\b`)
	abortSignalPattern      = regexp.MustCompile(`(?i)(?:^|[^/\w])SIGABRT\b|\bFatal Python error:\s*Aborted\b`)
	explicitSignalDeathRe   = regexp.MustCompile(`(?i)(?:\b(?:terminated|killed|died|crashed|aborted|exited)\s+(?:by|with|on|from)\s+(?:signal(?::\s*\d*|\s+\d+)?\s*\(?|code\s+\d+\s*\(?)?|\breceived\s+(?:crash\s+)?signal:?\s+|\*\*\*\s+)SIG(?:SEGV|ABRT|BUS|ILL|FPE)\b`)
	explicitNonAbortSigRe   = regexp.MustCompile(`(?i)(?:\b(?:terminated|killed|died|crashed|aborted|exited)\s+(?:by|with|on|from)\s+(?:signal(?::\s*\d*|\s+\d+)?\s*\(?|code\s+\d+\s*\(?)?|\breceived\s+(?:crash\s+)?signal:?\s+|\*\*\*\s+)SIG(?:SEGV|BUS|ILL|FPE)\b`)
	recoveredPanicPattern   = regexp.MustCompile(`(?i)\brecovered(?:\s+from)?\s+panic\b|\bpanic\s+recovered\b`)
	sqlQueryPattern         = regexp.MustCompile(`(?i)\b(?:SELECT\b[^\n]*\bFROM\b|INSERT\s+INTO\b|UPDATE\b[^\n]*\bSET\b|DELETE\s+FROM\b|WHERE\b)`)

	// Concrete exception and embedded fatal/error patterns.
	// SEVERE: stays in embeddedErrorPattern (matching Java JUL non-fatal ERROR in log_level.go).
	concreteExceptionPattern = regexp.MustCompile(`\bException(?:\s+in\b|:)|\bError\s*\[[A-Z0-9_-]+\]:|\b[A-Z][A-Za-z0-9_]*(?:Error|Exception)(?:\s*\[[\w-]+\])?[:)]|\bCaused by:\s*\S|\bPHP (?:Fatal error|Parse error|Recoverable fatal error):`)
	embeddedFatalPattern     = regexp.MustCompile(`\b(?:FATAL|CRITICAL)(?::|\s+state\b)|\bfatal:\s|\[(?:FATAL|CRITICAL)\]|\bPHP Fatal error:`)
	embeddedErrorPattern     = regexp.MustCompile(`\b(?:ERROR|SEVERE):(?:\s|[A-Za-z_][\w.]*:)|\[ERROR\]|\bPHP Warning:|\[(?:stdout|stderr)\][^\n]*?\b(?:FATAL|ERROR|CRITICAL)\b`)

	// Terminal OS/runtime failure phrases rescued when logger severity is absent or INFO.
	osRescueAlwaysPattern   = regexp.MustCompile(`(?i)\b(?:address already in use|no space left on device|cannot allocate memory|read-only file system|command not found|executable file not found|cannot open shared object|out of memory)\b|\bexec\b[^\n]*\bno such file or directory\b|(?:^|[\s:(\[])oom-kill(?:ed)?(?:$|[\s:)\],;.])`)
	osRescueTrailingPattern = regexp.MustCompile(`(?i)\b(?:permission denied|connection refused|broken pipe|no such file or directory)\b`)
	benignOSContextPattern  = regexp.MustCompile(`(?i)(?:mounted\s+as\s+read-only\s+file\s+system|oom-kill(?:ed)?\s+(?:monitor|watcher|handler)|out\s+of\s+memory\s+(?:monitor|watcher|handler)|if\s+you\s+are\s+running\s+out\s+of\s+memory|,\s*continuing\b)`)

	// Generic delegation-wrapper pointers (lines that explicitly point to a root
	// cause or traceback elsewhere in the log rather than stating the root error).
	delegationWrapperRe = regexp.MustCompile(`(?i)\bsee\s+(?:the\s+)?(?:root\s+cause|stack\s*trace(?:\s*\([^)]*\))?\s+for\s+(?:the\s+)?root\s+cause|traceback\s+(?:above|below))\b`)

	// Pure graceful shutdown / termination-signal receipts (rank: rankTeardown).
	// Logged when kubelet kills a pod on probe failure or rollout; these are
	// consequences of termination rather than the underlying failure cause.
	// Anchored after stripping logger prefixes (including klog headers) so
	// substantive errors mentioning a signal alongside another cause are never
	// misclassified as pure receipts.
	teardownLeadPrefixRe  = regexp.MustCompile(`^(?:\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?\s+)?(?:[IWEF]\d{4}\s+\d{2}:\d{2}:\d{2}\.\d+\s+\d+\s+[^\]\s]+:\d+\]\s*|(?:(?:\([^)]{1,128}\)|\[[^\]]{1,128}\])\s*)*)`)
	teardownLevelPrefixRe = regexp.MustCompile(`^(?i:INFO|WARN|WARNING|ERROR)\b[:\s-]*`)
	pureTeardownBodyRe    = regexp.MustCompile(`(?i)^(?:(?:caught\s+(?:[a-z0-9_]+_)?sig(?:term|int)|received\s+(?:a\s+)?sig(?:term|int)|sig(?:term|int)\s+received|(?:worker(?:\s*\(pid:\s*\d+\))?|process(?:\s+\d+)?|server)\s+(?:was\s+sent|received|caught)\s+sig(?:term|int))(?:\s+signal)?(?:\s*\((?:sig)?(?:term|int|terminated|interrupt|15|2)\))?|(?:received|got|handling|trapped)\s+(?:termination\s+)?signal[:\s]+(?:sig)?(?:term|int|terminated|interrupt|15|2)(?:\s*\((?:sig)?(?:term|int|terminated|interrupt|15|2)\))?)(?:[,;:\s]+(?:gracefully\s+)?(?:shutting down|exiting|stopping|terminating)(?:\s+(?:gracefully|server|worker|process|service|now))?)?$|^(?:gracefully\s+)?(?:exiting|terminating|shutting down|stopping)\s+(?:on|due to|after)\s+(?:signal\s+(?:sig)?(?:term|int|terminated|interrupt|15|2)|(?:sig)?(?:term|int|terminated|interrupt))$`)
	signalReceiptMsgRe    = regexp.MustCompile(`(?i)^(?:(?:received|got|caught|handling|trapped)\s+(?:termination\s+|shutdown\s+|os\s+)?signal|(?:gracefully\s+)?(?:shutting down|stopping|exiting|terminating)(?:\s+(?:on\s+signal|server|worker|process|service|application))?)$`)
	standaloneExitMsgRe   = regexp.MustCompile(`(?i)^(?:error running application|application stopped|context cancel(?:ed|led)|shutting down|stopping|exiting|terminated)$`)
	errorRunningAppRe     = regexp.MustCompile(`(?i)^error running [\w-]+$`)
	entityFailedMsgRe     = regexp.MustCompile(`(?i)^(?:module failed|service failed|component failed)$`)

	// Generic application-exit and module-dependency cascade wrappers (rank: rankWrapper / rankCascadeCause).
	// Examples: Grafana/dskit `msg="error running application|loki|tempo" err="failed services\n<stack>"`,
	// `failed to start X, because it depends on module Y, which has failed: ...`,
	// or bare downstream `context canceled` errors with generic lifecycle messages.
	failedServicesUnstructuredRe = regexp.MustCompile(`(?i)^error running [\w-]+(?::\s*|\s+(?:err=)?|\s*-\s*)failed services$`)
	cascadeDependencyRe          = regexp.MustCompile(`(?is)\bbecause it depends on (?:module|service|component)\s+[^,\n]+,\s*which has failed(?::\s*(.*)|[.;!\s]*$)`)
	cascadeLeadingWrapperRe      = regexp.MustCompile(`(?i)^(?:invalid service state:\s*failed(?:,\s*expected:\s*running)?(?:,\s*failure:)?|(?:starting|stopping)\s+(?:module|service|component)\s+[^:\n]+:|(?:failed to start\s+[^,\n]+,\s*)?because it depends on (?:module|service|component)\s+[^,\n]+,\s*which has failed(?::|\s*$))\s*`)
	cascadeGenericTailRe         = regexp.MustCompile(`(?i)^(?:context cancel(?:ed|led)|failed services|invalid service state:\s*failed(?:,\s*expected:\s*running)?)$`)
	goStackFileLineRe            = regexp.MustCompile(`^\t\S+:\d+$`)
	goStackFuncLineRe            = regexp.MustCompile(`^[A-Za-z_][\w./*-]*\.\S+$`)

	// Pure generic shutdown banners (rank: fatalBanner — beat generic ERRORs, yield to concrete crashes).
	genericBannerPrefixRe = regexp.MustCompile(`^(?:(?:\([^)]{1,64}\)|\[[^\]]{1,64}\])\s*)*(?:(?:INFO|WARN|WARNING|ERROR|FATAL|CRITICAL|CRIT|EMERG|PANIC)\b[:\s-]*)?(?:gave up:\s*)?`)
	genericBannerBodyRe   = regexp.MustCompile(`^(?:shutting down(?:\s+(?:worker|server|process|service|engine))?|worker failed to boot|[\w./-]+\s+entered fatal state|entered fatal state|exiting(?:\s+with\s+code\s+\d+)?|aborting|terminating|process exited(?:\s+with\s+code\s+\d+)?|fatal error|critical error)$`)

	escapedBodyWhitespace = strings.NewReplacer(`\\`, `\\`, `\n`, " ", `\r`, " ", `\t`, " ")
	dedupSuffixPattern    = regexp.MustCompile(`\s+\(repeated (?:x\d+|×\d+, [^)]+)\)$`)
)

// classifyLine executes Stage 2 over a single parsedLine using shallow,
// orthogonal detectors and produces a unified lineEvidence verdict.
func classifyLine(p parsedLine, inTrailingWindow bool) lineEvidence {
	if p.body == "" {
		return lineEvidence{}
	}
	eff := p.effectiveLevel()
	fields := p.fieldsForInspection()
	isDeclaredLow := (eff.Source == logLevelSourceStructured || eff.Source == logLevelSourceHeader) &&
		(eff.Level == logLevelInfo || eff.Level == logLevelDebug)
	isDebug := eff.Level == logLevelDebug

	var ev lineEvidence
	if isBareTracebackLine(p) {
		ev.bareHeader = true
	}

	// 1. Run shallow fatal detectors across all live sublines of the inspected fields.
	bestStrength, bestAnchor, sawRecovered, sawWrapper := scanFatalSignals(p, eff, fields, isDebug, isDeclaredLow)
	if bestStrength == fatalHard {
		ev.tier = tierFatal
		ev.fatalStrength = fatalHard
		ev.anchor = bestAnchor
	} else if bestStrength > fatalNone {
		ev.tier = tierFatal
		ev.fatalStrength = bestStrength
		ev.anchor = bestAnchor
	} else if sawRecovered || sawWrapper {
		// Recovered panics and delegation wrappers (with no real exception in
		// another field of the same record) stay in tierError with wrapper=true.
		ev.tier = tierError
		ev.wrapper = true
		ev.anchor = bestAnchor
	}

	// 2. Non-fatal severity and OS-error rescue (only when not already fatal/wrapper).
	if ev.tier == tierNone {
		switch {
		case eff.Level == logLevelError:
			ev.tier = tierError
		case !isDebug && hasEmbeddedError(fields):
			ev.tier = tierError
		case eff.Level == logLevelWarn:
			ev.tier = tierWarn
		case ev.bareHeader:
			// Bare traceback header stays eligible as a matched line so
			// selectCrashRun can return traceback_header_only if nothing follows.
			ev.tier = tierWarn
		default:
			if anchor, isWeak, ok := detectOSErrorRescue(p, eff, fields, inTrailingWindow); ok {
				ev.tier = tierError
				ev.weakRescue = isWeak
				ev.anchor = anchor
			}
		}
	}

	// 3. DNS symptom detection (also rescues otherwise-INFO DNS failures cleanly).
	if dnsOK, dnsAnchor := detectDNSSymptom(p, eff, ev.tier != tierNone); dnsOK {
		ev.dnsSymptom = true
		if ev.tier == tierNone {
			ev.tier = tierError
			ev.weakRescue = true
			ev.dnsOnlyRescue = true
		}
		if ev.anchor == "" {
			ev.anchor = dnsAnchor
		}
	}

	// 4. For non-fatal ERROR/WARN lines, capture any concrete OS/network anchor
	// (so CrashExcerpt keeps the root cause visible on long structured lines),
	// and demote pure SIGTERM teardown receipts and generic app-exit / dependency
	// cascade wrappers so earlier concrete causes win.
	if ev.tier == tierError || ev.tier == tierWarn {
		primaryGeneric := isPrimaryGenericOrTeardown(p)
		// Don't let a secondary DNS cause displace a substantive primary error
		// from the 320-rune excerpt window (while keeping ev.dnsSymptom=true and
		// preserving anchors for DNS-only rescued INFO lines).
		if ev.dnsSymptom && !ev.dnsOnlyRescue && p.structured.kind != structuredNone && !primaryGeneric && !anchorInPrimaryFields(p, ev.anchor) {
			ev.anchor = ""
		}
		primaryOSAnchor, secondaryOSAnchor := findConcreteOSAnchors(fields, p.structured.extraReasons)
		if primaryOSAnchor != "" {
			if ev.anchor == "" || (p.structured.kind != structuredNone && !anchorInPrimaryFields(p, ev.anchor)) {
				ev.anchor = primaryOSAnchor
			}
		} else if secondaryOSAnchor != "" && ev.anchor == "" && primaryGeneric {
			ev.anchor = secondaryOSAnchor
		}
		hasConcreteCause := primaryOSAnchor != "" || secondaryOSAnchor != "" || ev.dnsSymptom
		if !hasConcreteCause && !ev.wrapper && isPureTeardownLine(p) {
			ev.teardown = true
		} else if ev.tier == tierError && !ev.wrapper {
			if isWrap, hasCause, cascadeAnchor := isAppOrCascadeWrapper(p, fields, hasConcreteCause); isWrap {
				ev.wrapper = true
				ev.cascadeCause = hasCause
				if cascadeAnchor != "" && ev.anchor == "" {
					ev.anchor = cascadeAnchor
				}
			}
		}
		// Fallback excerpt anchoring after teardown/cascade classification so a
		// substantive cascade anchor beats generic metadata, secondary fields
		// only anchor when primary err/msg are generic/teardown, and a promoted
		// substantive primary err stays visible past long leading metadata.
		if ev.anchor == "" {
			if primaryGeneric {
				if extra := firstSubstantiveExtra(p.structured.extraErrs); extra != "" {
					ev.anchor = anchorForCascadeTail(extra)
				} else if p.structured.hasStderr && p.structured.stack != "" && !isGoStackLinesOnly(p.structured.stack) {
					ev.anchor = anchorForCascadeTail(p.structured.stack)
				} else if reason := firstSubstantiveExtra(p.structured.extraReasons); reason != "" {
					ev.anchor = anchorForCascadeTail(reason)
				} else if len(p.structured.extraErrs) > 0 {
					ev.anchor = anchorForCascadeTail(p.structured.extraErrs[0])
				} else if len(p.structured.extraReasons) > 0 {
					ev.anchor = anchorForCascadeTail(p.structured.extraReasons[0])
				}
			} else if p.structured.kind != structuredNone && p.structured.err != "" && isGenericOrTeardownMsg(p.structured.msg) {
				ev.anchor = firstLine(p.structured.err)
			}
		}
	}

	return ev
}

func scanFatalSignals(p parsedLine, eff detectedLogLevel, fields []textField, isDebug, isDeclaredLow bool) (fatalStrength, string, bool, bool) {
	var bestStrength fatalStrength
	var bestAnchor string
	sawRecovered := false
	sawWrapper := false

	record := func(strength fatalStrength, anchor string) {
		if strength > bestStrength {
			bestStrength = strength
			bestAnchor = anchor
		}
	}

	// Structured explicit signal field (e.g. {"signal":"SIGSEGV"} or {"signal":"SIGABRT"}).
	if p.structured.signal != "" {
		if s := classifySignalToken(p.structured.signal); s > fatalNone {
			record(s, p.structured.signal)
		}
	}

	for _, f := range fields {
		// On structured DEBUG records, only rescue hard process crashes (never
		// soft exceptions or embedded fatal prose).
		allowSoft := !isDebug
		if isDeclaredLow && p.structured.kind != structuredNone && f.role == fieldConsole {
			allowSoft = false
		}
		forEachLiveSubline(f.text, func(sub string) {
			if isBareTracebackHeader(sub) {
				return
			}
			mayHard := mayContainHardCrash(sub)
			maySoft := allowSoft && mayContainSoftFatal(sub)
			mayWrap := mayContainDelegationWrapper(sub)
			if !mayHard && !maySoft && !mayWrap {
				return
			}

			sanitized := sanitizeForFatalCheck(sub)
			if containsASCIIFold(sanitized, "panic") && recoveredPanicPattern.MatchString(sanitized) {
				if f.role != fieldExtraErr && !isDebug {
					sawRecovered = true
					if bestAnchor == "" {
						bestAnchor = sub
					}
				}
				return
			}
			if mayHard {
				if s, anchor := detectHardCrashInText(sanitized, sub, isDebug); s == fatalHard {
					record(fatalHard, anchor)
					return
				}
			}
			if mayWrap && isDelegationWrapperText(sub) {
				if f.role != fieldExtraErr {
					sawWrapper = true
					if bestAnchor == "" {
						bestAnchor = sub
					}
				}
				return
			}
			if !maySoft {
				return
			}
			if s, anchor := detectAbortOrExceptionInText(sanitized, sub); s > fatalNone {
				record(s, anchor)
			}
			if (containsASCIIFold(sanitized, "fatal") || strings.Contains(sanitized, "CRITICAL")) &&
				embeddedFatalPattern.MatchString(sanitized) {
				anchor := anchorFromPattern(sub, embeddedFatalPattern)
				if isGenericExitBanner(sub) {
					record(fatalBanner, anchor)
				} else {
					record(fatalDeclared, anchor)
				}
			}
		})
	}

	// For structured records, also scan the full body for unambiguous hard
	// crashes in non-standard fields (e.g. `{"level":"info","msg":"child","output":"panic: boom"}`).
	if bestStrength < fatalHard && p.structured.kind != structuredNone && mayContainHardCrash(p.body) {
		bodyText := p.body
		if strings.ContainsRune(bodyText, '\\') {
			bodyText = escapedBodyWhitespace.Replace(bodyText)
		}
		sanBody := sanitizeForFatalCheck(bodyText)
		if !(containsASCIIFold(sanBody, "panic") && recoveredPanicPattern.MatchString(sanBody)) {
			if s, anchor := detectHardCrashInText(sanBody, bodyText, isDebug); s == fatalHard {
				record(fatalHard, anchor)
			}
		}
	}

	// Logger-declared or keyword-detected FATAL/CRITICAL/EMERG/PANIC (excluding
	// soft alert/crit and lines already demoted as wrappers/recovered panics).
	// Substantive declared FATAL headers/records establish a minimum strength of
	// fatalDeclared even when the message also contains a concrete exception class
	// (so `FATAL ConnectionError: db down` beats an earlier handled `ERROR ValidationError:`).
	if eff.Fatal && !p.structured.softFatal && !sawRecovered && !sawWrapper {
		bannerText := primaryTextForBanner(p)
		if eff.Source == logLevelSourceStructured || eff.Source == logLevelSourceHeader {
			if isGenericExitBanner(bannerText) {
				record(fatalBanner, bannerText)
			} else if bestStrength < fatalDeclared {
				if bestAnchor == "" {
					bestAnchor = bannerText
				}
				bestStrength = fatalDeclared
			}
		} else if bestStrength == fatalNone {
			if isGenericExitBanner(bannerText) {
				record(fatalBanner, bannerText)
			} else {
				record(fatalDeclared, bannerText)
			}
		}
	}

	return bestStrength, bestAnchor, sawRecovered, sawWrapper
}

func classifySignalToken(sig string) fatalStrength {
	up := strings.ToUpper(strings.TrimSpace(sig))
	switch up {
	case "SIGSEGV", "SIGBUS", "SIGILL", "SIGFPE":
		return fatalHard
	case "SIGABRT":
		return fatalException
	}
	return fatalNone
}

func anchorFromPattern(sub string, re *regexp.Regexp) string {
	if loc := re.FindStringIndex(sub); loc != nil && loc[0] >= 0 && loc[0] < len(sub) {
		return strings.TrimSpace(sub[loc[0]:])
	}
	return sub
}

func detectHardCrashInText(sanitized, rawSub string, isDebug bool) (fatalStrength, string) {
	if hardCrashPattern.MatchString(sanitized) && !benignOSContextPattern.MatchString(sanitized) {
		return fatalHard, anchorFromPattern(rawSub, hardCrashPattern)
	}
	if !isDebug && strings.Contains(sanitized, "OutOfMemoryError") && outOfMemoryErrorPattern.MatchString(sanitized) {
		return fatalHard, anchorFromPattern(rawSub, outOfMemoryErrorPattern)
	}
	if jvmThreadCrashPattern.MatchString(sanitized) {
		return fatalHard, anchorFromPattern(rawSub, jvmThreadCrashPattern)
	}
	if containsASCIIFold(sanitized, "sig") {
		if explicitNonAbortSigRe.MatchString(sanitized) {
			return fatalHard, anchorFromPattern(rawSub, explicitNonAbortSigRe)
		}
		if nonAbortSignalPattern.MatchString(sanitized) && !signalHandlerRegistrationRe.MatchString(sanitized) {
			return fatalHard, anchorFromPattern(rawSub, nonAbortSignalPattern)
		}
	}
	return fatalNone, ""
}

func detectAbortOrExceptionInText(sanitized, rawSub string) (fatalStrength, string) {
	if containsASCIIFold(sanitized, "sig") || containsASCIIFold(sanitized, "aborted") {
		if explicitSignalDeathRe.MatchString(sanitized) {
			return fatalException, anchorFromPattern(rawSub, explicitSignalDeathRe)
		}
		if abortSignalPattern.MatchString(sanitized) && !signalHandlerRegistrationRe.MatchString(sanitized) {
			return fatalException, anchorFromPattern(rawSub, abortSignalPattern)
		}
	}
	if concreteExceptionPattern.MatchString(sanitized) {
		return fatalException, anchorFromPattern(rawSub, concreteExceptionPattern)
	}
	if standaloneExceptionClassPattern.MatchString(strings.TrimSpace(rawSub)) {
		return fatalException, strings.TrimSpace(rawSub)
	}
	return fatalNone, ""
}

func mayContainHardCrash(s string) bool {
	return containsASCIIFold(s, "panic") ||
		containsASCIIFold(s, "fatal") ||
		containsASCIIFold(s, "segmentation") ||
		containsASCIIFold(s, "cuda out of memory") ||
		strings.Contains(s, "OutOfMemoryError") ||
		containsASCIIFold(s, "sig") ||
		strings.Contains(s, "Exception in thread")
}

func mayContainSoftFatal(s string) bool {
	return strings.Contains(s, "Error") ||
		strings.Contains(s, "Exception") ||
		strings.Contains(s, "Caused by:") ||
		strings.Contains(s, "PHP ") ||
		containsASCIIFold(s, "fatal") ||
		strings.Contains(s, "CRITICAL") ||
		containsASCIIFold(s, "sig") ||
		containsASCIIFold(s, "aborted")
}

func mayContainDelegationWrapper(s string) bool {
	return containsASCIIFold(s, "root cause") ||
		containsASCIIFold(s, "traceback") ||
		containsASCIIFold(s, "stack trace") ||
		containsASCIIFold(s, "stacktrace")
}

func hasEmbeddedError(fields []textField) bool {
	for _, f := range fields {
		if f.role == fieldStack {
			continue
		}
		if !strings.Contains(f.text, "ERROR") && !strings.Contains(f.text, "SEVERE") && !strings.Contains(f.text, "PHP ") && !strings.Contains(f.text, "[std") {
			continue
		}
		found := false
		forEachLiveSubline(f.text, func(sub string) {
			if !found && embeddedErrorPattern.MatchString(maskSingleQuotedSQL(sanitizeForKeywordLevel(sub))) {
				found = true
			}
		})
		if found {
			return true
		}
	}
	return false
}

func detectOSErrorRescue(p parsedLine, eff detectedLogLevel, fields []textField, inTrailingWindow bool) (string, bool, bool) {
	if eff.Level == logLevelDebug {
		return "", false, false
	}
	// Structured INFO records from ordinary apps skip OS rescue to avoid noisy
	// retry telemetry, except CloudNativePG Postgres records.
	if p.structured.kind != structuredNone && eff.Level == logLevelInfo && !p.structured.cnpgPostgres {
		return "", false, false
	}
	for _, f := range fields {
		var matched string
		var isWeak bool
		forEachLiveSubline(f.text, func(sub string) {
			if matched != "" {
				return
			}
			san := maskSingleQuotedSQL(sanitizeForKeywordLevel(sub))
			if benignOSContextPattern.MatchString(san) {
				return
			}
			if osRescueAlwaysPattern.MatchString(san) {
				matched = anchorFromPattern(sub, osRescueAlwaysPattern)
				isWeak = false
				return
			}
			if inTrailingWindow && eff.Source == logLevelSourceNone && osRescueTrailingPattern.MatchString(san) {
				matched = anchorFromPattern(sub, osRescueTrailingPattern)
				isWeak = true
			}
		})
		if matched != "" {
			return matched, isWeak, true
		}
	}
	return "", false, false
}

func primaryTextForBanner(p parsedLine) string {
	if p.structured.kind != structuredNone {
		if p.structured.err != "" {
			return firstLine(p.structured.err)
		}
		if p.structured.msg != "" {
			return firstLine(p.structured.msg)
		}
	}
	return p.body
}

func isDelegationWrapperText(text string) bool {
	return delegationWrapperRe.MatchString(text)
}

func anchorFromSanitizedPattern(sub, san string, re *regexp.Regexp) string {
	if loc := re.FindStringIndex(san); loc != nil && loc[0] >= 0 && loc[0] < len(san) {
		if len(san) == len(sub) {
			return strings.TrimSpace(sub[loc[0]:])
		}
		// sanitizeForKeywordLevel changed byte length (e.g. URL query params or
		// `non-fatal` masking); locate the unmodified matched phrase in `sub` so
		// CrashExcerptWithAnchor always receives an exact substring of the raw line.
		if phrase := strings.TrimSpace(san[loc[0]:loc[1]]); phrase != "" {
			if idx := strings.LastIndex(sub, phrase); idx >= 0 {
				return strings.TrimSpace(sub[idx:])
			}
		}
	}
	return anchorFromPattern(sub, re)
}

func findConcreteOSAnchorInText(text string) string {
	var matched string
	forEachLiveSubline(text, func(sub string) {
		if matched != "" {
			return
		}
		san := maskSingleQuotedSQL(sanitizeForKeywordLevel(sub))
		if osRescueAlwaysPattern.MatchString(san) {
			if !benignOSContextPattern.MatchString(san) {
				matched = anchorFromSanitizedPattern(sub, san, osRescueAlwaysPattern)
			}
			return
		}
		if osRescueTrailingPattern.MatchString(san) && !benignOSContextPattern.MatchString(san) {
			matched = anchorFromSanitizedPattern(sub, san, osRescueTrailingPattern)
		}
	})
	return matched
}

func findConcreteOSAnchors(fields []textField, extraReasons []string) (primary, secondary string) {
	for _, f := range fields {
		if f.role == fieldStack && isGoStackLinesOnly(f.text) {
			continue
		}
		matched := findConcreteOSAnchorInText(f.text)
		if matched == "" {
			continue
		}
		if f.role == fieldExtraErr {
			if secondary == "" {
				secondary = matched
			}
			continue
		}
		return matched, secondary
	}
	if secondary == "" {
		for _, r := range extraReasons {
			if matched := findConcreteOSAnchorInText(r); matched != "" {
				secondary = matched
				break
			}
		}
	}
	return "", secondary
}

func isGracefulSignalToken(sig string) bool {
	switch strings.ToUpper(strings.TrimSpace(sig)) {
	case "SIGTERM", "SIGINT", "TERM", "INT", "TERMINATED", "INTERRUPT", "15", "2":
		return true
	default:
		return false
	}
}

func isPureTeardownText(text string) bool {
	trimmed := strings.TrimSpace(stripDedupSuffix(text))
	if trimmed == "" || strings.ContainsRune(trimmed, '\n') {
		return false
	}
	if !containsASCIIFold(trimmed, "term") && !containsASCIIFold(trimmed, "int") && !containsASCIIFold(trimmed, "signal") {
		return false
	}
	rest := strings.TrimSpace(teardownLeadPrefixRe.ReplaceAllString(trimmed, ""))
	rest = strings.TrimSpace(teardownLevelPrefixRe.ReplaceAllString(rest, ""))
	rest = strings.Trim(rest, ".!:; ")
	if rest == "" {
		return false
	}
	return pureTeardownBodyRe.MatchString(rest)
}

func hasHardExtraCause(p parsedLine) bool {
	return p.structured.hasOpaqueObj ||
		p.structured.hasStderr ||
		(p.structured.stack != "" && !isGoStackLinesOnly(p.structured.stack)) ||
		(p.structured.signal != "" && !isGracefulSignalToken(p.structured.signal))
}

func hasExtraStructuredCause(p parsedLine) bool {
	return hasHardExtraCause(p) ||
		len(p.structured.extraErrs) > 0 ||
		len(p.structured.extraReasons) > 0
}

func isPureTeardownLine(p parsedLine) bool {
	if p.structured.kind != structuredNone {
		if hasExtraStructuredCause(p) {
			return false
		}
		// Any substantive non-teardown error field prevents demotion (including
		// generic failure banners like "exiting with code 1" or "worker failed to boot",
		// which stay rankWrapper rather than dropping below WARN to rankTeardown).
		if p.structured.err != "" && !isPureTeardownText(p.structured.err) && !signalReceiptMsgRe.MatchString(strings.Trim(strings.TrimSpace(stripDedupSuffix(p.structured.err)), ".!:; ")) {
			return false
		}
		msg := strings.Trim(strings.TrimSpace(stripDedupSuffix(p.structured.msg)), ".!:; ")
		if p.structured.signal != "" {
			if !isGracefulSignalToken(p.structured.signal) {
				return false
			}
			return msg == "" || isPureTeardownText(msg) || signalReceiptMsgRe.MatchString(msg)
		}
		if p.structured.msg != "" && isPureTeardownText(p.structured.msg) {
			return true
		}
		if p.structured.err != "" && isPureTeardownText(p.structured.err) &&
			(msg == "" || signalReceiptMsgRe.MatchString(msg)) {
			return true
		}
		return false
	}
	return isPureTeardownText(p.body)
}

func isStandaloneExitMsg(msg string) bool {
	trimmed := strings.Trim(strings.TrimSpace(stripDedupSuffix(msg)), ".!:; ")
	if trimmed == "" {
		return true
	}
	return standaloneExitMsgRe.MatchString(trimmed) || isGenericExitBanner(trimmed)
}

func isGenericAppExitMsg(msg string) bool {
	trimmed := strings.Trim(strings.TrimSpace(stripDedupSuffix(msg)), ".!:; ")
	if trimmed == "" {
		return true
	}
	return standaloneExitMsgRe.MatchString(trimmed) || errorRunningAppRe.MatchString(trimmed) || entityFailedMsgRe.MatchString(trimmed) || isGenericExitBanner(trimmed)
}

func isGoStackLinesOnly(tail string) bool {
	var lines []string
	for line := range strings.SplitSeq(tail, "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	for i := 0; i < len(lines); i++ {
		if goStackFileLineRe.MatchString(lines[i]) {
			continue
		}
		if goStackFuncLineRe.MatchString(lines[i]) && i+1 < len(lines) && goStackFileLineRe.MatchString(lines[i+1]) {
			i++
			continue
		}
		return false
	}
	return true
}

func isFailedServicesStackOnly(errText string) bool {
	trimmed := strings.TrimSpace(errText)
	first := strings.TrimSpace(firstLine(trimmed))
	if !strings.EqualFold(first, "failed services") {
		return false
	}
	nl := strings.IndexByte(trimmed, '\n')
	if nl < 0 {
		return true
	}
	return isGoStackLinesOnly(trimmed[nl+1:])
}

func normalizeCascadeTail(tail string) string {
	s := strings.Trim(strings.TrimSpace(tail), ".!:;\"' ")
	if nl := strings.IndexByte(s, '\n'); nl >= 0 && isGoStackLinesOnly(s[nl+1:]) {
		s = strings.Trim(strings.TrimSpace(s[:nl]), ".!:;\"' ")
	}
	for range 12 {
		next := strings.Trim(strings.TrimSpace(cascadeLeadingWrapperRe.ReplaceAllString(s, "")), ".!:;\"' ")
		if next == s {
			break
		}
		s = next
	}
	return s
}

func anchorForCascadeTail(tail string) string {
	anchor := firstLine(tail)
	if len(anchor) > 160 {
		// In long Go error chains (`outer: middle: leaf cause`), anchor
		// on the trailing leaf so bounded excerpts preserve the root cause.
		if idx := strings.LastIndex(anchor[:len(anchor)-40], ": "); idx >= 0 {
			anchor = strings.TrimSpace(anchor[idx+2:])
		} else if idx := strings.IndexByte(anchor[len(anchor)-120:], ' '); idx >= 0 {
			anchor = strings.TrimSpace(anchor[len(anchor)-120+idx+1:])
		}
	}
	return anchor
}

func isUnstructuredFailedServices(text string) bool {
	if !containsASCIIFold(text, "failed services") {
		return false
	}
	s := strings.TrimSpace(stripDedupSuffix(text))
	s = strings.Trim(strings.TrimSpace(teardownLeadPrefixRe.ReplaceAllString(s, "")), ".!:; ")
	if failedServicesUnstructuredRe.MatchString(s) {
		return true
	}
	s = strings.Trim(strings.TrimSpace(teardownLevelPrefixRe.ReplaceAllString(s, "")), ".!:; ")
	return failedServicesUnstructuredRe.MatchString(s)
}

func isGenericOrTeardownMsg(msg string) bool {
	trimmed := strings.Trim(strings.TrimSpace(stripDedupSuffix(msg)), ".!:; ")
	if trimmed == "" {
		return true
	}
	return isGenericAppExitMsg(trimmed) || isPureTeardownText(trimmed) || signalReceiptMsgRe.MatchString(trimmed) || isUnstructuredFailedServices(msg)
}

func anchorInPrimaryFields(p parsedLine, anchor string) bool {
	if anchor == "" {
		return false
	}
	return strings.Contains(p.structured.err, anchor) ||
		strings.Contains(p.structured.msg, anchor) ||
		strings.Contains(p.structured.stack, anchor)
}

func substantiveCascadeTail(v string) (string, bool) {
	if isFailedServicesStackOnly(v) {
		return "", false
	}
	tail := normalizeCascadeTail(v)
	if tail == "" || cascadeGenericTailRe.MatchString(tail) || isGenericOrTeardownMsg(tail) {
		return "", false
	}
	return tail, true
}

func firstSubstantiveExtra(vals []string) string {
	for _, v := range vals {
		if _, ok := substantiveCascadeTail(v); ok {
			return v
		}
	}
	return ""
}

func isPrimaryGenericOrTeardown(p parsedLine) bool {
	if p.structured.kind == structuredNone {
		return false
	}
	errTrimmed := strings.TrimSpace(p.structured.err)
	normErr := normalizeCascadeTail(errTrimmed)
	errGeneric := isGenericOrTeardownMsg(p.structured.err) ||
		isFailedServicesStackOnly(errTrimmed) ||
		strings.EqualFold(normErr, "context canceled") ||
		strings.EqualFold(normErr, "context cancelled")
	msgGeneric := isGenericOrTeardownMsg(p.structured.msg)
	return errGeneric && msgGeneric
}

func isAppOrCascadeWrapper(p parsedLine, fields []textField, hasConcreteCause bool) (wrapper bool, cascadeCause bool, cascadeAnchor string) {
	// Hard-protected records (opaque/multi-property error objects, substantive
	// stderr, non-Go-stack traces, or non-graceful signals) are never demoted.
	if p.structured.kind != structuredNone && hasHardExtraCause(p) {
		return false, false, ""
	}
	for idx, f := range fields {
		if f.role == fieldStack || f.role == fieldExtraErr {
			continue
		}
		// Downstream dependency cascades ("failed to start X, because it depends
		// on module Y, which has failed: ...") yield to the originating standalone
		// module error, but keep rankCascadeCause when they carry a substantive
		// cause (OS/DNS or concrete detail like invalid config / x509 / timeout)
		// so they still beat bare app-exit wrappers if the log tail is truncated.
		if containsASCIIFold(f.text, "depends on ") {
			if m := cascadeDependencyRe.FindStringSubmatch(f.text); m != nil {
				tail := normalizeCascadeTail(m[1])
				hasSubstantiveTail := tail != "" && !cascadeGenericTailRe.MatchString(tail)
				anchor := ""
				if hasSubstantiveTail {
					anchor = anchorForCascadeTail(tail)
				} else {
					// Check sibling error/substantive-msg fields and extraReason so
					// a cascade in one field never loses a substantive cause in another.
					for j, other := range fields {
						if j == idx || other.role == fieldStack {
							continue
						}
						if other.role == fieldMsg && isGenericOrTeardownMsg(other.text) {
							continue
						}
						if otherTail, ok := substantiveCascadeTail(other.text); ok {
							hasSubstantiveTail = true
							anchor = anchorForCascadeTail(otherTail)
							break
						}
					}
					if !hasSubstantiveTail {
						for _, reason := range p.structured.extraReasons {
							if extraTail, ok := substantiveCascadeTail(reason); ok {
								hasSubstantiveTail = true
								anchor = anchorForCascadeTail(extraTail)
								break
							}
						}
					}
				}
				return true, hasConcreteCause || hasSubstantiveTail, anchor
			}
		}
	}
	if p.structured.kind != structuredNone && hasExtraStructuredCause(p) {
		return false, false, ""
	}
	if hasConcreteCause {
		return false, false, ""
	}
	if p.structured.kind != structuredNone {
		fullErr := strings.TrimSpace(p.structured.err)
		if isFailedServicesStackOnly(fullErr) && isGenericAppExitMsg(p.structured.msg) {
			return true, false, ""
		}
		if fullErr == "" && isUnstructuredFailedServices(p.structured.msg) {
			return true, false, ""
		}
		normErr := normalizeCascadeTail(fullErr)
		if (strings.EqualFold(normErr, "context canceled") || strings.EqualFold(normErr, "context cancelled")) && isGenericOrTeardownMsg(p.structured.msg) {
			return true, false, ""
		}
		if fullErr == "" && p.structured.msg != "" && isStandaloneExitMsg(p.structured.msg) {
			return true, false, ""
		}
		if fullErr != "" && isGenericExitBanner(fullErr) && isGenericOrTeardownMsg(p.structured.msg) {
			return true, false, ""
		}
		return false, false, ""
	}
	strippedBody := strings.TrimSpace(stripDedupSuffix(p.body))
	if isUnstructuredFailedServices(strippedBody) {
		return true, false, ""
	}
	afterLead := strings.Trim(strings.TrimSpace(teardownLeadPrefixRe.ReplaceAllString(strippedBody, "")), ".!:; ")
	if afterLead != "" && isStandaloneExitMsg(afterLead) {
		return true, false, ""
	}
	unprefixed := strings.Trim(strings.TrimSpace(teardownLevelPrefixRe.ReplaceAllString(afterLead, "")), ".!:; ")
	if unprefixed != "" && isStandaloneExitMsg(unprefixed) {
		return true, false, ""
	}
	if isGenericExitBanner(p.body) {
		return true, false, ""
	}
	return false, false, ""
}

func isGenericExitBanner(text string) bool {
	trimmed := strings.TrimSpace(stripDedupSuffix(text))
	if trimmed == "" {
		return false
	}
	rest := strings.ToLower(strings.TrimSpace(genericBannerPrefixRe.ReplaceAllString(trimmed, "")))
	rest = strings.Trim(rest, ".!:; ")
	if rest == "" {
		return false
	}
	return genericBannerBodyRe.MatchString(rest)
}

func isBareTracebackLine(p parsedLine) bool {
	if p.structured.kind != structuredNone {
		if p.structured.err != "" || p.structured.stack != "" {
			return false
		}
		return isBareTracebackHeader(p.structured.msg)
	}
	return isBareTracebackHeader(p.body)
}

func isBareTracebackHeader(line string) bool {
	const marker = "(most recent call last):"
	idx := strings.Index(line, marker)
	if idx < 0 || !strings.Contains(line[:idx], "Traceback ") {
		return false
	}
	rest := strings.TrimSpace(stripDedupSuffix(line[idx+len(marker):]))
	return rest == ""
}

func stripDedupSuffix(line string) string {
	if !strings.Contains(line, "(repeated ") {
		return line
	}
	return dedupSuffixPattern.ReplaceAllString(line, "")
}

func sanitizeForFatalCheck(s string) string {
	san := sanitizeForKeywordLevel(s)
	if strings.ContainsRune(san, '\'') && sqlQueryPattern.MatchString(san) {
		san = maskSingleQuotedSQL(san)
	}
	return san
}

func maskSingleQuotedSQL(s string) string {
	if !strings.ContainsRune(s, '\'') {
		return s
	}
	b := []byte(s)
	for i := 0; i < len(b); i++ {
		if b[i] != '\'' {
			continue
		}
		// Skip prose apostrophes immediately following an alphanumeric char (don't, can't).
		if i > 0 && isASCIIAlnum(b[i-1]) {
			continue
		}
		j := i + 1
		for j < len(b) {
			if b[j] == '\\' && j+1 < len(b) {
				j += 2
				continue
			}
			if b[j] == '\'' {
				if j+1 < len(b) && b[j+1] == '\'' {
					j += 2
					continue
				}
				break
			}
			j++
		}
		if j >= len(b) {
			break
		}
		for k := i + 1; k < j; k++ {
			b[k] = ' '
		}
		i = j
	}
	return string(b)
}

func isASCIIAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// forEachLiveSubline iterates over lines inside a text field, skipping embedded
// Python destructor teardown blocks (`Exception ignored in:`) and Python
// traceback source-code echo lines (indented line after `File "...", line N`).
func forEachLiveSubline(text string, fn func(sub string)) {
	if !strings.ContainsRune(text, '\n') {
		trimmed := strings.TrimSpace(text)
		if trimmed != "" && !matchesPythonDestructorHeader(trimmed) {
			fn(trimmed)
		}
		return
	}
	inDestructor := false
	afterFileFrame := false
	for rawSub := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(rawSub)
		if trimmed == "" {
			inDestructor = false
			afterFileFrame = false
			continue
		}
		if matchesPythonDestructorHeader(trimmed) {
			inDestructor = true
			afterFileFrame = false
			continue
		}
		if inDestructor {
			// Indented lines, traceback headers, and the destructor's final
			// exception belong to the teardown block; a non-indented non-exception
			// line exits it.
			if isBareTracebackHeader(trimmed) || isPythonFileFrame(trimmed) || hasLeadingIndent(rawSub) {
				continue
			}
			if concreteExceptionPattern.MatchString(trimmed) || standaloneExceptionClassPattern.MatchString(trimmed) {
				inDestructor = false
				continue
			}
			inDestructor = false
		}
		if isPythonFileFrame(trimmed) {
			afterFileFrame = true
			continue
		}
		if afterFileFrame {
			afterFileFrame = false
			if hasLeadingIndent(rawSub) {
				// Source code echo under a Python traceback File frame (e.g. `    raise Exception(`).
				continue
			}
		}
		fn(trimmed)
	}
}

func hasLeadingIndent(s string) bool {
	return len(s) > 0 && (s[0] == ' ' || s[0] == '\t')
}

func firstLine(s string) string {
	if line, _, ok := strings.Cut(s, "\n"); ok {
		return strings.TrimSpace(line)
	}
	return strings.TrimSpace(s)
}
