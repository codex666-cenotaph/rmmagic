package cloud

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

func builtinSpec(t *testing.T) TemplateSpec {
	t.Helper()
	b, ok := BuiltinByKey(BuiltinNextcloud)
	if !ok {
		t.Fatal("built-in template missing")
	}
	return b.TemplateSpec
}

func TestNormalizeHostname(t *testing.T) {
	for in, want := range map[string]string{
		"Cloud.Example.COM.": "cloud.example.com",
		" a-b.example.nl ":   "a-b.example.nl",
	} {
		got, err := NormalizeHostname(in)
		if err != nil || got != want {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "localhost", "*.example.com", "-a.example.com", "a..b", "10.0.0.1", "a_b.example.com"} {
		if _, err := NormalizeHostname(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestGeneratedHostnames(t *testing.T) {
	got := GeneratedHostnames("acme", builtinSpec(t), "cloud.msp.nl")
	want := map[string]string{"NC_PORT": "acme.cloud.msp.nl", "OO_PORT": "acme-oo.cloud.msp.nl"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	spec := builtinSpec(t)
	spec.Ports = append([]TemplatePort{}, spec.Ports...)
	spec.Ports[1].Subdomain = "office"
	if h := GeneratedHostnames("acme", spec, "c.nl")["OO_PORT"]; h != "acme-office.c.nl" {
		t.Errorf("subdomain override: %q", h)
	}
	if len(GeneratedHostnames("acme", spec, "")) != 0 {
		t.Error("no base domain must give no names")
	}
}

func TestClusterAccess(t *testing.T) {
	spec := builtinSpec(t)
	cl := store.CloudCluster{ID: uuid.New(), BaseDomain: "cloud.msp.nl", PublicIP: "203.0.113.10"}
	proxy := store.CloudServer{PublicHost: "proxy01", PrivateAddress: "10.0.0.2"}
	srv := store.CloudServer{PublicHost: "node01.lan"}
	now := time.Now()
	custom := []store.CloudTenantDomain{
		{Hostname: "cloud.klant.nl", PortKey: "NC_PORT", Kind: "custom", Status: "verified", CreatedAt: now},
		{Hostname: "later.klant.nl", PortKey: "NC_PORT", Kind: "custom", Status: "verified", CreatedAt: now.Add(time.Hour)},
		{Hostname: "pending.klant.nl", PortKey: "OO_PORT", Kind: "custom", Status: "pending_dns", CreatedAt: now},
	}
	a := ClusterAccess(cl, []store.CloudServer{proxy}, srv, "acme", spec, custom)
	if a.Scheme != "https" || a.PrimaryURL != "https://cloud.klant.nl" {
		t.Fatalf("access = %+v", a)
	}
	if a.URLs["OO_PORT"] != "https://acme-oo.cloud.msp.nl" {
		t.Errorf("OO url %q", a.URLs["OO_PORT"])
	}
	if _, ok := a.URLs["DB_PORT"]; ok {
		t.Error("private port got a URL")
	}
	doms := strings.Join(a.Domains, " ")
	for _, want := range []string{"acme.cloud.msp.nl", "acme-oo.cloud.msp.nl", "cloud.klant.nl", "later.klant.nl", "node01.lan"} {
		if !strings.Contains(doms, want) {
			t.Errorf("domains %q lack %s", doms, want)
		}
	}
	if strings.Contains(doms, "pending.klant.nl") {
		t.Error("unverified name is trusted")
	}
	if strings.Join(a.TrustedProxies, " ") != "10.0.0.2" {
		t.Errorf("proxies %v", a.TrustedProxies)
	}
	p := a.Params()
	if p["VAR_URL_NC_PORT"] != "https://cloud.klant.nl" || p["VAR_PUBLIC_SCHEME"] != "https" || p["ACCESS_HASH"] == "" {
		t.Errorf("params %v", p)
	}
	// Same input, same hash; a new name changes it.
	if ClusterAccess(cl, []store.CloudServer{proxy}, srv, "acme", spec, custom).Hash() != a.Hash() {
		t.Error("hash not stable")
	}
	if ClusterAccess(cl, []store.CloudServer{proxy}, srv, "acme", spec, custom[:1]).Hash() == a.Hash() {
		t.Error("hash ignores host names")
	}

	d := DirectAccess(store.CloudServer{PublicHost: "cloud01"}, spec, map[string]int{"NC_PORT": 8100, "OO_PORT": 8200})
	if d.PrimaryURL != "http://cloud01:8100" || d.URLs["OO_PORT"] != "http://cloud01:8200" {
		t.Errorf("direct %+v", d)
	}
}

func TestBuildCaddyConfig(t *testing.T) {
	cl := store.CloudCluster{ACMEEmail: "ops@msp.nl", ACMECA: "https://acme-staging-v02.api.letsencrypt.org/directory"}
	routes := []ProxyRoute{
		{Hostname: "acme.cloud.msp.nl", Upstream: "10.0.0.5:8100"},
		{Hostname: "cloud.klant.nl", Upstream: "10.0.0.5:8100", ACMEDNS: &ACMEDNSAccount{
			Username: "u", Password: "p", Subdomain: "s", FullDomain: "s.acme.msp.nl", ServerURL: "https://acme.msp.nl"}},
	}
	raw, err := BuildCaddyConfig(cl, routes, nil)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := BuildCaddyConfig(cl, routes, nil)
	if string(raw) != string(again) || ConfigHash(raw) != ConfigHash(again) {
		t.Fatal("config not deterministic")
	}
	var cfg struct {
		Apps struct {
			HTTP struct {
				Servers map[string]struct {
					Listen []string `json:"listen"`
					Routes []struct {
						Match []struct {
							Host []string `json:"host"`
						} `json:"match"`
						Handle []struct {
							Handler   string `json:"handler"`
							Upstreams []struct {
								Dial string `json:"dial"`
							} `json:"upstreams"`
						} `json:"handle"`
					} `json:"routes"`
					AutoHTTPS any `json:"automatic_https"`
				} `json:"servers"`
			} `json:"http"`
			TLS struct {
				Automation struct {
					Policies []struct {
						Subjects []string `json:"subjects"`
						Issuers  []struct {
							Module     string `json:"module"`
							Email      string `json:"email"`
							CA         string `json:"ca"`
							Challenges *struct {
								DNS struct {
									Provider map[string]string `json:"provider"`
								} `json:"dns"`
							} `json:"challenges"`
						} `json:"issuers"`
					} `json:"policies"`
				} `json:"automation"`
			} `json:"tls"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	srv := cfg.Apps.HTTP.Servers["tenants"]
	if len(srv.Routes) != 2 || srv.Routes[1].Match[0].Host[0] != "cloud.klant.nl" ||
		srv.Routes[0].Handle[0].Handler != "reverse_proxy" || srv.Routes[0].Handle[0].Upstreams[0].Dial != "10.0.0.5:8100" {
		t.Fatalf("routes: %s", raw)
	}
	if srv.AutoHTTPS != nil {
		t.Error("automatic https disabled with routes present")
	}
	pol := cfg.Apps.TLS.Automation.Policies
	if len(pol) != 2 || pol[0].Subjects[0] != "cloud.klant.nl" || pol[0].Issuers[0].Challenges == nil {
		t.Fatalf("policies: %s", raw)
	}
	prov := pol[0].Issuers[0].Challenges.DNS.Provider
	if prov["name"] != "acmedns" || prov["username"] != "u" || prov["server_url"] != "https://acme.msp.nl" {
		t.Errorf("dns provider %v", prov)
	}
	if def := pol[1]; len(def.Subjects) != 0 || def.Issuers[0].Email != "ops@msp.nl" || def.Issuers[0].CA != cl.ACMECA {
		t.Errorf("default policy %+v", def)
	}

	empty, _ := BuildCaddyConfig(cl, nil, nil)
	if !strings.Contains(string(empty), `"automatic_https"`) {
		t.Errorf("empty config should disable automatic https:\n%s", empty)
	}
}

type fakeResolver struct {
	hosts  map[string][]string
	cnames map[string]string
}

func (f fakeResolver) LookupHost(_ context.Context, h string) ([]string, error) {
	if a, ok := f.hosts[h]; ok {
		return a, nil
	}
	return nil, errors.New("no such host")
}

func (f fakeResolver) LookupCNAME(_ context.Context, h string) (string, error) {
	if c, ok := f.cnames[h]; ok {
		return c, nil
	}
	return "", errors.New("no such host")
}

func TestVerifyDomain(t *testing.T) {
	r := fakeResolver{
		hosts: map[string][]string{
			"ok.klant.nl":    {"203.0.113.10"},
			"mixed.klant.nl": {"203.0.113.10", "2001:db8::1"},
			"other.klant.nl": {"198.51.100.1"},
		},
		cnames: map[string]string{"_acme-challenge.dns.klant.nl": "abc.acme.msp.nl."},
	}
	target := "abc.acme.msp.nl"
	cases := []struct {
		d  store.CloudTenantDomain
		ok bool
	}{
		{store.CloudTenantDomain{Hostname: "ok.klant.nl", Validation: "http01"}, true},
		{store.CloudTenantDomain{Hostname: "mixed.klant.nl", Validation: "http01"}, false},
		{store.CloudTenantDomain{Hostname: "other.klant.nl", Validation: "http01"}, false},
		{store.CloudTenantDomain{Hostname: "missing.klant.nl", Validation: "http01"}, false},
		{store.CloudTenantDomain{Hostname: "dns.klant.nl", Validation: "dns01", ACMEDNSTarget: &target}, true},
		{store.CloudTenantDomain{Hostname: "ok.klant.nl", Validation: "dns01", ACMEDNSTarget: &target}, false},
	}
	for _, c := range cases {
		err := VerifyDomain(context.Background(), r, c.d, "203.0.113.10")
		if (err == nil) != c.ok {
			t.Errorf("%s/%s: err = %v", c.d.Hostname, c.d.Validation, err)
		}
	}
}

// TestReconfigureBuiltin: a deployed stack learns its cluster addresses
// without a restart: .env gets the https URLs and the post-install hook
// points Nextcloud and Euro-Office at them, trusting the proxy.
func TestReconfigureBuiltin(t *testing.T) {
	log := fakeDocker(t)
	path := filepath.Join(t.TempDir(), "acme")
	params := builtinParams(t, path)
	if out, err := runScript(t, ActionProvision, params); err != nil {
		t.Fatalf("provision: %v\n%s", err, out)
	}
	_ = os.Truncate(log, 0)

	spec := builtinSpec(t)
	cl := store.CloudCluster{BaseDomain: "cloud.msp.nl", PublicIP: "203.0.113.10"}
	proxy := store.CloudServer{PrivateAddress: "10.0.0.2"}
	SetAccessParams(params, ClusterAccess(cl, []store.CloudServer{proxy}, store.CloudServer{PublicHost: "cloud01.example.nl"}, "acme", spec, nil))
	out, err := runScript(t, ActionReconfigure, params)
	if err != nil || !strings.Contains(out, "RECONFIGURED_OK") {
		t.Fatalf("reconfigure: %v\n%s", err, out)
	}
	calls, _ := os.ReadFile(log)
	for _, want := range []string{
		"overwrite.cli.url --value=https://acme.cloud.msp.nl",
		"DocumentServerUrl --value=https://acme-oo.cloud.msp.nl/",
		"overwriteprotocol --value=https",
		"trusted_proxies 0 --value=10.0.0.2",
		"--value=acme-oo.cloud.msp.nl",
	} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("missing occ call %q\n%s", want, calls)
		}
	}
	for _, never := range []string{"compose up", "compose down", "compose pull"} {
		if strings.Contains(string(calls), never) {
			t.Errorf("reconfigure ran %q", never)
		}
	}
	env, _ := os.ReadFile(filepath.Join(path, ".env"))
	for _, want := range []string{"URL_NC_PORT='https://acme.cloud.msp.nl'", "PUBLIC_SCHEME='https'", "NC_PORT='8100'"} {
		if !strings.Contains(string(env), want) {
			t.Errorf(".env missing %s\n%s", want, env)
		}
	}
}

// TestProxySyncScript runs proxy_sync against a fake docker: the config
// is validated before it is installed, then the proxy is started.
func TestProxySyncScript(t *testing.T) {
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "docker.log")
	// Fake docker: the published image carries the label in bin/label;
	// local builds exist once bin/built-<tag> does.
	stub := `#!/bin/sh
B="` + bin + `"
echo "$*" >> "` + log + `"
case "$*" in
  "pull "*) [ -n "${FAIL_PULL:-}" ] && exit 1; touch "$B/pulled"; exit 0 ;;
  "image inspect -f {{index"*) cat "$B/label" 2>/dev/null; exit 0 ;;
  "image inspect -f {{.Id}}"*) echo sha256:img; exit 0 ;;
  "image inspect ghcr"*) [ -f "$B/pulled" ]; exit $? ;;
  "image inspect "*) img=$(echo "$*" | awk '{print $3}' | tr '/:' '__'); [ -f "$B/built-$img" ]; exit $? ;;
  "inspect rmm-vrrp") [ -f "$B/vrrp-on" ]; exit $? ;;
  "rm -f rmm-vrrp") rm -f "$B/vrrp-on"; exit 0 ;;
  "build "*) cat > "$B/Dockerfile"
             tag=$(echo "$*" | sed 's/.* -t \([^ ]*\).*/\1/' | tr '/:' '__'); touch "$B/built-$tag"; exit 0 ;;
  *"caddy validate"*) [ -n "${FAIL_VALIDATE:-}" ] && { echo "bad config"; exit 1; }; exit 0 ;;
  *"--network host"*"keepalived -t"*) exit 0 ;;
  *"keepalived -t"*) echo "interface eth7 doesn't exist"; exit 1 ;;
  *"{{.State.Running}}"*) [ -f "$B/started" ] && echo true || exit 1; exit 0 ;;
  *"{{.RestartCount}}"*) echo 0; exit 0 ;;
  "run -d"*) touch "$B/started"
             for a; do case "$a" in *:/etc/keepalived) echo MASTER > "${a%%:*}/state"; touch "$B/vrrp-on" ;; esac; done
             echo cid; exit 0 ;;
  *"caddy version"*) echo "v2.11.9 h1:abc"; exit 0 ;;
  *"{{.Image}}"*) exit 1 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	// Fake ip: the VIP is on eth7 once bin/vip-on exists.
	ipStub := "#!/bin/sh\ncase \"$*\" in\n  \"-o route get\"*) echo \"192.168.5.250 dev eth7 src 192.168.5.65 uid 0\" ;;\n" +
		"  \"-o -4 addr show\") echo \"2: eth7    inet 192.168.5.65/24 brd 192.168.5.255 scope global eth7\"\n" +
		"    [ -f \"" + bin + "/vip-on\" ] && echo \"2: eth7    inet 192.168.5.250/32 scope global eth7\" ;;\nesac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "ip"), []byte(ipStub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("CM_RW_PROBE", filepath.Join(t.TempDir(), "probe"))
	dir := filepath.Join(t.TempDir(), "proxy")
	t.Setenv("CM_PROXY_DIR", dir)
	calls := func() string { b, _ := os.ReadFile(log); return string(b) }
	cfg, _ := BuildCaddyConfig(store.CloudCluster{}, []ProxyRoute{{Hostname: "a.b.nl", Upstream: "10.0.0.1:8100"}}, nil)
	params := ProxySyncParams(store.CloudCluster{ID: uuid.New()}, cfg, []ProxyRoute{{Hostname: "a.b.nl"}}, "")
	if params["CADDY_BUILD_ID"] != CaddyBuildID() || params["VIP"] != "" || params["SECRET_VRRP_CONF_B64"] != "" {
		t.Fatalf("params %v", params)
	}
	os.WriteFile(filepath.Join(bin, "label"), []byte(CaddyBuildID()), 0o644)

	t.Setenv("FAIL_VALIDATE", "1")
	if out, err := runScript(t, ActionProxySync, params); err == nil || !strings.Contains(out, "does not validate") {
		t.Fatalf("invalid config accepted: %v\n%s", err, out)
	}
	t.Setenv("FAIL_VALIDATE", "")
	out, err := runScript(t, ActionProxySync, params)
	if err != nil || !strings.Contains(out, "PROXY_SYNC_OK") {
		t.Fatalf("proxy_sync: %v\n%s", err, out)
	}
	kvs := ParseOutput(out)
	if v, _ := firstValue(kvs, "caddy_version"); v != "v2.11.9" {
		t.Errorf("caddy_version %q", v)
	}
	if v, _ := firstValue(kvs, "config_hash"); v != params["CONFIG_HASH"] {
		t.Errorf("config_hash %q", v)
	}
	if _, has := firstValue(kvs, "vrrp_state"); has {
		t.Error("vrrp_state reported without a floating IP")
	}
	got, _ := os.ReadFile(filepath.Join(dir, "etc", "caddy.json"))
	want, _ := base64.StdEncoding.DecodeString(params["SECRET_CONFIG_B64"])
	if string(got) != string(want) {
		t.Error("installed config differs")
	}
	if !strings.Contains(calls(), "--network host") || !strings.Contains(calls(), CaddyImage+" caddy run") {
		t.Errorf("proxy not started from the published image on the host network:\n%s", calls())
	}
	if strings.Contains(calls(), "build ") {
		t.Errorf("image built although the published one is current:\n%s", calls())
	}

	// The published image predates the Dockerfile: the proxy server builds
	// the current one under a local tag carrying the build label.
	os.WriteFile(filepath.Join(bin, "label"), []byte("0123456789ab"), 0o644)
	os.Remove(log)
	out, err = runScript(t, ActionProxySync, params)
	local := "rmmagic-caddy:" + CaddyBuildID()
	if err != nil || !strings.Contains(out, "PROXY_SYNC_OK") || !strings.Contains(out, "Building the proxy image") {
		t.Fatalf("proxy_sync with an outdated image: %v\n%s", err, out)
	}
	if !strings.Contains(calls(), "build -q -t "+local+" --label rmmagic.build="+CaddyBuildID()+" -") ||
		!strings.Contains(calls(), local+" caddy run") {
		t.Errorf("current image not built and used:\n%s", calls())
	}
	if df, _ := os.ReadFile(filepath.Join(bin, "Dockerfile")); strings.TrimSpace(string(df)) != strings.TrimSpace(caddyDockerfile) {
		t.Errorf("built from another Dockerfile:\n%s", df)
	}
	// Built once: the next sync uses the local build.
	os.Remove(log)
	if out, err = runScript(t, ActionProxySync, params); err != nil || !strings.Contains(out, "using the local build") {
		t.Fatalf("second sync: %v\n%s", err, out)
	}
	if strings.Contains(calls(), "build ") {
		t.Errorf("rebuilt although a local build exists:\n%s", calls())
	}

	// A custom image (no build ID) that can't be pulled is built under its
	// own tag.
	t.Setenv("FAIL_PULL", "1")
	os.Remove(filepath.Join(bin, "pulled"))
	custom := map[string]string{}
	for k, v := range params {
		custom[k] = v
	}
	delete(custom, "CADDY_BUILD_ID")
	custom["CADDY_IMAGE"] = "registry.example/caddy:1"
	if out, err = runScript(t, ActionProxySync, custom); err != nil || !strings.Contains(out, "PROXY_SYNC_OK") {
		t.Fatalf("custom image: %v\n%s", err, out)
	}
	if !strings.Contains(calls(), "build -q -t registry.example/caddy:1 -") {
		t.Errorf("custom image not built under its tag:\n%s", calls())
	}
	t.Setenv("FAIL_PULL", "")

	// Floating IP: keepalived gets the proxy's config on the VIP's interface.
	vid := 42
	cl := store.CloudCluster{ID: uuid.New(), Name: "wh1", ProxyVIP: "192.168.5.250", VRRPID: &vid}
	self := VRRPPeer{ServerID: uuid.New(), Address: "192.168.5.12"}
	vp := ProxySyncParams(cl, cfg, nil, KeepalivedConfig(cl, 1, self, []VRRPPeer{self}, "s3cretPw"))
	os.Remove(log)
	out, err = runScript(t, ActionProxySync, vp)
	if err != nil || !strings.Contains(out, "PROXY_SYNC_OK") {
		t.Fatalf("proxy_sync with a VIP: %v\n%s", err, out)
	}
	if v, _ := firstValue(ParseOutput(out), "vrrp_state"); v != "MASTER" {
		t.Errorf("vrrp_state %q\n%s", v, out)
	}
	// keepalived says MASTER, but the address isn't on the interface.
	if v, _ := firstValue(ParseOutput(out), "vip_held"); v != "0" {
		t.Errorf("vip_held %q without the address\n%s", v, out)
	}
	// The floating IP monitor's restart: keepalived is stopped and started
	// again even though its config didn't change; it reports the VIP held.
	os.WriteFile(filepath.Join(bin, "vip-on"), nil, 0o644)
	os.Remove(log)
	vp["VRRP_RESTART"] = "1"
	out, err = runScript(t, ActionProxySync, vp)
	if err != nil || !strings.Contains(out, "Restarting keepalived: no proxy of the cluster holds the floating IP 192.168.5.250") {
		t.Fatalf("keepalived restart: %v\n%s", err, out)
	}
	if !strings.Contains(calls(), "stop -t 10 rmm-vrrp") || !strings.Contains(calls(), "--name rmm-vrrp") {
		t.Errorf("keepalived not restarted:\n%s", calls())
	}
	if v, _ := firstValue(ParseOutput(out), "vip_held"); v != "1" {
		t.Errorf("vip_held %q with the address\n%s", v, out)
	}
	delete(vp, "VRRP_RESTART")
	kc, _ := os.ReadFile(filepath.Join(dir, "vrrp", "keepalived.conf"))
	for _, w := range []string{"interface eth7", "192.168.5.250/32 dev eth7", "virtual_router_id 42", "priority 190", "auth_pass s3cretPw"} {
		if !strings.Contains(string(kc), w) {
			t.Errorf("keepalived.conf lacks %q:\n%s", w, kc)
		}
	}
	if !strings.Contains(calls(), "--name rmm-vrrp") || !strings.Contains(calls(), "--cap-add NET_ADMIN") {
		t.Errorf("keepalived not started:\n%s", calls())
	}
	// The VIP goes away: so does keepalived.
	os.Remove(log)
	if out, err = runScript(t, ActionProxySync, params); err != nil || !strings.Contains(out, "removing keepalived") {
		t.Fatalf("VIP removal: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "vrrp")); !os.IsNotExist(err) {
		t.Error("vrrp dir left behind")
	}

	// Retired: everything goes.
	if out, err = runScript(t, ActionProxyRemove, map[string]string{}); err != nil || !strings.Contains(out, "PROXY_REMOVE_OK") {
		t.Fatalf("proxy_remove: %v\n%s", err, out)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Error("proxy dir left behind")
	}
}

