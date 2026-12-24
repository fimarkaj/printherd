package web

// What every request goes through before any route: the security headers,
// the refusal of requests sent by another web site, and limits on request
// bodies.

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/fimarkaj/printherd/internal/library"
)

const (
	// maxUploadBody is the largest upload request: one file of the largest
	// size, and the form around it.
	maxUploadBody = library.MaxFileSize + 1<<20
	// maxFormBody is the largest body of any other request.
	maxFormBody = 64 << 10

	// A body must keep coming: bodyIdle is the longest wait for more of it,
	// and beyond bodyGrace it must arrive at minBodyRate bytes a second or
	// more. A slow Wi-Fi link is far above that.
	bodyIdle    = time.Minute
	bodyGrace   = 2 * time.Minute
	minBodyRate = 8 << 10
)

// tooBigText is for an upload above the limit, in one line for PrusaSlicer.
const tooBigText = "The largest G-code file printherd accepts is 500 MB."

// tooBig reports whether err is about a file or a request above its limit.
func tooBig(err error) bool {
	var mbe *http.MaxBytesError
	return errors.Is(err, library.ErrTooBig) || errors.As(err, &mbe)
}

// contentPolicy lets pages load everything from this server and nothing
// from elsewhere, and run no inline script. 'unsafe-inline' is only for
// style="..." attributes, which the templates use; pictures may also be
// data: URLs, for the arrow in app.css. The 3D view's module and its worker
// come from /static/.
const contentPolicy = "default-src 'none'; script-src 'self'; worker-src 'self'; connect-src 'self'; " +
	"img-src 'self' data:; media-src 'self'; style-src 'self'; style-src-attr 'unsafe-inline'; " +
	"form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// secure wraps the whole server.
func secure(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		// Browsers must keep sending Origin on this site's own forms:
		// "no-referrer" would turn it into "null", which is refused.
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")

		if r.Method != http.MethodGet && r.Method != http.MethodHead && !keyPath(r.URL.Path) && crossSite(r) {
			http.Error(w, "Cross-site request refused.", http.StatusForbidden)
			return
		}
		if r.Body != nil && r.Body != http.NoBody {
			limit := int64(maxFormBody)
			if r.URL.Path == "/library/upload" || strings.HasPrefix(r.URL.Path, "/printer/") {
				limit = maxUploadBody
			}
			r.Body = http.MaxBytesReader(w, &steadyBody{ReadCloser: r.Body, rc: http.NewResponseController(w)}, limit)
		}
		next.ServeHTTP(w, r)
	})
}

// keyPath reports whether p is guarded by the API key header, not by a
// cookie. Another site cannot make a browser send that header.
func keyPath(p string) bool {
	return strings.HasPrefix(p, "/printer/") || strings.HasPrefix(p, "/link/v1/")
}

// crossSite reports whether a browser sent r from a page of another site.
// Every current browser puts an Origin on such a request; it is "null" when
// the page hides where it comes from, which counts as another site. A
// request with neither Origin nor Referer comes from a program, not from a
// web page, and is let through to the login check.
func crossSite(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
	default:
		return true
	}
	from := r.Header.Get("Origin")
	if from == "" {
		from = r.Header.Get("Referer")
	}
	if from == "" {
		return false
	}
	u, err := url.Parse(from)
	return err != nil || !strings.EqualFold(u.Host, r.Host)
}

// steadyBody is a request body that may be large but must not stall: the
// connection's read deadline moves along as data arrives.
type steadyBody struct {
	io.ReadCloser
	rc    *http.ResponseController
	start time.Time
	n     int64
}

func (b *steadyBody) Read(p []byte) (int, error) {
	now := time.Now()
	if b.start.IsZero() {
		b.start = now
	}
	b.rc.SetReadDeadline(b.deadline(now))
	n, err := b.ReadCloser.Read(p)
	b.n += int64(n)
	if err != nil {
		// Done or broken. A deadline left on the connection would cut off
		// a handler that is still working on its answer.
		b.rc.SetReadDeadline(time.Time{})
	}
	return n, err
}

// deadline is the latest moment for the next read to return data.
func (b *steadyBody) deadline(now time.Time) time.Time {
	idle := now.Add(bodyIdle)
	total := b.start.Add(bodyGrace + time.Duration(b.n/minBodyRate)*time.Second)
	if total.Before(idle) {
		return total
	}
	return idle
}
