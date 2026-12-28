package macpreview

import (
	"errors"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
)

const maxHARBytes = 32 << 20

type HAREndpoint struct {
	Method      string `json:"method"`
	URL         string `json:"url"`
	Host        string `json:"host"`
	Path        string `json:"path"`
	Statuses    []int  `json:"statuses"`
	Count       int    `json:"count"`
	Grade       string `json:"grade"`
	StaticMatch bool   `json:"static_match"`
}

type HARCorrelationResult struct {
	AppID                  string        `json:"appid"`
	Name                   string        `json:"name"`
	TotalHAREntries        int           `json:"total_har_entries"`
	UniqueLiveEndpoints    int           `json:"unique_live_endpoints"`
	StaticCandidateTotal   int           `json:"static_candidate_total"`
	ConfirmedCount         int           `json:"confirmed_count"`
	LiveOnlyCount          int           `json:"live_only_count"`
	ConfirmedStaticAndLive []HAREndpoint `json:"confirmed_static_and_live"`
	LiveOnly               []HAREndpoint `json:"live_only"`
}

func normalizeEndpointKey(raw string) (host, path, cleanURL string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", "", "", false
	}
	host = strings.ToLower(u.Host)
	path = u.Path
	if path == "" {
		path = "/"
	}
	// Strip query parameters and fragments so tokens/credentials never appear in output.
	cleanURL = u.Scheme + "://" + host + path
	// net/url can return slices of the original string. Retain only the
	// normalized URL, not a potentially large query or user info.
	end := len(cleanURL) - len(path)
	return cleanURL[end-len(host) : end], cleanURL[end:], cleanURL, true
}

type harEntry struct {
	Request struct {
		Method string `json:"method"`
		URL    string `json:"url"`
	} `json:"request"`
	Response struct {
		Status int `json:"status"`
	} `json:"response"`
}

type harKey struct{ method, url string }
type harGroup struct {
	ep            HAREndpoint
	extraStatuses map[int]bool
}

type harGroups map[harKey]*harGroup

func (groups harGroups) add(entry harEntry) {
	h, p, clean, ok := normalizeEndpointKey(entry.Request.URL)
	if !ok {
		return
	}
	method := strings.ToUpper(strings.TrimSpace(entry.Request.Method))
	if method == "" {
		method = "GET"
	}
	k := harKey{method, clean}
	a := groups[k]
	if a == nil {
		a = &harGroup{
			ep: HAREndpoint{Method: method, URL: clean, Host: h, Path: p, Grade: "confirmed", Statuses: []int{}},
		}
		groups[k] = a
	}
	a.ep.Count++
	// A typical group only has one status; allocate a set only on a change.
	code := entry.Response.Status
	if code <= 0 {
		return
	}
	if len(a.ep.Statuses) == 0 {
		a.ep.Statuses = []int{code}
	} else if code != a.ep.Statuses[0] {
		if a.extraStatuses == nil {
			a.extraStatuses = make(map[int]bool)
		}
		a.extraStatuses[code] = true
	}
}

var errInvalidHAR = errors.New("无法解析 HAR 1.2 JSON 格式")

// Root candidates only match "/" itself. For other paths preserve the
// original raw prefix semantics, including matches across HTTP and HTTPS.
type harPathIndex map[string][]string

func newHARPathIndex(lists ...any) (harPathIndex, int) {
	index := make(harPathIndex)
	count := 0
	for _, list := range lists {
		rows, _ := list.([]any)
		count += len(rows)
		for _, item := range rows {
			pair, _ := item.([]any)
			if len(pair) == 0 {
				continue
			}
			s, _ := pair[0].(string)
			if h, p, _, ok := normalizeEndpointKey(s); ok {
				index[h] = append(index[h], p)
			}
		}
	}
	// Drop covered descendants so only the immediate predecessor can
	// match a non-exact lookup. A bare "/" never covers its descendants.
	for host, paths := range index {
		slices.Sort(paths)
		keep := paths[:0]
		for _, p := range paths {
			if n := len(keep); n > 0 && keep[n-1] != "/" && strings.HasPrefix(p, keep[n-1]) {
				continue
			}
			keep = append(keep, p)
		}
		index[host] = keep
	}
	return index, count
}

func (index harPathIndex) matches(host, path string) bool {
	paths := index[host]
	i, exact := slices.BinarySearch(paths, path)
	return exact || (i > 0 && paths[i-1] != "/" && strings.HasPrefix(path, paths[i-1]))
}

// CorrelateHARWithProject parses a HAR 1.2 archive (stripping all headers,
// cookies, query values and bodies) and cross-verifies observed L7 endpoints
// against static candidate URLs extracted from projectDir.
func CorrelateHARWithProject(harPath, projectDir string) (HARCorrelationResult, error) {
	fi, err := os.Stat(harPath)
	if err != nil {
		return HARCorrelationResult{}, err
	}
	if !fi.Mode().IsRegular() || fi.Size() == 0 || fi.Size() > maxHARBytes {
		return HARCorrelationResult{}, errors.New("HAR 文件无效或超过 32 MiB 上限")
	}
	f, err := os.Open(harPath)
	if err != nil {
		return HARCorrelationResult{}, err
	}
	defer f.Close()
	// Check the read limit too, in case the file grows after Stat.
	input := &io.LimitedReader{R: f, N: maxHARBytes + 1}
	byKey, total, err := decodeHARGroups(input)
	if err != nil || input.N == 0 {
		return HARCorrelationResult{}, errInvalidHAR
	}
	analyzed, err := AnalyzeProject(projectDir, 200, 0, false)
	if err != nil {
		return HARCorrelationResult{}, err
	}
	index, staticCount := newHARPathIndex(analyzed["request_urls"], analyzed["wx_api_urls"])
	confirmedCount := 0
	for _, a := range byKey {
		a.ep.StaticMatch = index.matches(a.ep.Host, a.ep.Path)
		if a.ep.StaticMatch {
			confirmedCount++
		}
	}
	confirmed := make([]HAREndpoint, 0, confirmedCount)
	liveOnly := make([]HAREndpoint, 0, len(byKey)-confirmedCount)
	for _, a := range byKey {
		if len(a.extraStatuses) > 0 {
			for code := range a.extraStatuses {
				a.ep.Statuses = append(a.ep.Statuses, code)
			}
			slices.Sort(a.ep.Statuses)
		}
		if a.ep.StaticMatch {
			confirmed = append(confirmed, a.ep)
		} else {
			liveOnly = append(liveOnly, a.ep)
		}
	}
	sortEndpoints := func(list []HAREndpoint) {
		slices.SortFunc(list, func(a, b HAREndpoint) int {
			if a.Count != b.Count {
				return b.Count - a.Count
			}
			if c := strings.Compare(a.URL, b.URL); c != 0 {
				return c
			}
			return strings.Compare(a.Method, b.Method)
		})
	}
	sortEndpoints(confirmed)
	sortEndpoints(liveOnly)

	appID, _ := analyzed["appid"].(string)
	name, _ := analyzed["name"].(string)
	return HARCorrelationResult{
		AppID:                  appID,
		Name:                   name,
		TotalHAREntries:        total,
		UniqueLiveEndpoints:    len(byKey),
		StaticCandidateTotal:   staticCount,
		ConfirmedCount:         len(confirmed),
		LiveOnlyCount:          len(liveOnly),
		ConfirmedStaticAndLive: confirmed,
		LiveOnly:               liveOnly,
	}, nil
}
