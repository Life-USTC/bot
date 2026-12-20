#!/usr/bin/env bash
set -euo pipefail

# Transfer a committed tree to the already provisioned user's service.
# The host owns the credentials, LaunchAgents and active-writer marker.
REMOTE_HOST="${REMOTE_HOST:-}"
REMOTE_USER="${REMOTE_USER:-}"
REMOTE_ROOT="${REMOTE_ROOT:-}"
DRY_RUN="${DEPLOY_DRY_RUN:-0}"
HEALTH_TIMEOUT="${DEPLOY_HEALTH_TIMEOUT:-180}"

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

die() {
	echo "deploy-mac: $*" >&2
	exit 1
}

require_command() {
	command -v "$1" >/dev/null 2>&1 || die "missing required command: $1"
}

validate_remote_path() {
	local path="$1"
	[[ "$path" == /* && "$path" != "/" && "$path" != */ ]] || die "REMOTE_ROOT must be a non-root absolute path without a trailing slash"
	[[ "$path" != *$'\n'* && "$path" != *$'\r'* ]] || die "REMOTE_ROOT contains a newline"
	local relative_path="${path#/}"
	[[ "$relative_path" != *//* ]] || die "REMOTE_ROOT contains an empty path component"
	local component
	local -a components
	IFS=/ read -r -a components <<<"$relative_path"
	for component in "${components[@]}"; do
		[[ -n "$component" && "$component" != "." && "$component" != ".." ]] || die "REMOTE_ROOT contains an empty or traversal component"
		[[ "$component" =~ ^[A-Za-z0-9_][A-Za-z0-9._-]*$ ]] || die "REMOTE_ROOT contains an unsupported character"
	done
}

[[ -n "$REMOTE_HOST" ]] || die "REMOTE_HOST must be set explicitly"
[[ -n "$REMOTE_USER" ]] || die "REMOTE_USER must be set explicitly"
[[ -n "$REMOTE_ROOT" ]] || die "REMOTE_ROOT must be set explicitly"
validate_remote_path "$REMOTE_ROOT"
[[ "$REMOTE_HOST" =~ ^[A-Za-z0-9_][A-Za-z0-9._-]*$ ]] || die "REMOTE_HOST contains unsupported characters"
[[ "$REMOTE_USER" =~ ^[A-Za-z0-9_][A-Za-z0-9._-]*$ ]] || die "REMOTE_USER contains unsupported characters"
[[ "$DRY_RUN" == 0 || "$DRY_RUN" == 1 ]] || die "DEPLOY_DRY_RUN must be 0 or 1"
[[ "$HEALTH_TIMEOUT" =~ ^[1-9][0-9]{0,3}$ ]] || die "DEPLOY_HEALTH_TIMEOUT must be a number of seconds"
(( HEALTH_TIMEOUT >= 1 && HEALTH_TIMEOUT <= 3600 )) || die "DEPLOY_HEALTH_TIMEOUT must be between 1 and 3600 seconds"

require_command git

if [[ -n "$(git -C "$ROOT" status --porcelain --untracked-files=all)" ]]; then
	if [[ "$DRY_RUN" == 0 ]]; then
		echo "refusing to deploy a dirty git checkout; commit or stash changes first" >&2
		git -C "$ROOT" status --short --untracked-files=all >&2
		exit 1
	fi
	echo "deploy-mac: dry-run from a dirty checkout; no remote changes will be made" >&2
fi

REVISION="$(git -C "$ROOT" rev-parse HEAD)"
[[ "$REVISION" =~ ^[0-9a-f]{40}$ ]] || die "git revision is not a 40-character lowercase SHA"

if [[ "$DRY_RUN" == 1 ]]; then
	echo "deploy-mac: dry-run would deploy revision $REVISION to $REMOTE_USER@$REMOTE_HOST:$REMOTE_ROOT"
	echo "deploy-mac: dry-run performs no SSH, source, binary, database, or launchd changes"
	exit 0
fi

require_command ssh
require_command tar
require_command go

quote_remote_arg() {
	local value="$1"
	printf "'%s'" "${value//\'/\'\\\'\'}"
}

SSH_TARGET="$REMOTE_USER@$REMOTE_HOST"
umask 077
work="$(mktemp -d "${TMPDIR:-/tmp}/deploy-mac.XXXXXXXX")"
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/source"
git -C "$ROOT" archive "$REVISION" | tar -xf - -C "$work/source"
(
	cd "$work/source"
	unset GIT_DIR GIT_WORK_TREE
	GOWORK=off go mod vendor
	test -f vendor/modules.txt
	tar -czf "$work/source.tar.gz" .
)

# A single SSH session owns the temporary directory, even on a failed
# upload or build. Never create a service tree at an unrecognized target.
remote="$(cat <<'REMOTE'
set -euo pipefail
umask 077
root=$1
cd "$root"
[[ "$(pwd -P)" == "$root" && -f runtime.json && -f data/active ]]
[[ -d tmp && ! -L tmp && "$(stat -f '%u:%Lp' tmp)" == "$(id -u):700" ]]
stage="$(mktemp -d "$root/tmp/release.XXXXXXXX")"
trap 'rm -rf -- "$stage"' EXIT
tar -xzf - -C "$stage"
/usr/bin/python3 -I "$stage/scripts/deploy_native.py" "$root" "$2" "$3"
REMOTE
)"
echo "deploy-mac: building $REVISION on $SSH_TARGET"
ssh -o BatchMode=yes -o ServerAliveInterval=30 "$SSH_TARGET" \
	"/bin/bash -c $(quote_remote_arg "$remote") -- $(quote_remote_arg "$REMOTE_ROOT") $REVISION $HEALTH_TIMEOUT" <"$work/source.tar.gz"
