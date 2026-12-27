#!/usr/bin/env bash
set -eu
cd "$(dirname "$0")/../.."

# The interactive script runs in a subshell with no real tag or publish commands.
git() {
  case "$*" in
    'fetch --tags --no-prune origin') [[ $scenario != offline ]] ;;
    'tag -l '*)
      printf '%sv1.3.0-rc.1\n%sv1.2.3\n' "$prefix" "$prefix" ;;
    'rev-parse --git-dir') echo .git ;;
    'status --porcelain') ;;
    "show-ref --verify --quiet refs/tags/$tag") [[ $scenario == existing ]] ;;
    "tag $tag") echo "CREATE $tag" ;;
    "push --porcelain --no-follow-tags origin refs/tags/$tag:refs/tags/$tag")
      if [[ $scenario == rejected ]]; then
        echo "rejected by remote"
        return 1
      fi
      local flag='*'
      [[ $scenario != unchanged ]] || flag='='
      printf '%s\trefs/tags/%s:refs/tags/%s\tstatus\n' "$flag" "$tag" "$tag" ;;
    *) echo "UNEXPECTED git $*"; return 1 ;;
  esac
}
gh() { echo "UNEXPECTED gh $*"; return 1; }
goreleaser() { echo "PUBLISH $*"; }
node() { echo '^1.2.3'; }

check() {
  local scenario=$1 menu=$2 prefix=$3 mode=${4:-} tag input output status expected
  tag="${prefix}v1.2.4"
  input="$menu"$'\n1\n'
  if [[ $scenario == existing ]]; then
    tag="${prefix}v1.2.3"
    input="$menu"$'\n4\n'"$tag"$'\n'
  fi
  if [[ $menu == 1 ]]; then
    input+="$mode"$'\n'
  fi
  input+=y

  set +e
  output=$(GITHUB_TOKEN=test source scripts/release.sh <<< "$input" 2>&1)
  status=$?
  set -e
  case $scenario in
    new) expected="CREATE $tag" ;;
    existing) expected="Tag $tag already exists" ;;
    offline) expected="Cannot refresh tags" ;;
    rejected) expected="Could not push $tag" ;;
    unchanged) expected="No new tag was pushed for $tag" ;;
  esac
  if [[ $output == *UNEXPECTED* || $output != *"$expected"* ]] ||
     [[ $scenario == new && $status != 0 ]] ||
     [[ $scenario == rejected && $output != *"rejected by remote"* ]] ||
     [[ $scenario != new && ( $status == 0 || $output == *PUBLISH* || $output == *"Tag pushed!"* ) ]] ||
     [[ ( $scenario == existing || $scenario == offline ) && $output == *CREATE* ]] ||
     [[ $scenario == new && $mode == 2 && $output != *PUBLISH* ]] ||
     [[ $mode != 2 && $output == *PUBLISH* ]]; then
    echo "Failed $scenario for $tag (mode $mode, exit $status)"
    echo "$output"
    exit 1
  fi
}

for scenario in new existing offline rejected unchanged; do
  check "$scenario" 1 "" 1
  check "$scenario" 1 "" 2
  check "$scenario" 2 pkg/
  check "$scenario" 3 k8s-ui-
  check "$scenario" 4 radar-app-
done
