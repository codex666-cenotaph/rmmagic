#!/bin/sh
# postinstall — deb postinst / rpm %post.
#   deb: $1 = "configure", $2 = previous version on upgrade
#   rpm: $1 = 1 (install) | 2 (upgrade)
set -e

upgrade=0
if [ "$1" = "configure" ]; then
  [ -n "$2" ] && upgrade=1
elif [ "$1" -ge 2 ] 2>/dev/null; then
  upgrade=1
fi

install -d -m 0700 -o rmmcollector -g rmmcollector /var/lib/rmmcollector

if command -v systemctl >/dev/null 2>&1; then
  systemctl daemon-reload >/dev/null 2>&1 || true
fi

if [ "$upgrade" -eq 1 ]; then
  if command -v systemctl >/dev/null 2>&1; then
    systemctl try-restart rmmcollector.service >/dev/null 2>&1 || true
  fi
else
  cat <<'MSG'
rmmcollector installed. Enroll it with a *collector* enrollment token
(dashboard: Hardware > Collectors > Add collector), then start it:

  sudo rmmcollector enroll --server https://YOUR_SERVER --token rmme_...
  sudo systemctl enable --now rmmcollector

Install the collector on a dedicated host in the management network,
not on a monitored server or a cloud server.
MSG
fi
exit 0
