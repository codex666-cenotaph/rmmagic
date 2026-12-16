package api

// Post-quantum status (Settings → Post-quantum status, docs/CRYPTO.md).
//
// Everything here is measured at request time or read from what the
// components reported about themselves: the keys the server actually
// holds, the trusted keys compiled into the bundled agents, the stored
// key encodings of devices and collectors, the TLS facts the bundled
// nginx front reports for each connection and about itself at start-up,
// the server's own database connection (pg_stat_ssl). Where something
// cannot be observed the answer is "unknown", never a guess.

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/gateway"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/server/internal/tlsinfo"
	"github.com/codex666-cenotaph/rmmagic/shared/credbox"
	"github.com/codex666-cenotaph/rmmagic/shared/hybridsig"
)

// ObjectStorageInfo describes the release blob store for the status page.
type ObjectStorageInfo struct {
	Kind     string // "s3", "filesystem" or "" (not configured)
	Endpoint string
	TLS      bool
}

// commandSigningKey is the server's hybrid command/bundle signing key,
// derived from the master key once (nil without one).
func (s *Server) commandSigningKey() *hybridsig.PrivateKey {
	s.cmdKeyOnce.Do(func() { s.cmdKey = gateway.CommandSigningKey(s.Box) })
	return s.cmdKey
}

// Status values of a row. The dashboard maps each to a badge and the
// legend explains them.
const (
	pqHybrid    = "hybrid"    // classical + post-quantum, secure while either holds
	pqSymmetric = "symmetric" // symmetric / hash: quantum-resistant at these sizes
	pqClassical = "classical" // breakable by a large quantum computer
	pqPlaintext = "plaintext" // not encrypted at all
	pqUnknown   = "unknown"   // could not be observed
	pqMissing   = "missing"   // not configured
	pqNotUsed   = "not_used"  // the component exists but nothing uses it
)

type pqcRow struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Value  string `json:"value"`
	Detail string `json:"detail,omitempty"`
	// Where the keys live, for signature/encryption rows.
	Keys   string `json:"keys,omitempty"`
	Status string `json:"status"`
}

type pqcSection struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	Rows  []pqcRow `json:"rows"`
}

type pqcFleetItem struct {
	Kind         string     `json:"kind"` // agent | collector
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Location     string     `json:"location,omitempty"` // customer / site
	Version      string     `json:"version"`
	LastSeenAt   *time.Time `json:"last_seen_at"`
	Identity     string     `json:"identity"`        // scheme name, "none"
	IdentityKind string     `json:"identity_status"` // hybrid | classical | missing
	Sealing      string     `json:"sealing,omitempty"`
	TLSProtocol  string     `json:"tls_protocol,omitempty"`
	TLSCipher    string     `json:"tls_cipher,omitempty"`
	TLSGroup     string     `json:"tls_group,omitempty"`
	TLSSeenAt    *time.Time `json:"tls_seen_at,omitempty"`
	ClientTLS    string     `json:"client_tls,omitempty"` // as the client reported it
	KexStatus    string     `json:"kex_status"`           // hybrid | classical | plaintext | unknown
	Status       string     `json:"status"`               // hybrid | classical_kex | must_reenroll | unknown
	Reason       string     `json:"reason"`
}

type pqcFleetSummary struct {
	Total        int `json:"total"`
	Hybrid       int `json:"hybrid"`
	ClassicalKex int `json:"classical_kex"`
	MustReenroll int `json:"must_reenroll"`
	Unknown      int `json:"unknown"`
}

type pqcResponse struct {
	GeneratedAt time.Time    `json:"generated_at"`
	Server      []pqcSection `json:"server"`
	Fleet       struct {
		Summary pqcFleetSummary `json:"summary"`
		Items   []pqcFleetItem  `json:"items"`
	} `json:"fleet"`
	Outside []pqcRow `json:"outside"`
}

