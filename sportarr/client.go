package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bchoor/marquee-plugins-public/internal/arr"
	"github.com/bchoor/marquee-plugins-public/internal/dl"
	"github.com/bchoor/marquee-plugins-public/internal/rank"
)

// event is the part of the event record we use.
type event struct {
	ID        int    `json:"id"`
	Title     string `json:"title"`
	League    string `json:"leagueName"`
	LeagueID  int    `json:"leagueId"`
	EventDate string `json:"eventDate"`
	HasFile   bool   `json:"hasFile"`
	// FilePath is where the service imported it; the media library sees the same path.
	FilePath string `json:"filePath"`
}

// leagueNames: the id prefix the app uses to the service's league name.
var leagueNames = map[string]string{"f1": "Formula 1", "ufc": "UFC", "motogp": "MotoGP"}

// client wraps the API client with the last search's releases.
type client struct {
	*arr.Client
	mu sync.Mutex
	// the last search's releases, as the service gave them, by event and guid: a grab
	// sends one back whole, as the service's own UI does
	found map[int]map[string]json.RawMessage
	at    map[int]time.Time
}

func newClient(base, key string) *client {
	c := arr.New(base, key, "/api")
	if c == nil {
		return nil
	}
	return &client{Client: c, found: map[int]map[string]json.RawMessage{}, at: map[int]time.Time{}}
}

// findEvent returns the service's event for an app event: the league its prefix names, held
// within a day and a half of day, whose title shares the most words with name ("Abu Dhabi
// Grand Prix" finds "Abu Dhabi Grand Prix - Race"). A race beats the other sessions of the weekend.
func (c *client) findEvent(ctx context.Context, prefix, day, name string) (event, error) {
	when, err := time.Parse("2006-01-02", day)
	if err != nil {
		return event{}, dl.E(400, "day must be YYYY-MM-DD")
	}
	var leagues []struct {
		ID   int    `json:"id"`
		Name string `json:"name"`
	}
	if err := c.Call(ctx, "GET", "/leagues", nil, &leagues, false); err != nil {
		return event{}, err
	}
	want := leagueNames[strings.ToLower(prefix)]
	if want == "" {
		want = prefix
	}
	league := 0
	for _, l := range leagues {
		if strings.EqualFold(l.Name, want) {
			league = l.ID
		}
	}
	if league == 0 {
		return event{}, dl.E(404, "the download service does not follow "+want)
	}
	words := tokens(name)
	best, bestScore := event{}, -1.0
	for _, season := range []int{when.Year(), when.Year() - 1} {
		for page := 1; page <= 10; page++ {
			var p struct {
				TotalPages int     `json:"totalPages"`
				Records    []event `json:"records"`
			}
			path := fmt.Sprintf("/leagues/%d/events?season=%d&pageSize=100&page=%d", league, season, page)
			if err := c.Call(ctx, "GET", path, nil, &p, false); err != nil {
				return event{}, err
			}
			for _, e := range p.Records {
				t, err := time.Parse(time.RFC3339, e.EventDate)
				if err != nil {
					continue
				}
				gap := t.Sub(when.Add(12 * time.Hour))
				if gap < -36*time.Hour || gap > 36*time.Hour {
					continue
				}
				score := overlap(words, tokens(e.Title))
				if strings.HasSuffix(strings.ToLower(e.Title), "- race") || strings.Contains(strings.ToLower(e.Title), "main card") {
					score += 0.5
				}
				if score > bestScore {
					best, bestScore = e, score
				}
			}
			if page >= p.TotalPages {
				break
			}
		}
		if bestScore > 0 {
			break
		}
	}
	if bestScore <= 0 {
		return event{}, dl.E(404, "no "+want+" event on "+day)
	}
	return best, nil
}

func tokens(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9') }) {
		if len(w) > 1 && w != "the" && w != "of" {
			out[w] = true
		}
	}
	return out
}

func overlap(a, b map[string]bool) float64 {
	n := 0.0
	for w := range a {
		if b[w] {
			n++
		}
	}
	return n
}

