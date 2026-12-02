#!/usr/bin/env bash
#
# Posts the gh-signoff statuses automatically, from the lefthook pre-push hook.
#
# main's branch protection requires two commit statuses, signoff/tests and
# signoff/lint. The full check suite (gofmt, go vet and go test -race) runs on
# this machine in the pre-push hook, not in CI. The
# two statuses say that the suite passed here. This script posts them, so
# nobody has to remember `gh signoff` on every PR.
#
# Timing: git has no post-push hook, and pre-push runs before the commit
# reaches GitHub. GitHub rejects a status for a commit it doesn't have yet, so
# the status can't be posted from here directly. Instead this starts a
# background job that waits for the pushed HEAD to appear on GitHub, then
# posts. If the push is rejected (another pre-push check failed, or it isn't a
# fast-forward), the commit never arrives, the wait times out and nothing is
# posted. So a signoff only ever follows a push that passed every check.
#
# The background job starts after the checks passed, so it only has to wait
# out the push itself. Ten minutes leaves room for a slow network; a push that
# arrives sooner is signed as soon as it arrives.
#
# The statuses go straight to GitHub's commit-status API by SHA, not through
# `gh signoff create`. That extension looks up the current branch's upstream.
# On the first push of a new branch, the background job can see the commit on
# GitHub before `git push -u` has saved the local tracking branch, and the
# extension then fails with "current branch is not tracking a remote branch".
# Posting by SHA doesn't depend on that. Don't switch this to the extension.
#
# The checks test the working tree, so a signoff is only true for the commit
# that matches that tree. Two rules follow, and both post nothing:
# - The working tree must equal HEAD. If `git status --porcelain` shows
#   anything (edits, staged changes, untracked files), the checks tested
#   content no commit holds. This rule exits 1 and fails the push. lefthook
#   shows a passing step as ✔️ whatever it printed, so a warning alone gets
#   missed and the push goes through unsigned. The commits stay unpushed, so a
#   plain re-push on a clean tree runs the checks again.
# - Only a pushed SHA equal to the tested HEAD is signed. Any other is refused
#   with a message and exits 0, so the push still goes ahead. pre-push passes
#   `<local ref> <local sha> <remote ref> <remote sha>` lines on stdin
#   (`use_stdin: true` in lefthook.yml). Any other SHA, such as the tip of
#   `git push origin other-branch`, was never tested. Deletes (an all-zero
#   local SHA) have nothing to sign and are skipped.
#
# lefthook runs this only after the other checks passed (pre-push is piped).
# It returns at once, so apart from a dirty tree it never blocks the push.
set -u

dirty="$(git status --porcelain)"
if [ -n "$dirty" ]; then
  {
    echo "signoff: refused; the working tree differs from HEAD, so the gate tested uncommitted content. The push is stopped and nothing was signed."
    printf '%s\n' "$dirty" | head -n 10
    echo "Commit, move or delete these, then run the same git push again."
  } >&2
  exit 1
fi

sha="$(git rev-parse HEAD)"
zero_sha="0000000000000000000000000000000000000000"
pushes_head=false

while read -r local_ref local_sha _remote_ref _remote_sha; do
  [ -n "${local_sha:-}" ] || continue
  [ "$local_sha" = "$zero_sha" ] && continue
  if [ "$local_sha" = "$sha" ]; then
    pushes_head=true
  else
    echo "signoff: refused for $local_ref ($local_sha); the gate tested HEAD ($sha), not this commit."
  fi
done

if [ "$pushes_head" != true ]; then
  echo "signoff: refused; no pushed ref is HEAD ($sha), so nothing was signed."
  exit 0
fi
. "$(dirname "$0")/within.sh"
export -f within

repo="$(within 20 gh repo view --json nameWithOwner -q .nameWithOwner 2>/dev/null)" || exit 0
[ -n "$repo" ] || exit 0

signer="$(within 20 gh api user --jq '.name // .login' 2>/dev/null)"
[ -n "$signer" ] || signer="$(git config user.name)"

# In a worktree the log goes in that worktree's own git dir, not the shared
# .git folder, so print the full path.
log="$(git rev-parse --absolute-git-dir)/signoff-after-push.log"
echo "signoff: waiting for $sha to land; the verdict goes to $log"
printf "signoff: waiting for %s to land on %s\n" "$sha" "$repo" >"$log"

perl -MPOSIX -e 'POSIX::setsid() or die "setsid: $!"; exec @ARGV or die "exec: $!"' bash -c '
  post_status() {
    for _try in 1 2 3; do
      if within 20 gh api "repos/'"$repo"'/statuses/'"$sha"'" \
           -f state=success \
           -f context="signoff/$1" \
           -f description="'"$signer"' signed off" >/dev/null 2>&1; then
        return 0
      fi
      sleep 2
    done
    return 1
  }
  for attempt in $(seq 1 300); do
    within 20 gh api "repos/'"$repo"'/commits/'"$sha"'" >/dev/null 2>&1
    found=$?
    case $found in
      0) printf "signoff: attempt %s/300: landed\n" "$attempt" ;;
      124) printf "signoff: attempt %s/300: gh api timed out after 20s\n" "$attempt" ;;
      *) printf "signoff: attempt %s/300: not on the remote yet\n" "$attempt" ;;
    esac
    if [ "$found" -eq 0 ]; then
      for context in tests lint; do
        if ! post_status "$context"; then
          printf "signoff: FAILED to post signoff/%s for %s; re-push or report\n" "$context" "'"$sha"'"
          exit 1
        fi
      done
      printf "signoff: posted tests + lint for %s\n" "'"$sha"'"
      exit 0
    fi
    sleep 2
  done
  printf "signoff: HEAD %s never landed on %s within 10 min; nothing was signed; re-push or report\n" "'"$sha"'" "'"$repo"'"
  exit 1
' >>"$log" 2>&1 &

exit 0