func TestKeepalivedAndStorage(t *testing.T) {
	cl := store.CloudCluster{ID: uuid.New(), Name: "c"}
	p1 := VRRPPeer{ServerID: uuid.New(), Address: "10.1.1.11"}
	p2 := VRRPPeer{ServerID: uuid.New(), Address: "10.1.1.12"}
	peers := []VRRPPeer{p1, p2}
	if KeepalivedConfig(cl, 0, p1, peers, "pw") != "" {
		t.Fatal("keepalived config without a VIP")
	}
	vid := 7
	cl.ProxyVIP, cl.VRRPID = "10.1.1.10", &vid
	if KeepalivedConfig(cl, 0, p1, peers, "") != "" {
		t.Fatal("keepalived config without a secret")
	}
	a, b := KeepalivedConfig(cl, 0, p1, peers, "Abc23xyz"), KeepalivedConfig(cl, 1, p2, peers, "Abc23xyz")
	if !strings.Contains(a, "priority 200") || !strings.Contains(b, "priority 190") || !strings.Contains(a, "10.1.1.10/32") {
		t.Errorf("keepalived:\n%s", a)
	}
	// Unicast to the other proxy only, with the cluster's secret (not one
	// anyone can derive from the cluster id).
	if !strings.Contains(a, "unicast_src_ip 10.1.1.11") || !strings.Contains(a, "\t\t10.1.1.12\n") ||
		strings.Contains(a, "\t\t10.1.1.11\n") || !strings.Contains(a, "auth_pass Abc23xyz") {
		t.Errorf("keepalived unicast/auth:\n%s", a)
	}
	// A peer known only by name: multicast, as before.
	named := KeepalivedConfig(cl, 0, p1, []VRRPPeer{p1, {ServerID: uuid.New(), Address: "proxy2.lan"}}, "Abc23xyz")
	if strings.Contains(named, "unicast") {
		t.Errorf("unicast with a named peer:\n%s", named)
	}
	s1, _ := NewVRRPSecret()
	s2, _ := NewVRRPSecret()
	if len(s1) != 8 || s1 == s2 {
		t.Errorf("VRRP secrets %q %q", s1, s2)
	}
	cfg, _ := BuildCaddyConfig(cl, nil, nil)
	if ProxyNodeHash(cfg, a) == ProxyNodeHash(cfg, b) {
		t.Error("proxies share a hash although their keepalived configs differ")
	}

	cl.CertStorage = store.CertStorage{Endpoint: "http://10.0.1.3:9500", Bucket: "certs"}
	raw, _ := BuildCaddyConfig(cl, nil, &CertStorageKeys{AccessKey: "AK", SecretKey: "SK"})
	var got struct {
		Storage map[string]any `json:"storage"`
	}
	json.Unmarshal(raw, &got)
	st := got.Storage
	if st["module"] != "s3" || st["endpoint"] != "http://10.0.1.3:9500" || st["bucket"] != "certs" ||
		st["access_key"] != "AK" || st["secret_key"] != "SK" || st["prefix"] != "caddy/"+cl.ID.String() ||
		st["use_path_style"] != true || st["region"] != "us-east-1" {
		t.Errorf("storage %v", st)
	}
	if raw2, _ := BuildCaddyConfig(cl, nil, nil); strings.Contains(string(raw2), "storage") {
		t.Error("storage without keys")
	}
}

