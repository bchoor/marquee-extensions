// Command torbox is a marquee-server download plugin for a cloud torrent
// account: the queue by info-hash (progress, speed, seeds), cancel, and send a
// stream's torrent to the account. A torrent that nobody seeds is deleted after
// TORBOX_NOSEED_AFTER (default 10 minutes), counted from when it is first asked
// about with no seeds.
//
//	TORBOX_API_KEY=... go run ./torbox      (listens on :8100, or PLUGIN_LISTEN)
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bchoor/marquee-plugins-public/internal/dl"
	"github.com/bchoor/marquee-plugins-public/internal/kit"
)

// torrent is one torrent on the account.
type torrent struct {
	hash, name, state string
	percent           float64
	speed, size, done int64
	eta               int64
	ready             bool
	seeds, peers      int
	id                int64
}

// noSeeds: nobody seeds it and it is not on the account's disk yet.
func (t torrent) noSeeds() bool {
	return !t.ready && t.seeds == 0 && t.state != "cached" && t.state != "completed"
}

type server struct {
	base, key, display string
	noSeedAfter        time.Duration
	http               *http.Client
	log                *slog.Logger

	mu   sync.Mutex
	at   time.Time
	list map[string]torrent
	zero map[string]time.Time // when each asked-about torrent was first seen with 0 seeds
}

// listFor is how long one read of the account's list serves every caller.
const listFor = 3 * time.Second

func main() {
	log := kit.NewLog()
	s := &server{
		base:        kit.Env("TORBOX_URL", "https://api.torbox.app"),
		key:         kit.Env("TORBOX_API_KEY", ""),
		display:     kit.Env("TORBOX_DISPLAY_NAME", "Cloud download"),
		noSeedAfter: 10 * time.Minute,
		http:        &http.Client{Timeout: 15 * time.Second},
		log:         log,
		zero:        map[string]time.Time{},
	}
	s.base = strings.TrimRight(s.base, "/")
	if d, err := time.ParseDuration(kit.Env("TORBOX_NOSEED_AFTER", "")); err == nil && d > 0 {
		s.noSeedAfter = d
	}
	if s.key == "" {
		log.Warn("TORBOX_API_KEY is not set: download routes answer 503")
	} else {
		log.Info("account", "host", kit.Host(s.base))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /manifest", s.manifest)
	mux.HandleFunc("GET /download/queue", s.guard(s.queue))
	mux.HandleFunc("DELETE /download/queue/{key}", s.guard(s.cancel))
	mux.HandleFunc("POST /download/send", s.guard(s.send))
	kit.Run("torbox", ":8100", log, mux)
}

func (s *server) manifest(w http.ResponseWriter, r *http.Request) {
	kit.JSON(w, 200, map[string]any{
		"id": "torbox", "name": s.display, "version": "1.0.0", "api": 1,
		"capabilities": []string{"download"},
		"download":     map[string]any{"kinds": []string{"movie", "episode"}, "send": true},
	})
}

func (s *server) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.key == "" {
			kit.Fail(w, 503, "not configured: TORBOX_API_KEY is not set")
			return
		}
		h(w, r)
	}
}

func (s *server) do(ctx context.Context, method, path string, body io.Reader, ctype string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.base+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.key)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	return s.http.Do(req)
}