func (s *Server) handlePQCStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out := pqcResponse{GeneratedAt: time.Now().UTC()}

	var (
		devices    []store.PQCDevice
		collectors []store.Collector
		releases   []store.AgentRelease
		hashes     map[string]int
		channels   map[string]int
		backups    map[string]int
		bmcTotal   int
		bmcPinned  int
		dbTLS      bool
		dbVer      string
		dbCipher   string
		dbErr      error
	)
	err := s.withTenantPerm(ctx, auth.PermDevicesRead, func(tx pgx.Tx) error {
		var err error
		if devices, err = store.ListPQCDevices(ctx, tx); err != nil {
			return err
		}
		if collectors, err = store.ListCollectors(ctx, tx); err != nil {
			return err
		}
		if releases, err = store.ListReleases(ctx, tx, ""); err != nil {
			return err
		}
		if hashes, err = store.PasswordHashKinds(ctx, tx); err != nil {
			return err
		}
		if channels, err = store.ChannelCounts(ctx, tx); err != nil {
			return err
		}
		if backups, err = store.BackupDestinationCounts(ctx, tx); err != nil {
			return err
		}
		if bmcTotal, bmcPinned, err = store.BMCTargetCount(ctx, tx); err != nil {
			return err
		}
		dbTLS, dbVer, dbCipher, dbErr = store.DBConnTLS(ctx, tx)
		return nil
	})
	if err != nil {
		writeHardwareError(w, err)
		return
	}

	front := tlsinfo.FrontFromRequest(r, s.ClientIP)
	session := tlsinfo.FromRequest(r, s.ClientIP)

	out.Server = []pqcSection{
		{ID: "signatures", Title: "Signatures", Rows: s.signatureRows(releases)},
		{ID: "encryption", Title: "Encryption and hashing", Rows: s.encryptionRows(collectors, hashes)},
		{ID: "tls", Title: "TLS front", Rows: tlsRows(front, session)},
		{ID: "internal", Title: "Internal links", Rows: s.internalRows(dbTLS, dbVer, dbCipher, dbErr)},
	}
	out.Fleet.Items, out.Fleet.Summary = fleetItems(devices, collectors)
	out.Outside = s.outsideRows(ctx, releases, front, channels, backups, bmcTotal, bmcPinned)
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) signatureRows(releases []store.AgentRelease) []pqcRow {
	var rows []pqcRow
	if k := s.commandSigningKey(); k != nil {
		rows = append(rows, pqcRow{ID: "command_signing", Label: "Commands, decommissions and pack bundles",
			Value:  k.Public().Scheme().String(),
			Detail: "Server key " + k.Public().FingerprintString() + ". Agents pin it on their first connection and refuse frames that are not signed with it.",
			Keys:   "Derived from RMM_MASTER_KEY on the server; the public key is pinned in each agent's identity.json.",
			Status: pqHybrid})
	} else {
		rows = append(rows, pqcRow{ID: "command_signing", Label: "Commands, decommissions and pack bundles",
			Value: "no key", Detail: "RMM_MASTER_KEY is not set: nothing can be signed and agents run nothing.", Status: pqMissing})
	}
	rows = append(rows, pqcRow{ID: "device_identity", Label: "Agent and collector identity",
		Value:  hybridsig.SchemeEd25519MLDSA65.String(),
		Detail: "Required for enrollment, the connection challenge and every signed request. Devices and collectors with an older classical key are refused and listed under Fleet as must re-enroll.",
		Keys:   "Generated on each device or collector at enrollment; the private key never leaves it.",
		Status: pqHybrid})

	s.bundledMu.Lock()
	info := s.bundledKeys
	s.bundledMu.Unlock()
	upd := pqcRow{ID: "update_signing", Label: "Agent update signatures",
		Keys: "Private key: RMM_UPDATE_SIGNING_KEY (server) and the release workflow secret; public keys compiled into each agent build."}
	switch {
	case info == nil:
		upd.Value, upd.Status = "unknown", pqUnknown
		upd.Detail = "This server image bundles no agent build (or has not read it yet), so the keys agents trust cannot be shown."
	case len(info.Trusted) == 0 && info.Classical > 0:
		upd.Value, upd.Status = "Ed25519 (classical)", pqClassical
		upd.Detail = fmt.Sprintf("The bundled agents were built to trust %d classical key(s); they refuse every update. Rebuild with a hybrid key (rmmkey generate).", info.Classical)
	case len(info.Trusted) == 0:
		upd.Value, upd.Status = "no trusted key", pqMissing
		upd.Detail = "The bundled agents trust no update key and refuse every update (built without TRUSTED_UPDATE_KEYS)."
	default:
		upd.Value, upd.Status = hybridsig.SchemeEd25519MLDSA65.String(), pqHybrid
		d := "Bundled agents trust " + strings.Join(info.Trusted, ", ") + "."
		switch {
		case info.SigningKeyError != "":
			d += " RMM_UPDATE_SIGNING_KEY is not usable: " + info.SigningKeyError
		case info.Signing == "":
			d += " RMM_UPDATE_SIGNING_KEY is not set on this server."
		default:
			trusted := false
			for _, t := range info.Trusted {
				trusted = trusted || t == info.Signing
			}
			if trusted {
				d += " This server signs with " + info.Signing + " (trusted)."
			} else {
				d += " This server signs with " + info.Signing + ", which the bundled agents do NOT trust."
			}
		}
		upd.Detail = d
	}
	rows = append(rows, upd)

	hybrid, other := 0, 0
	for _, rel := range releases {
		sig, err := base64.StdEncoding.DecodeString(rel.Signature)
		if err == nil && hybridsig.IsSignature(sig) {
			hybrid++
		} else {
			other++
		}
	}
	relRow := pqcRow{ID: "release_signatures", Label: "Registered agent releases",
		Value: fmt.Sprintf("%d hybrid-signed, %d other", hybrid, other)}
	switch {
	case len(releases) == 0:
		relRow.Status, relRow.Detail = pqUnknown, "No agent release is registered."
	case other > 0:
		relRow.Status = pqClassical
		relRow.Detail = "Releases with a classical (or unreadable) signature are refused by every current agent; remove or re-sign them."
	default:
		relRow.Status = pqHybrid
		relRow.Detail = "Every registered release carries a hybrid signature (format checked here; agents verify it against their embedded keys)."
	}
	return append(rows, relRow)
}

