import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { describe, expect, it } from 'vitest'
import {
  associateContinuations,
  detectLevel,
  groupContinuations,
  isContinuationLine,
  normalizeLevel,
  selectLevelField,
  type LevelSource,
  type LogLevel,
} from './log-level'
import { applySearchMode } from '../components/logs/useLogSearch'

interface SharedSeverityFixture {
  cases: Array<{
    name: string
    line: string
    level: LogLevel
    source: LevelSource
  }>
}

const SHARED_SEVERITY_FIXTURE: SharedSeverityFixture = JSON.parse(
  readFileSync(fileURLToPath(new URL('../../../../pkg/ai/context/testdata/log_severity.json', import.meta.url)), 'utf8'),
)

// Lines taken from real clusters (lightly shortened), grouped by the library that wrote them.
const CASES: [string, string, LogLevel, LevelSource][] = [
  // klog — most Kubernetes controllers
  ['klog error', 'E0929 22:27:48.228549       1 controller.go:157] "re-queuing item due to error processing" err="secrets \\"capi-serving-cert-\\" is forbidden"', 'error', 'header'],
  ['klog info', 'I0929 22:27:51.404929       1 reflector.go:376] Caches populated for *v1.Gateway from k8s.io/client-go@v0.32.0/tools/cache/reflector.go:251', 'info', 'header'],
  ['klog warning', 'W0930 10:00:00.000001       1 warnings.go:70] v1 Endpoints is deprecated in v1.33+', 'warn', 'header'],
  ['klog fatal', 'F0930 10:00:00.000001       1 main.go:12] cannot start', 'error', 'header'],

  // logfmt — Argo CD, Grafana, slog text (Prometheus, Beyla), logrus
  ['logfmt level beats message words', 'time=2026-09-30T10:00:00Z level=info msg="retrying after error: connection reset"', 'info', 'structured'],
  ['two-pair logfmt', 'level=info msg="retrying after error"', 'info', 'structured'],
  ['argocd', 'time="2026-09-29T22:28:21Z" level=info msg="started call" grpc.component=server grpc.method=GetGitFiles', 'info', 'structured'],
  ['slog uppercase', 'time=2026-09-12T22:00:43.702Z level=WARN msg="can\'t fetch Kubernetes Cluster Name"', 'warn', 'structured'],
  ['prometheus warning text at INFO', 'time=2026-09-25T09:12:00.796Z level=INFO source=warnings.go:107 msg="Warning: v1 Endpoints is deprecated in v1.33+; use discovery.k8s.io/v1 EndpointSlice"', 'info', 'structured'],
  ['grafana', 'logger=dashboard-service t=2026-09-29T22:28:31.732506197Z level=info msg="No last resource version found, starting from scratch" orgID=1', 'info', 'structured'],
  ['header level before a level= pair in the message', '2026-09-30T10:00:00Z ERROR request failed level=debug', 'error', 'header'],
  ['level inside quoted message', 'msg="upstream said level=error" level=info', 'info', 'structured'],
  ['unrecognized structured level', 'level=custom_level msg="error happened"', 'unknown', 'structured'],

  // JSON — zap, controller-runtime, pino, GCP, ECS
  ['zap json', '{"level":"error","ts":"2026-09-29T22:20:12.561715963Z","msg":"Reconciler error","controller":"cluster"}', 'error', 'structured'],
  ['json info with error key', '{"level":"info","ts":"2026-09-29T20:42:20.831Z","message":"RequestCompleted HTTP/1.1 GET / 404","error":null}', 'info', 'structured'],
  ['pino numeric aligns with severity text', '{"severity":"ERROR","level":50,"time":1790720767281,"errmsg":"Authentication failed."}', 'error', 'structured'],
  ['gcp severity', '{"time":"2026-09-29T12:18:58.483192609Z","severity":"INFO","message":"[audit] retention sweep"}', 'info', 'structured'],
  ['logfmt dotted level key', 'time=2026-09-30T10:00:00Z log.level=info msg="retry after error"', 'info', 'structured'],
  ['ecs dotted key', '{"@timestamp":"2026-09-30T10:00:00Z","log.level":"warn","message":"slow"}', 'warn', 'structured'],
  ['ecs nested', '{"log":{"level":"debug"},"message":"cache miss"}', 'debug', 'structured'],
  ['empty level falls through to next field', '{"level":"","severity":"error","msg":"failed"}', 'error', 'structured'],
  ['json without level, null error', '{"msg":"ok","error":null}', 'unknown', 'none'],

  // Console encoders and Java/Python loggers — level word in the line header
  ['zap console', '2026-09-29T22:19:30.112Z\tERROR\tprovider\tkubernetes/controller.go:639\tfailed to get Service\t{"runner": "provider"}', 'error', 'header'],
  ['zap console info', '2026-09-29T22:26:08.897Z\tINFO\tinfrastructure\trunner/runner.go:100\treceived an update', 'info', 'header'],
  ['zap verbosity', '2026-09-29T22:20:31Z\tLEVEL(-2)\tReconciling JobSet\t{"controller": "jobset"}', 'debug', 'header'],
  ['zerolog console', '2026-09-25T11:58:46Z WRN Controller is running', 'warn', 'header'],
  ['zerolog console info', '2026-09-25T11:58:46Z INF Starting controllers', 'info', 'header'],
  ['log4j kafka', '[2026-09-29 22:12:42,867] INFO [SnapshotEmitter id=0] Successfully wrote snapshot (org.apache.kafka.image.publisher.SnapshotEmitter)', 'info', 'header'],
  ['java agent prefix', '[otel.javaagent 2026-09-29 22:31:56:986 +0000] [EndpointMetricCollector] INFO software.amazon.opentelemetry.EndpointCollector - Error rate 0', 'info', 'header'],
  ['python logging', 'WARNING:root:disk almost full', 'warn', 'header'],
  ['nginx error log', '2026/09/30 10:00:00 [error] 29#29: *1 connect() failed (111: Connection refused)', 'error', 'header'],
  ['nestjs with ANSI colours', '\x1b[31m[Nest] 1  - \x1b[39m09/29/2026, 10:23:14 PM \x1b[31m  ERROR\x1b[39m \x1b[38;5;3m[MongooseModule] \x1b[39m\x1b[31mUnable to connect to the database.\x1b[39m', 'error', 'header'],
  ['nestjs LOG', '[Nest] 1  - 09/29/2026, 10:23:14 PM     LOG [RoutesResolver] AppController {/}:', 'info', 'header'],

  ['clickhouse', '2026.09.29 22:30:12.093808 [ 31 ] {} <Information> KeeperTCPHandler: Receiving request for session 36 took 4421 ms', 'info', 'header'],
  ['clickhouse error', '2026.09.29 22:30:12.093808 [ 31 ] {} <Error> TCPHandler: Code: 210. DB::NetException', 'error', 'header'],
  ['cloudwatch agent', '2026-09-29T20:38:42Z I! {"caller":"k8sapiserver/k8sapiserver.go:128","msg":"collect data from K8s API Server..."}', 'info', 'header'],
  ['cloudwatch agent error', '2026-09-29T20:38:42Z E! [outputs.cloudwatchlogs] Aws error received when sending logs', 'error', 'header'],
  ['supervisord', "2026-09-29 22:33:00,972 DEBG 'nginx' stdout output:", 'debug', 'header'],
  ['envoy bracketed', '[2026-09-29 22:43:46.517][1][info][main] [source/server/server.cc:493]   request header map: 664 bytes', 'info', 'header'],

  // Unstructured text — keyword fallback
  ['exception head', 'MongoServerError: Authentication failed.', 'error', 'keyword'],
  ['node error code', 'TypeError [ERR_INVALID_ARG_TYPE]: The "path" argument must be of type string', 'error', 'keyword'],
  ['logfmt empty level falls through', 'level= severity=error msg="failed"', 'error', 'structured'],
  ['java exception head', 'java.lang.IllegalStateException: Connection pool shut down', 'error', 'keyword'],
  ['python traceback', 'Traceback (most recent call last):', 'error', 'keyword'],
  ['go panic', 'panic: runtime error: invalid memory address or nil pointer dereference', 'error', 'keyword'],
  ['plain warning', 'deprecated flag used, warning: will be removed', 'warn', 'keyword'],
  ['key names are not severities', 'GET /healthz 200 errors=0 debug=false', 'unknown', 'none'],
  ['stack trace word is not debug', 'printing stack trace for request 42', 'unknown', 'none'],
  ['access log', '10.0.0.1 - - [30/Sep/2026:10:00:00 +0000] "GET / HTTP/1.1" 200 612', 'unknown', 'none'],
]

