package server

import (
	"net/http"
	"net/url"
	"strconv"
	"unicode/utf8"

	"tuktuk/internal/engine"
)

// Keep bearer-only /chat unchanged. The browser must deliberately pin the
// preview through this route; the normal model command still authorizes it.
func (a *api) pinSession(w http.ResponseWriter, r *http.Request) {
	if h := r.Header.Values("X-TukTuk-Chat"); len(h) != 1 || h[0] != "1" || r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "explicit chat request required", http.StatusForbidden)
		return
	}
	a.chat(w, r)
}

func (a *api) session(w http.ResponseWriter, r *http.Request) {
	s, err := a.engine.Session(r.PathValue("id"))
	reply(w, s, err)
}

func (a *api) workspacePage(activity bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q, err := url.ParseQuery(r.URL.RawQuery)
		offset, limit := 0, 30
		for k, v := range q {
			if err != nil || len(v) != 1 {
				err = engine.ErrInvalid
				break
			}
			switch k {
			case "offset":
				offset, err = strconv.Atoi(v[0])
			case "limit":
				limit, err = strconv.Atoi(v[0])
			case "q":
				if len(v[0]) > 256 || !utf8.ValidString(v[0]) {
					err = engine.ErrInvalid
				}
			case "decisions":
				if !activity || v[0] != "1" {
					err = engine.ErrInvalid
				}
			default:
				err = engine.ErrInvalid
			}
		}
		if err != nil || offset < 0 || limit < 1 || limit > 100 {
			reply(w, nil, engine.ErrInvalid)
			return
		}
		if activity {
			reply(w, a.engine.Activity(q.Get("q"), offset, limit, q.Has("decisions")), nil)
		} else {
			reply(w, a.engine.Sessions(q.Get("q"), offset, limit), nil)
		}
	}
}