func TestSupersededHooks(t *testing.T) {
	old := supersededHooks("nextcloud-eurooffice", "post-install")
	if len(old) != 2 || old[0] == "" || old[1] == "" {
		t.Fatalf("want two superseded hooks, got %d", len(old))
	}
	for _, b := range Builtins() {
		for _, h := range old {
			if b.Key == "nextcloud-eurooffice" && b.PostInstall == h {
				t.Fatal("current hook equals a superseded one")
			}
		}
	}
	if len(supersededHooks("nextcloud-eurooffice", "pre-upgrade")) != 0 {
		t.Fatal("unexpected superseded hooks")
	}
}

func TestStuckAfterCancel(t *testing.T) {
	now := time.Now()
	seen := now.Add(-10 * time.Second)
	sent := now.Add(-10 * time.Minute)
	job := &store.JobProgress{Status: "sent", TimeoutS: 86400, CreatedAt: sent, SentAt: &sent,
		DeviceStatus: "active", DeviceLastSeen: &seen}
	jid := uuid.New()
	m := store.CloudMigration{Status: "running", Stage: StageSync, ActiveJobID: &jid, UpdatedAt: now.Add(-5 * time.Minute)}
	if r := StuckReason(m, job, now); r != "" {
		t.Fatalf("a running copy is not stuck: %q", r)
	}
	m.CancelRequested = true
	if r := StuckReason(m, job, now); r == "" {
		t.Fatal("a cancelled copy that doesn't stop can't be aborted")
	}
	m.UpdatedAt = now.Add(-30 * time.Second)
	if r := StuckReason(m, job, now); r != "" {
		t.Fatalf("aborted before the grace period: %q", r)
	}
	m.UpdatedAt, m.Stage = now.Add(-5*time.Minute), StageFinal
	if r := StuckReason(m, job, now); r != "" {
		t.Fatalf("frozen step abortable after cancel: %q", r)
	}
}

