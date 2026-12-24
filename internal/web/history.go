package web

// Print history (see internal/history):
//
//	GET /api/history        login required; this Pi's records and, on a main
//	                        Pi, the linked Pis' (marked with "pi")
//	GET /link/v1/history    the same for a main Pi, with the API key; only this
//	                        Pi's own records
//
// Every job that ends is recorded through the printer's job-end hook
// (addPrinter). A linked Pi that cannot answer is skipped and named in the
// response, never an error for the whole request.

import (
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fimarkaj/printherd/internal/history"
	"github.com/fimarkaj/printherd/internal/printer"
)

const (
	defaultHistoryLimit = 100
	historyBodyLimit    = 8 << 20
)

// historyLinked says how asking one linked Pi went.
type historyLinked struct {
	Pi      string `json:"pi"`
	OK      bool   `json:"ok"`
	Problem string `json:"problem,omitempty"`
}

// historyReply is the body of GET /api/history.
type historyReply struct {
	Records []history.Record `json:"records"`
	Partial bool             `json:"partial"`
	Linked  []historyLinked  `json:"linked"`
}

// recordJob is the printer's job-end hook for printer id: it saves the
// record. It is one small append (a rewrite only when trimming), done on the
// printer's goroutine, which has nothing to stream at that moment.
func (s *server) recordJob(id string, jr printer.JobRecord) {
	src := jr.Source
	if src == "" {
		src = "browser"
	}
	rec := history.Record{
		Printer: s.name(id),
		ID:      id,
		File:    jr.File,
		Started: jr.Started.UTC().Truncate(time.Second),
		Ended:   jr.Ended.UTC().Truncate(time.Second),
		Outcome: string(jr.State),
		Source:  src,
	}
	s.hist.Append(rec)
}

// historyMatcher returns the test for a printer filter: the printer's
// current name, any old name, or its id, so a renamed printer keeps its
// history.
func (s *server) historyMatcher(want string) func(history.Record) bool {
	s.mu.Lock()
	id, current, ok := s.resolveLocked(want)
	if !ok {
		if _, isID := s.byID[want]; isID {
			id, ok = want, true
			current = s.names[id]
		}
	}
	names := map[string]bool{want: true}
	if ok {
		names[current] = true
		for _, o := range s.olds[id] {
			names[o] = true
		}
	}
	live := make(map[string]bool, len(s.byID))
	for i := range s.byID {
		live[i] = true
	}
	s.mu.Unlock()
	return func(r history.Record) bool {
		if live[r.ID] {
			return ok && r.ID == id
		}
		// The id is the printer's name at the start of the program. One from
		// before a rename and a restart is an old name now.
		return names[r.ID] || names[r.Printer]
	}
}

// currentName shows a record under its printer's present name.
func (s *server) currentName(r history.Record) history.Record {
	if r.ID != "" {
		s.mu.Lock()
		if n, ok := s.names[r.ID]; ok {
			r.Printer = n
		} else if _, n, ok := s.resolveLocked(r.ID); ok {
			r.Printer = n // an id from before a rename and a restart
		}
		s.mu.Unlock()
	}
	r.ID = ""
	return r
}

func (s *server) localHistory(printerQ, outcome string, limit int) []history.Record {
	f := history.Filter{Outcome: outcome, Limit: limit}
	if printerQ != "" {
		f.Match = s.historyMatcher(printerQ)
	}
	recs := s.hist.Query(f)
	for i := range recs {
		recs[i] = s.currentName(recs[i])
	}
	return recs
}

