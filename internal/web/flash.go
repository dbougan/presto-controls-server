package web

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
)

// After every action the browser goes back to an ordinary page (POST, then
// redirect, then GET). Otherwise it stays at an address that only takes
// POSTs, and reloading or a link there fails. What the next page
// should say travels in a cookie that page deletes.
const flashName = "__Host-presto-msg"

type flash struct {
	Notice  string `json:"n,omitempty"`
	Problem string `json:"p,omitempty"`
}

// done redirects to a page that will show the outcome.
func done(w http.ResponseWriter, r *http.Request, to, notice string, err error) {
	f := flash{Notice: notice}
	if err != nil {
		f = flash{Problem: err.Error()}
	}
	if len(f.Problem) > 1000 { // cookies hold 4 KB
		f.Problem = f.Problem[:1000]
	}
	b, _ := json.Marshal(f)
	http.SetCookie(w, &http.Cookie{Name: flashName, Value: base64.RawURLEncoding.EncodeToString(b), Path: "/",
		MaxAge: 60, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// outcome returns what done left, once. Call it before writing the page.
func outcome(w http.ResponseWriter, r *http.Request) (notice, problem string) {
	c, err := r.Cookie(flashName)
	if err != nil {
		return "", ""
	}
	http.SetCookie(w, &http.Cookie{Name: flashName, Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	var f flash
	b, err := base64.RawURLEncoding.DecodeString(c.Value)
	if err != nil || json.Unmarshal(b, &f) != nil {
		return "", ""
	}
	return f.Notice, f.Problem
}