// generic: words every event of a league shares, so they say nothing about which one
var generic = map[string]bool{"grand": true, "prix": true, "gp": true, "race": true, "formula": true, "f1": true,
	"ufc": true, "main": true, "card": true, "prelims": true, "early": true, "fight": true, "night": true, "vs": true,
	"motogp": true, "and": true}

// sessions: an F1/MotoGP weekend's other sessions, never "the race"
var sessions = []string{"qualifying", "quali", "sprint", "practice", "fp1", "fp2", "fp3", "shootout", "warmup"}

// matcher says whether a release title is of the event: its year (when the title names
// one), the event's own words (the place, or a UFC card's number), and for a race, no other
// session of the weekend.
func matcher(ev event) func(string) bool {
	year := ""
	if len(ev.EventDate) >= 4 {
		year = ev.EventDate[:4]
	}
	var nums, words []string
	for w := range tokens(ev.Title) {
		if generic[w] || (len(w) == 4 && strings.HasPrefix(w, "20")) {
			continue
		}
		if strings.Trim(w, "0123456789") == "" {
			nums = append(nums, w)
		} else {
			words = append(words, w)
		}
	}
	// a UFC card is named by its number; its fighters' names vary between releases
	need := words
	if len(nums) > 0 {
		need = nums
	}
	t := strings.ToLower(ev.Title)
	race := strings.HasSuffix(t, "race") || strings.Contains(t, "- race")
	return func(title string) bool {
		tk := tokens(title)
		flat := strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, strings.ToLower(title))
		for w := range tk {
			if len(w) == 4 && strings.HasPrefix(w, "20") && year != "" && w != year {
				return false
			}
		}
		for _, w := range need {
			// "AbuDhabi" and "Abu.Dhabi" both name Abu Dhabi
			if !tk[w] && !strings.Contains(flat, w) {
				return false
			}
		}
		if race {
			for _, s := range sessions {
				if strings.Contains(flat, s) {
					return false
				}
			}
		}
		return true
	}
}

// getEvent reads one event; a missing one is a 404.
func (c *client) getEvent(ctx context.Context, id int) (event, error) {
	var e event
	err := c.Call(ctx, "GET", "/events/"+strconv.Itoa(id), nil, &e, false)
	if de, ok := err.(*dl.Err); ok && de.Upstream == 404 {
		return e, dl.E(404, "no such item")
	}
	return e, err
}

// releases searches every indexer for the event and returns its releases, ranked like
// films'. The search returns the whole season, so only releases of this event stay; ones
// the service would not take are left out. Each is remembered for a grab and for stream links.
func (c *client) releases(ctx context.Context, eventID int) ([]rank.Release, error) {
	var res struct {
		Results []json.RawMessage `json:"results"`
	}
	if err := c.Call(ctx, "POST", fmt.Sprintf("/event/%d/search", eventID), map[string]any{}, &res, true); err != nil {
		return nil, err
	}
	ev, err := c.getEvent(ctx, eventID)
	if err != nil {
		return nil, err
	}
	match := matcher(ev)
	keep := map[string]json.RawMessage{}
	out := make([]rank.Release, 0, len(res.Results))
	for _, raw := range res.Results {
		var r struct {
			GUID        string `json:"guid"`
			Title       string `json:"title"`
			Indexer     string `json:"indexer"`
			IndexerID   int    `json:"indexerId"`
			Protocol    string `json:"protocol"`
			Size        int64  `json:"size"`
			Seeders     *int   `json:"seeders"`
			PublishDate string `json:"publishDate"`
			Blocked     bool   `json:"isBlocklisted"`
		}
		if json.Unmarshal(raw, &r) != nil || r.GUID == "" || r.Blocked || !match(r.Title) {
			continue
		}
		rel := rank.FromTitle(r.Title, r.Size)
		rel.GUID, rel.IndexerID, rel.Indexer, rel.Protocol = r.GUID, r.IndexerID, r.Indexer, strings.ToLower(r.Protocol)
		rel.Seeders = -1
		if r.Seeders != nil {
			rel.Seeders = *r.Seeders
		}
		if t, err := time.Parse(time.RFC3339, r.PublishDate); err == nil {
			rel.AgeDays = int(time.Since(t).Hours() / 24)
		}
		keep[r.GUID] = raw
		out = append(out, rel)
	}
	rank.Rank(out)
	c.mu.Lock()
	c.found[eventID], c.at[eventID] = keep, time.Now()
	for id, t := range c.at {
		if time.Since(t) > time.Hour {
			delete(c.found, id)
			delete(c.at, id)
		}
	}
	c.mu.Unlock()
	return out, nil
}

