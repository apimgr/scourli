package config

import (
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
)

// Truthy values (case-insensitive)
// Per AI.md PART 5: Boolean Handling
var truthyValues = map[string]bool{
	"1": true, "y": true, "t": true,
	"yes": true, "true": true, "on": true, "ok": true,
	"enable": true, "enabled": true,
	"yep": true, "yup": true, "yeah": true,
	"aye": true, "si": true, "oui": true, "da": true, "hai": true,
	"affirmative": true, "accept": true, "allow": true, "grant": true,
	"sure": true, "totally": true, "always": true,
	"okay": true, "ja": true, "agree": true, "approve": true,
	"permit": true, "include": true, "active": true, "confirm": true,
}

// Falsy values (case-insensitive)
// Per AI.md PART 5: Boolean Handling
var falsyValues = map[string]bool{
	"0": true, "n": true, "f": true,
	"no": true, "false": true, "off": true,
	"disable": true, "disabled": true,
	"nope": true, "nah": true, "nay": true,
	"nein": true, "non": true, "niet": true, "iie": true, "lie": true,
	"negative": true, "reject": true, "block": true, "revoke": true,
	"deny": true, "never": true, "noway": true, "none": true,
	"nee": true, "nix": true, "disagree": true, "decline": true,
	"cancel": true, "forbid": true, "exclude": true, "inactive": true,
}

var invalidBooleanWarnings sync.Map

// BooleanFlag parses a command-line boolean with the shared application vocabulary.
type BooleanFlag struct {
	setting       string
	value         *bool
	ignoreInvalid bool
	wasSet        bool
}

// NewBooleanFlag registers a boolean flag value. Invalid configuration flags
// can be ignored while action flags return the parse error.
func NewBooleanFlag(setting string, value *bool, defaultValue, ignoreInvalid bool) *BooleanFlag {
	if value != nil {
		*value = defaultValue
	}
	return &BooleanFlag{setting: setting, value: value, ignoreInvalid: ignoreInvalid}
}

func (flag *BooleanFlag) String() string {
	if flag == nil || flag.value == nil {
		return "false"
	}
	return strconv.FormatBool(*flag.value)
}

func (flag *BooleanFlag) Set(value string) error {
	if flag == nil || flag.value == nil {
		return fmt.Errorf("boolean flag %q has no destination", flag.setting)
	}
	parsed, err := ParseBool(value, *flag.value)
	if err != nil {
		if flag.ignoreInvalid {
			*flag.value = ParseBoolOrDefault(flag.setting, value, *flag.value)
			return nil
		}
		return err
	}
	*flag.value = parsed
	flag.wasSet = true
	return nil
}

// IsBoolFlag lets the standard flag package accept a bare flag as true.
func (*BooleanFlag) IsBoolFlag() bool { return true }

// WasSet reports whether a valid explicit value was supplied.
func (flag *BooleanFlag) WasSet() bool { return flag != nil && flag.wasSet }

// ParseBool parses a string into a boolean using truthy/falsy values.
// Returns the parsed value and nil on success.
// Returns false and an error for invalid values.
// Empty string returns the provided default value.
// Per AI.md PART 5: Boolean Handling (NON-NEGOTIABLE)
func ParseBool(s string, defaultVal bool) (bool, error) {
	s = strings.TrimSpace(strings.ToLower(s))

	if s == "" {
		return defaultVal, nil
	}

	if truthyValues[s] {
		return true, nil
	}

	if falsyValues[s] {
		return false, nil
	}

	return false, fmt.Errorf("invalid boolean value: %q", s)
}

// NormalizeOutputColor resolves auto or a truthy/falsey color value to the
// canonical output color setting used by the display package.
func NormalizeOutputColor(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" || strings.EqualFold(value, "auto") {
		return "auto", nil
	}
	enabled, err := ParseBool(value, false)
	if err != nil {
		return "", err
	}
	if enabled {
		return "on", nil
	}
	return "off", nil
}

// NormalizeOutputColorOrAuto returns the canonical output color value and
// warns once when a setting is invalid.
func NormalizeOutputColorOrAuto(setting, value string) string {
	normalized, err := NormalizeOutputColor(value)
	if err == nil {
		return normalized
	}
	if _, loaded := invalidBooleanWarnings.LoadOrStore(setting, struct{}{}); !loaded {
		slog.Warn("invalid output color, using auto", "setting", setting)
	}
	return "auto"
}

// ParseBoolOrDefault parses configuration input without making startup fail.
// Invalid values use the default and produce one warning per setting.
func ParseBoolOrDefault(name, value string, defaultValue bool) bool {
	parsed, err := ParseBool(value, defaultValue)
	if err == nil {
		return parsed
	}
	if _, loaded := invalidBooleanWarnings.LoadOrStore(name, struct{}{}); !loaded {
		slog.Warn("invalid boolean, using default", "setting", name, "value", value, "default", defaultValue)
	}
	return defaultValue
}

// IsTruthy returns true if the string is a truthy value.
// Returns false for empty, invalid, or falsy values (no error).
// Per AI.md PART 5: Boolean Handling (NON-NEGOTIABLE)
func IsTruthy(s string) bool {
	return truthyValues[strings.TrimSpace(strings.ToLower(s))]
}

// IsFalsy returns true if the string is a falsy value.
// Returns false for empty, invalid, or truthy values (no error).
// Per AI.md PART 5: Boolean Handling (NON-NEGOTIABLE)
func IsFalsy(s string) bool {
	return falsyValues[strings.TrimSpace(strings.ToLower(s))]
}
