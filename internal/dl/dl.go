// Package dl holds the wire shapes of the `download` capability and the few
// helpers every download plugin needs. Field names are neutral: no protocol and
// no service word in anything the app shows.
package dl

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/bchoor/marquee-plugins-public/internal/kit"
	"github.com/bchoor/marquee-plugins-public/internal/rank"
)

// Err is an error with the HTTP status to answer. Upstream is the status the
// service behind the plugin gave, when it did.
type Err struct {
	Status   int
	Upstream int
	Msg      string
}

func (e *Err) Error() string { return e.Msg }

// E makes an Err.
func E(status int, msg string) *Err { return &Err{Status: status, Msg: msg} }

// Fail answers err: an Err as its own status, anything else as a 502.
func Fail(w http.ResponseWriter, err error) {
	var e *Err
	if errors.As(err, &e) {
		kit.Fail(w, e.Status, e.Msg)
		return
	}
	kit.Fail(w, http.StatusBadGateway, "the download service failed")
}

// Entry states.
const (
	Queued      = "queued"
	Downloading = "downloading"
	Ready       = "ready"
	Failed      = "failed"
	Stuck       = "stuck"
)

// Entry is one line of the queue.
type Entry struct {
	Key      string  `json:"key"`
	Item     string  `json:"item"`
	Title    string  `json:"title"`
	Percent  float64 `json:"percent"`
	Speed    int64   `json:"speed"`
	ETAs     int64   `json:"eta_s"`
	Size     int64   `json:"size"`
	Done     int64   `json:"done"` // bytes downloaded
	State    string  `json:"state"`
	Peers    int     `json:"peers"`
	CancelIn *int64  `json:"cancel_in_s,omitempty"`
	Quality  string  `json:"quality,omitempty"`
	Client   string  `json:"client,omitempty"` // display name of what downloads it
}

// Filter keeps the entries whose key or item is in the comma list (all when keys is empty).
func Filter(list []Entry, keys string) []Entry {
	want := map[string]bool{}
	for _, k := range strings.Split(keys, ",") {
		if k = strings.TrimSpace(k); k != "" {
			want[strings.ToLower(k)] = true
		}
	}
	if len(want) == 0 {
		return list
	}
	out := []Entry{}
	for _, e := range list {
		if want[strings.ToLower(e.Key)] || want[strings.ToLower(e.Item)] {
			out = append(out, e)
		}
	}
	return out
}

// Item is the answer of an item lookup, with optional extra fields.
func Item(id, title, state string, hasFile bool, extra map[string]any) map[string]any {
	m := map[string]any{"id": id, "title": title, "state": state, "has_file": hasFile}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

// ItemState: missing, queued, downloading or ready, from whether it has its file and the queue lines for it.
func ItemState(hasFile bool, queue []Entry) string {
	if hasFile {
		return Ready
	}
	state := "missing"
	for _, e := range queue {
		if e.State == Downloading {
			return Downloading
		}
		if e.State == Queued || e.State == Stuck {
			state = Queued
		}
	}
	return state
}

// Release is one release the app may pick.
type Release struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Size     int64  `json:"size"`
	Quality  string `json:"quality"`
	AgeH     int    `json:"age_h"`
	Peers    int    `json:"peers"` // -1 when not known
	Source   string `json:"source"`
	Rejected bool   `json:"rejected"`
	Reason   string `json:"reason"`

	Best    bool   `json:"best"`
	Res     int    `json:"res"`
	Picture string `json:"picture"`
	Audio   string `json:"audio"`
	Kind    string `json:"kind"`
	Group   string `json:"group,omitempty"`
	Edition string `json:"edition,omitempty"`
	DTS     bool   `json:"dts"`
	Lesser  bool   `json:"lesser,omitempty"`
}

// FromRank converts a ranked release; id is what a later grab sends back.
func FromRank(r rank.Release, id string) Release {
	q := rank.Label(r.Title, r.Size)
	return Release{ID: id, Title: r.Title, Size: r.Size, Quality: q, AgeH: r.AgeDays * 24, Peers: r.Seeders, Source: r.Indexer,
		Best: r.Best, Res: r.Res, Picture: r.Picture, Audio: r.Audio, Kind: r.Kind, Group: r.Group, Edition: r.Edition, DTS: r.DTS, Lesser: r.Lesser}
}

