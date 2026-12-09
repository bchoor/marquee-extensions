// Command sonarr is a marquee-server download plugin for TV episodes. The app
// names an episode by its series' IMDb (or TVDB) id, season and number; the
// plugin finds the series (adding it unmonitored, nothing downloads), finds the
// episode, lists its releases from every indexer ranked like films', grabs one
// exact release and reads the queue. Season packs are left out.
//
//	SONARR_URL=http://host:8989 SONARR_API_KEY=... go run ./sonarr   (listens on :8102, or PLUGIN_LISTEN)
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/bchoor/marquee-plugins-public/internal/arr"
	"github.com/bchoor/marquee-plugins-public/internal/dl"
	"github.com/bchoor/marquee-plugins-public/internal/kit"
	"github.com/bchoor/marquee-plugins-public/internal/rank"
)

type server struct {
	c   *arr.Client
	log *slog.Logger
}

func main() {
	log := kit.NewLog()
	s := &server{c: arr.New(kit.BaseURL("SONARR_URL"), kit.Env("SONARR_API_KEY", ""), "/api/v3"), log: log}
	if s.c == nil {
		log.Warn("SONARR_URL or SONARR_API_KEY is not set: download routes answer 503")
	} else {
		log.Info("service", "host", kit.Host(kit.BaseURL("SONARR_URL")))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /manifest", s.manifest)
	mux.HandleFunc("GET /download/item", s.guard(s.item))
	mux.HandleFunc("GET /download/releases", s.guard(s.releases))
	mux.HandleFunc("POST /download/grab", s.guard(s.grab))
	mux.HandleFunc("GET /download/queue", s.guard(s.queue))
	mux.HandleFunc("DELETE /download/queue/{key}", s.guard(s.cancel))
	kit.Run("sonarr", ":8102", log, mux)
}

func (s *server) manifest(w http.ResponseWriter, r *http.Request) {
	kit.JSON(w, 200, map[string]any{
		"id": "sonarr", "name": "Episode downloads", "version": "1.0.0", "api": 1,
		"capabilities": []string{"download"},
		"download":     map[string]any{"kinds": []string{"episode"}, "send": false},
	})
}

func (s *server) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.c.Up() {
			kit.Fail(w, 503, "not configured: SONARR_URL and SONARR_API_KEY are required")
			return
		}
		h(w, r)
	}
}

// episode is the part of the episode record we use.
type episode struct {
	ID        int    `json:"id"`
	SeriesID  int    `json:"seriesId"`
	Season    int    `json:"seasonNumber"`
	Number    int    `json:"episodeNumber"`
	Title     string `json:"title"`
	HasFile   bool   `json:"hasFile"`
	Monitored bool   `json:"monitored"`
}

// find returns the episode for a series (an IMDb id "tt..." or a TVDB id), season and
// episode number. A series not held yet is added unmonitored with no search.
func (s *server) find(ctx context.Context, imdb, tvdb string, season, number int) (episode, error) {
	seriesID, err := s.ensureSeries(ctx, imdb, tvdb)
	if err != nil {
		return episode{}, err
	}
	var eps []episode
	if err := s.c.Call(ctx, "GET", fmt.Sprintf("/episode?seriesId=%d", seriesID), nil, &eps, false); err != nil {
		return episode{}, err
	}
	for _, e := range eps {
		if e.Season == season && e.Number == number {
			e.SeriesID = seriesID
			return e, nil
		}
	}
	return episode{}, dl.E(404, fmt.Sprintf("no S%02dE%02d for this series", season, number))
}

func (s *server) get(ctx context.Context, id int) (episode, error) {
	var e episode
	err := s.c.Call(ctx, "GET", "/episode/"+strconv.Itoa(id), nil, &e, false)
	if de, ok := err.(*dl.Err); ok && de.Upstream == 404 {
		return e, dl.E(404, "no such item")
	}
	return e, err
}

// ensureSeries returns the series' id, adding it unmonitored (no search, no episode
// monitored) when not held. Profile and root folder are the first ones.
func (s *server) ensureSeries(ctx context.Context, imdb, tvdb string) (int, error) {
	term := ""
	switch {
	case imdb != "":
		term = "imdb:" + imdb
	case tvdb != "":
		term = "tvdb:" + tvdb
	default:
		return 0, dl.E(400, "imdb or tvdb id required")
	}
	var look []map[string]any
	if err := s.c.Call(ctx, "GET", "/series/lookup?term="+url.QueryEscape(term), nil, &look, false); err != nil {
		return 0, err
	}
	if len(look) == 0 {
		return 0, dl.E(404, "the download service does not know this series")
	}
	ser := look[0]
	// a series already in the library comes back from the lookup with its id
	if id, _ := ser["id"].(float64); id > 0 {
		return int(id), nil
	}
	var profiles []struct {
		ID int `json:"id"`
	}
	if err := s.c.Call(ctx, "GET", "/qualityprofile", nil, &profiles, false); err != nil {
		return 0, err
	}
	var roots []struct {
		Path string `json:"path"`
	}
	if err := s.c.Call(ctx, "GET", "/rootfolder", nil, &roots, false); err != nil {
		return 0, err
	}
	if len(profiles) == 0 || len(roots) == 0 {
		return 0, dl.E(502, "the download service has no quality profile or root folder")
	}
	delete(ser, "id")
	ser["qualityProfileId"] = profiles[0].ID
	ser["rootFolderPath"] = roots[0].Path
	ser["monitored"] = false
	ser["seasonFolder"] = true
	ser["addOptions"] = map[string]any{"monitor": "none", "searchForMissingEpisodes": false, "searchForCutoffUnmetEpisodes": false}
	var added struct {
		ID int `json:"id"`
	}
	if err := s.c.Call(ctx, "POST", "/series", ser, &added, false); err != nil {
		return 0, err
	}
	if added.ID <= 0 {
		return 0, dl.E(502, "the download service did not add the series")
	}
	return added.ID, nil
}

