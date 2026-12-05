#!/bin/bash
# rmmagic OS updates (Linux): scan for and install operating system updates
# with the distribution's package manager (apt, dnf, yum or zypper).
#
# Parameters (set by the server):
#   RMM_PARAM_ACTION   scan | install | reboot
#   RMM_PARAM_INCLUDE  all | security        (install: which updates)
#   RMM_PARAM_UPGRADE  0 | 1                 (install: also do a release
#                                             upgrade where supported)
#   RMM_PARAM_REBOOT   never | if_required | always
#
# Results go to stdout as "OSU key=value" lines the server parses; one
# "OSU update=" line per pending update, tab-separated:
#   id  title  new-version  current-version  security(0/1)  category  reboot(0/1)
# Everything else on stdout is the human-readable log of the run.

ACTION="${RMM_PARAM_ACTION:-scan}"
INCLUDE="${RMM_PARAM_INCLUDE:-all}"
UPGRADE="${RMM_PARAM_UPGRADE:-0}"
REBOOT="${RMM_PARAM_REBOOT:-never}"
export DEBIAN_FRONTEND=noninteractive LC_ALL=C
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

if [ "$(id -u)" != 0 ]; then
	fail "the agent must run as root to manage OS updates"
fi

# --- OS identity -------------------------------------------------------------

os_info() {
	local name="Linux" version="" id=""
	if [ -r /etc/os-release ]; then
		# shellcheck disable=SC1091
		name="$(. /etc/os-release; echo "${NAME:-Linux}")"
		id="$(. /etc/os-release; echo "${ID:-}")"
		version="$(. /etc/os-release; echo "${VERSION_ID:-}")"
		case "$id" in
		ubuntu)
			# VERSION="22.04.4 LTS (Jammy Jellyfish)" carries the point release.
			version="$(. /etc/os-release; v="${VERSION:-$VERSION_ID}"; echo "${v%% (*}")"
			;;
		debian)
			[ -r /etc/debian_version ] && version="$(cat /etc/debian_version)"
			;;
		esac
	fi
	out os_name "$name"
	out os_version "$version"
	out os_build "$(uname -r)"
	OS_ID="$id"

	# A graphical default target means someone sits at this machine.
	local class=server
	if command -v systemctl >/dev/null 2>&1 &&
		[ "$(systemctl get-default 2>/dev/null)" = "graphical.target" ]; then
		class=workstation
	fi
	out class "$class"
}

# --- package manager detection -----------------------------------------------

if command -v apt-get >/dev/null 2>&1; then
	PM=apt
elif command -v dnf >/dev/null 2>&1; then
	PM=dnf
elif command -v yum >/dev/null 2>&1; then
	PM=yum
elif command -v zypper >/dev/null 2>&1; then
	PM=zypper
else
	PM=""
fi

# --- scan ----------------------------------------------------------------------

# Each scan_* function prints the "OSU update=" lines and sets
# PENDING / SECURITY counts and SEC_PKGS (security package names).

