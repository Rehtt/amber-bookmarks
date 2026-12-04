#!/usr/bin/env bash
set -eo pipefail

if (( $# != 1 )); then
  printf '用法：%s <tag>\n' "${0##*/}" >&2
  exit 1
fi

tag=$1
tag_ref="refs/tags/$tag"
previous_tag=
tags=$(git -c versionsort.suffix=- tag --list 'v*' --merged "$tag_ref" --sort=-version:refname)
while IFS= read -r candidate; do
  if [[ -z $candidate || $candidate == "$tag" ]]; then
    continue
  fi
  if [[ $tag != *-* && $candidate == *-* ]]; then
    continue
  fi
  previous_tag=$candidate
  break
done <<< "$tags"

range=$tag_ref
if [[ -n $previous_tag ]]; then
  range="refs/tags/$previous_tag..$tag_ref"
fi
commits=$(git log --no-merges --encoding=UTF-8 --format='%h%x09%s' "$range" --)

features=()
fixes=()
performance=()
other=()
prefix_pattern='^([[:alnum:]_-]+)(\(([^()]+)\))?(!)?:[[:blank:]]+(.+)$'
while IFS= read -r commit; do
  [[ -n $commit ]] || continue
  hash=${commit%%$'\t'*}
  subject=${commit#*$'\t'}
  type=
  description=$subject
  if [[ $subject =~ $prefix_pattern ]]; then
    type=${BASH_REMATCH[1]}
    scope=${BASH_REMATCH[3]}
    description=${BASH_REMATCH[5]}
    if [[ -n $scope ]]; then
      description="$description ($scope)"
    fi
  fi

  entry="- $description $hash"
  case $type in
    feat) features+=("$entry") ;;
    fix) fixes+=("$entry") ;;
    perf) performance+=("$entry") ;;
    docs|test|ci|style) ;;
    *) other+=("$entry") ;;
  esac
done <<< "$commits"

print_section() {
  local title=$1
  shift
  if (( $# > 0 )); then
    printf '## %s\n\n' "$title"
    printf '%s\n' "$@"
    printf '\n'
  fi
}

if [[ -z $previous_tag ]]; then
  printf '首个版本\n\n'
fi
if (( ${#features[@]} + ${#fixes[@]} + ${#performance[@]} + ${#other[@]} == 0 )); then
  printf '本版本没有功能变更\n\n'
else
  print_section '新功能' "${features[@]}"
  print_section '修复' "${fixes[@]}"
  print_section '性能' "${performance[@]}"
  print_section '其他' "${other[@]}"
fi

if [[ -n $previous_tag && -n ${GITHUB_REPOSITORY:-} ]]; then
  printf '**Full Changelog**: https://github.com/%s/compare/%s...%s\n' "$GITHUB_REPOSITORY" "$previous_tag" "$tag"
fi