describe('detectLevel', () => {
  it.each(CASES)('%s', (_name, line, level, source) => {
    expect(detectLevel(line)).toEqual({ level, source })
  })
})

describe('detectLevel shared Go/TS conformance fixture', () => {
  it.each(SHARED_SEVERITY_FIXTURE.cases.map(c => [c.name, c.line, c.level, c.source] as const))(
    '%s',
    (_name, line, level, source) => {
      expect(detectLevel(line)).toEqual({ level, source })
    },
  )
})

describe('normalizeLevel', () => {
  it('treats absent values as no level and unrecognized names as unknown', () => {
    expect(normalizeLevel(undefined)).toBeNull()
    expect(normalizeLevel('')).toBeNull()
    expect(normalizeLevel({ name: 'error' })).toBeNull()
    expect(normalizeLevel('custom')).toBe('unknown')
  })

  it('maps pino numbers, including as strings', () => {
    expect(normalizeLevel(60)).toBe('error')
    expect(normalizeLevel('40')).toBe('warn')
    expect(normalizeLevel(30)).toBe('info')
    expect(normalizeLevel(10)).toBe('debug')
  })
})

describe('selectLevelField', () => {
  it('returns the raw value of the field the level came from', () => {
    expect(selectLevelField({ level: '', severity: 'ERROR' })).toEqual({ raw: 'ERROR', level: 'error' })
    expect(selectLevelField({ msg: 'x' })).toBeNull()
  })
})

