#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C

tag=$2
if [[ ! $tag =~ ^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$ ]]; then
  echo "::error::Expected a valid Docker tag of up to 128 ASCII characters."
  exit 1
fi

number='(0|[1-9][0-9]*)'
core="$number\.$number\.$number"
case "$1" in
  feature)
    # Reserve the same release prefix and boundary as the Helm chart.
    reserved="^v?$core($|-)"
    if [[ $tag == latest || $tag == dev || $tag == dev-* || $tag == buildcache-dev || $tag =~ $reserved ]]; then
      echo "::error::Use a feature tag. This tag is reserved for release or dev images."
      exit 1
    fi
    ;;
  release)
    identifier="($number|[0-9]*[A-Za-z-][0-9A-Za-z-]*)"
    semver="^$core(-$identifier(\.$identifier)*)?$"
    if [[ ! $tag =~ $semver ]] || ! git check-ref-format "refs/tags/v$tag"; then
      echo "::error::Expected a release version like 1.9.0 or 1.9.0-rc.1 without a leading v or build metadata."
      exit 1
    fi
    # radar.labels uses appVersion verbatim. radar.chart truncates to
    # 63 characters and removes one trailing hyphen.
    chart="radar-$tag"
    chart=${chart:0:63}
    if [[ ${#tag} -gt 63 || ! $tag =~ [[:alnum:]]$ || ! ${chart%-} =~ [[:alnum:]]$ ]]; then
      echo "::error::Choose a version that produces valid app.kubernetes.io/version and helm.sh/chart labels."
      exit 1
    fi
    if [[ $tag == *-* && ${3:-false} == true ]]; then
      echo "::error::Prereleases cannot move latest. Leave push_latest disabled."
      exit 1
    fi
    ;;
  *) exit 2 ;;
esac
