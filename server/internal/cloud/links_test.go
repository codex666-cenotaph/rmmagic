package cloud

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

func linkSpec() TemplateSpec {
	return TemplateSpec{
		Compose: "services:\n  app:\n    image: x\n",
		Ports:   []TemplatePort{{Key: "HTTP_PORT", Base: 8100, Public: true}, {Key: "LDAP_PORT", Base: 8389}},
		Variables: []TemplateVar{
			{Key: "REALM", Kind: VarInput, Default: "main"},
			{Key: "ADMIN_PW", Kind: VarGenerated},
		},
		Provides: []TemplateProvide{{Name: "oidc", Ports: []string{"LDAP_PORT"}, Values: []string{"REALM"}}},
		Uses:     []TemplateUse{{Key: "SMTP", Provides: "smtp"}},
	}
}

func TestTemplateLinksValidate(t *testing.T) {
	s := linkSpec()
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if s.Provides[0].Label != "oidc" || s.Uses[0].Label != "SMTP" {
		t.Errorf("labels not defaulted: %+v %+v", s.Provides, s.Uses)
	}
	for name, mut := range map[string]func(*TemplateSpec){
		"bad capability":  func(s *TemplateSpec) { s.Provides[0].Name = "OIDC!" },
		"unknown port":    func(s *TemplateSpec) { s.Provides[0].Ports = []string{"NOPE"} },
		"secret value":    func(s *TemplateSpec) { s.Provides[0].Values = []string{"ADMIN_PW"} },
		"unknown value":   func(s *TemplateSpec) { s.Provides[0].Values = []string{"NOPE"} },
		"duplicate name":  func(s *TemplateSpec) { s.Provides = append(s.Provides, s.Provides[0]) },
		"bad use key":     func(s *TemplateSpec) { s.Uses[0].Key = "smtp" },
		"long use key":    func(s *TemplateSpec) { s.Uses[0].Key = "A_VERY_LONG_USE_KEY_NAME" },
		"use needs":       func(s *TemplateSpec) { s.Uses[0].Provides = "" },
		"duplicate use":   func(s *TemplateSpec) { s.Uses = append(s.Uses, s.Uses[0]) },
		"reserved LINK_":  func(s *TemplateSpec) { s.Variables[0].Key = "LINK_SSO_URL" },
		"reserved CUSTOM": func(s *TemplateSpec) { s.Variables[0].Key = "CUSTOMER_DOMAIN" },
	} {
		bad := linkSpec()
		mut(&bad)
		if err := bad.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// Clones don't share link slices.
	c := s.clone()
	c.Provides[0].Ports[0] = "X"
	if s.Provides[0].Ports[0] != "LDAP_PORT" {
		t.Error("clone shares provides")
	}
}

func TestPlanFirewallLinks(t *testing.T) {
	cust, other := uuid.New(), uuid.New()
	s1 := store.CloudServer{ID: uuid.New(), PrivateAddress: "10.30.0.11"}
	s2 := store.CloudServer{ID: uuid.New(), PrivateAddress: "10.30.0.12"}
	servers := map[uuid.UUID]store.CloudServer{s1.ID: s1, s2.ID: s2}
	provTpl, useTpl := uuid.New(), uuid.New()
	pspec := linkSpec()
	pspec.Provides[0].Name = "smtp"
	uspec := linkSpec()
	specs := map[uuid.UUID]*TemplateSpec{provTpl: &pspec, useTpl: &uspec}
	mk := func(name string, srv uuid.UUID, c *uuid.UUID, tpl uuid.UUID, ports map[string]int) store.CloudTenant {
		return store.CloudTenant{ID: uuid.New(), Name: name, ServerID: srv, CustomerID: c, TemplateID: &tpl,
			Status: "running", Ports: ports}
	}
	mail := mk("acme-mail", s1.ID, &cust, provTpl, map[string]int{"HTTP_PORT": 8100, "LDAP_PORT": 8389})
	ncRemote := mk("acme-nc", s2.ID, &cust, useTpl, map[string]int{"HTTP_PORT": 8100})
	ncLocal := mk("acme-wiki", s1.ID, &cust, useTpl, map[string]int{"HTTP_PORT": 8101})
	foreign := mk("evil", s2.ID, &other, useTpl, map[string]int{"HTTP_PORT": 8102})
	tenants := []store.CloudTenant{mail, ncRemote, ncLocal, foreign}
	links := []store.CloudTenantLink{
		{CloudTenantID: ncRemote.ID, Key: "SMTP", TargetID: mail.ID},
		{CloudTenantID: ncLocal.ID, Key: "SMTP", TargetID: mail.ID},
		{CloudTenantID: foreign.ID, Key: "SMTP", TargetID: mail.ID},  // another customer: ignored
		{CloudTenantID: ncRemote.ID, Key: "NOPE", TargetID: mail.ID}, // not a use of the template
	}
	got := PlanFirewallLinks(tenants, servers, links, specs)
	if len(got[s2.ID]) != 0 {
		t.Errorf("links planned on the consumer's server: %+v", got[s2.ID])
	}
	l := got[s1.ID]
	if len(l) != 1 || l[0].Port != 8389 || strings.Join(l[0].Sources, " ") != "10.30.0.12 tenant:acme-wiki" {
		t.Fatalf("links on the provider's server: %+v", l)
	}
	cl := store.CloudCluster{HostFirewall: true}
	plan := PlanFirewall(&cl, nil, s1, []store.CloudTenant{mail, ncLocal})
	base := plan.Hash()
	plan.Links = l
	if plan.Hash() == base || plan.Params()["LINKS"] != "8389=10.30.0.12,tenant:acme-wiki" {
		t.Errorf("links not in the plan: %q %v", plan.Params()["LINKS"], plan.Hash() == base)
	}
}

// TestFirewallSyncLinks: linked consumers get accept rules for the
// provider's port, from their server or (same server) their networks.
func TestFirewallSyncLinks(t *testing.T) {
	bin := t.TempDir()
	stub := "#!/bin/sh\nexit 0\n"
	docker := `#!/bin/sh
case "$*" in
  "network ls -q --filter label=com.docker.compose.project=acme-wiki") echo net1 ;;
  "network inspect -f "*) echo 172.21.0.0/16 ;;
esac
exit 0
`
	for name, body := range map[string]string{"nft": stub, "systemctl": stub, "docker": docker} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("CM_RW_PROBE", filepath.Join(t.TempDir(), "probe"))
	dir := filepath.Join(t.TempDir(), "etc")
	t.Setenv("CM_FIREWALL_DIR", dir)
	t.Setenv("CM_FIREWALL_UNIT", filepath.Join(t.TempDir(), "unit"))
	plan := FirewallPlan{Enabled: true, Ports: []int{8100, 8389}, Allow: []string{"10.20.0.11"},
		Links: []FirewallLink{{Port: 8389, Sources: []string{"10.30.0.12", "tenant:acme-wiki", "tenant:Bad;slug"}}}}
	out, err := runScript(t, ActionFirewallSync, plan.Params())
	if err != nil || !strings.Contains(out, "FIREWALL_SYNC_OK") {
		t.Fatalf("firewall_sync: %v\n%s", err, out)
	}
	rules, _ := os.ReadFile(filepath.Join(dir, "firewall.nft"))
	r := string(rules)
	for _, w := range []string{
		`ct status dnat meta l4proto tcp ct original proto-dst 8389 ip saddr { 10.30.0.12, 172.21.0.0/16 } accept`,
		`tcp dport 8389 ip saddr { 10.30.0.12, 172.21.0.0/16 } accept`,
	} {
		if !strings.Contains(r, w) {
			t.Errorf("ruleset lacks %q:\n%s", w, r)
		}
	}
	// The link rules come before the drops.
	if strings.Index(r, "proto-dst 8389") > strings.Index(r, "proto-dst @tenant_ports counter drop") ||
		strings.Index(r, "tcp dport 8389") > strings.Index(r, "tcp dport @tenant_ports counter drop") {
		t.Errorf("link rules after the drop:\n%s", r)
	}
	if strings.Contains(r, "Bad") {
		t.Errorf("invalid tenant slug reached the ruleset:\n%s", r)
	}
}

func TestBuiltinKeycloakAndNextcloudSSO(t *testing.T) {
	kc, ok := BuiltinByKey("keycloak")
	if !ok {
		t.Fatal("no built-in keycloak template")
	}
	if p, ok := kc.Provide("oidc"); !ok || len(p.Values) != 1 || p.Values[0] != "REALM" {
		t.Fatalf("keycloak provides: %+v", kc.Provides)
	}
	for _, w := range []string{"LINKED_OIDC_CLIENTS", "kcadm.sh", "redirectUris"} {
		if !strings.Contains(kc.PostInstall, w) {
			t.Errorf("keycloak post-install lacks %q", w)
		}
	}
	if !strings.Contains(kc.Compose, "KC_HOSTNAME: ${PUBLIC_URL}") || !strings.Contains(kc.Compose, "BIND_ADDR") {
		t.Error("keycloak compose: hostname or bind address")
	}
	nc, _ := BuiltinByKey(BuiltinNextcloud)
	if u, ok := nc.Use("SSO"); !ok || u.Provides != "oidc" || u.Required {
		t.Fatalf("nextcloud uses: %+v", nc.Uses)
	}
	if !strings.Contains(nc.PostInstall, "user_oidc:provider SSO") || !strings.Contains(nc.PostInstall, "LINK_SSO_CLIENT_SECRET") {
		t.Error("nextcloud post-install doesn't configure single sign-on")
	}
}

func TestLinkSecret(t *testing.T) {
	box, err := secrets.NewBox(strings.Repeat("ab", 32))
	if err != nil {
		t.Fatal(err)
	}
	c, p := uuid.New(), uuid.New()
	s := LinkSecret(box, c, "SSO", p)
	if len(s) != 32 || s != LinkSecret(box, c, "SSO", p) {
		t.Fatalf("link secret %q not stable", s)
	}
	for _, other := range []string{LinkSecret(box, c, "SMTP", p), LinkSecret(box, p, "SSO", c), LinkSecret(box, c, "SSO", uuid.New())} {
		if other == s {
			t.Fatal("different links share a secret")
		}
	}
	box2, _ := secrets.NewBox(strings.Repeat("cd", 32))
	if LinkSecret(box2, c, "SSO", p) == s {
		t.Fatal("secret doesn't depend on the master key")
	}
	for _, r := range s {
		if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789", r) {
			t.Fatalf("secret has %q", r)
		}
	}
	// Secrets reach the access hash only as a digest, but do change it.
	a := TenantAccess{URLs: map[string]string{}, Secrets: map[string]string{"SECRET_LINK_SSO_CLIENT_SECRET": s}}
	b := a
	b.Secrets = map[string]string{"SECRET_LINK_SSO_CLIENT_SECRET": "other"}
	if a.Hash() == b.Hash() || a.Params()["SECRET_LINK_SSO_CLIENT_SECRET"] != s {
		t.Error("secrets not in hash/params")
	}
}