// historyHandler serves the history; local true is the link API's: this
// Pi's own records only.
func (s *server) historyHandler(local bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		printerQ, outcome := strings.TrimSpace(q.Get("printer")), q.Get("outcome")
		if outcome != "" && !history.ValidOutcome(outcome) {
			http.Error(w, "outcome must be finished, cancelled, failed or interrupted.", http.StatusBadRequest)
			return
		}
		limit := defaultHistoryLimit
		if l := q.Get("limit"); l != "" {
			n, err := strconv.Atoi(l)
			if err != nil || n < 1 {
				http.Error(w, "limit must be a positive number.", http.StatusBadRequest)
				return
			}
			limit = min(n, history.Cap)
		}
		v := historyReply{Records: []history.Record{}, Linked: []historyLinked{}}
		onlySlug := ""
		if !local {
			// "pi2:S1" is a linked printer's dashboard id.
			if slug, rid, ok := splitRemoteID(printerQ); ok {
				onlySlug, printerQ = slug, rid
			}
		}
		if onlySlug == "" {
			v.Records = s.localHistory(printerQ, outcome, limit)
		}
		if !local {
			s.mergeLinkedHistory(&v, onlySlug, printerQ, outcome, limit)
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, v)
	}
}

// mergeLinkedHistory asks every linked Pi (or just onlySlug) at once and adds
// what answers; the others are named in v.Linked.
func (s *server) mergeLinkedHistory(v *historyReply, onlySlug, printerQ, outcome string, limit int) {
	s.mu.Lock()
	slugs := append([]string(nil), s.linkOrder...)
	s.mu.Unlock()
	type result struct {
		recs []history.Record
		info historyLinked
	}
	var wg sync.WaitGroup
	results := make([]*result, len(slugs))
	for i, slug := range slugs {
		if onlySlug != "" && slug != onlySlug {
			continue
		}
		ls, ok := s.linkSnap(slug)
		if !ok {
			continue
		}
		res := &result{info: historyLinked{Pi: ls.pi.Label}}
		results[i] = res
		if !ls.usable {
			res.info.Problem = s.linkProblem(slug)
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			res.recs, res.info.Problem = s.fetchHistory(ls.pi.URL, ls.pi.APIKey, printerQ, outcome, limit)
			res.info.OK = res.info.Problem == ""
			for j := range res.recs {
				res.recs[j].Pi = ls.pi.Label
			}
		}()
	}
	wg.Wait()
	for _, res := range results {
		if res == nil {
			continue
		}
		v.Linked = append(v.Linked, res.info)
		if !res.info.OK {
			v.Partial = true
		}
		v.Records = append(v.Records, res.recs...)
	}
	history.SortNewest(v.Records)
	if len(v.Records) > limit {
		v.Records = v.Records[:limit]
	}
}

// linkProblem is why an unusable linked Pi is skipped.
func (s *server) linkProblem(slug string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.links[slug]
	if l == nil {
		return "down"
	}
	if l.problem == linkKeyWrong || l.problem == linkOldBuild {
		return l.problem
	}
	return "offline"
}

// fetchHistory reads one linked Pi's history. problem is "" on success.
func (s *server) fetchHistory(base, key, printerQ, outcome string, limit int) (recs []history.Record, problem string) {
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if printerQ != "" {
		q.Set("printer", printerQ)
	}
	if outcome != "" {
		q.Set("outcome", outcome)
	}
	req, err := http.NewRequest(http.MethodGet, base+"/link/v1/history?"+q.Encode(), nil)
	if err != nil {
		return nil, "down"
	}
	req.Header.Set("X-Api-Key", key)
	res, err := s.linkClient.Do(req)
	if err != nil {
		log.Printf("web: linked history: %v", err)
		return nil, "down"
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusOK:
	case res.StatusCode == http.StatusForbidden || res.StatusCode == http.StatusUnauthorized:
		return nil, linkKeyWrong
	case res.StatusCode == http.StatusNotFound || (res.StatusCode >= 300 && res.StatusCode < 400):
		return nil, linkOldBuild
	default:
		return nil, "down"
	}
	all, err := decodeList[history.Record](io.LimitReader(res.Body, historyBodyLimit), "records", limit)
	if err != nil {
		return nil, "down"
	}
	for _, rec := range all {
		if !history.ValidOutcome(rec.Outcome) {
			continue
		}
		recs = append(recs, history.Record{
			Printer: cleanText(rec.Printer), File: cleanText(rec.File), Source: cleanText(rec.Source),
			Started: rec.Started, Ended: rec.Ended, Outcome: rec.Outcome, Layers: rec.Layers,
		})
	}
	return recs, ""
}
