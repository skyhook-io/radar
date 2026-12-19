import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { formatBytes, formatCompactAge, formatCPUString, formatMemoryBytes, splitCamelCase, formatMemoryString, formatRelativeAgeTime, parseCPUToNanocores, parseMemoryToBytes, parseQuantity, parseQuantityToNumber } from './format'

describe('formatCPUString', () => {
  it('renders exact zero as zero, not a fabricated near-zero', () => {
    expect(formatCPUString('0')).toBe('0 cores')
  })

  it('preserves the sign of negative quantities (over-limit headroom)', () => {
    expect(formatCPUString('-2')).toBe('-2 cores')
    expect(formatCPUString('-500m')).toBe('-0.50 cores')
  })

  it('keeps sub-centicore positives as an honest bound', () => {
    expect(formatCPUString('5m')).toBe('<0.01 cores')
  })
})

describe('formatMemoryString', () => {
  it('preserves the sign of negative quantities', () => {
    expect(formatMemoryString('-4Gi')).toBe('-4.00 GiB')
    expect(formatMemoryString('-256Mi')).toBe('-256 MiB')
  })

  it('renders zero as zero', () => {
    expect(formatMemoryString('0')).toBe('0 B')
  })
})

describe('parseMemoryToBytes', () => {
  it('parses signed quantities instead of silently zeroing them', () => {
    expect(parseMemoryToBytes('-1Ki')).toBe(-1024)
    expect(parseMemoryToBytes('1Ki')).toBe(1024)
  })

  // Aggregate cluster memory reaches suffixes a single node never carries —
  // "1Pi" must not fall through to the bare-number fallback and read as 1 byte.
  it('parses the large suffixes an aggregate capacity can carry', () => {
    expect(parseMemoryToBytes('1Pi')).toBe(1024 ** 5)
    expect(parseMemoryToBytes('1Ei')).toBe(1024 ** 6)
    expect(parseMemoryToBytes('1P')).toBe(1000 ** 5)
    expect(parseMemoryToBytes('1E')).toBe(1000 ** 6)
  })

  // The API server keeps a quoted exponent quantity as written, and defaults a
  // request from it the same way ("1e9" limit → "500e6" request).
  it('parses decimal-exponent quantities', () => {
    expect(parseMemoryToBytes('1e9')).toBe(1e9)
    expect(parseMemoryToBytes('500e6')).toBe(5e8)
    expect(parseMemoryToBytes('1E3')).toBe(1000)
    expect(formatMemoryString('1e9')).toBe('954 MiB')
  })

  it('reads sub-unit suffixes as fractions of a byte', () => {
    expect(parseMemoryToBytes('1181116006400m')).toBeCloseTo(1181116006.4)
    expect(parseMemoryToBytes('1000000u')).toBeCloseTo(1)
    expect(parseMemoryToBytes('1000000000n')).toBeCloseTo(1)
    expect(formatMemoryString('18360985190400m')).toBe('17.1 GiB')
  })
})

