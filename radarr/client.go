package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/bchoor/marquee-plugins-public/internal/arr"
	"github.com/bchoor/marquee-plugins-public/internal/dl"
	"github.com/bchoor/marquee-plugins-public/internal/rank"
)

// movie is the part of the movie record we use.
type movie struct {
	ID        int    `json:"id"`
	TMDB      int    `json:"tmdbId"`
	Title     string `json:"title"`
	Year      int    `json:"year"`
	HasFile   bool   `json:"hasFile"`
	Monitored bool   `json:"monitored"`
}

// tagLabel marks the films this plugin added, so a cancel can take them out again.
const tagLabel = "marquee"

// find returns the film held for a TMDB id, without adding it or searching; ID is 0 when there is none.
func find(ctx context.Context, c *arr.Client, tmdb int) (movie, error) {
	var have []movie
	if err := c.Call(ctx, "GET", fmt.Sprintf("/movie?tmdbId=%d", tmdb), nil, &have, false); err != nil {
		return movie{}, err
	}
	if len(have) == 0 {
		return movie{}, nil
	}
	return have[0], nil
}

func get(ctx context.Context, c *arr.Client, id int) (movie, error) {
	var m movie
	err := c.Call(ctx, "GET", fmt.Sprintf("/movie/%d", id), nil, &m, false)
	return m, err
}

// ensure returns the film's id, adding it unmonitored and without a search when
// it is not held yet, so nothing downloads until a release is picked. Profile
// and root folder are the first ones.
func ensure(ctx context.Context, c *arr.Client, tmdb int) (movie, error) {
	if m, err := find(ctx, c, tmdb); err != nil || m.ID > 0 {
		return m, err
	}
	var look map[string]any
	if err := c.Call(ctx, "GET", fmt.Sprintf("/movie/lookup/tmdb?tmdbId=%d", tmdb), nil, &look, false); err != nil {
		return movie{}, err
	}
	var profiles []struct {
		ID int `json:"id"`
	}
	if err := c.Call(ctx, "GET", "/qualityprofile", nil, &profiles, false); err != nil {
		return movie{}, err
	}
	var roots []struct {
		Path string `json:"path"`
	}
	if err := c.Call(ctx, "GET", "/rootfolder", nil, &roots, false); err != nil {
		return movie{}, err
	}
	if len(profiles) == 0 || len(roots) == 0 {
		return movie{}, dl.E(502, "the download service has no quality profile or root folder")
	}
	delete(look, "id")
	look["qualityProfileId"] = profiles[0].ID
	look["rootFolderPath"] = roots[0].Path
	look["monitored"] = false
	look["minimumAvailability"] = "released"
	look["addOptions"] = map[string]any{"searchForMovie": false, "monitor": "none"}
	if tag := marqueeTag(ctx, c); tag > 0 {
		look["tags"] = []int{tag}
	}
	var added movie
	if err := c.Call(ctx, "POST", "/movie", look, &added, false); err != nil {
		return movie{}, err
	}
	if added.ID <= 0 {
		return movie{}, dl.E(502, "the download service did not add the film")
	}
	return added, nil
}

// releases lists the film's releases, ranked best first. Ones that cannot be
// sent, matched to another film, or disc images are left out.
func releases(ctx context.Context, c *arr.Client, movieID int) ([]dl.Release, error) {
	var raw []struct {
		GUID            string   `json:"guid"`
		IndexerID       int      `json:"indexerId"`
		Indexer         string   `json:"indexer"`
		Protocol        string   `json:"protocol"`
		Title           string   `json:"title"`
		Size            int64    `json:"size"`
		Seeders         *int     `json:"seeders"`
		Age             int      `json:"age"`
		Rejected        bool     `json:"rejected"`
		Rejections      []string `json:"rejections"`
		DownloadAllowed *bool    `json:"downloadAllowed"`
	}
	if err := c.Call(ctx, "GET", fmt.Sprintf("/release?movieId=%d", movieID), nil, &raw, true); err != nil {
		return nil, err
	}
	var ranked []rank.Release
	why := map[string]string{}
	for _, r := range raw {
		if r.DownloadAllowed != nil && !*r.DownloadAllowed {
			continue
		}
		other := false
		for _, w := range r.Rejections {
			w = strings.ToLower(w)
			if strings.Contains(w, "wrong movie") || strings.Contains(w, "unknown movie") {
				other = true
			}
		}
		if other {
			continue
		}
		rel := rank.FromTitle(r.Title, r.Size)
		if rel.Disc {
			continue
		}
		rel.GUID, rel.IndexerID, rel.Indexer, rel.Protocol = r.GUID, r.IndexerID, r.Indexer, strings.ToLower(r.Protocol)
		rel.AgeDays = r.Age
		rel.Seeders = -1
		if r.Seeders != nil {
			rel.Seeders = *r.Seeders
		}
		if r.Rejected && len(r.Rejections) > 0 {
			why[r.GUID] = r.Rejections[0]
		} else if r.Rejected {
			why[r.GUID] = "rejected"
		}
		ranked = append(ranked, rel)
	}
	rank.Rank(ranked)
	out := make([]dl.Release, 0, len(ranked))
	for _, rel := range ranked {
		r := dl.FromRank(rel, dl.ReleaseID(rel.IndexerID, rel.Protocol, rel.GUID))
		if reason, bad := why[rel.GUID]; bad {
			r.Rejected, r.Reason = true, reason
		}
		out = append(out, r)
	}
	return out, nil
}

