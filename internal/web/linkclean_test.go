package web

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/fimarkaj/printherd/internal/config"
)

func TestDecodeList(t *testing.T) {
	get := func(s string, limit int) (int, error) {
		v, err := decodeList[cardView](strings.NewReader(s), "printers", limit)
		return len(v), err
	}
	for _, tc := range []struct {
		in  string
		n   int
		bad bool
	}{
		{`{"printers":[{"id":"a"},{"id":"b"}],"x":1}`, 2, false},
		{`{"x":{"printers":[1]},"printers":[{"id":"a"}]}`, 1, false},
		{`{"printers":[]}`, 0, false},
		{`{"printers":null}`, 0, false},
		{`{}`, 0, false},
		{`{"printers":[{},{},{},{},{}]}`, 3, false},
		{`{"printers":[{"id":"a"}`, 0, true},
		{`{"printers":{}}`, 0, true},
		{`{"printers":[1]}`, 0, true},
		{`[]`, 0, true},
		{``, 0, true},
	} {
		n, err := get(tc.in, 3)
		if (err != nil) != tc.bad || (!tc.bad && n != tc.n) {
			t.Errorf("decodeList(%s) = %d entries, %v", tc.in, n, err)
		}
	}
	// 4 MB of empty entries used to become gigabytes.
	big := `{"printers":[{}` + strings.Repeat(",{}", 1_300_000) + `]}`
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	n, err := get(big, 256)
	runtime.ReadMemStats(&b)
	if used := b.TotalAlloc - a.TotalAlloc; n != 256 || err != nil || used > 16<<20 {
		t.Errorf("%d entries, %v, %d MB allocated; want 256 and little memory", n, err, used>>20)
	}
}

// A linked Pi's answer to a start is checked: an impossible status would
// make the handler panic, and a redirect would reach the browser.
func TestLinkedStartRefusalStatus(t *testing.T) {
	status := 0
	pi := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/link/v1/start" {
			io.WriteString(w, `{"started":["A\u0007B"],"failed":[{"printer":"C\nD","error":"E\u202eF"}]}`)
			return
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		fmt.Fprintf(conn, "HTTP/1.1 %03d X\r\nLocation: /x\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", status)
		conn.Close()
	}))
	defer pi.Close()
	s := &server{linkClient: newLinkClient(time.Second)}
	l := config.LinkedPi{Label: "Pi 2", URL: pi.URL, APIKey: "k"}
	for in, want := range map[int]int{99: 502, 204: 502, 302: 502, 999: 502, 409: 409, 404: 404} {
		status = in
		_, err := s.remotePrepare(l, "a.gcode", nil, []string{"P1"})
		var le errLinkStart
		if !errors.As(err, &le) || (le.status != want && le.status != http.StatusServiceUnavailable) {
			t.Errorf("status %d became %v, want %d", in, err, want)
		}
	}
	s.links = map[string]*linkState{l.Slug(): {pi: l}}
	v := s.remoteConfirm(remoteStart{slug: l.Slug(), token: "t"})
	if len(v.Started) != 1 || v.Started[0] != "A B" || len(v.Failed) != 1 || v.Failed[0].Printer != "C D" || v.Failed[0].Error != "E F" {
		t.Errorf("names from a linked Pi not cleaned: %+v", v)
	}
}
