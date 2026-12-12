package cloud

import (
	"context"
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/secrets"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Customers and links between their tenants.
//
// A tenant is one application stack. A customer with Nextcloud, mail and
// Keycloak has three tenants, and the stacks find each other through
// links: a template's uses (e.g. SSO, needing "oidc") are bound to a
// tenant of the same customer whose template provides that capability.
// Every deploy (and reconfigure) tells the stack:
//
//	CUSTOMER_NAME, CUSTOMER_DOMAIN, CUSTOMER_ADMIN_EMAIL  (with a customer)
//	LINK_<KEY>_ENABLED   1 when linked, else 0 (and the rest empty)
//	LINK_<KEY>_TENANT    the provider's tenant ID (slug)
//	LINK_<KEY>_URL       its main URL; LINK_<KEY>_HOST its host name
//	LINK_<KEY>_URL_<P>   the URL of each of its public ports
//	LINK_<KEY>_ADDR      its server's address, for the ports below
//	LINK_<KEY>_PORT_<P>  each port the capability opens to consumers
//	LINK_<KEY>_<VAR>     each value the capability shares
//	LINK_<KEY>_CLIENT_ID      this tenant's ID, as its client name at the provider
//	LINK_<KEY>_CLIENT_SECRET  (secret) a secret only this link knows
//
// and a provider, per capability it offers:
//
//	LINKED_<CAP>_CONSUMERS  "client-id=url ..." of the tenants linked to it
//	LINKED_<CAP>_CLIENTS    (secret) one "client-id url secret" line each
//
// so it can register them (e.g. Keycloak creates an OIDC client per
// linked Nextcloud). Link secrets are derived from the server's master
// key and the link, so both ends get the same one without it being stored;
// relinking gives a new one.
//
// They are part of the tenant's access hash, so a changed link or a
// provider that moved is pushed into running stacks by a reconfigure.

// StackExtras are the customer and link values of a tenant's deploy, as
// task parameters: values (VAR_...) and secrets (SECRET_...).
func StackExtras(ctx context.Context, tx pgx.Tx, box *secrets.Box, t store.CloudTenant, spec TemplateSpec) (map[string]string, map[string]string, error) {
	out, sec := map[string]string{}, map[string]string{}
	if t.CustomerID != nil {
		cs, err := store.GetCloudCustomerSettings(ctx, tx, *t.CustomerID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, nil, err
		}
		if err == nil {
			out["VAR_CUSTOMER_NAME"] = envSafe(cs.CustomerName)
			out["VAR_CUSTOMER_DOMAIN"] = cs.Domain
			out["VAR_CUSTOMER_ADMIN_EMAIL"] = cs.AdminEmail
		}
	}
	if err := providerExtras(ctx, tx, box, t, spec, out, sec); err != nil {
		return nil, nil, err
	}
	if len(spec.Uses) == 0 {
		return out, sec, nil
	}
	links := map[string]uuid.UUID{}
	if t.ID != uuid.Nil {
		ls, err := store.ListCloudTenantLinks(ctx, tx, &t.ID)
		if err != nil {
			return nil, nil, err
		}
		for _, l := range ls {
			links[l.Key] = l.TargetID
		}
	}
	for _, u := range spec.Uses {
		pre := "VAR_LINK_" + u.Key + "_"
		vals := map[string]string{"ENABLED": "0", "TENANT": "", "URL": "", "HOST": "", "ADDR": "", "CLIENT_ID": ""}
		if target, ok := links[u.Key]; ok {
			got, err := linkValues(ctx, tx, t, target, u)
			if err != nil {
				return nil, nil, err
			}
			if got != nil {
				vals = got
				vals["CLIENT_ID"] = t.Name
				if box != nil {
					sec["SECRET_LINK_"+u.Key+"_CLIENT_SECRET"] = LinkSecret(box, t.ID, u.Key, target)
				}
			}
		}
		for k, v := range vals {
			out[pre+k] = v
		}
	}
	return out, sec, nil
}

// LinkSecret is the secret shared by the two ends of a link.
func LinkSecret(box *secrets.Box, consumer uuid.UUID, key string, provider uuid.UUID) string {
	raw := box.Derive("cloud-link\x00" + consumer.String() + "\x00" + key + "\x00" + provider.String())
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 32)
	for i := range b {
		b[i] = alphabet[int(raw[i])%len(alphabet)]
	}
	return string(b)
}

