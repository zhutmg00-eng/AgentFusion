package catalog

import (
	"regexp"
	"unicode/utf8"
)

const (
	MaxCatalogIDRunes = 256
	MaxManualIDChars  = 200
)

var (
	badID      = regexp.MustCompile(`[\x00-\x20\x7f]`)
	manualIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,199}$`)
)

// ValidID checks the catalog/runtime/request model ID rule (M07b / C4):
// 1..256 Unicode code points, valid UTF-8, and no ASCII whitespace, control
// characters, or DEL.
func ValidID(id string) bool {
	if id == "" || !utf8.ValidString(id) || badID.MatchString(id) {
		return false
	}
	return utf8.RuneCountInString(id) <= MaxCatalogIDRunes
}

// ValidManualID checks the strict manual model registration ID rule (M07b):
// 1..200 ASCII characters starting with [A-Za-z0-9], followed by [A-Za-z0-9_.:/-].
func ValidManualID(id string) bool {
	return manualIDRe.MatchString(id)
}
