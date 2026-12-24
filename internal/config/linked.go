package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// LinkedPi is another printherd Pi whose printers this one shows as cards
// and forwards actions and uploads to. Every call to it carries its own
// API key (the one on its settings page), never a browser login.
type LinkedPi struct {
	// Label names the Pi on its cards, such as "Pi 2".
	Label string `json:"label"`
	// URL is its base address, such as http://192.0.2.200.
	URL string `json:"url"`
	// APIKey is the linked Pi's API key.
	APIKey string `json:"api_key"`
}

// Slug is the label as used in card ids: lower-case ASCII letters and
// digits only ("Pi 2" -> "pi2").
func (l LinkedPi) Slug() string { return LinkSlug(l.Label) }

// LinkSlug is LinkedPi.Slug for a label.
func LinkSlug(label string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(label) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// CheckLinkedPi tidies a linked Pi entered on the settings page and checks
// it against the ones already configured. It returns the cleaned entry, or
// an error whose text is shown to the user as is.
func CheckLinkedPi(l LinkedPi, existing []LinkedPi) (LinkedPi, error) {
	l.Label = strings.TrimSpace(l.Label)
	l.URL = strings.TrimRight(strings.TrimSpace(l.URL), "/")
	l.APIKey = strings.TrimSpace(l.APIKey)
	if l.Label == "" || len([]rune(l.Label)) > 24 {
		return l, errors.New("Give the Pi a label of 1-24 characters, such as Pi 2.")
	}
	if LinkSlug(l.Label) == "" {
		return l, errors.New("The label needs at least one letter or digit.")
	}
	u, err := url.Parse(l.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return l, errors.New("Use the Pi's address as http://<address> or http://<address>:<port>, such as http://192.0.2.200.")
	}
	if l.APIKey == "" || len(l.APIKey) > 128 || strings.ContainsAny(l.APIKey, " \t\r\n") {
		return l, errors.New("Paste the API key from the linked Pi's settings page.")
	}
	for _, e := range existing {
		if e.Slug() == l.Slug() {
			return l, fmt.Errorf("A linked Pi called %q is already set up.", e.Label)
		}
		if strings.EqualFold(e.URL, l.URL) {
			return l, fmt.Errorf("%s is already linked as %q.", l.URL, e.Label)
		}
	}
	return l, nil
}
