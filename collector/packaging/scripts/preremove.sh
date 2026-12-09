#!/bin/sh
# preremove — stop the service on a real removal, keep it on upgrade.
#   deb: $1 = "remove" | "purge" | "upgrade";  rpm: $1 = 0 | 1
set -e
case "$1" in
  remove|purge|0)
    if command -v systemctl >/dev/null 2>&1; then
      systemctl disable --now rmmcollector.service >/dev/null 2>&1 || true
    fi ;;
esac
exit 0