// ReleaseID packs what a grab needs into the opaque id the app hands back:
// "<indexerId>:<protocol>:<guid>". The guid may hold colons, so it is last.
func ReleaseID(indexerID int, protocol, guid string) string {
	return fmt.Sprintf("%d:%s:%s", indexerID, protocol, guid)
}

// ParseReleaseID undoes ReleaseID.
func ParseReleaseID(id string) (indexerID int, protocol, guid string, ok bool) {
	p := strings.SplitN(id, ":", 3)
	if len(p) != 3 {
		return 0, "", "", false
	}
	n, err := strconv.Atoi(p[0])
	if err != nil || n <= 0 || p[2] == "" {
		return 0, "", "", false
	}
	return n, p[1], p[2], true
}

// ClockSeconds reads an *arr "HH:MM:SS" or "d.HH:MM:SS" time left; 0 when empty or unreadable.
func ClockSeconds(s string) int64 {
	if s == "" {
		return 0
	}
	days := int64(0)
	if i := strings.IndexByte(s, '.'); i >= 0 && i < strings.IndexByte(s+":", ':') {
		days, _ = strconv.ParseInt(s[:i], 10, 64)
		s = s[i+1:]
	}
	p := strings.Split(s, ":")
	if len(p) != 3 {
		return 0
	}
	var n [3]int64
	for i := range p {
		v, err := strconv.ParseInt(strings.SplitN(p[i], ".", 2)[0], 10, 64)
		if err != nil {
			return 0
		}
		n[i] = v
	}
	return days*86400 + n[0]*3600 + n[1]*60 + n[2]
}

// QueueState maps a Radarr/Sonarr-style queue record to an entry state.
func QueueState(status, tracked, trackedStatus string, size, left float64) string {
	st := strings.ToLower(tracked)
	switch {
	case st == "failed" || strings.EqualFold(status, "failed"):
		return Failed
	case strings.EqualFold(status, "warning") || st == "failedpending" || strings.EqualFold(trackedStatus, "warning"):
		return Stuck
	case st == "importpending" || st == "importing" || strings.EqualFold(status, "completed"):
		return Downloading // being imported: it is not playable yet
	case strings.EqualFold(status, "queued") || (size > 0 && left >= size):
		return Queued
	}
	return Downloading
}

var hash40 = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

// IsHash reports whether s is a 40 character info-hash.
func IsHash(s string) bool { return hash40.MatchString(s) }

// StreamMagnet reads an add-on stream (the Stremio stream object the app sends) and
// builds a magnet link, with a display title. ok is false when it holds no torrent.
// The link is never logged.
func StreamMagnet(raw json.RawMessage) (magnet, title string, ok bool) {
	var s struct {
		InfoHash string   `json:"infoHash"`
		URL      string   `json:"url"`
		Name     string   `json:"name"`
		Title    string   `json:"title"`
		Sources  []string `json:"sources"`
		Hints    struct {
			Filename string `json:"filename"`
		} `json:"behaviorHints"`
	}
	if json.Unmarshal(raw, &s) != nil {
		return "", "", false
	}
	title = strings.TrimSpace(s.Hints.Filename)
	if title == "" {
		title = strings.TrimSpace(strings.SplitN(s.Title, "\n", 2)[0])
	}
	if title == "" {
		title = strings.TrimSpace(strings.SplitN(s.Name, "\n", 2)[0])
	}
	if strings.HasPrefix(s.URL, "magnet:?") {
		return s.URL, title, true
	}
	if !IsHash(s.InfoHash) {
		return "", "", false
	}
	q := "magnet:?xt=urn:btih:" + strings.ToLower(s.InfoHash)
	if title != "" {
		q += "&dn=" + url.QueryEscape(title)
	}
	for _, src := range s.Sources {
		if tr, found := strings.CutPrefix(src, "tracker:"); found && tr != "" {
			q += "&tr=" + url.QueryEscape(tr)
		}
	}
	return q, title, true
}
