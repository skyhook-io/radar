import { LEVEL_FIELD_KEYS, LOGFMT_LEVEL_KEYS, LOGFMT_PAIR_RE, maskQuotedSpans, stripAnsi } from './log-format'
import type { LogEntry } from '../components/logs/useLogBuffer'

export type LogLevel = 'error' | 'warn' | 'info' | 'debug' | 'unknown'

/**
 * Where a line's level came from. `structured` and `header` are the line
 * stating its own severity; `keyword` is a guess from words in the message, so
 * it must not override a line's membership in a stack trace or a structured
 * field that says otherwise.
 */
export type LevelSource = 'structured' | 'header' | 'keyword' | 'none'

export interface DetectedLevel {
  level: LogLevel
  source: LevelSource
}

const ERROR_NAMES = new Set(['error', 'err', 'eror', 'fatal', 'ftl', 'panic', 'pnc', 'dpanic', 'critical', 'crit', 'alert', 'emerg', 'emergency', 'severe'])
const WARN_NAMES = new Set(['warn', 'warning', 'wrn'])
const INFO_NAMES = new Set(['info', 'inf', 'information', 'notice', 'log'])
const DEBUG_NAMES = new Set(['debug', 'dbg', 'debg', 'trace', 'trc', 'verbose', 'fine', 'finer', 'finest'])

function levelFromNumber(n: number): LogLevel | null {
  // Ignore syslog/GELF 0..7 (inverted scale), Monolog 100..600 (which ships
  // level_name alongside level), and non-finite values.
  // Pino/bunyan: 10 trace, 20 debug, 30 info, 40 warn, 50 error, 60 fatal.
  if (!Number.isFinite(n) || n < 10 || n >= 100) return null
  if (n >= 50) return 'error'
  if (n >= 40) return 'warn'
  if (n >= 30) return 'info'
  return 'debug'
}

function isNumericLevelRaw(raw: unknown): boolean {
  if (typeof raw === 'number') return true
  if (typeof raw === 'string') return /^\d+$/.test(raw.trim())
  return false
}

/**
 * Map a raw level value to a LogLevel. Returns null when the value carries no
 * level at all (missing, empty, non-scalar) so callers can fall through to the
 * next source; a present but unrecognized name is `unknown`.
 */
export function normalizeLevel(raw: unknown): LogLevel | null {
  if (typeof raw === 'number') return levelFromNumber(raw)
  if (typeof raw !== 'string') return null
  const v = raw.trim().toLowerCase()
  if (!v) return null
  if (/^\d+$/.test(v)) return levelFromNumber(Number(v))
  if (ERROR_NAMES.has(v)) return 'error'
  if (WARN_NAMES.has(v)) return 'warn'
  if (INFO_NAMES.has(v)) return 'info'
  if (DEBUG_NAMES.has(v)) return 'debug'
  // zap/logr verbosity levels render as LEVEL(-2)
  if (/^level\(-\d+\)$/.test(v)) return 'debug'
  return 'unknown'
}

// PostgreSQL writes every DEBUGn severity as DEBUG.
const POSTGRES_SEVERITIES: Record<string, LogLevel> = {
  DEBUG: 'debug', LOG: 'info', INFO: 'info', NOTICE: 'info', WARNING: 'warn', ERROR: 'error', FATAL: 'error', PANIC: 'error',
}

export function selectPostgresRecord(obj: Record<string, unknown>): { record: Record<string, unknown>; raw: string; level: LogLevel } | null {
  const record = obj.record
  if (obj.logger !== 'postgres' || obj.msg !== 'record' || !record || typeof record !== 'object' || Array.isArray(record)) return null
  const fields = record as Record<string, unknown>
  const raw = fields.error_severity
  const level = typeof raw === 'string' ? POSTGRES_SEVERITIES[raw.trim().toUpperCase()] : undefined
  return typeof raw === 'string' && level ? { record: fields, raw, level } : null
}

/**
 * Pick the level field of a structured record. Shared by detection and the
 * structured-line badge so the badge text and the line's resolved level always
 * come from the same field.
 */