interface TestEntry {
  id: number
  content: string
  level: LogLevel
  levelSource: LevelSource
  pod?: string
  container: string
}

function entry(id: number, content: string, pod = 'a'): TestEntry {
  const { level, source } = detectLevel(content)
  return { id, content, level, levelSource: source, pod, container: 'app' }
}

describe('isContinuationLine', () => {
  it.each([
    ['\tat com.example.Pool.get(Pool.java:10)', true],
    ['Caused by: java.io.IOException: closed', true],
    ['\x1b[90m    at process.processTicksAndRejections (node:internal/process/task_queues:104:5)', true],
    ['}', true],
    ['});', true],
    ['goroutine 1 [running]:', true],
    ['main.main()', true],
    ['net/http.(*conn).serve(0xc000112000, {0x1a2b3c, 0x4})', true],
    ['created by net/http.(*Server).Serve in goroutine 1', true],
    ['Starting server (version 1.2)', false],
    ['GET /api/v1/pods(list)', false],
    ['I0929 22:27:51.404929       1 reflector.go:376] Caches populated', false],
  ])('%s', (line, expected) => {
    expect(isContinuationLine(line)).toBe(expected)
  })

  it('keeps a Python traceback together, closing line included', () => {
    const lines = [
      entry(0, 'Traceback (most recent call last):'),
      entry(1, '  File "/app/main.py", line 7, in <module>'),
      entry(2, 'ValueError: bad config'),
      entry(3, 'ValueError: a separate error'),
    ]
    expect(associateContinuations(lines).headOf).toEqual([0, 0, 0, 3])
  })

  it('closes a traceback with a generic exception name', () => {
    const lines = [
      entry(0, 'Traceback (most recent call last):'),
      entry(1, '  File "/app/main.py", line 1, in <module>'),
      entry(2, '    raise Exception("boom")'),
      entry(3, 'Exception: boom'),
      entry(4, 'Traceback (most recent call last):'),
      entry(5, 'KeyboardInterrupt'),
    ]
    expect(associateContinuations(lines).headOf).toEqual([0, 0, 0, 0, 4, 4])
  })

  it('keeps an indented source line with a level word inside its traceback', () => {
    const lines = [
      entry(0, 'Traceback (most recent call last):'),
      entry(1, '  File "/app/main.py", line 2, in <module>'),
      entry(2, '    ERROR = "boom"'),
      entry(3, 'ValueError: bad'),
    ]
    expect(lines[2].levelSource).toBe('header')
    expect(associateContinuations(lines).headOf).toEqual([0, 0, 0, 0])
  })

  it('keeps interleaved multiprocess and PyTorch rank tracebacks grouped per worker prefix', () => {
    const lines = [
      entry(0, '(Worker pid=1) Traceback (most recent call last):'),
      entry(1, '(Worker pid=2) INFO ready'),
      entry(2, '(Worker pid=1)   File "/app/core.py", line 704, in run'),
      entry(3, '(Worker pid=1)     self._start()'),
      entry(4, '(Worker pid=1) RuntimeError: Engine core failed'),
      entry(5, '(Worker pid=1) INFO shutting down'),
      entry(6, '[rank0]: Traceback (most recent call last):'),
      entry(7, '[rank1]: INFO step 10'),
      entry(8, '[rank0]:   File "/app/train.py", line 42, in step'),
      entry(9, '[rank0]: RuntimeError: NCCL error'),
    ]
    const { headOf, effectiveLevel } = associateContinuations(lines)
    expect(headOf).toEqual([0, 1, 0, 0, 0, 5, 6, 7, 6, 6])
    expect(effectiveLevel).toEqual(['error', 'info', 'error', 'error', 'error', 'info', 'error', 'info', 'error', 'error'])

    // ANSI-colored multiprocess prefixes also stay grouped.
    const colored = [
      entry(0, '\x1b[36m(Worker pid=1)\x1b[0m Traceback (most recent call last):'),
      entry(1, '\x1b[36m(Worker pid=1)\x1b[0m   File "/app/core.py", line 12, in run'),
      entry(2, '\x1b[36m(Worker pid=1)\x1b[0m RuntimeError: colored failure'),
    ]
    expect(associateContinuations(colored).headOf).toEqual([0, 0, 0])

    // A stale unprefixed traceback must NOT splice later indented config/JSON
    // output or lowercase words like "ok" after another record starts.
    const staleUnprefixed = [
      entry(0, 'Traceback (most recent call last):'),
      entry(1, '[worker-2] INFO active config:'),
      entry(2, '  replicas: 3'),
      entry(3, '  minReadySeconds: 20'),
      entry(4, '[worker-2] INFO ready'),
      entry(5, 'ok'),
    ]
    const staleRes = associateContinuations(staleUnprefixed)
    expect(staleRes.headOf).toEqual([0, 1, 1, 1, 4, 5])
    expect(staleRes.effectiveLevel).toEqual(['error', 'info', 'info', 'info', 'info', 'unknown'])
  })

  it('keeps a Go panic together as one error record', () => {
    const lines = [
      entry(0, 'panic: runtime error: invalid memory address or nil pointer dereference'),
      entry(1, 'goroutine 1 [running]:'),
      entry(2, 'main.main()'),
      entry(3, '\t/app/main.go:12 +0x1d'),
    ]
    expect(associateContinuations(lines).effectiveLevel).toEqual(['error', 'error', 'error', 'error'])
  })

  it('handles repeated bare empty kv tokens and malformed ANSI Go frames in linear time', () => {
    expect(detectLevel('error='.repeat(10000)).level).toBe('error')
    expect(detectLevel('error= '.repeat(10000)).level).toBe('unknown')
    expect(detectLevel('a=1 error= fatal= status=ok').level).toBe('unknown')
    const malformedGo = '\x1b[31m' + 'a.'.repeat(4000) + 'a)\x1b[0m'
    expect(associateContinuations([entry(0, 'ERROR head'), entry(1, malformedGo)]).headOf).toEqual([0, 1])
  })
})

