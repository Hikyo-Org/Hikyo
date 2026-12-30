package adapter

import (
	"strconv"
	"strings"
)

// VersionLabel spells a provider's reported version for an error message: its
// major and minor numbers only, never the text the provider sent.
func VersionLabel(raw string) string {
	parts := strings.SplitN(strings.TrimPrefix(strings.TrimSpace(raw), "v"), ".", 3)
	if len(parts) >= 2 {
		major, errMajor := strconv.ParseUint(parts[0], 10, 16)
		minor, errMinor := strconv.ParseUint(strings.SplitN(parts[1], "-", 2)[0], 10, 16)
		if errMajor == nil && errMinor == nil {
			return strconv.FormatUint(major, 10) + "." + strconv.FormatUint(minor, 10)
		}
	}
	return "unrecognised version"
}