export function selectLevelField(obj: Record<string, unknown>): { raw: unknown; level: LogLevel } | null {
  // CloudNativePG wraps each PostgreSQL line in an instance-manager record
  // whose own level is usually info; the database's severity is nested.
  const pgRecord = selectPostgresRecord(obj)
  if (pgRecord) return { raw: pgRecord.raw, level: pgRecord.level }
  const log = obj.log
  const nestedRaw = log && typeof log === 'object' && !Array.isArray(log)
    ? (log as Record<string, unknown>).level
    : undefined

  // Prefer an explicit recognized textual severity name over a numeric level
  // when both exist (e.g. Python `{"level":40,"levelname":"ERROR"}` or
  // `{"severity":17,"severityText":"ERROR"}`).
  let fallback: { raw: unknown; level: LogLevel } | null = null
  for (const key of LEVEL_FIELD_KEYS) {
    const raw = obj[key]
    const level = normalizeLevel(raw)
    if (!level) continue
    if (!isNumericLevelRaw(raw) && level !== 'unknown') return { raw, level }
    if (!fallback) fallback = { raw, level }
  }
  if (nestedRaw !== undefined) {
    const level = normalizeLevel(nestedRaw)
    if (level) {
      if (!isNumericLevelRaw(nestedRaw) && level !== 'unknown') return { raw: nestedRaw, level }
      if (!fallback) fallback = { raw: nestedRaw, level }
    }
  }
  return fallback
}

// Uses shared LOGFMT_PAIR_RE and LOGFMT_LEVEL_KEYS from log-format.ts so
// severity detection and structured logfmt rendering tokenize identical pairs.
const LOGFMT_LEVEL_HINT = /(?:^|\s)(?:level|level_name|lvl|severity|levelname|severityText|log\.level)=/

interface PlacedLevel {
  level: LogLevel
  /** Where in the line the level marker starts */
  at: number
}

function trimTrailingPunctuation(s: string): string {
  let end = s.length
  while (end > 0 && (s[end - 1] === ',' || s[end - 1] === ';')) end--
  return end === s.length ? s : s.slice(0, end)
}

function logfmtLevel(line: string, maskedLine: string): PlacedLevel | null {
  if (!LOGFMT_LEVEL_HINT.test(maskedLine)) return null
  const re = new RegExp(LOGFMT_PAIR_RE.source, 'g')
  const fields = new Map<string, { value: string; at: number }>()
  let match: RegExpExecArray | null
  while ((match = re.exec(line)) !== null) {
    const keyOffset = match[0].startsWith(match[1]) ? match.index : match.index + 1
    // Reject pairs whose key sits inside a masked quoted span.
    if (maskedLine[keyOffset] !== line[keyOffset]) continue
    if (!LOGFMT_LEVEL_KEYS.has(match[1]) || fields.has(match[1])) continue
    let value = match[2]
    if (value.length >= 2 && ((value.startsWith('"') && value.endsWith('"')) || (value.startsWith('\'') && value.endsWith('\'')))) {
      value = value.slice(1, -1)
    } else {
      value = trimTrailingPunctuation(value)
    }
    fields.set(match[1], { value, at: match.index })
  }
  if (fields.size === 0) return null
  // Mirror selectLevelField: same key priority, preferring recognized textual
  // severity over numeric or unknown fallback, with first occurrence winning
  // per duplicate key (Go slog emits the logger's own level first).
  let fallback: PlacedLevel | null = null
  for (const key of LEVEL_FIELD_KEYS) {
    const field = fields.get(key)
    if (!field) continue
    const level = normalizeLevel(field.value)
    if (!level) continue
    if (!isNumericLevelRaw(field.value) && level !== 'unknown') {
      return { level, at: field.at }
    }
    if (!fallback) fallback = { level, at: field.at }
  }
  return fallback
}

// Outer kubelet/application timestamps that may precede structured JSON, klog,
// or header tokens (matches pkg/ai/context/logs.go's normalizeLogLine).
const LEADING_TIMESTAMP_RE = /^(?:(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d+)?(Z|[+-]\d{2}:\d{2})|\[(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d+)?(Z|[+-]\d{2}:\d{2})\]|(\d{4})\/(\d{2})\/(\d{2}) (\d{2}):(\d{2}):(\d{2})) ([^\n]*)$/

function isValidCalendarTimestamp(
  year: number, month: number, day: number,
  hour: number, minute: number, second: number,
  tz?: string,
): boolean {
  if (month < 1 || month > 12 || day < 1 || day > 31 || hour > 23 || minute > 59 || second > 59) return false
  if (tz && tz !== 'Z') {
    const tzH = Number(tz.slice(1, 3))
    const tzM = Number(tz.slice(4, 6))
    if (tzH > 23 || tzM > 59) return false
  }
  const dt = new Date(0)
  dt.setUTCFullYear(year, month - 1, day)
  dt.setUTCHours(hour, minute, second, 0)
  return dt.getUTCFullYear() === year && dt.getUTCMonth() === month - 1 && dt.getUTCDate() === day
}