func TestBindAddress(t *testing.T) {
	cid := uuid.New()
	for _, c := range []struct {
		srv  store.CloudServer
		want string
	}{
		{store.CloudServer{PrivateAddress: "10.30.0.13"}, ""}, // not in a cluster
		{store.CloudServer{ClusterID: &cid, PrivateAddress: "10.30.0.13"}, "10.30.0.13"},
		{store.CloudServer{ClusterID: &cid, PrivateAddress: " fd00::13 "}, "fd00::13"},
		{store.CloudServer{ClusterID: &cid, PrivateAddress: "node1.lan"}, ""},
		{store.CloudServer{ClusterID: &cid, PrivateAddress: "127.0.0.1"}, ""},
		{store.CloudServer{ClusterID: &cid}, ""},
	} {
		if got := BindAddress(c.srv); got != c.want {
			t.Errorf("BindAddress(%+v) = %q, want %q", c.srv, got, c.want)
		}
	}
	// The bind address is part of the access: a stack learns it from a
	// reconfigure, and a hash without one is unchanged from before.
	spec := builtinSpec(t)
	cl := store.CloudCluster{BaseDomain: "cloud.msp.nl"}
	without := ClusterAccess(cl, nil, store.CloudServer{PublicHost: "n1"}, "acme", spec, nil)
	with := ClusterAccess(cl, nil, store.CloudServer{PublicHost: "n1", ClusterID: &cid, PrivateAddress: "10.30.0.13"}, "acme", spec, nil)
	if without.Hash() == with.Hash() || with.Params()["BIND_ADDR"] != "10.30.0.13" {
		t.Fatalf("bind address not carried: %v", with.Params())
	}
	if _, ok := without.Params()["BIND_ADDR"]; ok {
		t.Fatal("BIND_ADDR set without a private address")
	}
}

