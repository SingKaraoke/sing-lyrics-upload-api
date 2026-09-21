package validation

import "github.com/SingKaraoke/sing-lyrics-pkg/ttml"

// MaxParagraphs bounds how many timed <p> elements a single lyrics file may
// contain - defense against pathological/oversized documents beyond the raw
// byte-size cap already enforced by the body-limit middleware.
const MaxParagraphs = 5000

func ValidateTTML(data []byte) error {
	return ttml.Validate(data, MaxParagraphs)
}
