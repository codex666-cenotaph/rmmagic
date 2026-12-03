# manifest: write (or refresh) a tenant's manifest without redeploying.
# Back-fills tenants deployed before manifests existed. The images come
# from what is actually deployed (the stack's .env, the disk's truth), not
# from the server's record; they are reported back so the record follows.
NAME=$(param NAME)
P=$(param DATA_PATH)
safe_tenant_path "$P" "$NAME"
[ -f "$P/docker-compose.yml" ] || die "no stack at $P"
# KEY=value or KEY='value' from the stack's .env.
envval() { sed -n "s/^$1=//p" "$P/.env" 2>/dev/null | head -n 1 | sed "s/^'\(.*\)'\$/\1/"; }
for key in $(param IMAGE_KEYS); do
	v=$(envval "$key")
	[ -n "$v" ] || v=$(param "VAR_$key")
	MF_IMG[$key]=$v
done
for key in $(param PORT_KEYS); do
	v=$(envval "$key")
	[ -n "$v" ] && export "RMM_PARAM_VAR_$key=$v"
done
write_manifest "$P"
echo "MANIFEST_OK"