func (s *Server) encryptionRows(collectors []store.Collector, hashes map[string]int) []pqcRow {
	classicalBox := 0
	for _, c := range collectors {
		if c.Status == "active" && c.BoxScheme != credbox.SchemeName {
			classicalBox++
		}
	}
	seal := pqcRow{ID: "credential_sealing", Label: "BMC passwords sent to collectors", Value: credbox.SchemeLabel,
		Keys:   "Private key generated on each collector at enrollment; the server holds only its public key.",
		Detail: "Sealed end to end to one collector and bound to tenant, collector and target.", Status: pqHybrid}
	if classicalBox > 0 {
		seal.Detail += fmt.Sprintf(" %d active collector(s) still have a classical X25519 key: nothing is sealed to them until they re-enroll.", classicalBox)
	}
	rows := []pqcRow{seal}

	atRest := pqcRow{ID: "secrets_at_rest", Label: "Secrets at rest (MFA seeds, BMC and SMTP passwords, webhook keys)",
		Value: "AES-256-GCM", Keys: "RMM_MASTER_KEY (256 bits) in the server environment.", Status: pqSymmetric,
		Detail: "Each value is bound to its row with associated data. A 256-bit key keeps a 128-bit margin against Grover's algorithm."}
	if s.Box == nil {
		atRest.Value, atRest.Status, atRest.Detail = "no master key", pqMissing, "RMM_MASTER_KEY is not set."
	}
	rows = append(rows, atRest)

	pw := pqcRow{ID: "password_hashing", Label: "Password hashing", Value: "Argon2id", Status: pqSymmetric}
	switch {
	case hashes["other"] > 0:
		pw.Status = pqUnknown
		pw.Detail = fmt.Sprintf("%d user(s) have a hash that is not Argon2id.", hashes["other"])
	case hashes["argon2id"] > 0:
		pw.Detail = fmt.Sprintf("All %d stored password hashes are Argon2id (checked now). Memory-hard hashing is not threatened by quantum computers beyond Grover's square-root speed-up.", hashes["argon2id"])
	default:
		pw.Status, pw.Detail = pqUnknown, "No users with a password."
	}
	rows = append(rows, pw,
		pqcRow{ID: "token_hashing", Label: "Session, API and enrollment tokens", Value: "SHA-256 of 256-bit random tokens",
			Detail: "Only hashes are stored. Database context and webhook signatures use HMAC-SHA-256.", Status: pqSymmetric})
	return rows
}

