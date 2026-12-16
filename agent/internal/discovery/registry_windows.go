//go:build windows

package discovery

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// registryRoots maps the hive names a probe may use (long and short,
// case-insensitive). HKEY_CURRENT_USER is deliberately absent: for the
// agent (SYSTEM) it is not the logged-on user's hive.
var registryRoots = map[string]registry.Key{
	"HKEY_LOCAL_MACHINE": registry.LOCAL_MACHINE, "HKLM": registry.LOCAL_MACHINE,
	"HKEY_USERS": registry.USERS, "HKU": registry.USERS,
	"HKEY_CURRENT_CONFIG": registry.CURRENT_CONFIG, "HKCC": registry.CURRENT_CONFIG,
	"HKEY_CLASSES_ROOT": registry.CLASSES_ROOT, "HKCR": registry.CLASSES_ROOT,
}

// registryLookup opens key read-only (64-bit view) and returns value's
// data as text: strings as-is, multi-strings one per line, integers in
// decimal, binary as hex. value "" only checks that the key exists.
func registryLookup(key, value string) (string, error) {
	rootName, path, _ := strings.Cut(key, `\`)
	root, ok := registryRoots[strings.ToUpper(rootName)]
	path = strings.Trim(path, `\`)
	if !ok || path == "" {
		return "", fmt.Errorf("unsupported registry key %q (use HKLM\\..., HKU\\..., HKCC\\... or HKCR\\...)", key)
	}
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if errors.Is(err, registry.ErrNotExist) {
		return "", ErrRegistryNotFound
	}
	if err != nil {
		return "", err
	}
	defer k.Close()
	if value == "" {
		return "", nil
	}
	_, typ, err := k.GetValue(value, nil)
	if errors.Is(err, registry.ErrNotExist) {
		return "", ErrRegistryNotFound
	}
	if err != nil && !errors.Is(err, registry.ErrShortBuffer) {
		return "", err
	}
	switch typ {
	case registry.SZ, registry.EXPAND_SZ:
		s, _, err := k.GetStringValue(value)
		return s, err
	case registry.MULTI_SZ:
		ss, _, err := k.GetStringsValue(value)
		return strings.Join(ss, "\n"), err
	case registry.DWORD, registry.QWORD:
		n, _, err := k.GetIntegerValue(value)
		return strconv.FormatUint(n, 10), err
	default:
		b, _, err := k.GetBinaryValue(value)
		return hex.EncodeToString(b), err
	}
}
