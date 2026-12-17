package ui

import (
	"errors"
	"maps"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/SrinjoyDev/rewynd/core/internal/model"
	"github.com/SrinjoyDev/rewynd/core/internal/store"
)

// The limits of Technical Design §6.1 (NFR-009, threat T11). Every query parameter is checked
// against them on the server, whatever the page sent, and every value reaches SQL only as a
// bound parameter.
const (
	defaultLimit = 200
	maxLimit     = 500
	maxSlowMs    = 600_000
	maxSearch    = 200 // characters
	maxServices  = 50
	maxService   = 256 // characters
	maxMethod    = 64  // characters: a job's operation
	maxRoute     = 512 // characters
	maxBefore    = 64  // characters
	// maxDelta bounds a changed_since answer: when more rows than this changed, the page is
	// told to reset and fetch its first page again.
	maxDelta = 5000
	// maxCandidates bounds the requests an ambiguous id prefix lists.
	maxCandidates = 20
)

// idPattern is a request id or a prefix of one, in a path (§6.1).
var idPattern = regexp.MustCompile(`^[0-9a-f]{4,32}$`)

// paramError is a refused input: the parameter it names and a one-line reason, answered as a
// 400 invalid-parameter Problem. The reason never repeats the value.
type paramError struct {
	param, reason string
}

func (s *server) invalidParam(w http.ResponseWriter, e *paramError) {
	writeProblem(w, slugInvalidParameter, e.reason, map[string]any{"param": e.param})
}

// queryParams parses the query string and refuses a malformed one, a parameter the endpoint
// does not take, and a repeat of any parameter but those in repeatable. Parameters are checked
// in name order, so the same request is always refused for the same parameter.
func queryParams(r *http.Request, allowed []string, repeatable ...string) (url.Values, *paramError) {
	vals, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, &paramError{"query", "the query string is malformed"}
	}
	for _, name := range slices.Sorted(maps.Keys(vals)) {
		if !slices.Contains(allowed, name) {
			takes := "no query parameters"
			if len(allowed) > 0 {
				takes = strings.Join(allowed, ", ")
			}
			return nil, &paramError{echoName(name), "unknown query parameter; this endpoint takes " + takes}
		}
		if len(vals[name]) > 1 && !slices.Contains(repeatable, name) {
			return nil, &paramError{name, name + " may be given only once"}
		}
	}
	return vals, nil
}

