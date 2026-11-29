# browse: list subdirectories of a path (data-root folder picker).
P=$(param PATH)
case "$P" in /*) ;; *) die "path must be absolute" ;; esac
if [ ! -d "$P" ]; then
	cm exists 0
	exit 0
fi
cm exists 1
find "$P" -mindepth 1 -maxdepth 1 -type d -printf '%f\n' 2>/dev/null | LC_ALL=C sort | head -n 500 |
	while IFS= read -r d; do cm dir "$d"; done
