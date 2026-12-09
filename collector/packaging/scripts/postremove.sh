#!/bin/sh
# postremove — reload systemd; on purge drop the identity (its keys
# open the BMC passwords the server sends this collector) and the user.
set -e
if command -v systemctl >/dev/null 2>&1; then
  systemctl daemon-reload >/dev/null 2>&1 || true
fi
if [ "$1" = "purge" ]; then
  rm -rf /var/lib/rmmcollector
  userdel rmmcollector >/dev/null 2>&1 || true
  groupdel rmmcollector >/dev/null 2>&1 || true
fi
exit 0
