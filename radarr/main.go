// Command radarr is a marquee-server download plugin for movies: it finds a
// film's releases from every indexer (ranked the way the Marquee app ranks
// sources), grabs one exact release, sends a stream's torrent straight to the
// torrent client, reads the queue, cancels, deletes files and removes the film.
// The service behind it owns the download clients and the library import.
//
//	RADARR_URL=http://host:7878 RADARR_API_KEY=... go run ./radarr   (listens on :8101, or PLUGIN_LISTEN)
package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/bchoor/marquee-plugins-public/internal/arr"
	"github.com/bchoor/marquee-plugins-public/internal/dl"
	"github.com/bchoor/marquee-plugins-public/internal/kit"
)

type server struct {
	c   *arr.Client
	log *slog.Logger
}

func main() {
	log := kit.NewLog()
	s := &server{c: arr.New(kit.BaseURL("RADARR_URL"), kit.Env("RADARR_API_KEY", ""), "/api/v3"), log: log}
	if s.c == nil {
		log.Warn("RADARR_URL or RADARR_API_KEY is not set: download routes answer 503")
	} else {
		log.Info("service", "host", kit.Host(kit.BaseURL("RADARR_URL")))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /manifest", s.manifest)
	mux.HandleFunc("GET /download/item", s.guard(s.item))
	mux.HandleFunc("GET /download/releases", s.guard(s.releases))
	mux.HandleFunc("POST /download/grab", s.guard(s.grab))
	mux.HandleFunc("POST /download/send", s.guard(s.send))
	mux.HandleFunc("GET /download/queue", s.guard(s.queue))
	mux.HandleFunc("DELETE /download/queue/{key}", s.guard(s.cancel))
	mux.HandleFunc("DELETE /download/item/{item}", s.guard(s.removeItem))
	mux.HandleFunc("POST /download/hook", s.hook)
	kit.Run("radarr", ":8101", log, mux)
}

func (s *server) manifest(w http.ResponseWriter, r *http.Request) {
	kit.JSON(w, 200, map[string]any{
		"id": "radarr", "name": "Movie downloads", "version": "1.0.0", "api": 1,
		"capabilities": []string{"download"},
		"download":     map[string]any{"kinds": []string{"movie"}, "send": true},
	})
}

func (s *server) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.c.Up() {
			kit.Fail(w, 503, "not configured: RADARR_URL and RADARR_API_KEY are required")
			return
		}
		h(w, r)
	}
}

// movieRef reads an item as the film's id, or "tmdb:<id>" to add the film (unmonitored, no search) first.
func (s *server) movieRef(r *http.Request, ref string) (movie, error) {
	if t, ok := strings.CutPrefix(ref, "tmdb:"); ok {
		n, err := strconv.Atoi(t)
		if err != nil || n <= 0 {
			return movie{}, dl.E(400, "a TMDB id is required")
		}
		return ensure(r.Context(), s.c, n)
	}
	n, err := strconv.Atoi(ref)
	if err != nil || n <= 0 {
		return movie{}, dl.E(400, "item is required")
	}
	return movie{ID: n}, nil
}

func (s *server) itemJSON(r *http.Request, m movie) (map[string]any, error) {
	q, err := queue(r.Context(), s.c)
	if err != nil {
		return nil, err
	}
	id := strconv.Itoa(m.ID)
	state := dl.ItemState(m.HasFile, dl.Filter(q, id))
	return dl.Item(id, m.Title, state, m.HasFile, map[string]any{"year": m.Year, "monitored": m.Monitored}), nil
}

// item: GET /download/item?tmdb=<id> (or ?item=<movie id>). What is held for the film, with
// no search and without adding it; 404 when nothing is.
func (s *server) item(w http.ResponseWriter, r *http.Request) {
	var m movie
	var err error
	if v := r.URL.Query().Get("item"); v != "" {
		var n int
		if n, err = strconv.Atoi(v); err != nil || n <= 0 {
			kit.Fail(w, 400, "item is required")
			return
		}
		m, err = get(r.Context(), s.c, n)
		if e, ok := err.(*dl.Err); ok && e.Upstream == 404 {
			kit.Fail(w, 404, "no such item")
			return
		}
	} else {
		tmdb, e := strconv.Atoi(r.URL.Query().Get("tmdb"))
		if e != nil || tmdb <= 0 {
			kit.Fail(w, 400, "tmdb id required")
			return
		}
		m, err = find(r.Context(), s.c, tmdb)
	}
	if err != nil {
		dl.Fail(w, err)
		return
	}
	if m.ID == 0 {
		kit.Fail(w, 404, "not held")
		return
	}
	it, err := s.itemJSON(r, m)
	if err != nil {
		dl.Fail(w, err)
		return
	}
	kit.JSON(w, 200, map[string]any{"item": it})
}

