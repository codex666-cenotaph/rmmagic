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
#
# Any other sandbox (ProtectHome, PrivateTmp, ... from a unit or drop-in)
# shows as a mount namespace different from PID 1's: files written under
# /root or /tmp would then be invisible to the rest of the system (sshd
# would never see an authorized key). On a systemd host that escapes too.
_cm_sandboxed() {
	local probe="${CM_RW_PROBE:-/usr/.rmmagic-rw-probe}"
	if ( : >"$probe" ) 2>/dev/null; then
		rm -f "$probe"
	else
		_cm_why="read-only /usr"
		return 0
	fi
	[ -n "${CM_SKIP_NS_CHECK:-}" ] && return 1
	[ -d /run/systemd/system ] || return 1 # not a systemd host (e.g. a container)
	local mine init
	mine=$(readlink /proc/self/ns/mnt 2>/dev/null) || return 1
	init=$(readlink /proc/1/ns/mnt 2>/dev/null) || return 1
	if [ -n "$mine" ] && [ -n "$init" ] && [ "$mine" != "$init" ]; then
		_cm_why="private filesystem view, e.g. ProtectHome/PrivateTmp"
		return 0
	fi
	return 1
}
if [ -z "${CM_UNSANDBOXED:-}" ] && [ "$(id -u)" = 0 ]; then
	if ! _cm_sandboxed; then
		:
	elif command -v systemd-run >/dev/null 2>&1 && [ -r "$0" ]; then
		echo "==> Agent is sandboxed ($_cm_why); running this task outside the sandbox"
		_vars=$(compgen -A variable RMM_PARAM_ || true)
		# The script arrives on bash's stdin, so it is wrapped in one { }
		# group with stdin from /dev/null: bash reads all of it before
		# running any of it, and a command that reads stdin (docker exec,
		# ssh, rsync) can't swallow the rest of the script.
		{
			echo '{'
			echo 'CM_UNSANDBOXED=1'
			# shellcheck disable=SC2086
			[ -n "$_vars" ] && declare -p $_vars
			cat "$0"
			echo
			echo '} </dev/null'
		} | systemd-run --pipe --wait --collect --quiet -p "RuntimeMaxSec=${RMM_PARAM_CM_RUNTIME_S:-3600}" /bin/bash -s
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

# Install packages with whatever package manager the host has.
ensure_pkg() { # command package...
	local cmd="$1"
	shift
	command -v "$cmd" >/dev/null 2>&1 && return 0
	echo "==> Installing $*"
	if command -v apt-get >/dev/null 2>&1; then
		apt-get update -qq >/dev/null 2>&1 || true
		apt-get install -y -qq "$@" >/dev/null || die "could not install $*"
	elif command -v dnf >/dev/null 2>&1; then
		dnf install -y -q "$@" >/dev/null || die "could not install $*"
	elif command -v yum >/dev/null 2>&1; then
		yum install -y -q "$@" >/dev/null || die "could not install $*"
	else
		die "$cmd is missing and no supported package manager was found"
	fi
	command -v "$cmd" >/dev/null 2>&1 || die "$cmd still missing after installing $*"
}

# Docker engine + compose plugin.
ensure_docker() {
	if ! command -v docker >/dev/null 2>&1; then
		echo "==> Installing docker.io"
		apt-get update -qq || die "apt-get update failed"
		apt-get install -y -qq docker.io curl || die "docker install failed"
		systemctl enable --now docker || die "could not start docker"
	fi
	command -v curl >/dev/null 2>&1 || apt-get install -y -qq curl || true
	if ! docker compose version >/dev/null 2>&1; then
		# docker-compose-plugin is only in Docker's own repo, so install the
		# pinned standalone plugin binary.
		echo "==> Installing docker compose plugin"
		local ver=v2.27.1
		mkdir -p /usr/local/lib/docker/cli-plugins
		curl -fsSL "https://github.com/docker/compose/releases/download/$ver/docker-compose-linux-$(uname -m)" \
			-o /usr/local/lib/docker/cli-plugins/docker-compose || die "compose download failed"
		chmod +x /usr/local/lib/docker/cli-plugins/docker-compose
	fi
}

