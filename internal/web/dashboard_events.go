package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/fimarkaj/printherd/internal/printer"
	"github.com/fimarkaj/printherd/internal/web/auth"
)

// events is the live-update stream. It subscribes to every printer and
// sends a "printer" event with the card whenever it changes, and a
// "library" event whenever the library panel changes. A card or panel
// identical to the last one sent is not sent again. On connect everything
// is sent once. A printer added later is subscribed on the change
// notification addPrinter sends. Every subscription is released when the
// browser goes away.
func (s *server) events(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	// A stream outlives any server write timeout.
	_ = rc.SetWriteDeadline(time.Time{})
	w.WriteHeader(http.StatusOK)

	ctx := r.Context()
	// The session can end while the stream is open: it expires, guests
	// are switched off, or the password changes.
	session := auth.WatchFrom(ctx)
	sessions := session.Changed()
	if !session.Valid() {
		return
	}
	type update struct {
		id   string
		snap printer.Snapshot
	}
	type sub struct {
		p  *printer.Printer
		ch <-chan printer.Snapshot
	}
	updates := make(chan update)
	// gone receives one value per subscription that closed (its printer
	// was closed: shutdown).
	gone := make(chan struct{})
	quit := make(chan struct{})
	var wg sync.WaitGroup
	subs := map[string]sub{}
	open := 0
	subscribeNew := func() {
		for _, e := range s.list() {
			if _, ok := subs[e.id]; ok {
				continue
			}
			ch := e.p.Subscribe()
			subs[e.id] = sub{e.p, ch}
			open++
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				// The subscription keeps only the newest snapshot, so a
				// slow browser never holds a printer up.
				for snap := range ch {
					select {
					case updates <- update{id, snap}:
					case <-quit:
						return
					}
				}
				select {
				case gone <- struct{}{}:
				case <-quit:
				}
			}(e.id)
		}
	}
	defer func() {
		close(quit)
		for _, sb := range subs {
			sb.p.Unsubscribe(sb.ch)
		}
		wg.Wait()
	}()

	sent := map[string]string{}
	send := func(event, key string, v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		if sent[key] == string(b) {
			return nil
		}
		sent[key] = string(b)
		_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		return err
	}
	sendAll := func() error {
		for _, e := range s.list() {
			if err := send("printer", "p:"+e.id, s.card(e.id, e.p.Status())); err != nil {
				return err
			}
		}
		// Linked Pis' cards come from the cache link.go keeps; it calls
		// notify when they change.
		for _, c := range s.remoteCards() {
			if err := send("printer", "p:"+c.ID, c); err != nil {
				return err
			}
		}
		return send("library", "library", s.libraryView())
	}

	// Take the change channel before subscribing, so a printer added in
	// between is not missed.
	changed := s.changes()
	subscribeNew()
	if err := sendAll(); err != nil {
		return
	}
	if rc.Flush() != nil {
		return
	}
	tick := time.NewTicker(s.refresh)
	defer tick.Stop()
	for {
		var err error
		select {
		case <-ctx.Done():
			return
		case <-s.done:
			return
		case <-sessions:
			sessions = session.Changed()
			if !session.Valid() {
				return
			}
		case <-gone:
			// Every printer closed: the program is shutting down.
			if open--; open == 0 {
				return
			}
		case u := <-updates:
			err = send("printer", "p:"+u.id, s.card(u.id, u.snap))
		case <-changed:
			changed = s.changes()
			subscribeNew()
			err = sendAll()
		case <-tick.C:
			// Catches what nothing announces, such as a file PrusaSlicer
			// uploaded and pre-selected, and keeps proxies from timing
			// the stream out.
			if !session.Valid() {
				return
			}
			if err = sendAll(); err == nil {
				_, err = fmt.Fprint(w, ": keepalive\n\n")
			}
		}
		if err == nil {
			err = rc.Flush()
		}
		if err != nil {
			return
		}
	}
}