scan_apt() {
	if ! apt-get update -qq >/tmp/rmm-osu-apt.log 2>&1; then
		echo "apt-get update reported problems:"
		tail -n 20 /tmp/rmm-osu-apt.log
	fi
	rm -f /tmp/rmm-osu-apt.log
	# Simulate the upgrade: exactly what an install would do.
	#   Inst libc6 [2.35-0ubuntu3.6] (2.35-0ubuntu3.7 Ubuntu:22.04/jammy-updates, Ubuntu:22.04/jammy-security [amd64])
	local line name cur new origin sec cat reboot
	while IFS= read -r line; do
		case "$line" in Inst\ *) ;; *) continue ;; esac
		name="$(printf '%s' "$line" | awk '{print $2}')"
		cur="$(printf '%s' "$line" | sed -n 's/^Inst [^ ]* \[\([^]]*\)\].*/\1/p')"
		new="$(printf '%s' "$line" | sed -n 's/^Inst [^(]*(\([^ ]*\) .*/\1/p')"
		origin="$(printf '%s' "$line" | sed -n 's/^Inst [^(]*([^ ]* \(.*\))$/\1/p')"
		sec=0
		cat=update
		case "$origin" in *-security*) sec=1 cat=security ;; esac
		reboot=0
		case "$name" in linux-image-* | linux-modules-* | linux-firmware | libc6 | systemd | dbus) reboot=1 ;; esac
		PENDING=$((PENDING + 1))
		[ "$sec" = 1 ] && SECURITY=$((SECURITY + 1)) && SEC_PKGS="$SEC_PKGS $name"
		upd "$name" "$name $new" "$new" "$cur" "$sec" "$cat" "$reboot"
	done < <(apt-get -s -o Debug::NoLocking=1 --with-new-pkgs upgrade 2>/dev/null)

	# Ubuntu: a newer release (per /etc/update-manager/release-upgrades,
	# normally the next LTS).
	if [ "$OS_ID" = ubuntu ] && command -v do-release-upgrade >/dev/null 2>&1; then
		local rel
		rel="$(do-release-upgrade -c 2>/dev/null | sed -n "s/^New release '\([^']*\)' available.*/\1/p" | head -n1)"
		if [ -n "$rel" ]; then
			out latest_version "$rel"
			out upgrade_available 1
			upd "release-upgrade" "Ubuntu $rel" "$rel" "$(. /etc/os-release; echo "$VERSION_ID")" 0 upgrade 1
		fi
	fi
}

# dnf/yum: "name.arch  version  repo" lines; the --security run lists the
# security subset in the same format.
rpm_updates() {
	"$PM" -q -y "$@" check-update 2>/dev/null |
		awk 'NF==3 && $1 ~ /\./ && $2 ~ /[0-9]/ {print $1, $2} /^Obsoleting/ {exit}'
}

scan_rpm() {
	local -A current=() security=()
	local nev ver line name arch
	while IFS="$TAB" read -r nev ver; do current["$nev"]="$ver"; done \
		< <(rpm -qa --qf "%{NAME}.%{ARCH}$TAB%{VERSION}-%{RELEASE}\n" 2>/dev/null)
	while read -r nev _; do security["$nev"]=1; done < <(rpm_updates --security)
	local latest_rel=""
	while read -r nev ver; do
		[ -z "$nev" ] && continue
		name="${nev%.*}"
		local sec=0 cat=update reboot=0
		[ -n "${security[$nev]:-}" ] && sec=1 cat=security
		case "$name" in kernel | kernel-core | kernel-* | glibc | systemd | linux-firmware) reboot=1 ;; esac
		# The distribution's *-release package carries the point release
		# (e.g. almalinux-release 9.5).
		case "$name" in *-release | redhat-release*) latest_rel="${ver%%-*}" ;; esac
		PENDING=$((PENDING + 1))
		[ "$sec" = 1 ] && SECURITY=$((SECURITY + 1))
		upd "$nev" "$name $ver" "$ver" "${current[$nev]:-}" "$sec" "$cat" "$reboot"
	done < <(rpm_updates)
	[ -n "$latest_rel" ] && out latest_version "$latest_rel"
}

scan_zypper() {
	zypper -q -n refresh >/dev/null 2>&1
	# v | Repository | Name | Current Version | Available Version | Arch
	local line repo name cur new arch reboot
	while IFS='|' read -r _ repo name cur new arch; do
		name="$(echo "$name" | xargs)"
		cur="$(echo "$cur" | xargs)"
		new="$(echo "$new" | xargs)"
		[ -z "$name" ] && continue
		reboot=0
		case "$name" in kernel-* | glibc | systemd) reboot=1 ;; esac
		PENDING=$((PENDING + 1))
		upd "$name" "$name $new" "$new" "$cur" "0" "update" "$reboot"
	done < <(zypper -q -n list-updates 2>/dev/null | grep '^v ')
	SECURITY="$(zypper -q -n list-patches --category security 2>/dev/null | grep -c '| needed')"
}

reboot_needed() {
	case "$PM" in
	apt) [ -f /var/run/reboot-required ] ;;
	dnf | yum)
		if command -v needs-restarting >/dev/null 2>&1; then
			! needs-restarting -r >/dev/null 2>&1
		else
			"$PM" needs-restarting -r >/dev/null 2>&1
			[ $? = 1 ]
		fi
		;;
	zypper)
		zypper needs-rebooting >/dev/null 2>&1
		[ $? = 102 ]
		;;
	*) false ;;
	esac
}