# Is the tenant stack in $1 running (any container up)?
stack_running() {
	[ -f "$1/docker-compose.yml" ] || return 1
	[ -n "$(cd "$1" && docker compose ps -q --status running 2>/dev/null)" ]
}

# Remove a migration's one-off SSH key and its forced-command wrapper.
revoke_migration_key() {
	local id="$1" ak=/root/.ssh/authorized_keys
	case "$id" in *[!0-9a-f-]*|"") die "bad migration id" ;; esac
	if [ -f "$ak" ] && grep -q "rmmagic-migrate-$id" "$ak"; then
		grep -v "rmmagic-migrate-$id" "$ak" >"$ak.rmmagic.tmp" || true
		cat "$ak.rmmagic.tmp" >"$ak"
		rm -f "$ak.rmmagic.tmp"
		echo "Transfer key revoked."
	fi
	rm -f "/usr/local/lib/rmmagic/migrate-$id.sh"
}

# bind_addr: the address tenant ports are published on (BIND_ADDR in
# .env), from the BIND_ADDR parameter: a cluster member's private address.
# Docker can only bind to an address this host has, so one it doesn't have
# (e.g. a NAT address) falls back to every address with a warning instead
# of failing the deploy. IPv6 comes back in brackets, as compose wants it.
# Prints nothing when there is no bind address (the template's default).
bind_addr() {
	local a
	a=$(param BIND_ADDR)
	[ -n "$a" ] || return 0
	case "$a" in *[!0-9a-fA-F.:]*) echo "WARNING: ignoring invalid bind address $a" >&2; return 0 ;; esac
	if command -v ip >/dev/null 2>&1 && ! ip -o addr show 2>/dev/null | awk '{split($4, x, "/"); print x[1]}' | grep -qxF "$a"; then
		echo "WARNING: $a is not an address of this server; tenant ports stay on every address" >&2
		printf '0.0.0.0'
		return 0
	fi
	case "$a" in *:*) printf '[%s]' "$a" ;; *) printf '%s' "$a" ;; esac
}

# Exit cleanups: on_exit "cmd" queues a command, run in reverse order when
# the script exits (success or die).
_cm_cleanups=()
on_exit() { _cm_cleanups+=("$1"); }
_cm_run_cleanups() {
	local i
	for ((i = ${#_cm_cleanups[@]} - 1; i >= 0; i--)); do eval "${_cm_cleanups[$i]}" || true; done
}
trap _cm_run_cleanups EXIT

# --- restic (backups) ---
# Destination parameters: BACKUP_KIND (local|sftp|s3), BACKUP_REPO (restic
# repository string), SECRET_RESTIC_PASSWORD; sftp: BACKUP_SSH_TARGET
# (user@host), BACKUP_SSH_PORT, SECRET_BACKUP_SSH_KEY; s3: BACKUP_S3_REGION,
# SECRET_AWS_ACCESS_KEY_ID, SECRET_AWS_SECRET_ACCESS_KEY and, for temporary keys
# (BACKUP_S3_STS=1), SECRET_AWS_SESSION_TOKEN.
RESTIC_VERSION=0.17.3

# A restic problem: reported as CM:restic_error (the caller decides if it
# is fatal) and on stderr for the log.
rerr() { echo "restic: $*" >&2; cm restic_error "$*"; }

ensure_restic() {
	command -v restic >/dev/null 2>&1 && return 0
	echo "==> Installing restic"
	if command -v apt-get >/dev/null 2>&1; then
		apt-get install -y -qq restic >/dev/null 2>&1 ||
			{ apt-get update -qq >/dev/null 2>&1; apt-get install -y -qq restic >/dev/null 2>&1; } || true
	fi
	command -v restic >/dev/null 2>&1 && return 0
	local a
	case "$(uname -m)" in
		x86_64) a=amd64 ;;
		aarch64 | arm64) a=arm64 ;;
		*) rerr "no restic build for $(uname -m)"; return 1 ;;
	esac
	command -v bunzip2 >/dev/null 2>&1 || { rerr "bunzip2 missing"; return 1; }
	curl -fsSL "https://github.com/restic/restic/releases/download/v$RESTIC_VERSION/restic_${RESTIC_VERSION}_linux_$a.bz2" |
		bunzip2 >/usr/local/bin/restic.tmp && chmod 755 /usr/local/bin/restic.tmp &&
		mv /usr/local/bin/restic.tmp /usr/local/bin/restic ||
		{ rm -f /usr/local/bin/restic.tmp; rerr "could not install restic"; return 1; }
}

