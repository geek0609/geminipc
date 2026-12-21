package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestFreshReleaseRedirect(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead || r.URL.Path != "/latest" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(404)
			return
		}
		tag := "v2.0.0"
		switch r.URL.Query().Get("check") {
		case "1":
			tag = "v2.0.1"
		case "2":
			tag = "v2.0.2"
		case "3":
			tag = "vbad"
		case "4":
			w.WriteHeader(503)
			return
		case "5":
			http.Redirect(w, r, "https://example.org/tag/v2.0.3", 302)
			return
		}
		http.Redirect(w, r, "/tag/"+tag, 302)
	}))
	defer server.Close()
	for i, want := range []string{"v2.0.1", "v2.0.2", "", "", ""} {
		got, err := releaseTag(server.URL, time.Unix(0, int64(i+1)))
		if got != want || (err != nil) != (want == "") {
			t.Errorf("check %d: got %q, %v, want %q", i+1, got, err, want)
		}
	}
}
