# CloudManager task prelude, prepended to every cloud task script.
# The RMM agent runs this as root and passes all inputs as RMM_PARAM_*
# environment variables; nothing user-supplied is ever spliced into the
# script text. Structured results are printed as "CM:key=value" lines,
# which the server parses when the job completes.
set -u
export DEBIAN_FRONTEND=noninteractive
export PATH="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin:${PATH:-}"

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
