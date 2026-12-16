package tools_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The webfetch tool (§2.3): plain GET only, body and char caps declared,
// content types triaged — text/plain passes through, HTML is stripped to
// text, anything else refuses as binary from the closed vocabulary.

// fetchServer spins the tool up against a test server with the given
// handlers and returns the fixture plus the server's base URL.
func fetchServer(t *testing.T, register func(mux *http.ServeMux)) (*fixture, string) {
	t.Helper()
	mux := http.NewServeMux()
	register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return newTool(t, "webfetch"), srv.URL
}

func TestWebFetchPlainTextPassesThrough(t *testing.T) {
	wf, base := fetchServer(t, func(mux *http.ServeMux) {
		mux.HandleFunc("/txt", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "hello world")
		})
	})

	got := wf.call(`{"url": "` + base + `/txt"}`)
	want := "hello world\n[fetched " + base + "/txt]"
	if got != want {
		t.Errorf("text fetch = %q, want %q", got, want)
	}
}

func TestWebFetchUnlabeledTextAndNulRefusal(t *testing.T) {
	wf, base := fetchServer(t, func(mux *http.ServeMux) {
		mux.HandleFunc("/bare", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "no content type here") // no Content-Type header
		})
		mux.HandleFunc("/nul", func(w http.ResponseWriter, r *http.Request) {
			// A NUL under a text label is still binary to the tool — a bare
			// NUL body would be sniffed and labeled by net/http itself.
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "binary\x00despite the label")
		})
	})

	got := wf.call(`{"url": "` + base + `/bare"}`)
	if !strings.HasPrefix(got, "no content type here\n[fetched ") {
		t.Errorf("unlabeled text fetch = %q", got)
	}

	got = wf.call(`{"url": "` + base + `/nul"}`)
	want := "refused (binary): " + base + "/nul served unlabeled binary content (NUL byte)"
	if !strings.HasPrefix(got, want) {
		t.Errorf("NUL under a text label = %q, want prefix %q", got, want)
	}
}

func TestWebFetchStripsHTMLToText(t *testing.T) {
	wf, base := fetchServer(t, func(mux *http.ServeMux) {
		mux.HandleFunc("/page", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<html><head><title>t</title><style>p{color:red}</style>`+
				`<script>var a=1;</script></head><body><nav>menu</nav>`+
				`<h1>Heading</h1><p>hello <b>world</b> &amp; friends</p>`+
				`<ul><li>one</li><li>two</li></ul>`+
				`<template>x</template><noscript>ns</noscript></body></html>`)
		})
	})

	got := wf.call(`{"url": "` + base + `/page"}`)
	for _, want := range []string{"Heading", "hello world & friends", "one", "two"} {
		if !strings.Contains(got, want) {
			t.Errorf("extracted text misses %q: %q", want, got)
		}
	}
	for _, dropped := range []string{"var a=1", "p{color:red}", "menu", "ns", "<b>"} {
		if strings.Contains(got, dropped) {
			t.Errorf("extracted text keeps %q: %q", dropped, got)
		}
	}
	if !strings.Contains(got, "; HTML stripped to text — script/style/nav dropped, JavaScript not executed]") {
		t.Errorf("conversion not declared: %q", got)
	}
}

func TestWebFetchRefusesBinaryContentTypes(t *testing.T) {
	wf, base := fetchServer(t, func(mux *http.ServeMux) {
		mux.HandleFunc("/img", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/octet-stream")
			fmt.Fprint(w, "\x00\x01\x02")
		})
	})

	got := wf.call(`{"url": "` + base + `/img"}`)
	want := `refused (binary): ` + base + `/img serves "application/octet-stream"`
	if !strings.HasPrefix(got, want) {
		t.Errorf("binary content type = %q, want prefix %q", got, want)
	}
}

func TestWebFetchHTTPErrorStatus(t *testing.T) {
	wf, base := fetchServer(t, func(mux *http.ServeMux) {
		mux.HandleFunc("/missing", func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		})
	})

	got := wf.call(`{"url": "` + base + `/missing"}`)
	want := "error: " + base + "/missing answered HTTP 404 Not Found"
	if got != want {
		t.Errorf("404 fetch = %q, want %q", got, want)
	}
}

func TestWebFetchFollowsBoundedRedirects(t *testing.T) {
	wf, base := fetchServer(t, func(mux *http.ServeMux) {
		mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/final", http.StatusFound)
		})
		mux.HandleFunc("/final", func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, "landing")
		})
		mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/loop", http.StatusFound)
		})
	})

	got := wf.call(`{"url": "` + base + `/start"}`)
	if !strings.HasPrefix(got, "landing\n[fetched "+base+"/final]") {
		t.Errorf("redirected fetch = %q, want the final landing page", got)
	}

	got = wf.call(`{"url": "` + base + `/loop"}`)
	if !strings.HasPrefix(got, "error: fetch of ") || !strings.Contains(got, "stopped after 5 redirects") {
		t.Errorf("redirect loop = %q, want a bounded-redirect error", got)
	}
}

func TestWebFetchCharCapDeclared(t *testing.T) {
	wf, base := fetchServer(t, func(mux *http.ServeMux) {
		mux.HandleFunc("/big", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, strings.Repeat("a", 60000))
		})
	})

	got := wf.call(`{"url": "` + base + `/big"}`)
	if !strings.HasSuffix(got, "; output capped at 50000 chars — the text continues]") {
		t.Errorf("char cap not declared: %q", tail(got))
	}
	body := strings.SplitN(got, "\n[fetched", 2)[0]
	if n := strings.Count(body, "a"); n != 50000 {
		t.Errorf("fetch returned %d chars of body, want 50000", n)
	}
}

func TestWebFetchBodyCapDeclared(t *testing.T) {
	wf, base := fetchServer(t, func(mux *http.ServeMux) {
		mux.HandleFunc("/huge", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, strings.Repeat("a", 3<<20))
		})
	})

	got := wf.call(`{"url": "` + base + `/huge"}`)
	// Both caps bite: the raw body stops at 2 MiB, and the 2 MiB of text
	// still exceeds the char cap.
	if !strings.Contains(got, "; raw body stopped at the 2097152-byte cap") {
		t.Errorf("body cap not declared: %q", tail(got))
	}
	if !strings.Contains(got, "; output capped at 50000 chars") {
		t.Errorf("char cap not declared: %q", tail(got))
	}
}

func TestWebFetchBadURLs(t *testing.T) {
	wf := newTool(t, "webfetch")

	tests := []struct {
		name string
		url  string
		want string
	}{
		{"ftp scheme", "ftp://example.com/doc", "error: webfetch speaks http and https only"},
		{"no scheme", "example.com/doc", "error: webfetch speaks http and https only"},
		{"relative path", "/doc", "error: webfetch speaks http and https only"},
		{"missing url", "", "error: arguments must be a JSON object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := wf.call(fmt.Sprintf(`{"url": %q}`, tt.url))
			if !strings.HasPrefix(got, tt.want) {
				t.Errorf("fetch of %q = %q, want prefix %q", tt.url, got, tt.want)
			}
		})
	}
}
