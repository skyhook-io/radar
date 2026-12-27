#!/usr/bin/env bash
set -eu
unset GH_TOKEN GITHUB_TOKEN
cd "$(dirname "$0")/../.."

# The interactive script runs in a subshell with no real tag or publish commands.
git() {
  case "$*" in
    'fetch --tags --no-prune origin') [[ $scenario != offline ]] ;;
    'tag -l '*)
      printf '%sv1.3.0-rc.1\n%sv1.2.3\n' "$prefix" "$prefix" ;;
    'rev-parse --git-dir') echo .git ;;
    'status --porcelain'|'status --short')
      if [[ $scenario == dirty-* ]]; then echo ' M README.md'; fi ;;
    "show-ref --verify --quiet refs/tags/$expected_tag") [[ $scenario == existing ]] ;;
    "tag $expected_tag") echo "CREATE $expected_tag" ;;
    "push --porcelain --no-follow-tags origin refs/tags/$expected_tag:refs/tags/$expected_tag")
      if [[ $scenario == rejected ]]; then
        echo "rejected by remote"
        return 1
      fi
      local flag='*'
      [[ $scenario != unchanged ]] || flag='='
      printf '%s\trefs/tags/%s:refs/tags/%s\tstatus\n' "$flag" "$expected_tag" "$expected_tag" ;;
    *) echo "UNEXPECTED git $*"; return 1 ;;
  esac
}
gh() { echo "UNEXPECTED gh $*"; return 1; }
goreleaser() { echo "UNEXPECTED goreleaser $*"; return 1; }
node() { echo '^1.2.3'; }

check() {
  local scenario=$1 menu=$2 prefix=$3 expected_tag input output status expected success=false
  expected_tag="${prefix}v1.2.4"
  input="$menu"$'\n1\n'
  if [[ $scenario == existing ]]; then
    expected_tag="${prefix}v1.2.3"
    input="$menu"$'\n4\n'"$expected_tag"$'\n'
  fi
  case $scenario in
    cancel) input+=n ;;
    dirty-decline) input+=ny ;; # A missed decline would accept the final prompt.
    dirty-accept) input+=yy ;;
    dirty-cancel) input+=yn ;;
    *) input+=y ;;
  esac

  set +e
  output=$(source scripts/release.sh <<< "$input" 2>&1)
  status=$?
  set -e
  case $scenario in
    new|dirty-accept) success=true; expected="CREATE $expected_tag" ;;
    cancel|dirty-cancel)
      expected="Tag: $expected_tag"
      if [[ $menu == 1 ]]; then expected="Version: $expected_tag"; fi ;;
    dirty-decline) expected="You have uncommitted changes" ;;
    existing) expected="Tag $expected_tag already exists" ;;
    offline) expected="Cannot refresh tags" ;;
    rejected) expected="Could not push $expected_tag" ;;
    unchanged) expected="No new tag was pushed for $expected_tag" ;;
  esac
  if [[ $output == *UNEXPECTED* || $output != *"$expected"* ]] ||
     [[ $success == true && ( $status != 0 || $output != *"Tag pushed!"* ) ]] ||
     [[ $scenario == dirty-* && $output != *"You have uncommitted changes"* ]] ||
     [[ $scenario == rejected && $output != *"rejected by remote"* ]] ||
     [[ $success == false && ( $status == 0 || $output == *"Tag pushed!"* ) ]] ||
     [[ $success == false && $scenario != rejected && $scenario != unchanged && $output == *CREATE* ]]; then
    echo "Failed $scenario for $expected_tag (exit $status)"
    echo "$output"
    exit 1
  fi
}

for scenario in new cancel dirty-accept dirty-decline dirty-cancel existing offline rejected unchanged; do
  check "$scenario" 1 ""
  check "$scenario" 2 pkg/
  check "$scenario" 3 k8s-ui-
  check "$scenario" 4 radar-app-
done
