package web

// A linked Pi is another computer: what it sends is checked before this Pi
// keeps it, shows it or passes it on. It may be broken, run another
// version, or not be a printherd at all.

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"unicode"
)

const (
	// maxLinkedCards is the most printers taken from one linked Pi.
	maxLinkedCards = 64
	// maxLinkedText is the longest text (runes) taken from it.
	maxLinkedText = 400
)

// linkedState is what a card's state and alert may look like: they become
// CSS class names.
var linkedState = regexp.MustCompile(`^[a-z][a-z_]{0,31}$`)

// cleanText makes s one line of limited length without control characters.
func cleanText(s string) string {
	n := 0
	return strings.Map(func(r rune) rune {
		if n++; n > maxLinkedText {
			return -1
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) {
			return ' '
		}
		return r
	}, s)
}

// decodeList reads the list called field from a JSON object, one entry at a
// time, and stops after limit entries. Decoding the whole answer at once
// would let a few megabytes of "{},{}," grow to gigabytes in memory.
func decodeList[T any](r io.Reader, field string, limit int) ([]T, error) {
	dec := json.NewDecoder(r)
	if t, err := dec.Token(); err != nil {
		return nil, err
	} else if t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if key != field {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, err
			}
			continue
		}
		t, err := dec.Token()
		if err != nil || t == nil { // null: an empty list
			return nil, err
		}
		if t != json.Delim('[') {
			return nil, errors.New(field + " is not a list")
		}
		var out []T
		for dec.More() && len(out) < limit {
			var v T
			if err := dec.Decode(&v); err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		if len(out) < limit {
			// The end of the list: an answer cut short is an error.
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
		}
		return out, nil
	}
	_, err := dec.Token()
	return nil, err
}

// cleanCards returns the usable cards of a linked Pi's answer: no more than
// maxLinkedCards, each with an id of its own, every text cleaned.
func cleanCards(in []cardView) []cardView {
	out := make([]cardView, 0, min(len(in), maxLinkedCards))
	seen := map[string]bool{}
	for _, c := range in {
		if len(out) == maxLinkedCards {
			break
		}
		if c.ID == "" || len(c.ID) > 100 || cleanText(c.ID) != c.ID || strings.ContainsAny(c.ID, "/:") || seen[c.ID] {
			continue
		}
		seen[c.ID] = true
		v := reflect.ValueOf(&c).Elem()
		for i := range v.NumField() {
			if f := v.Field(i); f.Kind() == reflect.String {
				f.SetString(cleanText(f.String()))
			}
		}
		if !linkedState.MatchString(c.State) {
			c.State = "error"
		}
		if c.Alert != "" && !linkedState.MatchString(c.Alert) {
			c.Alert, c.AlertID = "", 0
		}
		c.Percent = min(max(c.Percent, 0), 100)
		out = append(out, c)
	}
	return out
}

// linkAnswer is the status and content type to pass on for a linked Pi's
// answer. Only plain text and JSON are passed on as what they say they are,
// never a page; a status that is neither success nor an error (a redirect,
// say) becomes 502.
func linkAnswer(status int, ctype string) (int, string) {
	if (status < 200 || status > 299) && (status < 400 || status > 599) {
		status = http.StatusBadGateway
	}
	if mt, _, err := mime.ParseMediaType(ctype); err == nil && mt == "application/json" {
		return status, "application/json"
	}
	return status, "text/plain; charset=utf-8"
}
