// Command sportarr is a marquee-server extension for sports events. As a download
// extension it finds the event for an app event (league prefix, day, name), lists
// that event's releases from every indexer (ranked like films'), grabs one exact
// release and reads the queue. With ALTMOUNT_URL and ALTMOUNT_DOWNLOAD_KEY set it
// also answers `stream` and `catalog/item` for replays played straight from
// usenet through a streaming mount, built from the same releases.
//
//	SPORTARR_URL=http://host:port SPORTARR_API_KEY=... go run ./sportarr   (listens on :8103, or EXTENSION_LISTEN)
package main

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/bchoor/marquee-extensions/internal/dl"
	"github.com/bchoor/marquee-extensions/internal/kit"
)

type server struct {
	c   *client
	log *slog.Logger

	mountURL, mountKey, nzbHost string
	streams                     streamCache
}

func (s *server) mountOn() bool { return s.c != nil && s.mountURL != "" && s.mountKey != "" }

func main() {
	log := kit.NewLog()
	s := &server{
		c:        newClient(kit.BaseURL("SPORTARR_URL"), kit.Env("SPORTARR_API_KEY", "")),
		log:      log,
		mountURL: kit.BaseURL("ALTMOUNT_URL"),
		mountKey: kit.Env("ALTMOUNT_DOWNLOAD_KEY", ""),
		nzbHost:  kit.Env("ALTMOUNT_NZB_HOST", ""),
		streams:  streamCache{m: map[int]*streamsEntry{}},
	}
	if s.c == nil {
		log.Warn("SPORTARR_URL or SPORTARR_API_KEY is not set: download, stream and catalog routes answer 503")
	} else {
		log.Info("service", "host", kit.Host(kit.BaseURL("SPORTARR_URL")))
	}
	if s.mountOn() {
		log.Info("streaming mount", "host", kit.Host(s.mountURL))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /manifest", s.manifest)
	mux.HandleFunc("GET /download/item", s.guard(s.item))
	mux.HandleFunc("GET /download/releases", s.guard(s.releases))
	mux.HandleFunc("POST /download/grab", s.guard(s.grab))
	mux.HandleFunc("GET /download/queue", s.guard(s.queue))
	mux.HandleFunc("DELETE /download/queue/{key}", s.guard(s.cancel))
	mux.HandleFunc("GET /stream/{id}", s.guard(s.stream))
	mux.HandleFunc("GET /catalog/item/{id}", s.guard(s.catalogItem))
	kit.Run("sportarr", ":8103", log, mux)
}

func (s *server) manifest(w http.ResponseWriter, r *http.Request) {
	caps := []string{"download"}
	if s.mountOn() {
		caps = append(caps, "stream", "catalog")
	}
	kit.JSON(w, 200, map[string]any{
		"id": "sportarr", "name": "Sports downloads", "version": "1.0.0", "api": 1,
		"capabilities": caps,
		"download":     map[string]any{"kinds": []string{"event"}, "send": false},
	})
}

func (s *server) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.c == nil {
			kit.Fail(w, 503, "not configured: SPORTARR_URL and SPORTARR_API_KEY are required")
			return
		}
		h(w, r)
	}
}

func (s *server) itemJSON(ctx context.Context, e event) (map[string]any, error) {
	// the season list carries no file path, so the event itself is read for it
	if e.HasFile && e.FilePath == "" {
		if full, err := s.c.getEvent(ctx, e.ID); err == nil {
			e.FilePath = full.FilePath
		}
	}
	q, err := s.c.queue(ctx)
	if err != nil {
		return nil, err
	}
	var mine []dl.Entry
	for _, row := range q {
		if row.eventID == e.ID {
			mine = append(mine, row.entry)
		}
	}
	return dl.Item(strconv.Itoa(e.ID), e.Title, dl.ItemState(e.HasFile, mine), e.HasFile,
		map[string]any{"league": e.League, "file_path": e.FilePath}), nil
}

// item: GET /download/item?event=<id> for a known event, or ?event=<league prefix>&day=2026-11-29&name=Qatar+Grand+Prix
// (league may also be given as ?league=f1) to find the service's own event for the app's.
func (s *server) item(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var e event
	var err error
	if id, perr := strconv.Atoi(q.Get("event")); perr == nil && id > 0 {
		e, err = s.c.getEvent(r.Context(), id)
	} else {
		league := q.Get("league")
		if league == "" {
			league = q.Get("event")
		}
		if league == "" || q.Get("day") == "" || q.Get("name") == "" {
			kit.Fail(w, 400, "event id, or league, day and name, required")
			return
		}
		e, err = s.c.findEvent(r.Context(), league, q.Get("day"), q.Get("name"))
	}
	if err != nil {
		dl.Fail(w, err)
		return
	}
	it, err := s.itemJSON(r.Context(), e)
	if err != nil {
		dl.Fail(w, err)
		return
	}
	kit.JSON(w, 200, map[string]any{"item": it})
}

func eventID(w http.ResponseWriter, v string) (int, bool) {
	id, err := strconv.Atoi(v)
	if err != nil || id <= 0 {
		kit.Fail(w, 400, "event id required")
		return 0, false
	}
	return id, true
}

// releases: GET /download/releases?item=<event id>. Every indexer's releases, ranked, best marked.
func (s *server) releases(w http.ResponseWriter, r *http.Request) {
	id, ok := eventID(w, r.URL.Query().Get("item"))
	if !ok {
		return
	}
	rels, err := s.c.releases(r.Context(), id)
	if err != nil {
		dl.Fail(w, err)
		return
	}
	out := make([]dl.Release, 0, len(rels))
	for _, rel := range rels {
		out = append(out, dl.FromRank(rel, rel.GUID))
	}
	kit.JSON(w, 200, map[string]any{"item": map[string]any{"id": strconv.Itoa(id)}, "releases": out})
}

// grab: POST /download/grab {item, release}. The release must be one the last search for the event listed.
func (s *server) grab(w http.ResponseWriter, r *http.Request) {
	var b struct{ Item, Release string }
	if !kit.Decode(w, r, &b) {
		return
	}
	id, ok := eventID(w, b.Item)
	if !ok {
		return
	}
	if b.Release == "" {
		kit.Fail(w, 400, "release required")
		return
	}
	if err := s.c.grab(r.Context(), id, b.Release); err != nil {
		dl.Fail(w, err)
		return
	}
	s.log.Info("grab", "event", id)
	kit.JSON(w, 200, map[string]any{"queued": true})
}

// queue: GET /download/queue?keys=<event id>,...
func (s *server) queue(w http.ResponseWriter, r *http.Request) {
	q, err := s.c.queue(r.Context())
	if err != nil {
		dl.Fail(w, err)
		return
	}
	list := make([]dl.Entry, 0, len(q))
	for _, row := range q {
		list = append(list, row.entry)
	}
	kit.JSON(w, 200, map[string]any{"queue": dl.Filter(list, r.URL.Query().Get("keys"))})
}

// cancel: DELETE /download/queue/{event id}. Takes the event's download out of the queue and its client.
func (s *server) cancel(w http.ResponseWriter, r *http.Request) {
	id, ok := eventID(w, r.PathValue("key"))
	if !ok {
		return
	}
	gone, err := s.c.cancel(r.Context(), id)
	if err != nil {
		dl.Fail(w, err)
		return
	}
	s.log.Info("cancel", "event", id, "removed", gone)
	kit.JSON(w, 200, map[string]any{"ok": true, "removed": gone})
}