// grab sends that exact release to the download client and marks the film wanted, so it is kept and imported.
func grab(ctx context.Context, c *arr.Client, movieID int, releaseID string) (client string, err error) {
	indexer, protocol, guid, ok := dl.ParseReleaseID(releaseID)
	if !ok {
		return "", dl.E(400, "release is not one this plugin listed")
	}
	err = c.Call(ctx, "POST", "/release", map[string]any{"guid": guid, "indexerId": indexer, "movieId": movieID}, nil, true)
	if err != nil {
		return "", arr.Expired(err)
	}
	monitor(ctx, c, movieID)
	if protocol != "" {
		client = clientFor(ctx, c, protocol)
	}
	return client, nil
}

// monitor marks the film wanted, so what lands is kept and imported, and a pushed release is not turned down.
func monitor(ctx context.Context, c *arr.Client, movieID int) {
	var m map[string]any
	if c.Call(ctx, "GET", fmt.Sprintf("/movie/%d", movieID), nil, &m, false) == nil {
		if mon, _ := m["monitored"].(bool); !mon {
			m["monitored"] = true
			_ = c.Call(ctx, "PUT", fmt.Sprintf("/movie/%d", movieID), m, nil, false)
		}
	}
}

// push hands a torrent (a magnet) straight to the torrent client, with no indexer search.
// It returns that client's name. The magnet is never logged.
func push(ctx context.Context, c *arr.Client, movieID int, title, magnet, indexer string) (string, error) {
	if title == "" || !strings.HasPrefix(magnet, "magnet:?") {
		return "", dl.E(400, "a title and a torrent link are required")
	}
	hash := magnet
	if i := strings.Index(hash, "btih:"); i >= 0 {
		hash = hash[i+5:]
	}
	if i := strings.IndexByte(hash, '&'); i >= 0 {
		hash = hash[:i]
	}
	if indexer == "" {
		indexer = "Marquee"
	}
	monitor(ctx, c, movieID)
	body := map[string]any{
		"title": title, "downloadUrl": magnet, "magnetUrl": magnet, "infoHash": hash,
		"protocol": "torrent", "movieId": movieID, "indexer": indexer,
		"publishDate": time.Now().UTC().Format(time.RFC3339),
	}
	var raw json.RawMessage
	if err := c.Call(ctx, "POST", "/release/push", body, &raw, true); err != nil {
		return "", err
	}
	type pushed struct {
		Rejected   bool  `json:"rejected"`
		Rejections []any `json:"rejections"`
	}
	var got []pushed
	if json.Unmarshal(raw, &got) != nil {
		var one pushed
		if json.Unmarshal(raw, &one) == nil {
			got = []pushed{one}
		}
	}
	if len(got) > 0 && got[0].Rejected {
		why := "the download service turned it down"
		for _, r := range got[0].Rejections {
			switch v := r.(type) {
			case string:
				if v != "" {
					why = v
				}
			case map[string]any:
				if s, _ := v["reason"].(string); s != "" {
					why = s
				}
			}
			break
		}
		return "", dl.E(422, why)
	}
	return clientFor(ctx, c, "torrent"), nil
}

// clientFor names the enabled download client for a protocol ("torrent", "usenet"), the one
// with the best priority, or "" when it cannot tell.
func clientFor(ctx context.Context, c *arr.Client, protocol string) string {
	var list []struct {
		Name     string `json:"name"`
		Enable   bool   `json:"enable"`
		Protocol string `json:"protocol"`
		Priority int    `json:"priority"`
	}
	if c.Call(ctx, "GET", "/downloadclient", nil, &list, false) != nil {
		return ""
	}
	name, best := "", 1<<30
	for _, d := range list {
		if d.Enable && strings.EqualFold(d.Protocol, protocol) && d.Priority < best {
			name, best = d.Name, d.Priority
		}
	}
	return name
}