func tlsRows(front tlsinfo.Front, session tlsinfo.Facts) []pqcRow {
	var rows []pqcRow
	fr := pqcRow{ID: "front", Label: "TLS front (bundled nginx)"}
	switch {
	case front.TLS == "on":
		fr.Value = front.Protocols
		if fr.Value == "" {
			fr.Value = "unknown protocols"
		}
		fr.Detail = "Key exchange groups offered: " + orUnknown(front.Groups) + ". " + orUnknown(front.OpenSSL) + "."
		switch front.Hybrid {
		case "available":
			fr.Status = pqHybrid
			fr.Detail += " The hybrid X25519MLKEM768 group is available and preferred (detected when nginx started)."
		case "unavailable":
			fr.Status = pqClassical
			fr.Detail += " This OpenSSL has no X25519MLKEM768 (detected when nginx started): connections use classical key exchange. Update the web image (OpenSSL 3.5 or newer)."
		default:
			fr.Status = pqUnknown
		}
	case front.TLS == "off":
		fr.Value, fr.Status = "plain HTTP", pqPlaintext
		fr.Detail = "No certificate is mounted: the front serves plain HTTP (deploy/tls/README.md)."
	default:
		fr.Value, fr.Status = "unknown", pqUnknown
		fr.Detail = "This request did not come through the bundled nginx (or through a proxy that is not in RMM_TRUSTED_PROXIES), so the front's configuration cannot be read."
	}
	rows = append(rows, fr)

	sr := pqcRow{ID: "this_session", Label: "This browser session"}
	switch {
	case !session.Known():
		sr.Value, sr.Status = "unknown", pqUnknown
		sr.Detail = "TLS of this connection was not observed (TLS ends before the server's trusted proxy, or there is none)."
	case session.Protocol == "none":
		sr.Value, sr.Status = "plain HTTP", pqPlaintext
		sr.Detail = "This browser reached the server without TLS at the front (a TLS-terminating proxy in front of it may still exist; its key exchange is not visible here)."
	default:
		sr.Value = session.Protocol + ", " + orUnknown(session.Group)
		sr.Detail = "Cipher " + orUnknown(session.Cipher) + "."
		switch tlsinfo.GroupKind(session.Group) {
		case "hybrid", "pq":
			sr.Status = pqHybrid
		case "classical":
			sr.Status = pqClassical
			sr.Detail += " Your browser and the front agreed on a classical key exchange (an older browser, or the front lacks the hybrid group)."
		default:
			sr.Status = pqUnknown
		}
	}
	rows = append(rows, sr)

	cert := pqcRow{ID: "certificate", Label: "Served certificate"}
	if front.CertKey != "" {
		cert.Value = front.CertKey
		cert.Status = pqClassical
		cert.Detail = "Signature " + orUnknown(front.CertSig) + ", issuer " + orUnknown(front.CertIssuer)
		if front.CertNotAfter != "" {
			cert.Detail += ", valid until " + front.CertNotAfter
		}
		cert.Detail += ". Classical: public CAs do not issue post-quantum certificates yet. A certificate only authenticates the handshake as it happens, so it is not exposed to record-now-decrypt-later; replace it once PQ certificates are available."
	} else {
		cert.Value, cert.Status = "unknown", pqUnknown
		cert.Detail = "The front did not report its certificate."
	}
	return append(rows, cert)
}