function stripUpToTwoTimestamps(rawTrimmed: string): string {
  let cur = rawTrimmed
  for (let i = 0; i < 2; i++) {
    const m = LEADING_TIMESTAMP_RE.exec(cur)
    if (!m) break
    const isRFC = Boolean(m[1])
    const isBracket = Boolean(m[8])
    const base = isRFC ? 1 : isBracket ? 8 : 15
    const tz = isRFC ? m[7] : isBracket ? m[14] : undefined
    if (!isValidCalendarTimestamp(
      Number(m[base]), Number(m[base + 1]), Number(m[base + 2]),
      Number(m[base + 3]), Number(m[base + 4]), Number(m[base + 5]),
      tz,
    )) {
      break
    }
    const next = m[21].trim()
    if (!next) break
    cur = next
  }
  return cur
}

// klog: Lmmdd hh:mm:ss.uuuuuu threadid file:line]
const KLOG_RE = /^([IWEF])\d{4} \d{2}:\d{2}:\d{2}\.\d+\s/
const KLOG_LEVELS: Record<string, LogLevel> = { I: 'info', W: 'warn', E: 'error', F: 'error' }

// A standalone uppercase level word near the start of the line: zap and
// zerolog console output, logback/log4j, Python logging, NestJS. The window
// covers prefixes such as timestamps, thread names and agent tags. Bare `LOG`
// mid-sentence is excluded so prose like "cannot open LOG file" is not treated
// as an INFO header; Postgres `LOG:` and NestJS padded `  LOG ` match LOG_HEADER_RE.
const HEADER_WINDOW = 100
const HEADER_TOKEN_RE = /(?:^|[\s[<|(])(TRACE|TRC|DEBUG|DBG|DEBG|VERBOSE|INFO|INF|NOTICE|WARN|WARNING|WRN|ERROR|ERR|FATAL|FTL|PANIC|PNC|DPANIC|CRITICAL|CRIT|SEVERE|LEVEL\(-\d+\))(?=$|[\s\]>|:)])/
const LOG_HEADER_RE = /(?:^LOG(?:$|\s|:)|\sLOG:\s{2}|\]\s+LOG:\s|\]\s+LOG\s|\s{2,}LOG\s|\[Nest\]\s+\d+\s+-\s+[^A-Za-z\n]*?(?:[AP]M\s+)?LOG\s)/
// `[error]` (nginx, envoy), `<Information>` (ClickHouse). Unquoted logfmt values
// like `msg=[log]` are masked out of `head` by maskNonLevelLogfmtValues before
// header scanning, so bare brackets keep working after delimiters like `main:[info]`.
const BRACKETED_TOKEN_RE = /(?:\[(trace|debug|information|info|log|notice|warning|warn|error|critical|crit|alert|emerg|fatal)\]|<(trace|debug|information|info|log|notice|warning|warn|error|critical|crit|alert|emerg|fatal)>)/i
// Tab-delimited lowercase level columns (e.g. Istio/Envoy `<ts>\tinfo\t...`).
const TAB_LOWER_HEADER_RE = /\t(trace|debug|info|warn|warning|error|fatal|critical)\t/
// telegraf and the CloudWatch agent: `<timestamp> E! message` or `E! message` (post-timestamp strip)
const BANG_PREFIX_RE = /^(?:\S+\s)?([DIWE])!\s/
const BANG_LEVELS: Record<string, LogLevel> = { D: 'debug', I: 'info', W: 'warn', E: 'error' }
// npm CLI error prefix at start of line (after optional timestamp): `npm ERR! ...`
const NPM_ERR_HEADER_RE = /^npm ERR!(?:\s|$)/
// Concrete panic/exception/severity head preceding a spurious uppercase prose token
// or trailing logfmt pair (e.g. `panic: failed to open LOG file`, `Error: invalid log level: INFO`).
// Anchored away from `-`, `.`, `/`, `=` and requiring whitespace/EOL after `:` so
// host:port (`svc-error:8080`), image:tag (`app-warn:v1`), and logfmt values (`msg=Error:`)
// never override explicit logger levels.
const LEADING_CRASH_CI_RE = /(?:^|[\s[|(])(?:panic:(?:\s|$)|panicked at\b|error:(?:\s|$)|fatal(?:\s+error)?:(?:\s|$)|warn(?:ing)?:(?:\s|$))/i
const LEADING_EXCEPTION_HEAD_RE = /(?:^|[\s.$|(])(?:Exception(?:\s+in\b|:(?:\s|$))|Error\s*\[[A-Z0-9_-]+\]:(?:\s|$)|[A-Z][A-Za-z0-9_]*(?:Error|Exception)(?:\s*\[[\w-]+\])?:(?:\s|$))/

// Mask unquoted non-level logfmt pair values (`msg=[INFO]`, `msg=Error:`,
// `msg=java.lang.IllegalStateException:`) in the header window with spaces of
// the same length so header and crash-head scans never mistake logfmt field
// values for independent logger headers while preserving exact offsets.
function maskNonLevelLogfmtValues(body: string, maskedBody: string): string {
  if (!maskedBody.includes('=')) return maskedBody.slice(0, HEADER_WINDOW)
  const re = new RegExp(LOGFMT_PAIR_RE.source, 'g')
  const parts: string[] = []
  let copied = 0
  let match: RegExpExecArray | null
  while ((match = re.exec(body)) !== null) {
    if (match.index >= HEADER_WINDOW) break
    const key = match[1]
    const keyOffset = match[0].startsWith(key) ? match.index : match.index + 1
    if (maskedBody[keyOffset] !== body[keyOffset] || LOGFMT_LEVEL_KEYS.has(key)) continue
    const valStart = keyOffset + key.length + 1
    const valEnd = Math.min(match.index + match[0].length, HEADER_WINDOW)
    if (valEnd > valStart) {
      parts.push(maskedBody.slice(copied, valStart), ' '.repeat(valEnd - valStart))
      copied = valEnd
    }
  }
  if (copied === 0) return maskedBody.slice(0, HEADER_WINDOW)
  if (copied < HEADER_WINDOW) parts.push(maskedBody.slice(copied, HEADER_WINDOW))
  return parts.join('')
}

function findCrashHeadStart(head: string): number {
  const ci = LEADING_CRASH_CI_RE.exec(head)
  const exc = LEADING_EXCEPTION_HEAD_RE.exec(head)
  if (ci && exc) return Math.min(ci.index, exc.index)
  if (ci) return ci.index
  if (exc) return exc.index
  return -1
}

function headerLevel(body: string, head: string, crashHeadStart: number): PlacedLevel | null {
  const klog = KLOG_RE.exec(body)
  if (klog) return { level: KLOG_LEVELS[klog[1]], at: 0 }
  const bang = BANG_PREFIX_RE.exec(body)
  if (bang) return { level: BANG_LEVELS[bang[1]], at: 0 }
  if (NPM_ERR_HEADER_RE.test(body)) return { level: 'error', at: 0 }

  let best: PlacedLevel | null = null
  const consider = (rawToken: string | undefined, at: number) => {
    if (!rawToken) return
    if (crashHeadStart >= 0 && at > crashHeadStart) return
    if (best && at >= best.at) return
    const lvl = normalizeLevel(rawToken)
    if (lvl) best = { level: lvl, at }
  }

  const token = HEADER_TOKEN_RE.exec(head)
  if (token) consider(token[1], token.index)
  const logHdr = LOG_HEADER_RE.exec(head)
  if (logHdr) consider('LOG', logHdr.index)
  const bracketed = BRACKETED_TOKEN_RE.exec(head)
  if (bracketed) consider(bracketed[1] ?? bracketed[2], bracketed.index)
  const tabLower = TAB_LOWER_HEADER_RE.exec(head)
  if (tabLower) consider(tabLower[1], tabLower.index)
  return best
}

// Keyword-level sanitization (covered by pkg/ai/context/testdata/log_severity.json).
const PROMETHEUS_ZERO_METRIC_RE = /^[a-zA-Z_:][a-zA-Z0-9_:]*\{[^\n}]*\}\s+0(?:\.0+)?(?:\s|$)/
const JSON_EMPTY_LEVEL_FIELD_RE = /"(?:error|fatal|panic|critical|crit|exception|warn|warning|debug|info)"\s*:\s*(?:null|false|0|""|\[\]|\{\})\s*[,}]/gi
const JSON_PANIC_BOOL_TRUE_RE = /"panic"\s*:\s*true\s*[,}]/gi
const QUERY_PARAM_LEVEL_RE = /[?&](?:error|fatal|panic|critical|crit|exception|warn|warning|debug|info)=[^\s"'&;)\]}]*/gi
const KV_BARE_EMPTY_KEY_RE = /(?:^|[\s,;([{])(?:error|fatal|panic|critical|crit|exception|warn|warning|debug|info)=/gi
const KV_EMPTY_VAL_RE = /\b(?:error|fatal|panic|critical|crit|exception|warn|warning|debug|info)\s*=\s*(?:""|''|"(?:0(?:\.0+)?%?|false|null|nil|none|<nil>|-|\[\]|\{\}|ok|n\/a)"|'(?:0(?:\.0+)?%?|false|null|nil|none|<nil>|-|\[\]|\{\}|ok|n\/a)'|0(?:\.0+)?%?|false|null|nil|none|<nil>|-|\[\]|\{\}|ok|n\/a)(?:$|\s|[,;)\]}])/gi
const GO_NIL_FIELD_RE = /\b[A-Za-z_]\w*:<nil>(?=$|\s|[,;)\]}])/g
const KV_FLAG_OR_THRESHOLD_RE = /(?:\b(?:panic|debug|info)\s*=\s*(?:true|1)|\b(?:critical|crit|warn|warning)\s*=\s*\d+(?:\.\d+)?%?|\berror\s*=\s*0(?:\.\d+)?%)(?:$|\s|[,;)\]}])/gi
const BENIGN_NON_FATAL_RE = /\bnon-fatal\b|\bfatal:\s*0(?:$|[\s,;)\]}])/gi
const BENIGN_ZERO_CRITICAL_RE = /\b0\s+critical\b|\b0\s+(?:fatal|FATAL)(?:$|[,;)\]}])/g

