#!/usr/bin/env bash
# Called only from the protected write step of the scheduled workflow.
set -euo pipefail

report=${1:?path to the complete audit report is required}
repo=${GITHUB_REPOSITORY:?GitHub repository is required}
marker='<!-- kiac-artifact-freshness:v1 -->'
title='Review Kubernetes and CNI artifact updates'

if [[ ! -s "$report" ]]; then
  exit 0
fi
IFS= read -r first_line < "$report"
if [[ "$first_line" != "$marker" ]]; then
  echo 'Refusing to publish an invalid artifact report' >&2
  exit 2
fi

# Find both open and closed instances. Other users' issues and pull requests
# cannot become the bot's tracking issue, even if they contain this marker.
matches="$(gh api --paginate --slurp --method GET "repos/$repo/issues" \
  -f state=all -f 'creator=github-actions[bot]' -F per_page=100 |
  jq -ce --arg marker "$marker" '
    [.[][] | select(
      (has("pull_request") | not)
      and .user.login == "github-actions[bot]"
      and .user.type == "Bot"
      and ((.body // "") | startswith($marker + "\n"))
    )]')"
case "$(jq 'length' <<< "$matches")" in
  0)
    jq -n --arg title "$title" --rawfile body "$report" '{title:$title,body:$body}' |
      gh api --method POST "repos/$repo/issues" --input - --jq .html_url
    ;;
  1)
    number="$(jq -er '.[0].number | select(type == "number" and . > 0 and floor == .)' <<< "$matches")"
    if ! jq -e --arg title "$title" --rawfile body "$report" '
      .[0] | .title == $title and .body == $body and .state == "open"
    ' <<< "$matches" >/dev/null; then
      jq -n --arg title "$title" --rawfile body "$report" '{title:$title,body:$body,state:"open"}' |
        gh api --method PATCH "repos/$repo/issues/$number" --input - --jq .html_url
    fi
    ;;
  *)
    echo 'Multiple matching artifact freshness tracking issues; refusing to update any' >&2
    exit 2
    ;;
esac