func (s *Server) internalRows(dbTLS bool, dbVer, dbCipher string, dbErr error) []pqcRow {
	pg := pqcRow{ID: "postgres", Label: "Server ↔ PostgreSQL"}
	switch {
	case dbErr != nil:
		pg.Value, pg.Status, pg.Detail = "unknown", pqUnknown, "pg_stat_ssl could not be read."
	case dbTLS:
		pg.Value, pg.Status = dbVer+", "+dbCipher, pqClassical
		pg.Detail = "Encrypted (pg_stat_ssl for this connection). Postgres does not report the key exchange group; the compose network does not leave the host."
		if dbVer == "TLSv1.3" {
			pg.Detail = "Encrypted with TLS 1.3 (pg_stat_ssl). The key exchange group is not reported by Postgres, so it is shown as classical until it can be verified."
		}
	default:
		pg.Value, pg.Status = "not encrypted", pqPlaintext
		pg.Detail = "Plain TCP (pg_stat_ssl: ssl = false). In the compose deployment this link stays on the host's private Docker network; see docs/CRYPTO.md for enabling TLS."
	}
	obj := pqcRow{ID: "object_storage", Label: "Server ↔ object storage (agent releases)"}
	switch s.ObjectStorage.Kind {
	case "s3":
		if s.ObjectStorage.TLS {
			obj.Value, obj.Status = "HTTPS ("+s.ObjectStorage.Endpoint+")", pqUnknown
			obj.Detail = "Encrypted. The S3 client offers X25519MLKEM768 (Go default); what the endpoint negotiates is not recorded."
		} else {
			obj.Value, obj.Status = "plain HTTP ("+s.ObjectStorage.Endpoint+")", pqPlaintext
			obj.Detail = "RMM_S3_USE_SSL=false. In the compose deployment this link stays on the host's private Docker network. Binaries are signed, so tampering is detected by agents; the S3 secret key travels in clear on that network."
		}
	case "filesystem":
		obj.Value, obj.Status, obj.Detail = "local filesystem", pqNotUsed, "No network link."
	default:
		obj.Value, obj.Status = "not configured", pqMissing
	}
	nats := pqcRow{ID: "nats", Label: "NATS", Value: "not used", Status: pqNotUsed,
		Detail: "The compose files start a NATS container, but no rmmagic component connects to it (this server has no NATS client), so no data crosses that link."}
	return []pqcRow{pg, obj, nats}
}