describe('associateContinuations', () => {
  it('closes Python tracebacks on lowercase/underscore module exceptions and keeps comma-separated kwargs grouped', () => {
    for (const exc of [
      'StopIteration',
      'StopAsyncIteration',
      'NotFound',
      'foo.bar.Unavailable',
      'socket.gaierror: [Errno -2] Name or service not known',
      'grpc._channel._InactiveRpcError: <_InactiveRpcError of RPC that terminated with:',
      'socket.timeout: timed out',
      'struct.error: unpack requires a buffer of 4 bytes',
    ]) {
      const lines = [
        entry(0, 'Traceback (most recent call last):'),
        entry(1, '  File "/app/main.py", line 1'),
        entry(2, exc),
      ]
      const res = associateContinuations(lines)
      expect(res.headOf).toEqual([0, 0, 0])
      expect(res.effectiveLevel).toEqual(['error', 'error', 'error'])
    }

    const truncatedWorker = [
      entry(0, '[rank0]: Traceback (most recent call last):'),
      entry(1, '[rank1]: INFO ready'),
      entry(2, '[rank0]:   level=info ts=now msg="ready"'),
      entry(3, '[rank0]:   {"level":"info","msg":"healthy"}'),
      entry(4, '[rank0]: status: ok'),
    ]
    const truncRes = associateContinuations(truncatedWorker)
    expect(truncRes.headOf).toEqual([0, 1, 2, 3, 4])
    expect(truncRes.effectiveLevel[2]).toBe('info')

    // Indented complete structured record immediately after a File frame must
    // also start its own head rather than falling back to generic indentation.
    const afterFileStructured = [
      entry(0, 'Traceback (most recent call last):'),
      entry(1, '  File "/app/main.py", line 1'),
      entry(2, '  {"level":"info","msg":"healthy"}'),
    ]
    const afterFileRes = associateContinuations(afterFileStructured)
    expect(afterFileRes.headOf).toEqual([0, 0, 2])
    expect(afterFileRes.effectiveLevel).toEqual(['error', 'error', 'info'])

    // Indented Python source containing `level=` keyword args (including single
    // and multi-kwarg comma-separated calls) stays inside the traceback.
    const pythonLevelKwarg = [
      entry(0, 'Traceback (most recent call last):'),
      entry(1, '  File "/app/main.py", line 1, in <module>'),
      entry(2, '    logging.basicConfig(format=FMT, level=LOG_LEVEL)'),
      entry(3, '    level="INFO",'),
      entry(4, '    level="INFO", msg=description,'),
      entry(5, '  File "/l/__init__.py", line 2, in basicConfig'),
      entry(6, '    root.setLevel(level)'),
      entry(7, "ValueError: Unknown level: 'VERBOSE'"),
    ]
    const kwargRes = associateContinuations(pythonLevelKwarg)
    expect(kwargRes.headOf).toEqual([0, 0, 0, 0, 0, 0, 0, 0])
    expect(kwargRes.effectiveLevel).toEqual(['error', 'error', 'error', 'error', 'error', 'error', 'error', 'error'])

    // Outside tracebacks, indented logfmt lines with trailing `)` or empty first
    // value still start independent records instead of attaching to an earlier INFO.
    for (const logfmtLine of ['  ts=now level=error msg=connect()', '  trace= level=error msg=failed']) {
      const res = associateContinuations([entry(0, 'INFO healthy'), entry(1, logfmtLine)])
      expect(res.headOf).toEqual([0, 1])
      expect(res.effectiveLevel).toEqual(['info', 'error'])
    }

    // A truncated unprefixed traceback that already saw a `File` frame must still
    // close when a new bracketed log header (`[INFO]`, `[2026-...]`) starts, so
    // subsequent indented config lines attach to the new header, not the old trace.
    for (const nextHeader of ['[INFO] active config:', '[2026-09-29 22:12:42,867] INFO active config:']) {
      const truncated = [
        entry(0, 'Traceback (most recent call last):'),
        entry(1, '  File "/app/main.py", line 1'),
        entry(2, nextHeader),
        entry(3, '  replicas: 3'),
        entry(4, '  minReadySeconds: 20'),
      ]
      const res = associateContinuations(truncated)
      expect(res.headOf).toEqual([0, 0, 2, 2, 2])
      expect(res.effectiveLevel).toEqual(['error', 'error', 'info', 'info', 'info'])
    }

    // Re-associating already-ingested unprefixed JSON lines (including indented
    // ones that enter the structured-continuation check) must not re-run JSON.parse.
    const jsonLines = [
      entry(0, '{"level":"info","msg":"ok"}'),
      entry(1, '  {"level":"error","msg":"boom"}'),
      entry(2, '{"msg":"access log without level"}'),
    ]
    const origParse = JSON.parse
    let parseCalls = 0
    JSON.parse = ((...args: Parameters<typeof JSON.parse>) => {
      parseCalls++
      return origParse(...args)
    }) as typeof JSON.parse
    try {
      expect(associateContinuations(jsonLines).headOf).toEqual([0, 1, 2])
      expect(parseCalls).toBe(0)
    } finally {
      JSON.parse = origParse
    }
  })

  const nodeTrace = [
    entry(0, '[Nest] 1  - 09/29/2026, 10:25:37 PM   ERROR [ExceptionHandler] MongoServerError: Authentication failed.'),
    entry(1, 'MongoServerError: Authentication failed.'),
    entry(2, '    at Connection.sendCommand (/app/node_modules/mongodb/lib/cmap/connection.js:306:27)'),
    entry(3, '    at process.processTicksAndRejections (node:internal/process/task_queues:104:5)'),
    entry(4, '[Nest] 1  - 09/29/2026, 10:25:38 PM     LOG [NestApplication] Nest application successfully started'),
  ]

  it('gives stack frames the level of the line that started their record', () => {
    const { headOf, effectiveLevel } = associateContinuations(nodeTrace)
    expect(headOf).toEqual([0, 1, 1, 1, 4])
    expect(effectiveLevel).toEqual(['error', 'error', 'error', 'error', 'info'])
  })

  it('keeps a frame whose text contains a level word inside its record', () => {
    const lines = [
      entry(0, '2026-09-30 10:00:00 ERROR [main] request failed'),
      entry(1, '    at example.debug.Handler.run(Handler.java:42)'),
    ]
    expect(lines[1].levelSource).toBe('keyword')
    expect(associateContinuations(lines).effectiveLevel).toEqual(['error', 'error'])
  })

  it('does not splice interleaved pods into each other\'s traces', () => {
    const lines = [
      entry(0, 'java.lang.IllegalStateException: pool closed', 'a'),
      entry(1, 'GET /healthz 200', 'b'),
      entry(2, '\tat com.example.Pool.get(Pool.java:10)', 'a'),
      entry(3, '\tat com.example.Pool.get(Pool.java:10)', 'c'),
    ]
    const { headOf, effectiveLevel } = associateContinuations(lines)
    expect(headOf).toEqual([0, 1, 0, 3])
    expect(effectiveLevel[2]).toBe('error')
    // A continuation with no earlier line from its own source starts its own record.
    expect(effectiveLevel[3]).toBe('unknown')
  })
})

