# Turns the filled DCGM expositions into SYNTHETIC OpenMetrics history for
# `promtool tsdb create-blocks-from openmetrics`: one sample a minute from
# `start` to `end` (Unix seconds, whole minutes) for every series whose Pod has
# a profile. Run by scripts/gpu-metrics-demo.sh; see its README.
#
#   awk -v start=S -v end=E -v profiles="pod=profile ..." -v instance=HOST:PORT \
#     -f backfill.awk job=dcgm-v4 v4.prom job=dcgm-legacy legacy.prom ...
#
# Profiles shape only compute metrics (GR_ENGINE*, GPU_UTIL*); framebuffer
# readings keep the live value. Values are a function of the minute, so a rerun
# writes the same samples where the windows overlap (bursty excepted).
#   steady  the live value all day
#   busy    the live value, -0..10%
#   quiet   the live value, +0..1 point, and a 4-minute burst to 30% every 4h:
#           about 1.7% of the day, so the time-weighted p95 stays under 5%
#   bursty  quiet, except a 2-hour stretch at 65% from 5h to 3h before `end`:
#           8% of the day, so the p95 is 65% although the GPU is quiet now
BEGIN {
  n = split(profiles, kv, " ")
  for (i = 1; i <= n; i++) { split(kv[i], p, "="); profile[p[1]] = p[2] }
}

/^#/ || NF == 0 { next }

{
  lb = index($0, "{"); rb = length($0)
  while (substr($0, rb, 1) != "}") rb--
  name = substr($0, 1, lb - 1)
  labels = substr($0, lb + 1, rb - lb - 1)
  split(substr($0, rb + 1), rest, " ")
  if (3 in rest) next  # explicitly timestamped (the stale GPU): never backfilled
  if (!match(labels, /(^|,)pod="[^"]*"/)) next
  pod = substr(labels, RSTART, RLENGTH); sub(/^,?pod="/, "", pod); sub(/"$/, "", pod)
  if (!(pod in profile)) next
  if (!(name in seen)) { seen[name] = 1; families[++nf] = name }
  k = ++count[name]
  series[name, k] = labels ",job=\"" job "\",instance=\"" instance "\""
  live[name, k] = rest[1]
  prof[name, k] = profile[pod]
}

function value(name, p, v, t,   m, full) {
  if (name !~ /GR_ENGINE|GPU_UTIL/ || p == "steady") return v
  m = int(t / 60)
  full = (name ~ /_RATIO$|_ACTIVE$/) ? 1 : 100
  if (p == "busy") return sprintf("%.4f", v * (1 - (m % 11) / 100))
  if (p == "bursty" && t >= end - 5 * 3600 && t < end - 3 * 3600) return 0.65 * full
  if (m % 240 < 4) return 0.30 * full
  return sprintf("%.4f", v + (m % 3) * 0.005 * full)
}

END {
  for (f = 1; f <= nf; f++) {
    name = families[f]
    print "# TYPE " name " gauge"
    for (k = 1; k <= count[name]; k++)
      for (t = start; t <= end; t += 60)
        printf "%s{%s} %s %d\n", name, series[name, k], value(name, prof[name, k], live[name, k], t), t
  }
  print "# EOF"
}
