# CloudManager task prelude, prepended to every cloud task script.
# The RMM agent runs this as root and passes all inputs as RMM_PARAM_*
# environment variables; nothing user-supplied is ever spliced into the
# script text. Structured results are printed as "CM:key=value" lines,
# which the server parses when the job completes.
set -u

# Agents installed with the old hardened unit run every job inside a
# systemd sandbox (ProtectSystem=full: /usr and /etc read-only, private
# /tmp), so apt, Docker installs and compose plugins fail with "Read-only
# file system". When that is the case, re-run this whole script outside the
# sandbox as a transient unit via systemd-run (the same escape the agent
# upgrade uses), streaming its output and exit code back. Parameters travel
# inside the piped script, not on the command line or in the unit's
# environment.
# Only a root task is a sandbox signal: a non-root process can't write /usr
# anyway (or start units), and must run as-is.
if [ -z "${CM_UNSANDBOXED:-}" ] && [ "$(id -u)" = 0 ]; then
	_probe="${CM_RW_PROBE:-/usr/.rmmagic-rw-probe}"
	if ( : >"$_probe" ) 2>/dev/null; then
		rm -f "$_probe"
	elif command -v systemd-run >/dev/null 2>&1 && [ -r "$0" ]; then
		echo "==> Agent is sandboxed (read-only /usr); running this task outside the sandbox"
		_vars=$(compgen -A variable RMM_PARAM_ || true)
		{
			echo 'CM_UNSANDBOXED=1'
			# shellcheck disable=SC2086
			[ -n "$_vars" ] && declare -p $_vars
			cat "$0"
		} | systemd-run --pipe --wait --collect --quiet -p RuntimeMaxSec=3600 /bin/bash -s
		exit $?
	fi
fi

export DEBIAN_FRONTEND=noninteractive
# System dirs are appended (not prepended): agents already have them, and
# tests can put fakes first.
export PATH="${PATH:+$PATH:}/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

# Values are flattened to one line so a stray newline can't forge a result.
cm() { local v="${2//$'\n'/ }"; printf 'CM:%s=%s\n' "$1" "${v//$'\r'/ }"; }
die() { echo "ERROR: $*" >&2; exit 1; }
param() { local v="RMM_PARAM_$1"; printf '%s' "${!v:-}"; }

# A tenant stack directory must be an absolute, non-root path whose last
# component is the tenant slug: refuses to rm -rf anything else.
safe_tenant_path() {
	local p="$1" name="$2"
	case "$p" in
		/*/*) ;;
		*) die "refusing unsafe tenant path: $p" ;;
	esac
	case "$p" in *..*) die "refusing unsafe tenant path: $p" ;; esac
	[ "$(basename "$p")" = "$name" ] || die "tenant path $p does not end in $name"
}

# Nearest existing ancestor (df/find need an existing path).
existing_ancestor() {
	local p="$1"
	while [ ! -e "$p" ] && [ "$p" != "/" ]; do p=$(dirname "$p"); done
	printf '%s' "$p"
}
