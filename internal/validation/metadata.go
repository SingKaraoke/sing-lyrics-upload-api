// Package validation holds upload-api's request-level validation rules, on
// top of the structural TTML checks in pkg/ttml.
package validation

import "regexp"

var isrcPattern = regexp.MustCompile(`^[A-Z]{2}[A-Z0-9]{3}\d{2}\d{5}$`)

func IsValidISRC(isrc string) bool {
	return isrcPattern.MatchString(isrc)
}

// languagePattern accepts simple BCP-47-ish tags (en, en-US, fr-FR, und) -
// not exhaustive, just enough to reject obvious garbage.
var languagePattern = regexp.MustCompile(`^[a-zA-Z]{2,3}(-[a-zA-Z0-9]{2,8})?$`)

func IsValidLanguage(lang string) bool {
	if lang == "" {
		return true // caller defaults to "und"
	}
	return languagePattern.MatchString(lang)
}