// downloadURL is the NZB or torrent link the last search gave for a release ("" when that
// search is gone). It carries the indexer's key: never log it.
func (c *client) downloadURL(eventID int, guid string) string {
	c.mu.Lock()
	raw := c.found[eventID][guid]
	c.mu.Unlock()
	var r struct {
		DownloadURL string `json:"downloadUrl"`
	}
	_ = json.Unmarshal(raw, &r)
	return r.DownloadURL
}

// grab sends one release from the last search for the event to the download client (the
// service takes the release back whole, plus the event).
func (c *client) grab(ctx context.Context, eventID int, guid string) error {
	c.mu.Lock()
	raw, ok := c.found[eventID][guid]
	c.mu.Unlock()
	if !ok {
		return dl.E(410, "that search expired; open the item again to search anew")
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		return err
	}
	body["eventId"] = eventID
	return c.Call(ctx, "POST", "/release/grab", body, nil, true)
}

// queueRow is one record of the queue, with the event it belongs to.
type queueRow struct {
	id, eventID int
	entry       dl.Entry
}

func (c *client) queue(ctx context.Context) ([]queueRow, error) {
	var q []struct {
		ID      int `json:"id"`
		EventID int `json:"eventId"`
		Event   *struct {
			Title string `json:"title"`
		} `json:"event"`
		Title          string  `json:"title"`
		Status         int     `json:"status"`
		Size           float64 `json:"size"`
		Downloaded     float64 `json:"downloaded"`
		Progress       float64 `json:"progress"`
		TimeRemaining  *string `json:"timeRemaining"`
		DownloadClient *struct {
			Name string `json:"name"`
		} `json:"downloadClient"`
	}
	if err := c.Call(ctx, "GET", "/queue", nil, &q, false); err != nil {
		return nil, err
	}
	out := make([]queueRow, 0, len(q))
	for _, r := range q {
		id := strconv.Itoa(r.EventID)
		e := dl.Entry{Key: id, Item: id, Title: r.Title, Size: int64(r.Size), Done: int64(r.Downloaded), Percent: float64(int(r.Progress)),
			Quality: rank.Label(r.Title, int64(r.Size))}
		if r.TimeRemaining != nil {
			e.ETAs = dl.ClockSeconds(*r.TimeRemaining)
		}
		if r.DownloadClient != nil {
			e.Client = r.DownloadClient.Name
		}
		if r.Event != nil && r.Event.Title != "" {
			e.Title = r.Event.Title
		}
		// the service's states: 0 Queued, 1 Downloading, 2 Paused, 3 Completed, 4 Failed,
		// 5 Warning, 6 Importing, 7 Imported, 8 ImportPending, 9 ImportWarning
		switch r.Status {
		case 0, 2:
			e.State = dl.Queued
		case 1, 3, 6, 8:
			e.State = dl.Downloading
		case 7:
			e.State = dl.Ready
		case 4:
			e.State = dl.Failed
		default:
			e.State = dl.Stuck
		}
		out = append(out, queueRow{id: r.ID, eventID: r.EventID, entry: e})
	}
	return out, nil
}

// cancel takes the event's download out of the queue (and its client). It reports whether any was there.
func (c *client) cancel(ctx context.Context, eventID int) (bool, error) {
	q, err := c.queue(ctx)
	if err != nil {
		return false, err
	}
	gone := false
	for _, row := range q {
		if row.eventID != eventID {
			continue
		}
		v := url.Values{"removeFromClient": {"true"}}
		if err := c.Call(ctx, "DELETE", fmt.Sprintf("/queue/%d?%s", row.id, v.Encode()), nil, nil, false); err != nil {
			return gone, err
		}
		gone = true
	}
	return gone, nil
}
