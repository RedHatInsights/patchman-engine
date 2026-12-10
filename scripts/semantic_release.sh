#!/bin/bash
set -euo pipefail

open_release_pr() {
  # A version bump is already a release.
  changed=$(git diff --name-only "$BEFORE_SHA" "$GITHUB_SHA" -- VERSION)
  if [[ -n "$changed" ]]; then
    return 0
  fi

  pr=$(gh api --paginate "repos/$GITHUB_REPOSITORY/pulls?state=open&base=master&per_page=100" |
    jq -r --arg repo "$GITHUB_REPOSITORY" --arg bot "$RELEASE_BOT" '
      .[] | select(.head.repo.full_name == $repo and .user.login == $bot
                   and (.head.ref | startswith("version/"))) | .number')
  if [[ -z "$pr" ]]; then
    git fetch --prune --tags origin
    git switch --detach origin/master
    # A release may have merged while this run was queued.
    changed=$(git diff --name-only "$GITHUB_SHA" HEAD -- VERSION)
    if [[ -n "$changed" ]]; then
      return 0
    fi

    base_version=$({ cat VERSION; git tag --list 'v*'; } |
      awk '/^v[0-9]+\.[0-9]+\.[0-9]+$/' | sort -V | tail -n 1)
    message=$(git log -1 --format=%B "$GITHUB_SHA")
    release_type=$(printf '%s\n' "$message" | tail -n 1)
    version=$(./scripts/increment_version.sh "$base_version" "$release_type")
    branch="version/$version"
    branch_ref="refs/remotes/origin/$branch"
    branch_exists=false
    if git show-ref --verify --quiet "$branch_ref"; then
      branch_exists=true
      # Rebuild the expected version bump from the parent of the pushed commit.
      git merge-base --is-ancestor "$branch_ref^" HEAD
      git switch --detach "$branch_ref^"
    fi

    docs=(docs/v3/openapi.json docs/admin/openapi.json)
    sed -i 's|\("version": "\)[^"]*\("\)$|\1'"$version"'\2|' "${docs[@]}"
    for doc in "${docs[@]}"; do
      jq -e --arg version "$version" '.info.version == $version' "$doc" >/dev/null
    done
    printf '%s\n' "$version" > VERSION
    git add VERSION "${docs[@]}"
    if [[ "$branch_exists" == true ]]; then
      if ! git diff --cached --quiet "$branch_ref"; then
        echo "Existing release branch $branch contains unexpected changes" >&2
        exit 1
      fi
    else
      git commit -m "$version"
      git push origin "HEAD:refs/heads/$branch"
    fi
    pr=$(gh pr create --base master --head "$branch" --title "$version" --body "Bump the release version to $version.")
  fi
  needs_auto_merge=$(gh pr view "$pr" --json state,autoMergeRequest \
    --jq '.state == "OPEN" and .autoMergeRequest.mergeMethod != "SQUASH"')
  if [[ "$needs_auto_merge" == true ]]; then
    gh pr merge --auto --squash "$pr"
  fi
}

tag_merged_release() {
  version=$(git show "$MERGE_SHA:VERSION")
  if [[ "$PR_HEAD" != "version/$version" ]]; then
    echo "Release branch $PR_HEAD does not match merged version $version" >&2
    exit 1
  fi
  tag_ref="refs/tags/$version"
  if git show-ref --verify --quiet "$tag_ref"; then
    if [[ "$(git rev-parse "$tag_ref^{commit}")" == "$MERGE_SHA" ]]; then
      return 0
    fi
    echo "Tag $version already points to a different commit" >&2
    exit 1
  fi
  git tag "$version" "$MERGE_SHA" -m "$version"
  git push origin "$tag_ref"
}

case "${1:-}" in
  open_release_pr) open_release_pr ;;
  tag_merged_release) tag_merged_release ;;
  *)
    echo "Usage: $0 {open_release_pr|tag_merged_release}" >&2
    exit 2
    ;;
esac
