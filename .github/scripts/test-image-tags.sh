#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"

check() {
  local expected=$1 actual=0
  shift
  bash check-image-tag.sh "$@" >/dev/null || actual=$?
  if [[ $expected != "$actual" ]]; then
    printf 'Expected exit %s, got %s for' "$expected" "$actual"
    printf ' %q' "$@"
    echo
    exit 1
  fi
}

for tag in latest dev dev-main buildcache-dev v1.2.3 v1.2.3-rc.1 1.2.3-01; do
  check 1 feature "$tag"
done
for tag in my-feature _test 1.22.0.1 01.22.0 1.2.3patch; do
  check 0 feature "$tag"
done
for tag in 0.0.0 1.2.3 1.2.3-rc.1 1.2.3-01a; do
  check 0 release "$tag"
  check 1 feature "$tag"
done
for tag in 1.2 1.2.3.4 v1.2.3 01.2.3 1.02.3 1.2.03 1.2.3-01 1.2.3-a..b 1.2.3-a.lock; do
  check 1 release "$tag"
done
check 0 release 1.2.3 true
check 1 release 1.2.3-rc.1 true
check 0 release 1.2.3-rc.1 false
long="1.2.3-$(printf '%0122d' 1 | tr 0 a)"
check 1 release "$long"
check 1 release 1.2.3-rc-
check 0 release "${long:0:63}"
check 1 release "${long:0:64}"
check 0 release "${long:0:56}-rc1"
check 1 release "${long:0:56}.rc1"
check 1 release "${long:0:55}--rc1"
check 0 feature "$(printf '%0128d' 1)"
for tag in '' .test -test '1.2.3+build' 'a,b' 'a/b' 'a b' $'a\nb' $'1.2.3\n' $'a\r' 'café' "${long}x"; do
  check 1 release "$tag"
  check 1 feature "$tag"
done
