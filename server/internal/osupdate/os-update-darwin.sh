#!/bin/bash
# rmmagic OS updates (macOS): scan for and install macOS updates with
# softwareupdate(8).
#
# Parameters (set by the server):
#   RMM_PARAM_ACTION   scan | install | reboot
#   RMM_PARAM_INCLUDE  all | security        (install: which updates)
#   RMM_PARAM_UPGRADE  0 | 1                 (install: also install a new
#                                             major macOS version)
#   RMM_PARAM_REBOOT   never | if_required | always
#
# Apple doesn't classify updates by severity: "security" installs the
# macOS point releases of the installed major version and Apple's security
# responses (macOS point releases are where Apple ships its security fixes),
# and skips app updates such as Safari, Xcode tools and major upgrades.
#
# Results go to stdout as "OSU key=value" lines the server parses; one
# "OSU update=" line per pending update, tab-separated:
#   id  title  new-version  current-version  security(0/1)  category  reboot(0/1)
#
# Note: on Apple silicon, Apple requires the credentials of a volume owner
# (or an MDM) to install macOS updates from the command line. When that
# blocks the install, the run fails with softwareupdate's message; app
# updates still install.

ACTION="${RMM_PARAM_ACTION:-scan}"
INCLUDE="${RMM_PARAM_INCLUDE:-all}"
UPGRADE="${RMM_PARAM_UPGRADE:-0}"
REBOOT="${RMM_PARAM_REBOOT:-never}"
export LC_ALL=C
TAB=$'\t'

clean() { printf '%s' "$*" | tr '\t\r\n' '   '; }
out() { printf 'OSU %s=%s\n' "$1" "$(clean "$2")"; }
fail() { out error "$1"; exit 1; }
# upd id title new-version current-version security category reboot
upd() {
	local r="" f first=1
	for f in "$@"; do
		if [ "$first" = 1 ]; then r="$(clean "$f")" first=0; else r="$r$TAB$(clean "$f")"; fi
	done
	printf 'OSU update=%s\n' "$r"
}

[ "$(id -u)" = 0 ] || fail "the agent must run as root to manage OS updates"

CUR_VER="$(sw_vers -productVersion)"
CUR_MAJOR="${CUR_VER%%.*}"
out os_name "$(sw_vers -productName)"
out os_version "$CUR_VER"
out os_build "$(sw_vers -buildVersion)"
out class workstation
out source softwareupdate

# version_gt A B: A is a newer dotted version than B.
version_gt() {
	[ "$1" != "$2" ] && [ "$(printf '%s\n%s\n' "$1" "$2" | sort -t. -k1,1n -k2,2n -k3,3n | tail -n1)" = "$1" ]
}

# Parsed scan: parallel arrays, one entry per available update.
LABELS=() TITLES=() VERSIONS=() SECURITY_F=() CATS=() RESTART=()

scan() {
	LABELS=() TITLES=() VERSIONS=() SECURITY_F=() CATS=() RESTART=()
	local pending=0 security=0 latest="" upgrade=0
	echo "OSU scan_begin=1"
	#   * Label: macOS Sonoma 14.6.1-23G93
	#   	Title: macOS Sonoma 14.6.1, Version: 14.6.1, Size: 1234567KiB, Recommended: YES, Action: restart,
	local listing label="" line title version action sec cat restart cur
	listing="$(softwareupdate --list 2>&1)"
	while IFS= read -r line; do
		case "$line" in
		*"* Label: "*)
			label="${line#*Label: }"
			continue
			;;
		*"Title: "*) ;;
		*) continue ;;
		esac
		[ -z "$label" ] && continue
		title="$(printf '%s' "$line" | sed -n 's/.*Title: \([^,]*\),.*/\1/p')"
		version="$(printf '%s' "$line" | sed -n 's/.*Version: \([^,]*\),.*/\1/p')"
		action="$(printf '%s' "$line" | sed -n 's/.*Action: \([^,]*\),.*/\1/p')"
		sec=0 cat=update restart=0 cur=""
		[ "$action" = restart ] && restart=1
		case "$title" in
		macOS*)
			cur="$CUR_VER"
			if [ -n "$version" ] && [ "${version%%.*}" -gt "$CUR_MAJOR" ] 2>/dev/null; then
				cat=upgrade upgrade=1
			else
				cat=security sec=1
			fi
			if [ -n "$version" ] && { [ -z "$latest" ] || version_gt "$version" "$latest"; }; then
				latest="$version"
			fi
			;;
		*Security*)
			cat=security sec=1 cur="$CUR_VER"
			;;
		esac
		LABELS+=("$label")
		TITLES+=("$title")
		VERSIONS+=("$version")
		SECURITY_F+=("$sec")
		CATS+=("$cat")
		RESTART+=("$restart")
		pending=$((pending + 1))
		[ "$sec" = 1 ] && security=$((security + 1))
		upd "$label" "$title $version" "$version" "$cur" "$sec" "$cat" "$restart"
		label=""
	done <<<"$listing"
	if [ -n "$latest" ] && version_gt "$latest" "$CUR_VER"; then out latest_version "$latest"; fi
	out upgrade_available "$upgrade"
	out pending "$pending"
	out security "$security"
	# softwareupdate has no "restart pending" query; an install run reports it.
	out reboot_required 0
	PENDING="$pending"
}

case "$ACTION" in
scan)
	scan
	exit 0
	;;
reboot)
	# A minute's grace so this result reaches the server first.
	echo "restarting in 1 minute"
	out rebooting 1
	shutdown -r +1 >/dev/null 2>&1 &
	exit 0
	;;
install)
	scan >/dev/null
	before="$PENDING"
	rc=0
	need_restart=0
	picked=0
	for i in "${!LABELS[@]}"; do
		cat="${CATS[$i]}"
		if [ "$cat" = upgrade ] && [ "$UPGRADE" != 1 ]; then
			echo "skipping major upgrade ${TITLES[$i]} (upgrades not enabled)"
			continue
		fi
		if [ "$INCLUDE" = security ] && [ "$cat" = update ]; then
			echo "skipping ${TITLES[$i]} (security updates only)"
			continue
		fi
		picked=$((picked + 1))
		echo "== installing ${TITLES[$i]} ${VERSIONS[$i]} =="
		if softwareupdate --install "${LABELS[$i]}" --agree-to-license --no-scan 2>&1; then
			[ "${RESTART[$i]}" = 1 ] && need_restart=1
		else
			rc=1
		fi
	done
	[ "$picked" = 0 ] && echo "no updates to install"
	scan
	installed=$((before - PENDING))
	[ "$installed" -lt 0 ] && installed=0
	out installed "$installed"
	if [ "$rc" = 0 ]; then out install_status ok; else out install_status failed; fi
	if [ "$REBOOT" = always ] || { [ "$REBOOT" = if_required ] && [ "$need_restart" = 1 ]; }; then
		out rebooting 1
		shutdown -r +1 >/dev/null 2>&1 &
	elif [ "$need_restart" = 1 ]; then
		out reboot_required 1
	fi
	exit "$rc"
	;;
*)
	fail "unknown action '$ACTION'"
	;;
esac