# restic_setup prepares the environment for rs (restic with the
# destination's options). Returns non-zero (without exiting) on failure.
RESTIC_OPTS=()
RESTIC_TMP=""
restic_setup() {
	ensure_restic || return 1
	local d
	d=$(mktemp -d /tmp/rmmagic-restic.XXXXXX) || return 1
	chmod 700 "$d"
	on_exit "rm -rf -- '$d'"
	RESTIC_TMP="$d"
	printf '%s' "$(param SECRET_RESTIC_PASSWORD)" >"$d/pw"
	[ -s "$d/pw" ] || { rerr "no repository password"; return 1; }
	export RESTIC_PASSWORD_FILE="$d/pw"
	export RESTIC_REPOSITORY="$(param BACKUP_REPO)"
	export RESTIC_CACHE_DIR=/var/cache/rmmagic-restic
	[ -n "$RESTIC_REPOSITORY" ] || { rerr "no repository"; return 1; }
	RESTIC_OPTS=()
	case "$(param BACKUP_KIND)" in
		local)
			mkdir -p "$(dirname "$RESTIC_REPOSITORY")" 2>/dev/null ||
				{ rerr "cannot create $(dirname "$RESTIC_REPOSITORY") (is the backup volume mounted?)"; return 1; }
			;;
		sftp)
			printf '%s\n' "$(param SECRET_BACKUP_SSH_KEY)" >"$d/key"
			chmod 600 "$d/key"
			mkdir -p /var/lib/rmmagic
			RESTIC_OPTS=(-o "sftp.command=ssh -i $d/key -p $(param BACKUP_SSH_PORT) -o BatchMode=yes -o ConnectTimeout=15 -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=/var/lib/rmmagic/backup_known_hosts $(param BACKUP_SSH_TARGET) -s sftp")
			;;
		s3)
			export AWS_ACCESS_KEY_ID="$(param SECRET_AWS_ACCESS_KEY_ID)"
			export AWS_SECRET_ACCESS_KEY="$(param SECRET_AWS_SECRET_ACCESS_KEY)"
			# Temporary keys (STS) come with a session token.
			if [ -n "$(param SECRET_AWS_SESSION_TOKEN)" ]; then
				export AWS_SESSION_TOKEN="$(param SECRET_AWS_SESSION_TOKEN)"
			elif [ "$(param BACKUP_S3_STS)" = 1 ]; then
				rerr "no temporary S3 key was sent with this task"; return 1
			fi
			[ -n "$AWS_ACCESS_KEY_ID" ] && [ -n "$AWS_SECRET_ACCESS_KEY" ] || { rerr "no S3 key"; return 1; }
			[ -n "$(param BACKUP_S3_REGION)" ] && export AWS_DEFAULT_REGION="$(param BACKUP_S3_REGION)"
			;;
		*) rerr "unknown backup destination kind"; return 1 ;;
	esac
	return 0
}

rs() { restic "${RESTIC_OPTS[@]}" "$@"; }

# The repository exists and opens with our password (created on first use).
restic_reachable() {
	local out
	if out=$(rs cat config 2>&1); then
		echo "Repository reachable: $RESTIC_REPOSITORY"
		return 0
	fi
	case "$out" in
		*"does not exist"* | *"no such file"* | *"Is there a repository at"* | *"unable to open config file"*)
			echo "Initializing repository $RESTIC_REPOSITORY"
			if out=$(rs init 2>&1); then return 0; fi
			;;
	esac
	rerr "backup destination unreachable: $(printf '%s' "$out" | tail -n 3 | tr '\n' ' ')"
	return 1
}