// queue lists what is downloading now, one entry per record; key and item are the film's id.
func queue(ctx context.Context, c *arr.Client) ([]dl.Entry, error) {
	var q struct {
		Records []struct {
			ID                    int     `json:"id"`
			MovieID               int     `json:"movieId"`
			Title                 string  `json:"title"`
			Size                  float64 `json:"size"`
			SizeLeft              float64 `json:"sizeleft"`
			TimeLeft              string  `json:"timeleft"`
			Status                string  `json:"status"`
			TrackedDownloadState  string  `json:"trackedDownloadState"`
			TrackedDownloadStatus string  `json:"trackedDownloadStatus"`
			DownloadClient        string  `json:"downloadClient"`
			Movie                 *movie  `json:"movie"`
		} `json:"records"`
	}
	if err := c.Call(ctx, "GET", "/queue?pageSize=100&includeMovie=true", nil, &q, false); err != nil {
		return nil, err
	}
	out := make([]dl.Entry, 0, len(q.Records))
	for _, r := range q.Records {
		e := dl.Entry{Key: fmt.Sprint(r.MovieID), Item: fmt.Sprint(r.MovieID), Title: r.Title, Size: int64(r.Size),
			Done: int64(r.Size - r.SizeLeft), ETAs: dl.ClockSeconds(r.TimeLeft), Client: r.DownloadClient,
			Quality: rank.Label(r.Title, int64(r.Size)),
			State:   dl.QueueState(r.Status, r.TrackedDownloadState, r.TrackedDownloadStatus, r.Size, r.SizeLeft)}
		if r.Movie != nil && r.Movie.Title != "" {
			e.Title = r.Movie.Title
		}
		if r.Size > 0 {
			e.Percent = float64(int((r.Size - r.SizeLeft) / r.Size * 100))
		}
		out = append(out, e)
	}
	return out, nil
}

// cancel takes the film's downloads out of the queue and the download client, blocklists
// those releases, then settles the film. It reports whether any was queued.
func cancel(ctx context.Context, c *arr.Client, movieID int) (bool, error) {
	var q struct {
		Records []struct {
			ID      int `json:"id"`
			MovieID int `json:"movieId"`
		} `json:"records"`
	}
	if err := c.Call(ctx, "GET", fmt.Sprintf("/queue?movieIds=%d&pageSize=20", movieID), nil, &q, false); err != nil {
		return false, err
	}
	n := 0
	for _, r := range q.Records {
		if r.MovieID != movieID {
			continue
		}
		if err := c.Call(ctx, "DELETE", fmt.Sprintf("/queue/%d?removeFromClient=true&blocklist=true", r.ID), nil, nil, false); err != nil {
			return n > 0, err
		}
		n++
	}
	settle(ctx, c, movieID)
	return n > 0, nil
}

// settle stops the film being fetched again by itself once its download is cancelled: a
// film with no file that this plugin added goes, any other one is left unmonitored. A film
// with a file is left as it is.
func settle(ctx context.Context, c *arr.Client, movieID int) {
	var m map[string]any
	if c.Call(ctx, "GET", fmt.Sprintf("/movie/%d", movieID), nil, &m, false) != nil {
		return
	}
	if has, _ := m["hasFile"].(bool); has {
		return
	}
	if tag := findTag(ctx, c); tag > 0 {
		if tags, _ := m["tags"].([]any); tags != nil {
			for _, t := range tags {
				if v, _ := t.(float64); int(v) == tag {
					_ = remove(ctx, c, movieID)
					return
				}
			}
		}
	}
	if mon, _ := m["monitored"].(bool); mon {
		m["monitored"] = false
		_ = c.Call(ctx, "PUT", fmt.Sprintf("/movie/%d", movieID), m, nil, false)
	}
}

func findTag(ctx context.Context, c *arr.Client) int {
	var tags []struct {
		ID    int    `json:"id"`
		Label string `json:"label"`
	}
	if c.Call(ctx, "GET", "/tag", nil, &tags, false) != nil {
		return 0
	}
	for _, t := range tags {
		if t.Label == tagLabel {
			return t.ID
		}
	}
	return 0
}

// marqueeTag returns the tag's id, creating it when there is none (0 on failure).
func marqueeTag(ctx context.Context, c *arr.Client) int {
	if id := findTag(ctx, c); id > 0 {
		return id
	}
	var t struct {
		ID int `json:"id"`
	}
	if c.Call(ctx, "POST", "/tag", map[string]string{"label": tagLabel}, &t, false) != nil {
		return 0
	}
	return t.ID
}

// deleteFiles deletes the film's files from disk (for a redownload); the film stays. It reports how many.
func deleteFiles(ctx context.Context, c *arr.Client, movieID int) (int, error) {
	var files []struct {
		ID int `json:"id"`
	}
	if err := c.Call(ctx, "GET", fmt.Sprintf("/moviefile?movieId=%d", movieID), nil, &files, false); err != nil {
		return 0, err
	}
	n := 0
	for _, f := range files {
		if err := c.Call(ctx, "DELETE", fmt.Sprintf("/moviefile/%d", f.ID), nil, nil, false); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// remove drops the film, keeping any files and with no import exclusion. For a film a
// release search added and nothing was picked.
func remove(ctx context.Context, c *arr.Client, movieID int) error {
	return c.Call(ctx, "DELETE", fmt.Sprintf("/movie/%d?deleteFiles=false&addImportExclusion=false", movieID), nil, nil, false)
}