describe('parseQuantityToNumber', () => {
  // The reported bug. A Quantity's canonical form collapses trailing zeros into
  // an SI suffix, so a node started with --max-pods=1000 reports "1k". Read as
  // a raw integer that is 1, and a node running 216 pods rendered as 216 / 1
  // with the usage bar pegged at 21600%.
  it('reads a pod capacity of 1000 as 1000, not 1', () => {
    expect(parseQuantityToNumber('1k')).toBe(1000)
    expect((216 / parseQuantityToNumber('1k')) * 100).toBeCloseTo(21.6)
  })

  it('only collapses zeros in groups of three, so nearby counts are unchanged', () => {
    expect(parseQuantityToNumber('2k')).toBe(2000)
    expect(parseQuantityToNumber('1020')).toBe(1020)
    expect(parseQuantityToNumber('990')).toBe(990)
    expect(parseQuantityToNumber('216')).toBe(216)
  })

  it('handles the sub-unit decimal suffixes a count can legally carry', () => {
    expect(parseQuantityToNumber('3000m')).toBe(3)
    expect(parseQuantityToNumber('1500m')).toBe(1.5)
    expect(parseQuantityToNumber('1000000u')).toBe(1)
    expect(parseQuantityToNumber('1000000000n')).toBe(1)
  })

  it('handles the whole decimal SI range', () => {
    expect(parseQuantityToNumber('5M')).toBe(5e6)
    expect(parseQuantityToNumber('5G')).toBe(5e9)
    expect(parseQuantityToNumber('5T')).toBe(5e12)
    expect(parseQuantityToNumber('5P')).toBe(5e15)
    expect(parseQuantityToNumber('5E')).toBe(5e18)
  })

  it('handles binary suffixes in powers of 1024', () => {
    expect(parseQuantityToNumber('1Ki')).toBe(1024)
    expect(parseQuantityToNumber('2Gi')).toBe(2 * 1024 ** 3)
    expect(parseQuantityToNumber('1Ei')).toBe(1024 ** 6)
  })

  // "1E3" is the exponent form (1000), while "1E" is exa. Deciding the exponent
  // first is what keeps the two apart.
  it('reads the decimal-exponent form without confusing it for exa', () => {
    expect(parseQuantityToNumber('1e3')).toBe(1000)
    expect(parseQuantityToNumber('1E3')).toBe(1000)
    expect(parseQuantityToNumber('1.5e3')).toBe(1500)
    expect(parseQuantityToNumber('1e-3')).toBe(0.001)
    expect(parseQuantityToNumber('1E')).toBe(1e18)
  })

  it('preserves the sign', () => {
    expect(parseQuantityToNumber('-1k')).toBe(-1000)
    expect(parseQuantityToNumber('+1k')).toBe(1000)
  })

  // A number this cannot read is reported as unknown so the caller can fall back,
  // rather than becoming a plausible-looking wrong number on screen.
  it('yields zero for input it cannot parse rather than guessing', () => {
    expect(parseQuantityToNumber('1z')).toBe(0)
    expect(parseQuantityToNumber('1KB')).toBe(0)
    expect(parseQuantityToNumber('abc')).toBe(0)
    expect(parseQuantityToNumber('')).toBe(0)
    expect(parseQuantityToNumber('   ')).toBe(0)
    expect(parseQuantityToNumber(null)).toBe(0)
    expect(parseQuantityToNumber(undefined)).toBe(0)
  })

  it('passes through numbers the API already decoded, and rejects non-finite ones', () => {
    expect(parseQuantityToNumber(216)).toBe(216)
    expect(parseQuantityToNumber(0)).toBe(0)
    expect(parseQuantityToNumber(Number.NaN)).toBe(0)
    expect(parseQuantityToNumber(Number.POSITIVE_INFINITY)).toBe(0)
  })
})

describe('relative ages', () => {
  const now = Date.parse('2026-10-11T12:00:00Z')
  const ago = (ms: number) => new Date(now - ms).toISOString()
  const MIN = 60_000
  const DAY = 24 * 60 * MIN

  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(now)
  })
  afterEach(() => {
    vi.useRealTimers()
  })

  it('counts days past a month instead of rounding to months or years', () => {
    expect(formatCompactAge(ago(212 * DAY))).toBe('212d')
    expect(formatCompactAge(ago(364 * DAY))).toBe('364d')
    expect(formatRelativeAgeTime(ago(364 * DAY))).toBe('364d ago')
  })

  it('says just now for the current moment and for small clock skew', () => {
    expect(formatRelativeAgeTime(ago(0))).toBe('just now')
    expect(formatRelativeAgeTime(ago(-30_000))).toBe('just now')
    expect(formatRelativeAgeTime(ago(5 * MIN))).toBe('5m ago')
  })

  it('shows a real future time as a date, not a negative age', () => {
    const future = ago(-2 * 60 * MIN)
    expect(formatRelativeAgeTime(future)).toBe(new Date(future).toLocaleString())
  })

  it('keeps missing and unparseable input visible', () => {
    expect(formatRelativeAgeTime(undefined)).toBe('-')
    expect(formatRelativeAgeTime('', '')).toBe('')
    expect(formatRelativeAgeTime('not a time')).toBe('not a time')
  })
})

describe('parseCPUToNanocores', () => {
  it.each([
    ['', 0],
    ['2', 2_000_000_000],
    ['1.5', 1_500_000_000],
    ['.5', 500_000_000],
    ['1.', 1_000_000_000],
    ['250m', 250_000_000],
    ['98753000n', 98_753_000],
    // metrics-server's shortest exact form for the same reading
    ['98753u', 98_753_000],
    ['2k', 2_000_000_000_000],
    ['garbage', 0],
  ])('%s -> %d', (input, want) => {
    expect(parseCPUToNanocores(input)).toBe(want)
  })
})