func (s *Server) outsideRows(ctx context.Context, releases []store.AgentRelease, front tlsinfo.Front,
	channels, backups map[string]int, bmcTotal, bmcPinned int) []pqcRow {
	var rows []pqcRow
	ac := pqcRow{ID: "authenticode", Label: "Windows Authenticode signature of the agent", Status: pqUnknown}
	for _, rel := range releases {
		if rel.OS != "windows" || rel.StorageKey == "" {
			continue
		}
		res := s.inspectRelease(ctx, rel)
		switch {
		case res.Authenticode != nil && res.Authenticode.Signer != nil:
			sg := res.Authenticode.Signer
			ac.Value = orUnknown(sg.KeyAlgorithm) + " (" + res.Authenticode.DigestAlgorithm + ")"
			ac.Status = pqClassical
			ac.Detail = "Agent " + rel.Version + " is signed by " + sg.CommonName + ". Windows only accepts RSA/ECDSA code signatures today; the update itself is protected by our hybrid signature regardless."
		case res.Status == "unsigned":
			ac.Value, ac.Status = "unsigned", pqMissing
			ac.Detail = "The newest Windows agent (" + rel.Version + ") has no Authenticode signature (Settings → Code signing)."
		default:
			ac.Value = "unknown"
			ac.Detail = "Could not inspect the newest Windows agent: " + res.Error
		}
		break
	}
	if ac.Value == "" {
		ac.Value, ac.Detail = "unknown", "No server-hosted Windows agent release to inspect."
	}
	rows = append(rows, ac)

	bk := pqcRow{ID: "ssh_backup", Label: "SSH keys for CloudManager backups and migrations", Value: "ssh-ed25519", Status: pqClassical,
		Detail: "OpenSSH has no standardized post-quantum signature key type yet. Whether an SFTP destination's SSH key exchange is post-quantum (sntrup761x25519 or mlkem768x25519) depends on its OpenSSH version and is not recorded."}
	if n := backups["sftp"] + backups["s3"]; n > 0 {
		bk.Detail += fmt.Sprintf(" Configured remote backup destinations: %d SFTP, %d S3.", backups["sftp"], backups["s3"])
	}
	rows = append(rows, bk)

	bmc := pqcRow{ID: "bmc_tls", Label: "Collector ↔ BMC (iLO / Redfish) TLS", Status: pqClassical,
		Value:  fmt.Sprintf("%d target(s), %d with a pinned certificate", bmcTotal, bmcPinned),
		Detail: "BMC firmware decides the TLS version and key exchange (typically classical). The collector authenticates the BMC by its pinned certificate fingerprint; the BMC password itself reaches the collector sealed with HPKE X-Wing."}
	if bmcTotal == 0 {
		bmc.Status = pqNotUsed
	}
	rows = append(rows, bmc)

	rows = append(rows,
		pqcRow{ID: "smtp", Label: "Mail server (SMTP)", Value: fmt.Sprintf("%d email channel(s)", channels["email"]), Status: pqUnknown,
			Detail: "STARTTLS with whatever the mail server supports; Go offers X25519MLKEM768, the negotiated group is not recorded. Mail then travels between mail servers outside our control."},
		pqcRow{ID: "webhooks", Label: "Webhook receivers", Value: fmt.Sprintf("%d webhook channel(s)", channels["webhook"]), Status: pqUnknown,
			Detail: "HTTPS to the receiver: Go offers X25519MLKEM768; whether the receiver supports it is up to its operator. Payloads are authenticated with HMAC-SHA-256."})
	pc := pqcRow{ID: "public_cert", Label: "Public certificates (Web PKI)", Value: orUnknown(front.CertKey), Status: pqClassical,
		Detail: "Certificate authorities issue RSA/ECDSA certificates only; ML-DSA certificates are not yet accepted by browsers. Replace when they are."}
	if front.CertKey == "" {
		pc.Status = pqUnknown
	}
	return append(rows, pc)
}