describe('groupContinuations', () => {
  const lines = [
    entry(0, 'java.lang.IllegalStateException: pool closed', 'a'),
    entry(1, 'GET /healthz 200', 'b'),
    entry(2, '\tat com.example.Pool.get(Pool.java:10)', 'a'),
    entry(3, '\tat com.example.Main.run(Main.java:5)', 'a'),
  ]
  const { headOf } = associateContinuations(lines)
  const headIdById = new Map<number, number>()
  headOf.forEach((h, i) => { if (h !== i) headIdById.set(lines[i].id, lines[h].id) })

  it('groups frames under their own pod\'s record, not the previous row', () => {
    const groups = groupContinuations(lines, headIdById)
    expect(groups.map(g => [g.head.id, g.continuations.map(c => c.id)])).toEqual([[0, [2, 3]], [1, []]])
  })

  it('leaves frames on their own rows when their record start is filtered out', () => {
    const groups = groupContinuations(lines.slice(1), headIdById)
    expect(groups.map(g => g.head.id)).toEqual([1, 2, 3])
  })

  const recordIdOf = (e: TestEntry) => headIdById.get(e.id) ?? e.id

  it('hides a whole record when its first line matches', () => {
    expect(applySearchMode(lines, [0], 'hide', recordIdOf).map(e => e.id)).toEqual([1])
  })

  it('hides a whole record when only a frame matches', () => {
    expect(applySearchMode(lines, [3], 'hide', recordIdOf).map(e => e.id)).toEqual([1])
  })

  it('shows a whole record, error line included, when only a frame matches', () => {
    expect(applySearchMode(lines, [3], 'only', recordIdOf).map(e => e.id)).toEqual([0, 2, 3])
  })
})

describe('applySearchMode', () => {
  const lines = [{ id: 0 }, { id: 1 }, { id: 2 }, { id: 3 }]
  const ids = (xs: { id: number }[]) => xs.map(x => x.id)
  it('shows everything when highlighting', () => {
    expect(ids(applySearchMode(lines, [1, 3], 'highlight'))).toEqual([0, 1, 2, 3])
  })
  it('keeps only matches', () => {
    expect(ids(applySearchMode(lines, [1, 3], 'only'))).toEqual([1, 3])
  })
  it('drops matches when hiding', () => {
    expect(ids(applySearchMode(lines, [1, 3], 'hide'))).toEqual([0, 2])
  })
})