function isAsciiLetter(code: number): boolean {
  return (code >= 65 && code <= 90) || (code >= 97 && code <= 122)
}

function isAsciiKeyChar(code: number): boolean {
  return isAsciiLetter(code) || (code >= 48 && code <= 57) || code === 95 || code === 46 || code === 45
}

function stripBareEmptyKVs(s: string): string {
  // Single-pass O(n) scan: strips bare empty key=value pairs (`error=`,
  // `error=,`, `error= next_key=val`) without re-scanning from index 0.
  const re = KV_BARE_EMPTY_KEY_RE
  re.lastIndex = 0
  const parts: string[] = []
  let copied = 0
  let m: RegExpExecArray | null
  while ((m = re.exec(s)) !== null) {
    const matchStart = m.index
    const eqEnd = matchStart + m[0].length
    let keyStart = matchStart
    if (!isAsciiLetter(s.charCodeAt(keyStart))) {
      keyStart++
    }
    let k = eqEnd
    while (k < s.length && (s[k] === ' ' || s[k] === '\t')) k++
    let isEmpty = false
    const ch = k < s.length ? s[k] : ''
    if (k === s.length || ch === ',' || ch === ';' || ch === ')' || ch === ']' || ch === '}') {
      isEmpty = true
    } else if (k > eqEnd && (isAsciiLetter(s.charCodeAt(k)) || ch === '_')) {
      let j = k + 1
      while (j < s.length && isAsciiKeyChar(s.charCodeAt(j))) j++
      if (j < s.length && s[j] === '=') {
        isEmpty = true
      }
    }
    if (isEmpty) {
      parts.push(s.slice(copied, keyStart), ' ')
      copied = eqEnd
      re.lastIndex = k > eqEnd ? k - 1 : k
    } else {
      re.lastIndex = Math.max(eqEnd, k)
    }
  }
  if (copied === 0) return s
  parts.push(s.slice(copied))
  return parts.join('')
}