// releases: GET /download/releases?item=<movie id | tmdb:<id>>. With a TMDB id the film is
// added unmonitored first (nothing downloads). Answers the releases, best first and marked,
// and the item they belong to.
func (s *server) releases(w http.ResponseWriter, r *http.Request) {
	m, err := s.movieRef(r, r.URL.Query().Get("item"))
	if err != nil {
		dl.Fail(w, err)
		return
	}
	rels, err := releases(r.Context(), s.c, m.ID)
	if err != nil {
		dl.Fail(w, err)
		return
	}
	kit.JSON(w, 200, map[string]any{"item": map[string]any{"id": strconv.Itoa(m.ID), "has_file": m.HasFile}, "releases": rels})
}

// grab: POST /download/grab {item, release}.
func (s *server) grab(w http.ResponseWriter, r *http.Request) {
	var b struct{ Item, Release string }
	if !kit.Decode(w, r, &b) {
		return
	}
	m, err := s.movieRef(r, b.Item)
	if err != nil {
		dl.Fail(w, err)
		return
	}
	client, err := grab(r.Context(), s.c, m.ID, b.Release)
	if err != nil {
		dl.Fail(w, err)
		return
	}
	s.log.Info("grab", "movie", m.ID)
	kit.JSON(w, 200, map[string]any{"queued": true, "to": client})
}

// send: POST /download/send {item, stream}. Hands the stream's torrent to the torrent
// client, no indexer search. The link is never logged.
func (s *server) send(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Item   string          `json:"item"`
		Stream json.RawMessage `json:"stream"`
	}
	if !kit.Decode(w, r, &b) {
		return
	}
	magnet, title, ok := dl.StreamMagnet(b.Stream)
	if !ok || title == "" {
		kit.Fail(w, 400, "the stream needs a title and a torrent")
		return
	}
	m, err := s.movieRef(r, b.Item)
	if err != nil {
		dl.Fail(w, err)
		return
	}
	client, err := push(r.Context(), s.c, m.ID, title, magnet, "")
	if err != nil {
		dl.Fail(w, err)
		return
	}
	s.log.Info("send", "movie", m.ID)
	kit.JSON(w, 200, map[string]any{"queued": true, "to": client})
}

// queue: GET /download/queue?keys=<movie id>,...
func (s *server) queue(w http.ResponseWriter, r *http.Request) {
	q, err := queue(r.Context(), s.c)
	if err != nil {
		dl.Fail(w, err)
		return
	}
	kit.JSON(w, 200, map[string]any{"queue": dl.Filter(q, r.URL.Query().Get("keys"))})
}

// cancel: DELETE /download/queue/{movie id}. Takes the film's downloads out of the queue and
// the client, blocklisting them; a film this plugin added leaves, any other is unmonitored.
func (s *server) cancel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("key"))
	if err != nil || id <= 0 {
		kit.Fail(w, 400, "key required")
		return
	}
	removed, err := cancel(r.Context(), s.c, id)
	if err != nil {
		dl.Fail(w, err)
		return
	}
	s.log.Info("cancel", "movie", id, "removed", removed)
	kit.JSON(w, 200, map[string]any{"ok": true, "removed": removed})
}

// removeItem: DELETE /download/item/{movie id}. Without parameters it drops a film a release
// search added and nobody picked from (files kept, no import exclusion). With files=1 it
// deletes the film's files first, then drops it; with files=1&keep=1 the film stays and only
// the files go (for a redownload).
func (s *server) removeItem(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("item"))
	if err != nil || id <= 0 {
		kit.Fail(w, 400, "item required")
		return
	}
	q := r.URL.Query()
	deleted := 0
	if q.Get("files") == "1" {
		if deleted, err = deleteFiles(r.Context(), s.c, id); err != nil {
			dl.Fail(w, err)
			return
		}
		if q.Get("keep") == "1" {
			s.log.Info("files deleted", "movie", id, "files", deleted)
			kit.JSON(w, 200, map[string]any{"ok": true, "deleted": deleted})
			return
		}
	}
	if err := remove(r.Context(), s.c, id); err != nil {
		dl.Fail(w, err)
		return
	}
	s.log.Info("movie removed", "movie", id, "files", deleted)
	kit.JSON(w, 200, map[string]any{"ok": true, "deleted": deleted})
}

// hook: POST /download/hook, for the service's Connect, Webhook (On Grab, On Import, On
// Download Failure). Answers {"events":[{"item","state"}]} and the host sends each on /events.
func (s *server) hook(w http.ResponseWriter, r *http.Request) {
	var b struct {
		EventType string `json:"eventType"`
		Movie     struct {
			ID int `json:"id"`
		} `json:"movie"`
	}
	events := []map[string]string{}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&b) == nil && b.Movie.ID > 0 {
		state := map[string]string{"Grab": dl.Downloading, "Download": dl.Ready, "DownloadFailure": dl.Failed,
			"ManualInteractionRequired": dl.Stuck}[b.EventType]
		if state != "" {
			events = append(events, map[string]string{"item": strconv.Itoa(b.Movie.ID), "state": state})
		}
	}
	kit.JSON(w, 200, map[string]any{"events": events})
}
