package entities

import "unicode/utf8"

// Field lengths of OCPP 1.6, in characters.
const (
	MaxIdTagLength           = 20
	MaxInfoLength            = 50
	MaxVendorErrorCodeLength = 50
	MaxConfigKeyLength       = 50
	MaxConfigValueLength     = 500
	MaxVendorLength          = 20
	MaxModelLength           = 20
	MaxVendorIdLength        = 255
	MaxMessageIdLength       = 50
	// MaxEnumLength bounds the fields that carry a fixed set of words.
	MaxEnumLength = 50
)

// TooLong reports a value over a field length.
func TooLong(value string, limit int) bool {
	return utf8.RuneCountInString(value) > limit
}

// Truncate cuts a string to at most max bytes without splitting a character.
func Truncate(value string, max int) string {
	if len(value) <= max {
		return value
	}
	for max > 0 && !utf8.RuneStart(value[max]) {
		max--
	}
	return value[:max]
}