// capEnv is a capability name as an environment key part (oidc-x → OIDC_X).
func capEnv(name string) string {
	return strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
}

// providerExtras: for each capability the tenant offers, the tenants
// linked to it (LINKED_<CAP>_CONSUMERS, and with their secrets
// LINKED_<CAP>_CLIENTS).
func providerExtras(ctx context.Context, tx pgx.Tx, box *secrets.Box, t store.CloudTenant, spec TemplateSpec,
	out, sec map[string]string) error {
	if len(spec.Provides) == 0 {
		return nil
	}
	type consumer struct{ id, url, secret string }
	byCap := map[string][]consumer{}
	if t.ID != uuid.Nil {
		links, err := store.ListCloudTenantLinksTo(ctx, tx, t.ID)
		if err != nil {
			return err
		}
		for _, l := range links {
			c, err := store.GetCloudTenant(ctx, tx, l.CloudTenantID)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			if !SameCustomer(c, t) || c.Status == "deprovisioned" {
				continue
			}
			cspec, _, err := TenantSpec(ctx, tx, c, false)
			if err != nil {
				return err
			}
			use, ok := cspec.Use(l.Key)
			if !ok {
				continue
			}
			if _, ok := spec.Provide(use.Provides); !ok {
				continue
			}
			srv, err := store.GetCloudServer(ctx, tx, c.ServerID)
			if err != nil {
				return err
			}
			a, err := baseAccess(ctx, tx, c, srv, cspec, c.Ports)
			if err != nil {
				return err
			}
			cn := consumer{id: c.Name, url: a.PrimaryURL}
			if box != nil {
				cn.secret = LinkSecret(box, c.ID, l.Key, t.ID)
			}
			byCap[use.Provides] = append(byCap[use.Provides], cn)
		}
	}
	for _, p := range spec.Provides {
		cs := byCap[p.Name]
		sort.Slice(cs, func(i, j int) bool { return cs[i].id < cs[j].id })
		var ids, lines []string
		for _, c := range cs {
			ids = append(ids, c.id+"="+c.url)
			lines = append(lines, c.id+" "+c.url+" "+c.secret)
		}
		out["VAR_LINKED_"+capEnv(p.Name)+"_CONSUMERS"] = strings.Join(ids, " ")
		if box != nil && len(lines) > 0 {
			sec["SECRET_LINKED_"+capEnv(p.Name)+"_CLIENTS"] = strings.Join(lines, "\n")
		}
	}
	return nil
}

// linkValues are the values of one link; nil when the link no longer
// holds (another customer, or the provider stopped offering it).
func linkValues(ctx context.Context, tx pgx.Tx, t store.CloudTenant, targetID uuid.UUID, u TemplateUse) (map[string]string, error) {
	p, err := store.GetCloudTenant(ctx, tx, targetID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !SameCustomer(t, p) || p.Status == "deprovisioned" {
		return nil, nil
	}
	pspec, _, err := TenantSpec(ctx, tx, p, false)
	if err != nil {
		return nil, err
	}
	prov, ok := pspec.Provide(u.Provides)
	if !ok {
		return nil, nil
	}
	srv, err := store.GetCloudServer(ctx, tx, p.ServerID)
	if err != nil {
		return nil, err
	}
	access, err := baseAccess(ctx, tx, p, srv, pspec, p.Ports)
	if err != nil {
		return nil, err
	}
	v := map[string]string{
		"ENABLED": "1",
		"TENANT":  p.Name,
		"URL":     access.PrimaryURL,
		"HOST":    "",
		"ADDR":    UpstreamAddress(srv),
	}
	if pu, err := url.Parse(access.PrimaryURL); err == nil {
		v["HOST"] = pu.Hostname()
	}
	for k, u := range access.URLs {
		v["URL_"+k] = u
	}
	for _, k := range prov.Ports {
		if n, ok := p.Ports[k]; ok {
			v["PORT_"+k] = strconv.Itoa(n)
		}
	}
	for _, k := range prov.Values {
		pv, ok := pspec.Var(k)
		if !ok {
			continue
		}
		val := pv.Default
		if pv.Kind == VarInput {
			if s, ok := p.Variables[k]; ok && s != "" {
				val = s
			}
		}
		v[k] = val
	}
	return v, nil
}

// SameCustomer reports whether two tenants belong to the same customer
// (both assigned): links only ever connect a customer's own tenants.
func SameCustomer(a, b store.CloudTenant) bool {
	return a.CustomerID != nil && b.CustomerID != nil && *a.CustomerID == *b.CustomerID
}

// envSafe drops what a single-quoted .env value can't hold.
func envSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '\'' || r == '\\' {
			return -1
		}
		return r
	}, s)
}

