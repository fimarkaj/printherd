package web

// Roles: a guest session (no password) may use the dashboard to print;
// everything that changes settings, names or printer state beyond
// pause/resume/cancel is admin-only and refused here with 403, whatever the
// templates show. The rule is an allow-list for guests, so a new route is
// admin-only until it is added to guestAllowed.
//
// A request without a role on its context did not come through a session:
// the link API (X-Api-Key) runs the app routes that way, and tests without
// auth do too. Those are not restricted.

import (
	"net/http"
	"strings"

	"github.com/fimarkaj/printherd/internal/web/auth"
)

// guestPrinterActions are the card buttons a guest may press.
var guestPrinterActions = map[string]bool{
	"pause": true, "resume": true, "cancel": true, "speed": true, "dismiss": true,
}

// guestAllowed reports whether a guest may make this request.
func guestAllowed(r *http.Request) bool {
	p := r.URL.Path
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		switch {
		case p == "/", p == "/events", p == "/library", p == "/settings",
			p == "/upload", p == "/history", p == "/library/", p == "/api/printers",
			p == "/api/history", p == "/api/files/info",
			strings.HasPrefix(p, "/library/files/"):
			return true
		}
		if rest, ok := strings.CutPrefix(p, "/printers/"); ok {
			id, action, ok := strings.Cut(rest, "/")
			return ok && id != "" && action == "gcode"
		}
	case http.MethodPost:
		switch p {
		case "/start/prepare", "/start", "/library/upload":
			return true
		}
		if rest, ok := strings.CutPrefix(p, "/printers/"); ok {
			id, action, ok := strings.Cut(rest, "/")
			return ok && id != "" && guestPrinterActions[action]
		}
	}
	return false
}

// roleGate answers 403 to a guest on any route not in guestAllowed.
func roleGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth.RoleFrom(r.Context()) == auth.RoleGuest && !guestAllowed(r) {
			http.Error(w, "Admin only.", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
