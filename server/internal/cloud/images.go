package cloud

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Pinned images and the tenant manifest.
//
// A tenant runs the images it was provisioned (or last upgraded) with.
// Redeploy, move, copy and restore keep them; only an upgrade moves the
// tenant to the images in Cloud Settings. After every deploy the agent
// records the registry digest each reference resolved to, and later
// deploys pull name@digest, so even ':latest' recreates the same image.
//
// The same facts are written next to the tenant's data as
// rmmagic-tenant.json (the manifest): it travels with moves, copies and
// backups, and lets a server's stacks be imported again.

var digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// Pinned is the reference to deploy: name@digest when the digest is known.
func Pinned(ref string, digest *string) string {
	if digest != nil && digestRe.MatchString(*digest) {
		return strings.SplitN(ref, "@", 2)[0] + "@" + *digest
	}
	return ref
}

// ImageParams are the NC/OO/DB_IMAGE task parameters for a tenant.
func ImageParams(im store.TenantImages) map[string]string {
	return map[string]string{
		"NC_IMAGE": Pinned(im.Nextcloud, im.NextcloudDigest),
		"OO_IMAGE": Pinned(im.Onlyoffice, im.OnlyofficeDigest),
		"DB_IMAGE": Pinned(im.DB, im.DBDigest),
	}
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
	return p
}

// SettingsImages are the images new tenants get and upgrades move to.
func SettingsImages(set store.CloudSettings) store.TenantImages {
	return store.TenantImages{Nextcloud: set.NextcloudImage, Onlyoffice: set.OnlyofficeImage, DB: set.DBImage}
}

// reportedImages reads the img_* lines a deploy or manifest task printed
// ("ref|digest"). ok is false when they are missing or malformed.
func reportedImages(kvs []KV) (store.TenantImages, bool) {
	var im store.TenantImages
	get := func(key string) (string, *string, bool) {
		v, has := firstValue(kvs, key)
		if !has {
			return "", nil, false
		}
		ref, dig, _ := strings.Cut(strings.TrimSpace(v), "|")
		ref = strings.TrimSpace(ref)
		if !ImageRe.MatchString(ref) {
			return "", nil, false
		}
		var d *string
		if digestRe.MatchString(dig) {
			d = &dig
		}
		return ref, d, true
	}
	var ok1, ok2, ok3 bool
	im.Nextcloud, im.NextcloudDigest, ok1 = get("img_nextcloud")
	im.Onlyoffice, im.OnlyofficeDigest, ok2 = get("img_onlyoffice")
	im.DB, im.DBDigest, ok3 = get("img_db")
	return im, ok1 && ok2 && ok3
}

// recordImages applies a task's reported images to its tenant: the disk
// is the truth about what runs.
func recordImages(ctx context.Context, tx pgx.Tx, t store.CloudTask, ok bool, kvs []KV) error {
	if t.CloudTenantID == nil {
		return nil
	}
	im, has := reportedImages(kvs)
	if !has {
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
	if err := store.SetCloudTenantImages(ctx, tx, *t.CloudTenantID, im, true); err != nil {
		return err
	}
	if v, _ := firstValue(kvs, "manifest"); v == "1" {
		return store.MarkCloudTenantManifest(ctx, tx, *t.CloudTenantID)
	}
	return nil
}

var majorRe = regexp.MustCompile(`:(\d+)(?:[.-]|$)`)

// nextcloudMajor is the major version in a Nextcloud image tag
// ("nextcloud:28-apache" -> 28), or 0 when the tag has none (latest, ...).
func nextcloudMajor(ref string) int {
	m := majorRe.FindStringSubmatch(strings.SplitN(ref, "@", 2)[0])
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// CheckUpgrade refuses Nextcloud upgrades that skip a major version or go
// back one (Nextcloud can do neither). Returns a warning for tags without
// a version, where the step can't be checked.
func CheckUpgrade(from, to store.TenantImages) (warning string, err error) {
	a, b := nextcloudMajor(from.Nextcloud), nextcloudMajor(to.Nextcloud)
	switch {
	case a == 0 || b == 0:
		return "the Nextcloud tags carry no version, so the one-major-version-at-a-time rule can't be checked", nil
	case b < a:
		return "", fmt.Errorf("Nextcloud can't be downgraded (%d → %d)", a, b)
	case b > a+1:
		return "", fmt.Errorf("Nextcloud upgrades one major version at a time: set the Nextcloud image to %d first (%d → %d)", a+1, a, b)
	}
	return "", nil
}

// ensureUUID parses a manifest's tenant ID.
func ensureUUID(s string) (uuid.UUID, bool) {
	id, err := uuid.Parse(strings.TrimSpace(s))
	return id, err == nil && id != uuid.Nil
}
