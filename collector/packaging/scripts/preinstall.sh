#!/bin/sh
# preinstall — create the unprivileged service account before the files
# land. No home, no shell, no group memberships.
set -e
if ! getent group rmmcollector >/dev/null 2>&1; then
  groupadd --system rmmcollector 2>/dev/null || addgroup --system rmmcollector
fi
if ! getent passwd rmmcollector >/dev/null 2>&1; then
  useradd --system --gid rmmcollector --no-create-home --home-dir /var/lib/rmmcollector \
    --shell /usr/sbin/nologin --comment "rmmagic hardware collector" rmmcollector 2>/dev/null \
  || adduser --system --ingroup rmmcollector --no-create-home --home /var/lib/rmmcollector \
    --shell /usr/sbin/nologin rmmcollector
fi
exit 0