describe('parseQuantity', () => {
  it.each([
    ['+1Gi', 1024 ** 3],
    ['.5Ki', 512],
    ['-.5', -0.5],
    ['1.e3', 1000],
    ['0', 0],
  ])('%s -> %d', (input, want) => {
    expect(parseQuantity(input)).toBe(want)
    expect(parseMemoryToBytes(input)).toBe(want)
  })

  it.each(['', 'abcMi', '.', '1.2.3', '5Xi', null, undefined])('cannot read %s', (input) => {
    expect(parseQuantity(input)).toBeNull()
    expect(parseQuantityToNumber(input)).toBe(0)
  })
})

describe('splitCamelCase', () => {
  it.each([
    ['AToB', 'A To B'],
    ['HTTPToHTTPS', 'HTTP To HTTPS'],
    ['TLSInUse', 'TLS In Use'],
    ['PLEGOnDemandRelist', 'PLEG On Demand Relist'],
    ['noVBMIByInstanceType', 'no VBMI By Instance Type'],
    ['CPUToRAM', 'CPU To RAM'],
    ['VPCId', 'VPC Id'],
    ['podIPs', 'pod IPs'],
    ['APIs', 'APIs'],
    ['APIsReady', 'APIs Ready'],
    ['PVCsReady', 'PVCs Ready'],
    ['IPv6', 'IPv6'],
    ['IPv6Address', 'IPv6 Address'],
    ['assignedIPv4', 'assigned IPv4'],
    ['ETCD', 'ETCD'],
    ['ETCDBackup', 'ETCD Backup'],
    ['PIDPressure', 'PID Pressure'],
    ['CSIDriver', 'CSI Driver'],
    ['myASN', 'my ASN'],
    ['OAuthClient', 'O Auth Client'],
    ['K8sCluster', 'K8s Cluster'],
    ['x509Cert', 'x509 Cert'],
    ['v1beta1', 'v1beta1'],
    ['préFix', 'pré Fix'],
    ['A', 'A'],
    ['XAxis', 'X Axis'],
    ['ID', 'ID'],
    ['URLs', 'URLs'],
    ['TLSIsEnabled', 'TLSIs Enabled'],
    ['hostIP', 'host IP'],
    ['hostIPs', 'host IPs'],
    ['podIP', 'pod IP'],
    ['containerID', 'container ID'],
    ['imageID', 'image ID'],
    ['podCIDRs', 'pod CIDRs'],
    ['DNSReady', 'DNS Ready'],
    ['HTTPRoute', 'HTTP Route'],
    ['observedGeneration', 'observed Generation'],
    ['DiskPressure', 'Disk Pressure'],
    ['PersistentVolumeClaim', 'Persistent Volume Claim'],
    ['ipv4Address', 'ipv4 Address'],
  ])('%s → %s', (input, out) => {
    expect(splitCamelCase(input)).toBe(out)
  })
})

describe('formatBytes', () => {
  it('keeps the largest unit for sizes beyond it', () => {
    expect(formatBytes(1024 ** 4)).toBe('1 TB')
    expect(formatBytes(1024 ** 5)).toBe('1024 TB')
    expect(formatBytes(3 * 1024 ** 6)).toBe('3145728 TB')
  })

  it('reads a sub-byte value as bytes', () => {
    expect(formatBytes(0.5)).toBe('0.5 B')
  })
})

describe('formatMemoryBytes', () => {
  it('moves up a unit when rounding would reach 1024', () => {
    expect(formatMemoryBytes(1073700000)).toBe('1.00 GiB')
    expect(formatMemoryBytes(1048500)).toBe('1 MiB')
  })
  it('keeps values that round below 1024 in the smaller unit', () => {
    expect(formatMemoryBytes(1023 * 1024 * 1024)).toBe('1023 MiB')
    expect(formatMemoryBytes(256 * 1024 * 1024)).toBe('256 MiB')
    expect(formatMemoryBytes(1536 * 1024 * 1024)).toBe('1.50 GiB')
  })
})