// all reads the account's torrents, at most once every listFor.
func (s *server) all(ctx context.Context) (map[string]torrent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.list != nil && time.Since(s.at) < listFor {
		return s.list, nil
	}
	res, err := s.do(ctx, "GET", "/v1/api/torrents/mylist?bypass_cache=true", nil, "")
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mylist: HTTP %d", res.StatusCode)
	}
	var body struct {
		Success bool `json:"success"`
		Data    []struct {
			ID               int64   `json:"id"`
			Hash             string  `json:"hash"`
			Name             string  `json:"name"`
			DownloadState    string  `json:"download_state"`
			Progress         float64 `json:"progress"`
			DownloadSpeed    int64   `json:"download_speed"`
			Size             int64   `json:"size"`
			ETA              int64   `json:"eta"`
			Seeds            int     `json:"seeds"`
			Peers            int     `json:"peers"`
			DownloadPresent  bool    `json:"download_present"`
			DownloadFinished bool    `json:"download_finished"`
		} `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		return nil, err
	}
	if !body.Success && body.Data == nil {
		return nil, errors.New("mylist: not successful")
	}
	list := map[string]torrent{}
	for _, t := range body.Data {
		h := strings.ToLower(t.Hash)
		if h == "" {
			continue
		}
		// progress is a fraction (0.42); guard against a percentage
		p := t.Progress * 100
		if t.Progress > 1 {
			p = t.Progress
		}
		ready := t.DownloadFinished && t.DownloadPresent
		if ready {
			p = 100
		}
		if p > 100 {
			p = 100
		}
		list[h] = torrent{hash: h, name: t.Name, state: t.DownloadState, percent: p, speed: t.DownloadSpeed, size: t.Size,
			done: int64(float64(t.Size) * p / 100), eta: t.ETA, ready: ready, seeds: t.Seeds, peers: t.Peers, id: t.ID}
	}
	s.list, s.at = list, time.Now()
	return list, nil
}

func (s *server) forget(hash string) {
	s.mu.Lock()
	delete(s.list, hash)
	delete(s.zero, hash)
	s.mu.Unlock()
}

// remove deletes a torrent from the account by its id.
func (s *server) remove(ctx context.Context, id int64) error {
	b, _ := json.Marshal(map[string]any{"torrent_id": id, "operation": "delete"})
	res, err := s.do(ctx, "POST", "/v1/api/torrents/controltorrent", bytes.NewReader(b), "application/json")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("controltorrent: HTTP %d", res.StatusCode)
	}
	return nil
}

// cancelIfSeedless deletes a torrent that has had 0 seeds for noSeedAfter.
// When it is kept, left is the time before that happens.
func (s *server) cancelIfSeedless(t torrent) (gone bool, left time.Duration) {
	s.mu.Lock()
	if !t.noSeeds() {
		delete(s.zero, t.hash)
		s.mu.Unlock()
		return false, 0
	}
	first, ok := s.zero[t.hash]
	if !ok {
		s.zero[t.hash] = time.Now()
		s.mu.Unlock()
		return false, s.noSeedAfter
	}
	s.mu.Unlock()
	if left = s.noSeedAfter - time.Since(first); left > 0 || t.id == 0 {
		return false, max(left, 0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := s.remove(ctx, t.id); err != nil {
		s.log.Warn("cancel without seeds failed", "err", err)
		return false, 0
	}
	s.log.Info("cancelled, no seeds", "after", time.Since(first).Round(time.Second).String())
	s.forget(t.hash)
	return true, 0
}

func entryState(t torrent, cancelIn *int64) string {
	st := strings.ToLower(t.state)
	switch {
	case t.ready:
		return dl.Ready
	case strings.Contains(st, "error") || strings.Contains(st, "failed") || strings.Contains(st, "expired"):
		return dl.Failed
	case cancelIn != nil || strings.Contains(st, "stalled"):
		return dl.Stuck
	case strings.Contains(st, "metadl") || strings.Contains(st, "checking") || strings.Contains(st, "queued") || strings.Contains(st, "paused"):
		return dl.Queued
	}
	return dl.Downloading
}

func entry(t torrent, cancelIn *int64) dl.Entry {
	title := t.name
	if title == "" {
		title = t.hash
	}
	return dl.Entry{Key: t.hash, Item: t.hash, Title: title, Percent: t.percent, Speed: t.speed, ETAs: t.eta,
		Size: t.size, Done: t.done, State: entryState(t, cancelIn), Peers: t.peers, CancelIn: cancelIn}
}

// queue: GET /download/queue?keys=<hash>,<hash>. How far the account has got with each
// torrent it holds; a hash it does not hold is left out. Without keys: every torrent.
// A torrent asked about with 0 seeds carries cancel_in_s, and is deleted when that runs out.
func (s *server) queue(w http.ResponseWriter, r *http.Request) {
	all, err := s.all(r.Context())
	if err != nil {
		s.log.Warn("queue", "host", kit.Host(s.base))
		kit.Fail(w, 502, "the download service did not answer")
		return
	}
	out := []dl.Entry{}
	asked := strings.TrimSpace(r.URL.Query().Get("keys"))
	if asked == "" {
		for _, t := range all {
			out = append(out, entry(t, nil))
		}
		kit.JSON(w, 200, map[string]any{"queue": out})
		return
	}
	for _, h := range strings.Split(asked, ",") {
		h = strings.ToLower(strings.TrimSpace(h))
		if !dl.IsHash(h) || len(out) >= 100 {
			continue
		}
		t, ok := all[h]
		if !ok {
			continue
		}
		gone, left := s.cancelIfSeedless(t)
		if gone {
			continue // deleted: the app sees it as not on the account, DOWNLOAD FIRST again
		}
		var cancelIn *int64
		if t.noSeeds() {
			secs := int64(left.Round(time.Second) / time.Second)
			cancelIn = &secs
		}
		out = append(out, entry(t, cancelIn))
	}
	kit.JSON(w, 200, map[string]any{"queue": out})
}

// cancel: DELETE /download/queue/{hash}. Deletes that torrent from the account; 404 when it holds none.
func (s *server) cancel(w http.ResponseWriter, r *http.Request) {
	h := strings.ToLower(strings.TrimSpace(r.PathValue("key")))
	if !dl.IsHash(h) {
		kit.Fail(w, 400, "an info-hash is required")
		return
	}
	s.mu.Lock()
	s.list = nil // read the account afresh: the id must be current
	s.mu.Unlock()
	all, err := s.all(r.Context())
	if err != nil {
		kit.Fail(w, 502, "the download service did not answer")
		return
	}
	t, ok := all[h]
	if !ok || t.id == 0 {
		kit.Fail(w, 404, "not on the account")
		return
	}
	if err := s.remove(r.Context(), t.id); err != nil {
		s.log.Warn("cancel", "host", kit.Host(s.base))
		kit.Fail(w, 502, "the download service refused")
		return
	}
	s.forget(h)
	s.log.Info("cancelled by the app")
	kit.JSON(w, 200, map[string]bool{"ok": true})
}

// send: POST /download/send {item, stream}. Adds the stream's torrent (its info-hash and
// trackers) to the account. The link is never logged.
func (s *server) send(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Item   string          `json:"item"`
		Stream json.RawMessage `json:"stream"`
	}
	if !kit.Decode(w, r, &b) {
		return
	}
	magnet, _, ok := dl.StreamMagnet(b.Stream)
	if !ok {
		kit.Fail(w, 400, "the stream carries no torrent to send")
		return
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("magnet", magnet)
	_ = mw.Close()
	res, err := s.do(r.Context(), "POST", "/v1/api/torrents/createtorrent", &buf, mw.FormDataContentType())
	if err != nil {
		kit.Fail(w, 502, "the download service did not answer")
		return
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		s.log.Warn("send refused", "status", res.StatusCode, "host", kit.Host(s.base))
		kit.Fail(w, 502, "the download service refused")
		return
	}
	s.mu.Lock()
	s.list = nil
	s.mu.Unlock()
	s.log.Info("sent", "host", kit.Host(s.base))
	kit.JSON(w, 200, map[string]any{"queued": true, "to": s.display})
}