function sanitizeForKeywordLevel(text: string): string {
  const s = stripBareEmptyKVs(
    text
      .replace(PROMETHEUS_ZERO_METRIC_RE, ' ')
      .replace(JSON_EMPTY_LEVEL_FIELD_RE, ' ')
      .replace(JSON_PANIC_BOOL_TRUE_RE, ' ')
      .replace(QUERY_PARAM_LEVEL_RE, ' '),
  )
  return s
    .replace(KV_EMPTY_VAL_RE, ' ')
    .replace(GO_NIL_FIELD_RE, ' ')
    .replace(KV_FLAG_OR_THRESHOLD_RE, ' ')
    .replace(BENIGN_NON_FATAL_RE, ' ')
    .replace(BENIGN_ZERO_CRITICAL_RE, ' ')
}

const SIGNAL_DEATH_RE = /(?:^|[^/\w])SIG(?:SEGV|ABRT|BUS|ILL|FPE)\b/i
const SIGNAL_HANDLER_REG_RE = /\b(?:signal\s+handlers?|SIG(?:SEGV|ABRT|BUS|ILL|FPE)\s+handlers?|register(?:ed|ing)?|install(?:ed|ing)?|altstack|ignori?ng|mask(?:ed|ing)?)\b/i

const KEYWORD_FATAL_CI_RE = /\bpanic:|\bpanicked at\b|\bsegmentation fault\b|\b(?:fatal|critical)\b/i
const KEYWORD_FATAL_EXCEPTION_RE = /\bException(?:\s+in\b|:)|\bError\s*\[[A-Z0-9_-]+\]:|\b[A-Z][A-Za-z0-9_]*(?:Error|Exception)(?:\s*\[[\w-]+\])?[:)]|\bCaused by:\s*\S/
const STANDALONE_EXCEPTION_CLASS_RE = /^(?:[\w$]+\.)*[A-Z][A-Za-z0-9_$]*(?:Error|Exception)(?:\s*\[[\w-]+\])?$/
const KEYWORD_ERROR_RE = /\b(?:error|crit|exception)\b|\bpanic(?:\s*$|[^\w.=\s(]|\s+[^\s=])|\bTraceback\b|\bnpm ERR!|\b(?:address already in use|no space left on device|cannot allocate memory|read-only file system|command not found|executable file not found|out of memory)\b|(?:^|[\s:(\[])oom-kill(?:ed)?(?:$|[\s:)\],;.])/i
const KEYWORD_WARN_RE = /\b(?:warn|warning)\b/i
const KEYWORD_DEBUG_RE = /\bdebug\b/i
const KEYWORD_INFO_RE = /\binfo\b/i

// Matches bare or multiprocess-prefixed Python traceback headers, e.g.
// `Traceback (most recent call last):`, `(EngineCore pid=123) Traceback (most recent call last):`,
// or PyTorch DDP `[rank0]: Traceback (most recent call last):`.
const PYTHON_TRACEBACK_HEAD_RE = /^((?:\([^)\n]+\)|\[[^\]\n]+\]):? )?Traceback \(most recent call last\):$/
// Leading single-space-delimited multiprocess prefix, preserving any indentation that follows.
const PROCESS_PREFIX_RE = /^((?:\([^)\n]+\)|\[[^\]\n]+\]):? )/
// The unindented line that ends a Python traceback: either a module-qualified
// exception class (`socket.gaierror: ...`, `grpc._channel._InactiveRpcError:`,
// `foo.bar.Unavailable`) or a bare capitalized/underscore-capitalized class
// (`ValueError: bad`, `StopIteration`, `KeyboardInterrupt`). Rejects lowercase
// bare words (`ok`) and YAML/property keys (`status: ok`, `replicas: 3`).
const PYTHON_EXCEPTION_LINE_RE = /^(?:[A-Za-z_][\w.]*\.[A-Za-z_]\w*|_*[A-Z][A-Za-z0-9_]*)(?::\s*(?:\S|$)|$)/

