package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// The webfetch caps (§2.3): plain HTTP GET only — per-request timeout, a
// hard body cap via io.LimitReader, bounded redirect follows, and a char
// cap on the extracted text with the cut declared.
const (
	fetchTimeout      = 30 * time.Second
	fetchMaxRedirects = 5
	fetchBodyMax      = 2 << 20 // raw bytes accepted from any response
	fetchCharMax      = 50000   // output chars, cut declared
)

type webfetchTool struct{}

func newWebFetch() Tool { return webfetchTool{} }

type fetchArgs struct {
	URL string `json:"url"`
}

func (t webfetchTool) Def() (string, json.RawMessage) {
	return "webfetch", json.RawMessage(`{
  "description": "Fetch a web page over http(s) and return its text. HTML is stripped to readable text (script/style/nav dropped, JavaScript not executed — pages that need it degrade). text/plain passes through; anything binary is refused. Output caps at ` + fmt.Sprint(fetchCharMax) + ` chars with the cut declared.",
  "type": "object",
  "properties": {
    "url": {"type": "string", "description": "Absolute http or https URL."}
  },
  "required": ["url"]
}`)
}

func (t webfetchTool) Call(ctx context.Context, args json.RawMessage) string {
	a, ok := decodeArgs[fetchArgs](args)
	if !ok || a.URL == "" {
		return `error: arguments must be a JSON object like {"url": "https://example.com/doc"}`
	}
	resp, err := t.get(ctx, a.URL)
	if err != nil {
		return toolText(err)
	}
	defer resp.Body.Close()
	raw, bodyCut, err := readCapped(resp.Body)
	if err != nil {
		return toolText(fmt.Errorf("reading %s failed mid-body: %w", a.URL, err))
	}
	text, converted, err := extract(resp, raw)
	if err != nil {
		return toolText(err)
	}
	return fetchReport(resp, text, converted, bodyCut)
}

// fetchURL validates the argument URL: absolute http(s) only.
func fetchURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, fmt.Errorf("webfetch speaks http and https only — %q is not a usable URL", raw)
	}
	return u, nil
}

// get issues the plain GET (§2.3): per-request timeout and bounded
// redirect follows.
func (t webfetchTool) get(ctx context.Context, raw string) (*http.Response, error) {
	if _, err := fetchURL(raw); err != nil {
		return nil, err
	}
	client := &http.Client{
		Timeout: fetchTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= fetchMaxRedirects {
				return fmt.Errorf("stopped after %d redirects", fetchMaxRedirects)
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch of %s failed: %w", raw, err)
	}
	if resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, fmt.Errorf("%s answered HTTP %d %s", raw, resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	return resp, nil
}

// fetchReport trims the extracted text to the char cap and declares every
// cut — body cap, conversion, char cap — at the end of the result.
func fetchReport(resp *http.Response, text string, converted, bodyCut bool) string {
	out, charCut := cutRunes(text, fetchCharMax)
	tail := "\n[fetched " + resp.Request.URL.String()
	if converted {
		tail += "; HTML stripped to text — script/style/nav dropped, JavaScript not executed"
	}
	if bodyCut {
		tail += fmt.Sprintf("; raw body stopped at the %d-byte cap", fetchBodyMax)
	}
	if charCut {
		tail += fmt.Sprintf("; output capped at %d chars — the text continues", fetchCharMax)
	}
	return out + tail + "]"
}

// readCapped reads r up to fetchBodyMax bytes, reporting whether the cap
// cut anything; a transport error mid-body is an error, never silent
// partial content.
func readCapped(r io.Reader) (raw []byte, cut bool, err error) {
	raw, err = io.ReadAll(io.LimitReader(r, fetchBodyMax+1))
	if err != nil {
		return nil, false, err
	}
	if len(raw) > fetchBodyMax {
		return raw[:fetchBodyMax], true, nil
	}
	return raw, false, nil
}

// extract turns the response body into text per its content type (§2.3):
// text/plain passes through, HTML is stripped to readable text, anything
// else refuses as binary from the closed vocabulary.
func extract(resp *http.Response, raw []byte) (text string, converted bool, err error) {
	ctype, _, _ := mime.ParseMediaType(strings.TrimSpace(strings.ToLower(resp.Header.Get("Content-Type"))))
	switch ctype {
	case "text/html", "application/xhtml+xml":
		return htmlText(raw), true, nil
	case "text/plain", "":
		if bytes.IndexByte(raw, 0) >= 0 {
			return "", false, refuse(RefuseBinary, resp.Request.URL.String(), "%s served unlabeled binary content (NUL byte) — webfetch returns text only", resp.Request.URL)
		}
		return string(raw), false, nil
	default:
		return "", false, refuse(RefuseBinary, resp.Request.URL.String(), "%s serves %q — webfetch returns text only, not binaries", resp.Request.URL, ctype)
	}
}

// htmlText strips an HTML page to readable text: script, style, and nav
// dropped; block boundaries become newlines; runs of blank collapsed.
// Lossy but sufficient — no JS runs, and bytes are taken as UTF-8, so
// non-UTF-8 pages decode imperfectly.
func htmlText(raw []byte) string {
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return string(raw)
	}
	var b strings.Builder
	walkHTML(&b, doc)
	return tidyHTML(b.String())
}

// droppedElems carry no readable text.
var droppedElems = map[string]bool{
	"script": true, "style": true, "nav": true, "template": true, "noscript": true,
}

// blockElems break lines: their boundaries become newlines in the text.
var blockElems = map[string]bool{
	"address": true, "article": true, "aside": true, "blockquote": true,
	"caption": true, "dd": true, "details": true, "div": true, "dl": true,
	"dt": true, "fieldset": true, "figcaption": true, "figure": true,
	"footer": true, "form": true, "h1": true, "h2": true, "h3": true,
	"h4": true, "h5": true, "h6": true, "header": true, "hr": true,
	"li": true, "main": true, "ol": true, "option": true, "p": true,
	"pre": true, "section": true, "summary": true, "table": true,
	"tbody": true, "td": true, "textarea": true, "tfoot": true, "th": true,
	"thead": true, "tr": true, "ul": true,
}

func walkHTML(b *strings.Builder, n *html.Node) {
	if n.Type == html.ElementNode {
		if droppedElems[n.Data] {
			return
		}
		if blockElems[n.Data] {
			b.WriteByte('\n')
		}
	}
	if n.Type == html.TextNode {
		// Whitespace collapses to single spaces; the trailing space keeps
		// words apart across inline tags ("a<b>c</b>d" reads "a c d").
		b.WriteString(strings.Join(strings.Fields(n.Data), " "))
		b.WriteString(" ")
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walkHTML(b, c)
	}
	if n.Type == html.ElementNode && blockElems[n.Data] {
		b.WriteByte('\n')
	}
}

// tidyHTML drops per-line padding and runs of blank lines.
func tidyHTML(s string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" && (len(out) == 0 || out[len(out)-1] == "") {
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// cutRunes trims s to at most max runes, reporting whether it cut.
func cutRunes(s string, max int) (string, bool) {
	if utf8.RuneCountInString(s) <= max {
		return s, false
	}
	r := []rune(s)
	return string(r[:max]), true
}