# sshd's own log lines since an epoch time that explain refused logins
# (journald, else auth.log / secure). Prints up to 6 lines.
sshd_log_since() {
	local since="$1"
	# sshd's reasons for refusing a login (OpenSSH wording).
	local pat='not allowed because|Authentication refused|ROOT LOGIN REFUSED|refused connect|Invalid user|bad ownership|AuthorizedKeysCommand|authorized_keys|Failed publickey for root|maximum authentication attempts'
	{
		if command -v journalctl >/dev/null 2>&1; then
			journalctl -q --no-pager -o cat --since "@$since" -u ssh -u sshd -u 'ssh@*' 2>/dev/null
		fi
		for f in /var/log/auth.log /var/log/secure; do
			[ -r "$f" ] && tail -n 400 "$f"
		done
	} | grep -E "$pat" | sed 's/^.*sshd\[[0-9]*\]: //' | awk '!seen[$0]++' | tail -n 6
}

# Pre-flight / migration checks: one result line per check, shown as a
# checklist. check ID STATUS(ok|warn|fail) LABEL DETAIL
check() { cm check "$1|$2|$3|$4"; [ "$2" = fail ] && echo "CHECK FAILED: $3: $4" || echo "check $2: $3: $4"; }
# A failed check that ends the step.
fatal() { check "$1" fail "$2" "$3"; die "$3"; }
check_value() { cm check_value "$1|$2"; }
human_kb() { awk -v k="$1" 'BEGIN{ if (k>=1048576) printf "%.1f GB", k/1048576; else printf "%.0f MB", k/1024 }'; }

# --- snapshots ---
# snapshot_src SNAP: sets SRC to the folder the snapshot was taken of (it
# may be another server's data root, after a move).
snapshot_src() {
	SRC=$(rs snapshots --json "$1" 2>/dev/null | sed -n 's/.*"paths":\["\([^"]*\)".*/\1/p' | head -n 1)
	[ -n "$SRC" ] || die "snapshot ${1:0:8} not found in $RESTIC_REPOSITORY"
	case "$SRC" in /*/*) ;; *) die "unexpected snapshot path $SRC" ;; esac
}

# valid_rel PATH: a path relative to a tenant folder, with no "." or ".."
# segments, no leading "-" and no backslashes or control characters.
valid_rel() {
	local r="$1"
	case "$r" in "" | /* | -* | *\\*) return 1 ;; esac
	case "/$r/" in */../* | */./* | *//*) return 1 ;; esac
	[[ "$r" =~ [[:cntrl:]] ]] && return 1
	return 0
}

# Folders a file restore never touches: what the deploy itself manages.
managed_rel() {
	case "${1%%/*}" in .env | docker-compose.yml | secrets | rmmagic-tenant.json | rmmagic-template.json) return 0 ;; esac
	return 1
}

# glob_escape: a literal path as a restic include pattern.
glob_escape() { local s="$1"; s=${s//\[/\\[}; s=${s//\*/\\*}; s=${s//\?/\\?}; printf '%s' "$s"; }

# --- template hooks ---
# run_hook DIR NAME B64: run a template hook (base64 bash) as root in the
# tenant folder. Its environment: the stack's .env (ports, variables,
# images; secrets marked "in .env"), TENANT, DATA_PATH and, for deploy
# hooks (HOOK_SECRETS=1), every template SECRET_<KEY> as <KEY>. The
# backup destination's credentials (restic password, S3 keys, SSH key)
# never reach a hook, whatever task runs it. Its output can't forge result
# lines. Returns the hook's exit status (0 when there is no hook).
run_hook() {
	local dir="$1" name="$2" b64="$3" f rc
	[ -n "$b64" ] || return 0
	f=$(mktemp /tmp/rmmagic-hook.XXXXXX) || return 1
	chmod 700 "$f"
	printf '%s' "$b64" | base64 -d >"$f" || { rm -f "$f"; echo "ERROR: invalid $name hook" >&2; return 1; }
	echo "==> Running the $name hook"
	(
		cd "$dir" || exit 1
		# restic_setup's environment stays with restic (a stack's own .env
		# may still set AWS_* for the app, e.g. S3 object storage).
		unset AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN AWS_DEFAULT_REGION \
			RESTIC_PASSWORD_FILE RESTIC_PASSWORD RESTIC_REPOSITORY RESTIC_CACHE_DIR RESTIC_TMP RESTIC_OPTS
		if [ -f .env ]; then set -a; . ./.env 2>/dev/null; set +a; fi
		export TENANT="$(param NAME)" DATA_PATH="$dir"
		[ -n "$(param PUBLIC_HOST)" ] && export PUBLIC_HOST="$(param PUBLIC_HOST)"
		[ -n "$(param ADMIN_EMAIL)" ] && export ADMIN_EMAIL="$(param ADMIN_EMAIL)"
		for v in $(compgen -A variable RMM_PARAM_VAR_ || true); do export "${v#RMM_PARAM_VAR_}=${!v}"; done
		if [ "${HOOK_SECRETS:-0}" = 1 ]; then
			for v in $(compgen -A variable RMM_PARAM_SECRET_ || true); do
				case "$v" in RMM_PARAM_SECRET_RESTIC_PASSWORD | RMM_PARAM_SECRET_BACKUP_SSH_KEY | RMM_PARAM_SECRET_AWS_*) continue ;; esac
				export "${v#RMM_PARAM_SECRET_}=${!v}"
			done
		fi
		for v in $(compgen -A variable RMM_PARAM_ || true); do unset "$v"; done
		exec bash "$f"
	) 2>&1 | sed -u 's/^CM:/CM_:/'
	rc=${PIPESTATUS[0]}
	rm -f "$f"
	return "$rc"
}

