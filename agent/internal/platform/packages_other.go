//go:build !linux && !windows && !darwin

package platform

import "context"

// CollectPackages has no implementation on this OS; empty slice keeps
// reporting uniform.
func CollectPackages(ctx context.Context) ([]Package, error) {
	return []Package{}, nil
}