function keywordLevel(body: string): LogLevel | null {
  const sanitized = sanitizeForKeywordLevel(body)
  if (
    KEYWORD_FATAL_CI_RE.test(sanitized) ||
    (SIGNAL_DEATH_RE.test(sanitized) && !SIGNAL_HANDLER_REG_RE.test(sanitized)) ||
    KEYWORD_FATAL_EXCEPTION_RE.test(sanitized) ||
    STANDALONE_EXCEPTION_CLASS_RE.test(body.trim())
  ) {
    return 'error'
  }
  if (KEYWORD_ERROR_RE.test(sanitized)) return 'error'
  if (KEYWORD_WARN_RE.test(sanitized)) return 'warn'
  if (KEYWORD_DEBUG_RE.test(sanitized)) return 'debug'
  if (KEYWORD_INFO_RE.test(sanitized)) return 'info'
  return null
}

/**
 * Resolve a log line's severity. Sources are tried from most to least
 * authoritative, and the first that yields a level wins: a structured field,
 * then a header the logging library wrote, then words in the message.
 * Verified against the shared fixture pkg/ai/context/testdata/log_severity.json.
 */
export function detectLevel(content: string): DetectedLevel {
  const line = content.includes('\x1b') ? stripAnsi(content) : content
  const rawTrimmed = line.trim()
  if (!rawTrimmed) return { level: 'unknown', source: 'none' }
  const body = stripUpToTwoTimestamps(rawTrimmed)
  if (!body) return { level: 'unknown', source: 'none' }

  if (body[0] === '{' && body[body.length - 1] === '}') {
    try {
      const obj = JSON.parse(body)
      if (obj && typeof obj === 'object' && !Array.isArray(obj)) {
        const selected = selectLevelField(obj as Record<string, unknown>)
        if (selected) return { level: selected.level, source: 'structured' }
      }
    } catch {}
  }

  const maskedBody = maskQuotedSpans(body)
  const head = maskNonLevelLogfmtValues(body, maskedBody)
  const crashHeadStart = findCrashHeadStart(head)

  // A console line can carry key=value pairs in its message, so between a
  // header level word and a `level=` pair the one written first is the
  // line's own.
  const fromHeader = headerLevel(body, head, crashHeadStart)
  let fromLogfmt = body[0] === '{' ? null : logfmtLevel(body, maskedBody)
  if (fromLogfmt && crashHeadStart >= 0 && fromLogfmt.at > crashHeadStart) {
    fromLogfmt = null
  }
  if (fromLogfmt && (!fromHeader || fromLogfmt.at <= fromHeader.at)) return { level: fromLogfmt.level, source: 'structured' }
  if (fromHeader) return { level: fromHeader.level, source: 'header' }

  const fromKeyword = keywordLevel(body)
  if (fromKeyword) return { level: fromKeyword, source: 'keyword' }

  return { level: 'unknown', source: 'none' }
}

