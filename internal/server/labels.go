package server

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode"
)

// Labels are set by whoever creates a task or session through the API, so a
// program built on Anvil can find its own work again. Anvil only stores them.

const (
	maxLabels      = 20
	maxLabelLength = 255
)

var labelKeyPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,62}$`)

func validateLabels(labels map[string]string) error {
	if len(labels) > maxLabels {
		return fmt.Errorf("at most %d labels are allowed", maxLabels)
	}
	for key, value := range labels {
		if !labelKeyPattern.MatchString(key) {
			return fmt.Errorf("label %q: a name is 1 to 63 letters, digits, dots, dashes, underscores or slashes, and starts with a letter or digit", key)
		}
		if len(value) > maxLabelLength || strings.ContainsFunc(value, unicode.IsControl) {
			return fmt.Errorf("label %q: a value is at most %d bytes on one line", key, maxLabelLength)
		}
	}
	return nil
}

// labelFilter is what ?label= asks for: "name" for any value, or "name=value".
// Given more than once, all must match.
type labelFilter []string

func labelFilterFrom(r *http.Request) (labelFilter, error) {
	filter := labelFilter(r.URL.Query()["label"])
	for _, want := range filter {
		if key, _, _ := strings.Cut(want, "="); !labelKeyPattern.MatchString(key) {
			return nil, errors.New("label must be a label's name, or name=value")
		}
	}
	return filter, nil
}

func (f labelFilter) matches(labels map[string]string) bool {
	for _, want := range f {
		key, value, exact := strings.Cut(want, "=")
		got, ok := labels[key]
		if !ok || (exact && got != value) {
			return false
		}
	}
	return true
}
