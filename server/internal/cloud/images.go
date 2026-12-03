package cloud

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Pinned images and the tenant manifest.
//
// A tenant runs the images it was provisioned (or last upgraded) with:
// its template's image variables, pinned per tenant. Redeploy, move, copy
// and restore keep them; only an upgrade moves the tenant to its
// template's current version. After every deploy the agent records the
// registry digest each reference resolved to, and later deploys pull
// name@digest, so even ':latest' recreates the same image.
//
// The same facts are written next to the tenant's data as
// rmmagic-tenant.json (the manifest), with the template definition in
// rmmagic-template.json: they travel with moves, copies and backups, and
// let a server's stacks be imported again.

var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Pinned is the reference to deploy: name@digest when the digest is known.
func Pinned(ref string, digest *string) string {
	if digest != nil && digestRe.MatchString(*digest) {
		return strings.SplitN(ref, "@", 2)[0] + "@" + *digest
	}
	return ref
}

// TenantImages resolves the images a tenant deploys with a spec: its
// pinned image where it has one, else the spec's value.
func TenantImages(spec TemplateSpec, pinned map[string]store.PinnedImage) map[string]store.PinnedImage {
	out := map[string]store.PinnedImage{}
	for _, v := range spec.Variables {
		if v.Type != TypeImage {
			continue
		}
		if p, ok := pinned[v.Key]; ok && ImageRe.MatchString(p.Ref) {
			out[v.Key] = p
		} else if v.Default != "" {
			out[v.Key] = store.PinnedImage{Ref: v.Default}
		}
	}
	return out
}

// SpecImages are the images a spec itself names (what an upgrade moves to).
func SpecImages(spec TemplateSpec) map[string]store.PinnedImage {
	return TenantImages(spec, nil)
}

// ImageRefs are the pinned references to deploy, in template order.
func ImageRefs(spec TemplateSpec, images map[string]store.PinnedImage) []string {
	var out []string
	for _, k := range spec.ImageKeys() {
		if im, ok := images[k]; ok {
			out = append(out, Pinned(im.Ref, im.Digest))
		}
	}
	return out
}

// ManifestParams are what the manifest records besides images and ports.
func ManifestParams(t store.CloudTenant) map[string]string {
	p := map[string]string{
		"TENANT_ID":    t.ID.String(),
		"DISPLAY_NAME": t.DisplayName,
		"MAX_USERS":    strconv.Itoa(t.MaxUsers),
		"STORAGE_GB":   strconv.Itoa(t.StorageGB),
	}
	if t.BackupPolicyID != nil {
		p["BACKUP_POLICY_ID"] = t.BackupPolicyID.String()
	}
	if t.TemplateSlug != nil {
		p["TEMPLATE_SLUG"] = *t.TemplateSlug
	}
	return p
}

// reportedImages reads the "img=KEY|ref|digest" lines a deploy or
// manifest task printed. Malformed lines are skipped.
func reportedImages(kvs []KV) map[string]store.PinnedImage {
	out := map[string]store.PinnedImage{}
	for _, v := range allValues(kvs, "img") {
		f := strings.SplitN(strings.TrimSpace(v), "|", 3)
		if len(f) < 2 || !KeyRe.MatchString(f[0]) || !ImageRe.MatchString(strings.TrimSpace(f[1])) {
			continue
		}
		im := store.PinnedImage{Ref: strings.TrimSpace(f[1])}
		if len(f) == 3 && digestRe.MatchString(f[2]) {
			d := f[2]
			im.Digest = &d
		}
		out[f[0]] = im
	}
	return out
}

// recordImages applies a task's reported images to its tenant: the disk
// is the truth about what runs.
func recordImages(ctx context.Context, tx pgx.Tx, t store.CloudTask, ok bool, kvs []KV) error {
	if t.CloudTenantID == nil {
		return nil
	}
	im := reportedImages(kvs)
	if len(im) == 0 {
		return nil
	}
	if _, err := store.GetCloudTenant(ctx, tx, *t.CloudTenantID); errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	// A failed deploy may have printed images it never started: only a
	// successful one, or the manifest back-fill, says what runs.
	if !ok && t.Action != ActionManifest {
		return nil
	}
	if err := store.SetCloudTenantImages(ctx, tx, *t.CloudTenantID, im); err != nil {
		return err
	}
	if v, _ := firstValue(kvs, "manifest"); v == "1" {
		return store.MarkCloudTenantManifest(ctx, tx, *t.CloudTenantID)
	}
	return nil
}