export function detectLogLevel(content: string): LogLevel {
  return detectLevel(content).level
}

const LEADING_ANSI_RE = /^(?:\x1b\[[0-9;]*m)+/

// `goroutine 1 [running]:`, `created by net/http.(*Server).Serve in goroutine 1`
const GO_PANIC_HEADER_RE = /^(?:goroutine \d+ \[[^\]]*\]:$|created by \S+)/
// `main.main`, `net/http.(*conn).serve` (no dot after final dot -> strictly O(n))
const GO_PANIC_FUNC_NAME_RE = /^[\w./*()[\]-]+\.[\w*[\]-]+$/

function looksLikeGoPanicFunction(content: string): boolean {
  if (!content.endsWith(')')) return false
  let depth = 0
  let argOpen = -1
  for (let i = content.length - 1; i >= 0; i--) {
    const ch = content[i]
    if (ch === ')') depth++
    else if (ch === '(') {
      depth--
      if (depth === 0) {
        argOpen = i
        break
      }
    }
  }
  if (argOpen <= 0) return false
  const fn = content.slice(0, argOpen)
  return !fn.includes(' ') && GO_PANIC_FUNC_NAME_RE.test(fn)
}

/**
 * Lines that continue the previous line's record rather than starting a new
 * one: stack frames and wrapped detail, which almost always start indented.
 */
export function isContinuationLine(raw: string): boolean {
  return isIndented(raw) || looksLikeUnindentedFrame(raw)
}

// Java `\tat com.foo.Bar`, Go `\tpackage.func`, Node `    at func`, Python `  File "..."`.
function isIndented(raw: string): boolean {
  // Colored output (Node's inspector) can put an escape code ahead of the indentation.
  const content = raw.charCodeAt(0) === 0x1b ? raw.replace(LEADING_ANSI_RE, '') : raw
  return /^\s/.test(content)
}

function looksLikeUnindentedFrame(content: string): boolean {
  // Java's secondary chain markers that don't start with whitespace.
  if (/^(Caused by:|Suppressed:|\.\.\. \d+ more)/.test(content)) return true
  // The closing bracket of an object printed across lines (Node's util.inspect).
  if (/^[}\])]+[;,]?$/.test(content)) return true
  // A Go panic prints its goroutine header and function frames unindented;
  // only the file:line under each frame is indented.
  if (content.startsWith('goroutine ') || content.startsWith('created by ')) return GO_PANIC_HEADER_RE.test(content)
  return looksLikeGoPanicFunction(content)
}

interface AssociableEntry {
  content: string
  level: LogLevel
  levelSource?: LevelSource
  pod?: string
  container: string
}

export interface ContinuationAssociation {
  /** Index of the record's first line for each entry; equals the entry's own index for a head. */
  headOf: number[]
  /** The level filters should use: a continuation carries its record's level. */
  effectiveLevel: LogLevel[]
}

/**
 * Link each continuation line to the record it belongs to, per pod and
 * container, so a filter keeps or drops a stack trace together with its
 * first line and interleaved pods never splice into each other's traces.
 */
