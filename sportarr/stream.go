package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bchoor/marquee-plugins-public/internal/dl"
	"github.com/bchoor/marquee-plugins-public/internal/kit"
)

// Sports replays streamed from usenet through a streaming mount. The mount lists streams
// only for IMDb ids, but its play endpoint takes any NZB link with any content id, so the
// streams are built here from the event's own releases. The play links carry the mount's
// key and the indexer's: they are never logged.

const streamTTL = 10 * time.Minute

// streamsEntry is one event's streams; ready closes when the (slow) search is done.
type streamsEntry struct {
	ready   chan struct{}
	at      time.Time
	streams []map[string]any
	err     error
}

type streamCache struct {
	sync.Mutex
	m map[int]*streamsEntry
}

// stream: GET /stream/{event id}. The best usenet release of the event, played through the
// mount: manifest_url is the mount's play link (a file, so manifest_type is "file"), and
// alternatives lists the others, best first.
func (s *server) stream(w http.ResponseWriter, r *http.Request) {
	if !s.mountOn() {
		kit.Fail(w, 503, "not configured: ALTMOUNT_URL and ALTMOUNT_DOWNLOAD_KEY are required")
		return
	}
	id, ok := eventID(w, r.PathValue("id"))
	if !ok {
		return
	}
	list, err := s.streamsFor(r.Context(), id)
	if err != nil {
		dl.Fail(w, err)
		return
	}
	if len(list) == 0 {
		kit.Fail(w, 404, "no streamable release for this event")
		return
	}
	best := list[0]
	kit.JSON(w, 200, map[string]any{
		"manifest_url": best["url"], "manifest_type": "file",
		"headers": map[string]string{}, "drm": nil, "subtitles": []any{}, "resume_s": 0, "live": false,
		"title": best["title"], "size": best["size"], "alternatives": list[1:],
	})
}

// catalogItem: GET /catalog/item/{event id}. The event as an Item, so a replay can be opened from its id.
func (s *server) catalogItem(w http.ResponseWriter, r *http.Request) {
	if !s.mountOn() {
		kit.Fail(w, 503, "not configured: ALTMOUNT_URL and ALTMOUNT_DOWNLOAD_KEY are required")
		return
	}
	id, ok := eventID(w, r.PathValue("id"))
	if !ok {
		return
	}
	e, err := s.c.getEvent(r.Context(), id)
	if err != nil {
		dl.Fail(w, err)
		return
	}
	it := map[string]any{"id": fmt.Sprint(e.ID), "type": "movie", "title": e.Title, "description": e.League}
	if len(e.EventDate) >= 10 {
		it["air_date"] = e.EventDate[:10]
		if n, err := strconv.Atoi(e.EventDate[:4]); err == nil {
			it["year"] = n
		}
	}
	kit.JSON(w, 200, it)
}

func (s *server) streamsFor(ctx context.Context, id int) ([]map[string]any, error) {
	c := &s.streams
	c.Lock()
	e := c.m[id]
	if e != nil && e.err == nil && !e.at.IsZero() && time.Since(e.at) > streamTTL {
		e = nil
	}
	if e == nil {
		for k, o := range c.m {
			if !o.at.IsZero() && time.Since(o.at) > streamTTL {
				delete(c.m, k)
			}
		}
		e = &streamsEntry{ready: make(chan struct{})}
		c.m[id] = e
		go s.fill(id, e)
	}
	c.Unlock()
	select {
	case <-e.ready:
	case <-ctx.Done():
		return nil, dl.E(499, "the caller left")
	}
	if e.err != nil {
		c.Lock()
		if c.m[id] == e {
			delete(c.m, id) // a failure is not kept: the next ask searches again
		}
		c.Unlock()
		return nil, e.err
	}
	return e.streams, nil
}

// fill runs the search on its own context (the first asker may leave; the next one still wants it).
func (s *server) fill(id int, e *streamsEntry) {
	defer close(e.ready)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	rels, err := s.c.releases(ctx, id)
	if err != nil {
		e.err = err
		return
	}
	out := []map[string]any{} // releases is ranked best first; the order stays
	for _, rel := range rels {
		if rel.Protocol != "usenet" {
			continue
		}
		dlURL := s.c.downloadURL(id, rel.GUID)
		if dlURL == "" {
			continue
		}
		out = append(out, map[string]any{
			"title": rel.Title, "url": s.playURL(id, rel.GUID, rel.Title, rel.Indexer, dlURL),
			"size": rel.Size, "quality": dl.FromRank(rel, "").Quality, "source": rel.Indexer,
		})
	}
	e.streams, e.at = out, time.Now()
	s.log.Info("streams", "event", id, "usenet", len(out), "of", len(rels), "host", kit.Host(s.mountURL))
}

// playURL is the mount's play endpoint for one NZB. The release token is stable per release
// so the mount's memory of failed releases holds across searches.
func (s *server) playURL(eventID int, guid, title, indexer, nzb string) string {
	sum := sha256.Sum256([]byte(guid))
	q := url.Values{}
	q.Set("release", "mq-"+hex.EncodeToString(sum[:])[:16])
	q.Set("id", fmt.Sprintf("sportarr:%d", eventID))
	q.Set("type", "movie")
	q.Set("url", s.nzbHostName(nzb))
	q.Set("title", title)
	q.Set("indexer", indexer)
	return s.mountURL + "/stremio/" + url.PathEscape(s.mountKey) + "/play?" + q.Encode()
}

// nzbHostName swaps a literal private IP host for ALTMOUNT_NZB_HOST, keeping the port (the mount refuses IPs, accepts names).
func (s *server) nzbHostName(raw string) string {
	name := s.nzbHost
	if name == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	ip := net.ParseIP(u.Hostname())
	if ip == nil || !(ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()) {
		return raw
	}
	if p := u.Port(); p != "" {
		u.Host = net.JoinHostPort(name, p)
	} else {
		u.Host = name
	}
	return strings.TrimSpace(u.String())
}