// paramName is a parameter name safe to name in a Problem.
var paramName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,32}$`)

// echoName is an unknown parameter's name when it is short and plain, else "query", so a
// refusal never carries arbitrary text back.
func echoName(name string) string {
	if paramName.MatchString(name) {
		return name
	}
	return "query"
}

// wholeNumber is a decimal whole number with no sign, as every count and threshold is given.
var wholeNumber = regexp.MustCompile(`^[0-9]{1,19}$`)

// intParam reads name as a whole number from lo to hi; ok is false when it is absent.
func intParam(vals url.Values, name string, lo, hi int64) (n int64, ok bool, perr *paramError) {
	if !vals.Has(name) {
		return 0, false, nil
	}
	v := vals.Get(name)
	n, err := strconv.ParseInt(v, 10, 64)
	if !wholeNumber.MatchString(v) || err != nil || n < lo || n > hi {
		return 0, false, &paramError{name, name + " must be a whole number from " + strconv.FormatInt(lo, 10) + " to " + strconv.FormatInt(hi, 10)}
	}
	return n, true, nil
}

// checkText refuses text that is not UTF-8, holds a control character, or is not min to max
// characters long.
func checkText(name, v string, min, max int) *paramError {
	n := utf8.RuneCountInString(v)
	if !utf8.ValidString(v) || strings.ContainsFunc(v, unicode.IsControl) || n < min || n > max {
		length := strconv.Itoa(min) + " to " + strconv.Itoa(max)
		if min == 0 {
			length = "at most " + strconv.Itoa(max)
		}
		return &paramError{name, name + " must be " + length + " characters of text"}
	}
	return nil
}

// listParams are the parameters of GET /api/v1/requests.
var listParams = []string{"before", "changed_since", "entry_service", "error", "kind", "last", "limit", "method", "previous_of", "q", "route", "service", "slow", "status"}

// listQuery is a validated GET /api/v1/requests.
type listQuery struct {
	filter store.ListOptions // the filters, with no limit or position
	limit  int               // the page size
	last   int               // the N most recent matches only; 0 when not given
	before *pageToken        // the position after the previous page
	// delta is set by changed_since: the rows changed after changedSince that match, and the
	// changed rows that no longer do.
	delta        bool
	changedSince int64
}

// filtered reports whether any filter narrows the list.
func (q listQuery) filtered() bool {
	f := q.filter
	return f.StatusClass != "" || f.HasError || f.Slow || f.Kind != "" || len(f.InvolvesServices) > 0 ||
		len(f.EntryServices) > 0 || f.Search != "" || f.Method != "" || f.Route != "" || f.Endpoint != nil
}

// parseList validates every parameter of the list. The service names must be services the
// buffer holds, and changed_since must not be past the recording position, so both read the
// store; err is a failed store read.
func (s *server) parseList(r *http.Request) (q listQuery, perr *paramError, err error) {
	vals, perr := queryParams(r, listParams, "service")
	if perr != nil {
		return q, perr, nil
	}
	if vals.Has("previous_of") {
		if !idPattern.MatchString(vals.Get("previous_of")) {
			return q, &paramError{"previous_of", "previous_of must be 4 to 32 lowercase hexadecimal characters"}, nil
		}
		for name := range vals {
			if name != "previous_of" && name != "limit" && name != "before" {
				return q, &paramError{"previous_of", "previous_of cannot be combined with filters"}, nil
			}
		}
	}
	f := &q.filter

	if vals.Has("status") {
		switch v := vals.Get("status"); v {
		case "2xx", "3xx", "4xx", "5xx":
			f.StatusClass = v
		default:
			return q, &paramError{"status", "status must be one of 2xx, 3xx, 4xx or 5xx"}, nil
		}
	}
	if vals.Has("error") {
		if vals.Get("error") != "1" {
			return q, &paramError{"error", "error must be 1"}, nil
		}
		f.HasError = true
	}
	if n, ok, perr := intParam(vals, "slow", 1, maxSlowMs); perr != nil {
		return q, perr, nil
	} else if ok {
		f.Slow, f.SlowMs = true, float64(n)
	}
	// An empty q or route is no filter, as an empty search box is none.
	f.Search, f.Route = vals.Get("q"), vals.Get("route")
	if perr := checkText("q", f.Search, 0, maxSearch); perr != nil {
		return q, perr, nil
	}
	if perr := checkText("route", f.Route, 0, maxRoute); perr != nil {
		return q, perr, nil
	}
	if vals.Has("kind") {
		switch v := vals.Get("kind"); v {
		case "http", "job":
			f.Kind = v
		default:
			return q, &paramError{"kind", "kind must be http or job"}, nil
		}
	}
	// An HTTP method (^[A-Z]{1,16}$) or a job's operation: text of at most maxMethod characters.
	if vals.Has("method") {
		f.Method = vals.Get("method")
		if checkText("method", f.Method, 1, maxMethod) != nil {
			return q, &paramError{"method", "method must be an HTTP method or a job operation of 1 to 64 characters"}, nil
		}
	}
	if n, ok, perr := intParam(vals, "limit", 1, maxLimit); perr != nil {
		return q, perr, nil
	} else if ok {
		q.limit = int(n)
	} else {
		q.limit = defaultLimit
	}
	if n, ok, perr := intParam(vals, "last", 1, int64(s.o.Capacity)); perr != nil {
		return q, perr, nil
	} else if ok {
		q.last = int(n)
	}
	if vals.Has("before") {
		tok, perr := parsePageToken(vals.Get("before"))
		if perr != nil {
			return q, perr, nil
		}
		// A list capped by last carries what is left of the cap in its tokens, and only then.
		if (tok.remaining > 0) != (q.last > 0) || tok.remaining > q.last {
			return q, &paramError{"before", "before does not belong to a list with these parameters"}, nil
		}
		q.before = &tok
	}
	if vals.Has("previous_of") {
		if perr, err := s.previousOf(&q, vals.Get("previous_of")); perr != nil || err != nil {
			return q, perr, err
		}
	}
	if names := vals["service"]; len(names) > 0 {
		if perr, err := s.checkServices("service", names); perr != nil || err != nil {
			return q, perr, err
		}
		f.InvolvesServices = names
	}
	// The load view's endpoint (REQ-035): the request's own entry service, not any span's.
	if vals.Has("entry_service") {
		name := []string{vals.Get("entry_service")}
		if perr, err := s.checkServices("entry_service", name); perr != nil || err != nil {
			return q, perr, err
		}
		f.EntryServices = name
	}
	if vals.Has("changed_since") {
		if q.before != nil || vals.Has("limit") {
			return q, &paramError{"changed_since", "changed_since returns every changed row and cannot be paged with limit or before"}, nil
		}
		seq, _, perr := intParam(vals, "changed_since", 0, math.MaxInt64)
		if perr != nil {
			return q, perr, nil
		}
		h, err := s.o.Store.Head()
		if err != nil {
			return q, nil, err
		}
		if seq > h.IngestSeq {
			return q, &paramError{"changed_since", "changed_since is past the recording position, ingest_seq " + strconv.FormatInt(h.IngestSeq, 10)}, nil
		}
		q.delta, q.changedSince = true, seq
	}
	return q, nil, nil
}

// checkServices refuses more than maxServices names, a name that is not 1 to maxService
// characters of text, and a name no recorded request took part in: the service filters take
// only the values GET /api/v1/services lists (NFR-009, threat T10). param names the parameter
// the names came from in a refusal.
func (s *server) checkServices(param string, names []string) (*paramError, error) {
	if len(names) > maxServices {
		return &paramError{param, param + " may be given at most 50 times"}, nil
	}
	for _, name := range names {
		if perr := checkText(param, name, 1, maxService); perr != nil {
			return perr, nil
		}
	}
	present, err := s.o.Store.ServicesPresent(names)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if !present[name] {
			return &paramError{param, param + " must name a service in the buffer, as GET /api/v1/services lists them"}, nil
		}
	}
	return nil, nil
}

// previousOf narrows q to the requests of one request's endpoint that started before it (design
// §7.3). id names the request as resolve resolves a path id: exactly, else as the prefix of one
// request. The page starts at the older of that request's position and q's before token, so it
// never lists the request or anything newer.
func (s *server) previousOf(q *listQuery, id string) (*paramError, error) {
	endpoint, at, err := s.o.Store.EndpointOf(id)
	if errors.Is(err, store.ErrNotFound) {
		var matches []model.Request
		if matches, err = s.o.Store.Resolve(id, 2); err == nil {
			err = store.ErrNotFound
			if len(matches) == 1 {
				endpoint, at, err = s.o.Store.EndpointOf(matches[0].ID)
			}
		}
	}
	if errors.Is(err, store.ErrNotFound) {
		return &paramError{"previous_of", "previous_of must name one recorded request"}, nil
	}
	if err != nil {
		return nil, err
	}
	q.filter.Endpoint = &endpoint
	if q.before == nil || older(at, q.before.Cursor) {
		q.before = &pageToken{Cursor: at}
	}
	return nil, nil
}

// older reports whether position a comes after b in the list order (started_at DESC, id DESC).
func older(a, b store.Cursor) bool {
	return a.StartedAt < b.StartedAt || a.StartedAt == b.StartedAt && a.ID < b.ID
}

// pageToken is the opaque position the list's next_before carries: where the previous page
// ended, and, for a list capped by last, how many of the cap's rows are still to come.
type pageToken struct {
	store.Cursor
	remaining int
}

// pageTokenPattern is "<started_at>.<id>[.<remaining>]": a request id of a trace is at most 32
// hex characters, so a token is never longer than maxBefore.
var pageTokenPattern = regexp.MustCompile(`^(-?[0-9]{1,19})\.([0-9a-f]{1,32})(?:\.([1-9][0-9]{0,8}))?$`)

func (t pageToken) String() string {
	s := strconv.FormatInt(t.StartedAt, 10) + "." + t.ID
	if t.remaining > 0 {
		s += "." + strconv.Itoa(t.remaining)
	}
	return s
}

func parsePageToken(v string) (pageToken, *paramError) {
	bad := &paramError{"before", "before must be the next_before of a previous page"}
	m := pageTokenPattern.FindStringSubmatch(v)
	if len(v) > maxBefore || m == nil {
		return pageToken{}, bad
	}
	startedAt, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return pageToken{}, bad
	}
	tok := pageToken{Cursor: store.Cursor{StartedAt: startedAt, ID: m[2]}}
	if m[3] != "" {
		tok.remaining, _ = strconv.Atoi(m[3]) // at most 9 digits
	}
	return tok, nil
}

// checkID refuses a path id that is not 4 to 32 lowercase hex characters: a request id or a
// prefix of one (§6.1).
func checkID(id string) *paramError {
	if !idPattern.MatchString(id) {
		return &paramError{"id", "id must be 4 to 32 lowercase hexadecimal characters"}
	}
	return nil
}