func (s *server) itemJSON(ctx context.Context, e episode) (map[string]any, error) {
	q, err := s.queue1(ctx)
	if err != nil {
		return nil, err
	}
	id := strconv.Itoa(e.ID)
	return dl.Item(id, e.Title, dl.ItemState(e.HasFile, dl.Filter(q, id)), e.HasFile,
		map[string]any{"series_id": e.SeriesID, "season": e.Season, "episode": e.Number}), nil
}

// item: GET /download/item?imdb=tt..&season=N&episode=M (or tvdb=<id> in place of imdb), or
// ?item=<episode id> for one already known.
func (s *server) item(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var e episode
	var err error
	if v := q.Get("item"); v != "" {
		n, perr := strconv.Atoi(v)
		if perr != nil || n <= 0 {
			kit.Fail(w, 400, "item is required")
			return
		}
		e, err = s.get(r.Context(), n)
	} else {
		season, err1 := strconv.Atoi(q.Get("season"))
		number, err2 := strconv.Atoi(q.Get("episode"))
		if (q.Get("imdb") == "" && q.Get("tvdb") == "") || err1 != nil || err2 != nil || season < 0 || number <= 0 {
			kit.Fail(w, 400, "imdb (or tvdb), season and episode required")
			return
		}
		e, err = s.find(r.Context(), q.Get("imdb"), q.Get("tvdb"), season, number)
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

// releases: GET /download/releases?item=<episode id>. Every indexer's releases for the
// episode, ranked, best marked. Ones that cannot be sent, season packs, ones matched to
// another series or episode, and disc images are left out.
func (s *server) releases(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.URL.Query().Get("item"))
	if err != nil || id <= 0 {
		kit.Fail(w, 400, "item required")
		return
	}
	var raw []struct {
		GUID            string   `json:"guid"`
		IndexerID       int      `json:"indexerId"`
		Indexer         string   `json:"indexer"`
		Protocol        string   `json:"protocol"`
		Title           string   `json:"title"`
		Size            int64    `json:"size"`
		Seeders         *int     `json:"seeders"`
		Age             int      `json:"age"`
		FullSeason      bool     `json:"fullSeason"`
		Rejected        bool     `json:"rejected"`
		Rejections      []string `json:"rejections"`
		DownloadAllowed *bool    `json:"downloadAllowed"`
	}
	if err := s.c.Call(r.Context(), "GET", fmt.Sprintf("/release?episodeId=%d", id), nil, &raw, true); err != nil {
		dl.Fail(w, err)
		return
	}
	var ranked []rank.Release
	why := map[string]string{}
	for _, x := range raw {
		if x.GUID == "" || x.FullSeason || (x.DownloadAllowed != nil && !*x.DownloadAllowed) {
			continue
		}
		other := false
		for _, reason := range x.Rejections {
			l := strings.ToLower(reason)
			if strings.Contains(l, "wrong episode") || strings.Contains(l, "wrong season") || strings.Contains(l, "unknown series") || strings.Contains(l, "season pack") {
				other = true
			}
		}
		if other {
			continue
		}
		rel := rank.FromTitle(x.Title, x.Size)
		if rel.Disc {
			continue
		}
		rel.GUID, rel.IndexerID, rel.Indexer, rel.Protocol = x.GUID, x.IndexerID, x.Indexer, strings.ToLower(x.Protocol)
		rel.AgeDays = x.Age
		rel.Seeders = -1
		if x.Seeders != nil {
			rel.Seeders = *x.Seeders
		}
		if x.Rejected {
			why[x.GUID] = "rejected"
			if len(x.Rejections) > 0 {
				why[x.GUID] = x.Rejections[0]
			}
		}
		ranked = append(ranked, rel)
	}
	rank.Rank(ranked)
	out := make([]dl.Release, 0, len(ranked))
	for _, rel := range ranked {
		rr := dl.FromRank(rel, dl.ReleaseID(rel.IndexerID, rel.Protocol, rel.GUID))
		if reason, bad := why[rel.GUID]; bad {
			rr.Rejected, rr.Reason = true, reason
		}
		out = append(out, rr)
	}
	kit.JSON(w, 200, map[string]any{"item": map[string]any{"id": strconv.Itoa(id)}, "releases": out})
}

func (s *server) setMonitored(ctx context.Context, id int, on bool) error {
	return s.c.Call(ctx, "PUT", "/episode/monitor", map[string]any{"episodeIds": []int{id}, "monitored": on}, nil, false)
}

// grab: POST /download/grab {item, release}. Marks the episode wanted (so what lands is
// imported), then sends that exact release to the download client.
func (s *server) grab(w http.ResponseWriter, r *http.Request) {
	var b struct{ Item, Release string }
	if !kit.Decode(w, r, &b) {
		return
	}
	id, err := strconv.Atoi(b.Item)
	indexer, _, guid, ok := dl.ParseReleaseID(b.Release)
	if err != nil || id <= 0 || !ok {
		kit.Fail(w, 400, "item and a release this plugin listed are required")
		return
	}
	if err := s.setMonitored(r.Context(), id, true); err != nil {
		dl.Fail(w, err)
		return
	}
	if err := s.c.Call(r.Context(), "POST", "/release", map[string]any{"guid": guid, "indexerId": indexer}, nil, true); err != nil {
		dl.Fail(w, arr.Expired(err))
		return
	}
	s.log.Info("grab", "episode", id)
	kit.JSON(w, 200, map[string]any{"queued": true})
}

// queue1 lists what is downloading now, one entry per record; key and item are the episode id.
func (s *server) queue1(ctx context.Context) ([]dl.Entry, error) {
	var q struct {
		Records []struct {
			ID                    int     `json:"id"`
			EpisodeID             int     `json:"episodeId"`
			Title                 string  `json:"title"`
			Size                  float64 `json:"size"`
			SizeLeft              float64 `json:"sizeleft"`
			TimeLeft              string  `json:"timeleft"`
			Status                string  `json:"status"`
			TrackedDownloadState  string  `json:"trackedDownloadState"`
			TrackedDownloadStatus string  `json:"trackedDownloadStatus"`
			DownloadClient        string  `json:"downloadClient"`
			Series                *struct {
				Title string `json:"title"`
			} `json:"series"`
		} `json:"records"`
	}
	if err := s.c.Call(ctx, "GET", "/queue?pageSize=100&includeSeries=true&includeEpisode=true", nil, &q, false); err != nil {
		return nil, err
	}
	out := make([]dl.Entry, 0, len(q.Records))
	for _, x := range q.Records {
		e := dl.Entry{Key: strconv.Itoa(x.EpisodeID), Item: strconv.Itoa(x.EpisodeID), Title: x.Title, Size: int64(x.Size),
			Done: int64(x.Size - x.SizeLeft), ETAs: dl.ClockSeconds(x.TimeLeft), Client: x.DownloadClient,
			Quality: rank.Label(x.Title, int64(x.Size)),
			State:   dl.QueueState(x.Status, x.TrackedDownloadState, x.TrackedDownloadStatus, x.Size, x.SizeLeft)}
		if x.Series != nil && x.Series.Title != "" {
			e.Title = x.Series.Title
		}
		if x.Size > 0 {
			e.Percent = float64(int((x.Size - x.SizeLeft) / x.Size * 100))
		}
		out = append(out, e)
	}
	return out, nil
}

// queue: GET /download/queue?keys=<episode id>,...
func (s *server) queue(w http.ResponseWriter, r *http.Request) {
	q, err := s.queue1(r.Context())
	if err != nil {
		dl.Fail(w, err)
		return
	}
	kit.JSON(w, 200, map[string]any{"queue": dl.Filter(q, r.URL.Query().Get("keys"))})
}

// cancel: DELETE /download/queue/{episode id}. Takes the episode's downloads out of the queue
// and the client, blocklisting the release, and unmonitors an episode with no file so it is
// not fetched again by itself.
func (s *server) cancel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("key"))
	if err != nil || id <= 0 {
		kit.Fail(w, 400, "key required")
		return
	}
	ctx := r.Context()
	var q struct {
		Records []struct {
			ID        int `json:"id"`
			EpisodeID int `json:"episodeId"`
		} `json:"records"`
	}
	if err := s.c.Call(ctx, "GET", "/queue?pageSize=100", nil, &q, false); err != nil {
		dl.Fail(w, err)
		return
	}
	// Unmonitor first: a blocklisted download counts as failed, and a monitored episode is
	// searched again at once (seen live: a cancelled grab was replaced by another release 7 s later).
	if e, err := s.get(ctx, id); err == nil && !e.HasFile && e.Monitored {
		_ = s.setMonitored(ctx, id, false)
	}
	n := 0
	for _, rec := range q.Records {
		if rec.EpisodeID != id {
			continue
		}
		if err := s.c.Call(ctx, "DELETE", fmt.Sprintf("/queue/%d?removeFromClient=true&blocklist=true&skipRedownload=true", rec.ID), nil, nil, false); err != nil {
			dl.Fail(w, err)
			return
		}
		n++
	}
	s.log.Info("cancel", "episode", id, "removed", n > 0)
	kit.JSON(w, 200, map[string]any{"ok": true, "removed": n > 0})
}