# --- tenant manifest (<data_path>/rmmagic-tenant.json) ---
# What a tenant is, which template it runs and which images, kept next to
# its data so it travels with moves, copies and backups and lets a
# server's stacks be imported again. The template definition itself is in
# rmmagic-template.json beside it. No secrets (those stay in secrets/ and
# .env, mode 600). One key per line: written and read by these scripts,
# parsed as JSON by the server. Format 2 keys are flat: "image.<KEY>",
# "digest.<KEY>", "port.<KEY>", "var.<KEY>". Format 1 (before templates)
# had fixed nextcloud_/onlyoffice_/db_ keys.
MANIFEST_FILE=rmmagic-tenant.json
TEMPLATE_FILE=rmmagic-template.json

jesc() { printf '%s' "$1" | tr -d '\000-\037' | sed 's/\\/\\\\/g; s/"/\\"/g'; }

# Registry digest (sha256:...) of a local image reference, or "".
image_digest() {
	case "$1" in *@sha256:*) printf '%s' "${1##*@}"; return ;; esac
	docker image inspect --format '{{range .RepoDigests}}{{println .}}{{end}}' "$1" 2>/dev/null |
		sed -n 's/.*@\(sha256:[0-9a-f]\{64\}\)$/\1/p' | head -n 1
}

# Strip a pinned digest: nextcloud:28-apache@sha256:... -> nextcloud:28-apache
image_ref() { printf '%s' "${1%%@*}"; }

# mf_get FILE KEY: a string or number value from a manifest.
mf_get() { sed -n "s/^  \"$2\": \"\{0,1\}\([^\"]*\)\"\{0,1\},\{0,1\}\$/\1/p" "$1" | head -n 1; }

# Format 1 manifest key of a built-in image variable.
mf1_image_key() {
	case "$1" in NC_IMAGE) echo nextcloud ;; OO_IMAGE) echo onlyoffice ;; DB_IMAGE) echo db ;; esac
}