var majorRe = regexp.MustCompile(`:(\d+)(?:[.-]|$)`)

// imageMajor is the major version in an image tag ("nextcloud:28-apache"
// -> 28), or 0 when the tag has none (latest, ...).
func imageMajor(ref string) int {
	m := majorRe.FindStringSubmatch(strings.SplitN(ref, "@", 2)[0])
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// isNextcloud reports whether an image reference is a Nextcloud image
// (nextcloud:..., library/nextcloud, registry/.../nextcloud).
func isNextcloud(ref string) bool {
	name := strings.SplitN(strings.SplitN(ref, "@", 2)[0], ":", 2)[0]
	return path.Base(name) == "nextcloud"
}

// CheckUpgrade refuses Nextcloud upgrades that skip a major version or go
// back one (Nextcloud can do neither), for every image variable that is a
// Nextcloud image in both versions. Returns a warning for tags without a
// version, where the step can't be checked.
func CheckUpgrade(from, to map[string]store.PinnedImage) (warning string, err error) {
	for key, a := range from {
		b, ok := to[key]
		if !ok || !isNextcloud(a.Ref) || !isNextcloud(b.Ref) {
			continue
		}
		ma, mb := imageMajor(a.Ref), imageMajor(b.Ref)
		switch {
		case ma == 0 || mb == 0:
			if a.Ref != b.Ref {
				warning = "the Nextcloud tags carry no version, so the one-major-version-at-a-time rule can't be checked"
			}
		case mb < ma:
			return "", fmt.Errorf("Nextcloud can't be downgraded (%d → %d)", ma, mb)
		case mb > ma+1:
			return "", fmt.Errorf("Nextcloud upgrades one major version at a time: set the template's Nextcloud image to %d first (%d → %d)", ma+1, ma, mb)
		}
	}
	return warning, nil
}

// ensureUUID parses a manifest's tenant ID.
func ensureUUID(s string) (uuid.UUID, bool) {
	id, err := uuid.Parse(strings.TrimSpace(s))
	return id, err == nil && id != uuid.Nil
}

// ManifestTaskParams are a manifest task's parameters: what the manifest
// records, the tenant's spec and the image / port keys to read back from
// the deployed stack.
func ManifestTaskParams(ctx context.Context, tx pgx.Tx, t store.CloudTenant) (map[string]string, error) {
	spec, version, err := TenantSpec(ctx, tx, t, false)
	if err != nil {
		return nil, err
	}
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return nil, err
	}
	p := map[string]string{
		"NAME": t.Name, "DATA_PATH": t.DataPath, "ADMIN_EMAIL": t.AdminEmail,
		"SPEC_B64":   base64.StdEncoding.EncodeToString(specJSON),
		"IMAGE_KEYS": strings.Join(spec.ImageKeys(), " "),
	}
	if version != nil {
		p["TEMPLATE_VERSION"] = strconv.Itoa(*version)
	}
	for k, v := range ManifestParams(t) {
		p[k] = v
	}
	var portKeys, inputKeys []string
	for _, port := range spec.Ports {
		portKeys = append(portKeys, port.Key)
		if n, ok := t.Ports[port.Key]; ok {
			p["VAR_"+port.Key] = strconv.Itoa(n)
		}
	}
	for _, v := range spec.Variables {
		if v.Kind == VarInput && !v.Secret() {
			inputKeys = append(inputKeys, v.Key)
			p["VAR_"+v.Key] = t.Variables[v.Key]
		}
	}
	for k, im := range TenantImages(spec, t.Images) {
		p["VAR_"+k] = Pinned(im.Ref, im.Digest)
	}
	p["PORT_KEYS"] = strings.Join(portKeys, " ")
	p["INPUT_KEYS"] = strings.Join(inputKeys, " ")
	return p, nil
}