func fleetItems(devices []store.PQCDevice, collectors []store.Collector) ([]pqcFleetItem, pqcFleetSummary) {
	items := []pqcFleetItem{}
	for _, d := range devices {
		it := pqcFleetItem{Kind: "agent", ID: d.ID.String(), Name: d.Hostname, Location: d.CustomerName + " / " + d.SiteName,
			Version: d.AgentVersion, LastSeenAt: d.LastSeenAt}
		setIdentity(&it, d.KeyScheme)
		setTLS(&it, d.TLSProtocol, d.TLSCipher, d.TLSGroup, d.TLSSeenAt, d.TLSClientProtocol, d.TLSClientGroup)
		classify(&it, "")
		items = append(items, it)
	}
	for _, c := range collectors {
		if c.Status != "active" {
			continue
		}
		it := pqcFleetItem{Kind: "collector", ID: c.ID.String(), Name: c.Name, Location: c.SiteName,
			Version: c.Version, LastSeenAt: c.LastSeenAt}
		setIdentity(&it, c.KeyScheme)
		it.Sealing = "HPKE X-Wing"
		extra := ""
		if c.BoxScheme != credbox.SchemeName {
			it.Sealing = "NaCl box (X25519)"
			extra = "credential sealing key is classical X25519"
		}
		setTLS(&it, c.TLSProtocol, c.TLSCipher, c.TLSGroup, c.TLSSeenAt, c.TLSClientProtocol, c.TLSClientGroup)
		classify(&it, extra)
		items = append(items, it)
	}
	var sum pqcFleetSummary
	rank := map[string]int{"must_reenroll": 0, "classical_kex": 1, "unknown": 2, "hybrid": 3}
	for _, it := range items {
		sum.Total++
		switch it.Status {
		case "hybrid":
			sum.Hybrid++
		case "classical_kex":
			sum.ClassicalKex++
		case "must_reenroll":
			sum.MustReenroll++
		default:
			sum.Unknown++
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if rank[items[i].Status] != rank[items[j].Status] {
			return rank[items[i].Status] < rank[items[j].Status]
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})
	return items, sum
}

func setIdentity(it *pqcFleetItem, scheme string) {
	switch scheme {
	case store.KeySchemeHybrid:
		it.Identity, it.IdentityKind = hybridsig.SchemeEd25519MLDSA65.String(), pqHybrid
	case store.KeySchemeClassical:
		it.Identity, it.IdentityKind = "Ed25519", pqClassical
	default:
		it.Identity, it.IdentityKind = "none", pqMissing
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func setTLS(it *pqcFleetItem, proto, cipher, group *string, seen *time.Time, cProto, cGroup *string) {
	it.TLSProtocol, it.TLSCipher, it.TLSGroup, it.TLSSeenAt = deref(proto), deref(cipher), deref(group), seen
	if cp := deref(cProto); cp != "" {
		it.ClientTLS = strings.TrimSpace(cp + " " + deref(cGroup))
	}
	switch {
	case it.TLSProtocol == "":
		it.KexStatus = pqUnknown
	case it.TLSProtocol == "none":
		it.KexStatus = pqPlaintext
	default:
		switch tlsinfo.GroupKind(it.TLSGroup) {
		case "hybrid", "pq":
			it.KexStatus = pqHybrid
		case "classical":
			it.KexStatus = pqClassical
		default:
			it.KexStatus = pqUnknown
		}
	}
}

func classify(it *pqcFleetItem, extraClassical string) {
	switch {
	case it.IdentityKind == pqClassical:
		it.Status = "must_reenroll"
		it.Reason = "Identity key is classical Ed25519: the server refuses it. Re-enroll this " + it.Kind + "."
	case extraClassical != "":
		it.Status = "must_reenroll"
		it.Reason = "The " + extraClassical + ": re-enroll this " + it.Kind + "."
	case it.IdentityKind == pqMissing:
		it.Status = "unknown"
		it.Reason = "No active identity key."
	case it.KexStatus == pqPlaintext:
		it.Status = "classical_kex"
		it.Reason = "Its last connection reached the front over plain HTTP: no transport encryption at all."
	case it.KexStatus == pqClassical:
		it.Status = "classical_kex"
		it.Reason = "Key exchange " + it.TLSGroup + " is classical: recorded traffic could be decrypted by a future quantum computer."
	case it.KexStatus == pqUnknown && it.TLSProtocol != "":
		it.Status = "unknown"
		it.Reason = "The front reported no key exchange group for its last connection."
	case it.KexStatus == pqUnknown:
		it.Status = "unknown"
		it.Reason = "TLS of its connection not observed yet: it has not connected since this server version, or TLS ends before the bundled nginx."
	default:
		it.Status = "hybrid"
		it.Reason = "Hybrid identity and hybrid key exchange (" + it.TLSGroup + ")."
	}
}

func orUnknown(s string) string {
	if strings.TrimSpace(s) == "" {
		return "unknown"
	}
	return s
}