# manifest_image FILE KEY: the image (ref[@digest]) a manifest records
# for an image variable, or fails.
manifest_image() {
	local f="$1" key="$2" r d k
	r=$(mf_get "$f" "image.$key")
	d=$(mf_get "$f" "digest.$key")
	if [ -z "$r" ] && k=$(mf1_image_key "$key") && [ -n "$k" ]; then
		r=$(mf_get "$f" "${k}_image")
		d=$(mf_get "$f" "${k}_digest")
	fi
	case "$r" in "" | *[!A-Za-z0-9./:_-]*) return 1 ;; esac
	case "$d" in sha256:*) printf '%s@%s' "$r" "$d" ;; *) printf '%s' "$r" ;; esac
}

# write_manifest DIR: from the deploy's parameters and the images as
# deployed (MF_IMG[KEY], possibly name@digest). Reports each image's
# reference and digest ("CM:img=KEY|ref|digest").
declare -A MF_IMG=()
write_manifest() {
	local dir="$1" tmp key ref dig v
	tmp="$dir/.$MANIFEST_FILE.tmp"
	{
		echo "{"
		echo "  \"format\": 2,"
		echo "  \"tenant_id\": \"$(jesc "$(param TENANT_ID)")\","
		echo "  \"name\": \"$(jesc "$(param NAME)")\","
		echo "  \"display_name\": \"$(jesc "$(param DISPLAY_NAME)")\","
		echo "  \"admin_email\": \"$(jesc "$(param ADMIN_EMAIL)")\","
		echo "  \"template_slug\": \"$(jesc "$(param TEMPLATE_SLUG)")\","
		echo "  \"template_version\": $(param TEMPLATE_VERSION | tr -cd 0-9 | sed 's/^$/0/'),"
		for key in "${!MF_IMG[@]}"; do
			ref=$(image_ref "${MF_IMG[$key]}")
			dig=$(image_digest "${MF_IMG[$key]}")
			echo "  \"image.$key\": \"$(jesc "$ref")\","
			echo "  \"digest.$key\": \"$dig\","
		done
		for v in $(compgen -A variable RMM_PARAM_VAR_ || true); do
			key=${v#RMM_PARAM_VAR_}
			[ -n "${MF_IMG[$key]+x}" ] && continue
			case " $(param PORT_KEYS) " in
				*" $key "*) echo "  \"port.$key\": $(printf '%s' "${!v}" | tr -cd 0-9 | sed 's/^$/0/')," ;;
				*) case " $(param INPUT_KEYS) " in *" $key "*) echo "  \"var.$key\": \"$(jesc "${!v}")\"," ;; esac ;;
			esac
		done
		echo "  \"max_users\": $(param MAX_USERS | tr -cd 0-9 | sed 's/^$/0/'),"
		echo "  \"storage_gb\": $(param STORAGE_GB | tr -cd 0-9 | sed 's/^$/0/'),"
		echo "  \"backup_policy_id\": \"$(param BACKUP_POLICY_ID | tr -cd '0-9a-f-')\","
		echo "  \"updated_at\": \"$(date -u +%Y-%m-%dT%H:%M:%SZ)\""
		echo "}"
	} >"$tmp"
	chmod 644 "$tmp" && mv -f "$tmp" "$dir/$MANIFEST_FILE"
	for key in "${!MF_IMG[@]}"; do
		cm img "$key|$(image_ref "${MF_IMG[$key]}")|$(image_digest "${MF_IMG[$key]}")"
	done
	if [ -n "$(param SPEC_B64)" ]; then
		param SPEC_B64 | base64 -d >"$dir/.$TEMPLATE_FILE.tmp" 2>/dev/null &&
			chmod 644 "$dir/.$TEMPLATE_FILE.tmp" && mv -f "$dir/.$TEMPLATE_FILE.tmp" "$dir/$TEMPLATE_FILE"
	fi
	cm manifest 1
	echo "Manifest written: $dir/$MANIFEST_FILE"
}

# vip_held ADDR: 1 when ADDR is on one of this host's interfaces, else 0.
vip_held() {
	if ip -o -4 addr show 2>/dev/null | awk -v vip="$1" '{split($4, a, "/"); if (a[1] == vip) f=1} END {exit !f}'; then
		echo 1
	else
		echo 0
	fi
}
