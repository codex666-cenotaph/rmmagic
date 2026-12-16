//go:build !windows

package discovery

// registryLookup: there is no registry off Windows, so registry probes
// never match there.
func registryLookup(key, value string) (string, error) {
	return "", ErrRegistryNotFound
}
