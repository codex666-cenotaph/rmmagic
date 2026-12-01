# manifest: write (or refresh) a tenant's manifest without redeploying.
# Back-fills tenants deployed before manifests existed. The images come
# from what is actually deployed (the stack's .env, the disk's truth), not
# from the server's record; they are reported back so the record follows.
NAME=$(param NAME)
P=$(param DATA_PATH)
safe_tenant_path "$P" "$NAME"
[ -f "$P/docker-compose.yml" ] || die "no stack at $P"
envval() { sed -n "s/^$1=//p" "$P/.env" 2>/dev/null | head -n 1; }
NCI=$(envval NC_IMAGE)
OOI=$(envval OO_IMAGE)
DBI=$(envval DB_IMAGE)
[ -n "$NCI" ] || NCI=$(param NC_IMAGE)
[ -n "$OOI" ] || OOI=$(param OO_IMAGE)
[ -n "$DBI" ] || DBI=$(param DB_IMAGE)
write_manifest "$P" "$NCI" "$OOI" "$DBI" "$(envval NC_PORT)" "$(envval OO_PORT)" "$(envval DB_PORT)"
echo "MANIFEST_OK"