export function associateContinuations(entries: readonly AssociableEntry[]): ContinuationAssociation {
  const headOf = new Array<number>(entries.length)
  const effectiveLevel = new Array<LogLevel>(entries.length)
  const lastHeadBySource = new Map<string, number>()
  // Open Python tracebacks keyed by `(pod, container, processPrefix)` -> head index,
  // so interleaved workers (e.g. `(Worker pid=1)` / `(Worker pid=2)` or PyTorch
  // `[rank0]:` / `[rank1]:`) do not clear or splice into each other's tracebacks.
  const openTraceback = new Map<string, { head: number; seenFile: boolean }>()
  for (let i = 0; i < entries.length; i++) {
    const entry = entries[i]
    const source = `${entry.pod ?? ''}\x00${entry.container}`
    const lastHead = lastHeadBySource.get(source)
    const explicit = entry.levelSource === 'structured' || entry.levelSource === 'header'

    const cleanContent = entry.content.includes('\x1b') ? stripAnsi(entry.content) : entry.content
    const prefixMatch = PROCESS_PREFIX_RE.exec(cleanContent)
    const prefix = prefixMatch ? prefixMatch[1] : ''
    const tbKey = `${source}\x00${prefix}`
    const openTb = openTraceback.get(tbKey)
    const indentedRaw = isIndented(entry.content)

    let isStructuredRecord = false
    if (openTb !== undefined || indentedRaw) {
      const stripped = prefix ? cleanContent.slice(prefix.length) : cleanContent
      const strippedTrimmed = stripped.trim()
      const looksLikeJSON = strippedTrimmed.length >= 2 &&
        strippedTrimmed[0] === '{' &&
        strippedTrimmed[strippedTrimmed.length - 1] === '}'
      // Reuse ingestion's levelSource for unprefixed records to avoid reparsing
      // every JSON line on each buffer flush; only re-detect when prefixed or missing.
      const looksLikeStructuredJSON = looksLikeJSON && (
        (!prefix && entry.levelSource !== undefined)
          ? entry.levelSource === 'structured'
          : detectLevel(strippedTrimmed).source === 'structured'
      )
      // Require at least two space-separated logfmt pairs (allowing empty first
      // values like `trace= level=error`), and inside an open Python traceback
      // reject comma/paren-terminated Python call kwargs like `level="INFO", msg=x,`.
      const looksLikeLogfmtRecord = entry.levelSource === 'structured' &&
        entry.level !== 'unknown' &&
        !(openTb !== undefined && /[,)]$/.test(strippedTrimmed)) &&
        /^[a-zA-Z_][\w.-]*=(?:"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[^\s"',)]*)\s+[a-zA-Z_][\w.-]*=/.test(strippedTrimmed)
      isStructuredRecord = looksLikeStructuredJSON || looksLikeLogfmtRecord

      if (openTb !== undefined) {
        const isFileFrame = /^\s+File "/.test(stripped)
        const indentedFrame = isIndented(stripped) && !isStructuredRecord && (isFileFrame || openTb.seenFile)
        const closesTraceback = !explicit && !looksLikeStructuredJSON && PYTHON_EXCEPTION_LINE_RE.test(stripped)
        if (indentedFrame || closesTraceback) {
          if (isFileFrame) openTb.seenFile = true
          headOf[i] = openTb.head
          effectiveLevel[i] = effectiveLevel[openTb.head]
          if (closesTraceback) openTraceback.delete(tbKey)
          continue
        }
        openTraceback.delete(tbKey)
      }
    }

    // Indentation continues a record unless the line is itself a complete
    // structured log record (JSON/logfmt with a declared level); unindented
    // frame patterns yield to a line's own explicit level.
    const continues = !isStructuredRecord && (indentedRaw || (!explicit && looksLikeUnindentedFrame(cleanContent)))
    if (lastHead !== undefined && continues) {
      headOf[i] = lastHead
      effectiveLevel[i] = effectiveLevel[lastHead]
    } else {
      headOf[i] = i
      effectiveLevel[i] = entry.level
      lastHeadBySource.set(source, i)
      // Starting a new non-continuing head closes any stale unprefixed traceback
      // on this stream so later indented config/JSON output (e.g. after `[INFO]`
      // or `[2026-...]` headers) cannot splice into a truncated unprefixed trace,
      // while explicitly worker-prefixed tracebacks remain independent.
      openTraceback.delete(`${source}\x00`)
      const tbHead = PYTHON_TRACEBACK_HEAD_RE.exec(cleanContent.trim())
      if (tbHead) {
        openTraceback.set(`${source}\x00${tbHead[1] ?? ''}`, { head: i, seenFile: false })
      }
    }
  }
  return { headOf, effectiveLevel }
}

export interface LogGroup<T extends { id: number } = LogEntry> {
  head: T
  continuations: T[]
}

/**
 * Fold visible lines into records using `headIdById` (continuation id → id of
 * its record's first line). A line whose record start is not visible keeps
 * its own row rather than attaching to an unrelated neighbour.
 */
export function groupContinuations<T extends { id: number }>(visible: readonly T[], headIdById: ReadonlyMap<number, number>): LogGroup<T>[] {
  const groups: LogGroup<T>[] = []
  const groupByHeadId = new Map<number, LogGroup<T>>()
  for (const entry of visible) {
    const headId = headIdById.get(entry.id)
    const headGroup = headId !== undefined ? groupByHeadId.get(headId) : undefined
    if (headGroup) {
      headGroup.continuations.push(entry)
    } else {
      const group: LogGroup<T> = { head: entry, continuations: [] }
      groups.push(group)
      groupByHeadId.set(entry.id, group)
    }
  }
  return groups
}