scan() {
	PENDING=0 SECURITY=0 SEC_PKGS=""
	echo "OSU scan_begin=1"
	out source "$PM"
	case "$PM" in
	apt) scan_apt ;;
	dnf | yum) scan_rpm ;;
	zypper) scan_zypper ;;
	esac
	out pending "$PENDING"
	out security "$SECURITY"
	if reboot_needed; then out reboot_required 1; else out reboot_required 0; fi
}

# --- install -----------------------------------------------------------------

install_updates() {
	local rc=0
	echo "== installing OS updates ($PM, include=$INCLUDE) =="
	case "$PM" in
	apt)
		local opts=(-y -q -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold)
		if [ "$INCLUDE" = security ]; then
			if [ -n "${SEC_PKGS// /}" ]; then
				# shellcheck disable=SC2086
				apt-get "${opts[@]}" install --only-upgrade $SEC_PKGS || rc=$?
			else
				echo "no security updates pending"
			fi
		else
			apt-get "${opts[@]}" --with-new-pkgs upgrade || rc=$?
		fi
		;;
	dnf | yum)
		if [ "$INCLUDE" = security ]; then
			"$PM" -y upgrade --security || rc=$?
		else
			"$PM" -y upgrade || rc=$?
		fi
		;;
	zypper)
		if [ "$INCLUDE" = security ]; then
			zypper -n patch --category security
		else
			zypper -n update
		fi
		rc=$?
		# 100-104 are informational ("reboot needed", "restart zypper").
		[ "$rc" -ge 100 ] && [ "$rc" -le 104 ] && rc=0
		;;
	esac

	if [ "$rc" = 0 ] && [ "$UPGRADE" = 1 ]; then
		if [ "$OS_ID" = ubuntu ] && command -v do-release-upgrade >/dev/null 2>&1; then
			if do-release-upgrade -c >/dev/null 2>&1; then
				echo "== release upgrade =="
				do-release-upgrade -f DistUpgradeViewNonInteractive || rc=$?
				out upgraded 1
			fi
		else
			echo "release upgrades are not automated for this distribution; installed updates only"
		fi
	fi
	return "$rc"
}

# --- main --------------------------------------------------------------------

os_info

if [ "$ACTION" = reboot ]; then
	# A minute's grace so this result reaches the server first.
	if reboot_needed 2>/dev/null; then echo "a restart was pending"; fi
	echo "restarting in 1 minute"
	out rebooting 1
	shutdown -r +1 "rmmagic: restart requested from the dashboard" >/dev/null 2>&1 ||
		(sleep 60 && systemctl reboot) >/dev/null 2>&1 &
	exit 0
fi

[ -z "$PM" ] && fail "no supported package manager (apt, dnf, yum, zypper) found"

case "$ACTION" in
scan)
	scan
	exit 0
	;;
install)
	# Scan first (in this shell, so SEC_PKGS is kept): the security subset
	# for apt and the before-count come from it.
	scan >/tmp/rmm-osu-before.txt
	before="$(sed -n 's/^OSU pending=//p' /tmp/rmm-osu-before.txt)"
	rm -f /tmp/rmm-osu-before.txt
	install_updates
	rc=$?
	scan
	after="$PENDING"
	installed=$(( ${before:-0} - after ))
	[ "$installed" -lt 0 ] && installed=0
	out installed "$installed"
	if [ "$rc" = 0 ]; then out install_status ok; else out install_status failed; fi

	if [ "$REBOOT" = always ] || { [ "$REBOOT" = if_required ] && reboot_needed; }; then
		# A minute's grace so this result reaches the server first.
		out rebooting 1
		shutdown -r +1 "rmmagic: restarting to finish OS updates" >/dev/null 2>&1 ||
			(sleep 60 && systemctl reboot) >/dev/null 2>&1 &
	fi
	exit "$rc"
	;;
*)
	fail "unknown action '$ACTION'"
	;;
esac