// FirewallLink lets sources reach one tenant port through the host
// firewall: the provider's port of a link, from its consumer.
type FirewallLink struct {
	Port int
	// Sources: the consumer's server address, or "tenant:<slug>" for a
	// consumer on the same server (its Docker networks, resolved there).
	Sources []string
}

// PlanFirewallLinks works out, per server, which linked consumers may
// reach which provider ports. A link counts when both ends exist, belong
// to the same customer and the provider's template opens ports for the
// capability.
func PlanFirewallLinks(tenants []store.CloudTenant, servers map[uuid.UUID]store.CloudServer,
	links []store.CloudTenantLink, specs map[uuid.UUID]*TemplateSpec) map[uuid.UUID][]FirewallLink {
	byID := map[uuid.UUID]store.CloudTenant{}
	for _, t := range tenants {
		byID[t.ID] = t
	}
	type key struct {
		server uuid.UUID
		port   int
	}
	srcs := map[key]map[string]bool{}
	for _, l := range links {
		c, ok1 := byID[l.CloudTenantID]
		p, ok2 := byID[l.TargetID]
		if !ok1 || !ok2 || !SameCustomer(c, p) || c.Status == "deprovisioned" || p.Status == "deprovisioned" {
			continue
		}
		cspec, pspec := EffectiveSpec(c, specs), EffectiveSpec(p, specs)
		if cspec == nil || pspec == nil {
			continue
		}
		use, ok := cspec.Use(l.Key)
		if !ok {
			continue
		}
		prov, ok := pspec.Provide(use.Provides)
		if !ok {
			continue
		}
		src := "tenant:" + c.Name
		if c.ServerID != p.ServerID {
			cs, ok := servers[c.ServerID]
			if !ok || UpstreamAddress(cs) == "" {
				continue
			}
			src = UpstreamAddress(cs)
		}
		for _, pk := range prov.Ports {
			n, ok := p.Ports[pk]
			if !ok || n <= 0 {
				continue
			}
			k := key{p.ServerID, n}
			if srcs[k] == nil {
				srcs[k] = map[string]bool{}
			}
			srcs[k][src] = true
		}
	}
	out := map[uuid.UUID][]FirewallLink{}
	for k, set := range srcs {
		fl := FirewallLink{Port: k.port}
		for s := range set {
			fl.Sources = append(fl.Sources, s)
		}
		sort.Strings(fl.Sources)
		out[k.server] = append(out[k.server], fl)
	}
	for id := range out {
		sort.Slice(out[id], func(i, j int) bool { return out[id][i].Port < out[id][j].Port })
	}
	return out
}

// HasLocalLinks reports whether a tenant uses a provider on its own
// server: its Docker networks are then in that server's firewall, which
// must be refreshed when a deploy recreates them.
func HasLocalLinks(ctx context.Context, tx pgx.Tx, t store.CloudTenant) (bool, error) {
	ls, err := store.ListCloudTenantLinks(ctx, tx, &t.ID)
	if err != nil {
		return false, err
	}
	for _, l := range ls {
		p, err := store.GetCloudTenant(ctx, tx, l.TargetID)
		if err == nil && p.ServerID == t.ServerID {
			return true, nil
		}
	}
	return false, nil
}

// refreshLinkFirewall: a deploy may give a stack new Docker networks; when
// it uses a provider on its own server, that server's host firewall (which
// lets those networks in) is pushed again.
func refreshLinkFirewall(ctx context.Context, tx pgx.Tx, t store.CloudTask, ok bool) error {
	if !ok || t.CloudTenantID == nil {
		return nil
	}
	ct, err := store.GetCloudTenant(ctx, tx, *t.CloudTenantID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	local, err := HasLocalLinks(ctx, tx, ct)
	if err != nil || !local {
		return err
	}
	return store.ResetCloudFirewallApplied(ctx, tx, ct.ServerID)
}