// TestReconfigureBindAddress: a stack whose server joined a cluster moves
// its published ports to the private address (services recreated); an
// address the host doesn't have leaves them on every address.
func TestReconfigureBindAddress(t *testing.T) {
	log := fakeDocker(t)
	bin := t.TempDir()
	ip := "#!/bin/sh\necho '2: eth1    inet 10.30.0.13/24 brd 10.30.0.255 scope global eth1'\n"
	if err := os.WriteFile(filepath.Join(bin, "ip"), []byte(ip), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	path := filepath.Join(t.TempDir(), "acme")
	params := builtinParams(t, path)
	if out, err := runScript(t, ActionProvision, params); err != nil {
		t.Fatalf("provision: %v\n%s", err, out)
	}
	compose, _ := os.ReadFile(filepath.Join(path, "docker-compose.yml"))
	if !strings.Contains(string(compose), "${BIND_ADDR:-0.0.0.0}:${NC_PORT}:80") {
		t.Fatalf("built-in compose doesn't publish on BIND_ADDR:\n%s", compose)
	}
	_ = os.Truncate(log, 0)

	cid := uuid.New()
	spec := builtinSpec(t)
	cl := store.CloudCluster{BaseDomain: "cloud.msp.nl"}
	srv := store.CloudServer{PublicHost: "n1", ClusterID: &cid, PrivateAddress: "10.30.0.13"}
	SetAccessParams(params, ClusterAccess(cl, nil, srv, "acme", spec, nil))
	out, err := runScript(t, ActionReconfigure, params)
	if err != nil {
		t.Fatalf("reconfigure: %v\n%s", err, out)
	}
	env, _ := os.ReadFile(filepath.Join(path, ".env"))
	calls, _ := os.ReadFile(log)
	if !strings.Contains(string(env), "BIND_ADDR='10.30.0.13'") || !strings.Contains(string(calls), "compose up -d") {
		t.Fatalf("ports not moved:\n%s\n%s\n%s", env, calls, out)
	}

	// Same address again: nothing is recreated.
	_ = os.Truncate(log, 0)
	if out, err := runScript(t, ActionReconfigure, params); err != nil {
		t.Fatalf("reconfigure: %v\n%s", err, out)
	}
	if calls, _ := os.ReadFile(log); strings.Contains(string(calls), "compose up") {
		t.Fatalf("unchanged bind address recreated services:\n%s", calls)
	}

	// An address this host doesn't have (NAT): every address, with a warning.
	params["BIND_ADDR"] = "10.99.0.1"
	out, err = runScript(t, ActionProvision, params)
	env, _ = os.ReadFile(filepath.Join(path, ".env"))
	if err != nil || !strings.Contains(out, "not an address of this server") || !strings.Contains(string(env), "BIND_ADDR='0.0.0.0'") {
		t.Fatalf("foreign address: %v\n%s\n%s", err, out, env)
	}
}
