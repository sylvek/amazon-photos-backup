package amazon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ProbeResult describes one answer from Amazon without any secret in it:
// status, cookies set (names only), and the shape of a JSON body.
type ProbeResult struct {
	Path        string
	Status      int
	ContentType string
	Err         string
	SetCookies  []string // "name domain=… path=… expires=…"
	Fields      []string // "key: type …" for each top-level JSON field
}

func (r ProbeResult) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "GET %s\n", r.Path)
	if r.Err != "" {
		fmt.Fprintf(&b, "  error: %s\n", r.Err)
	}
	if r.Status != 0 {
		fmt.Fprintf(&b, "  status: %d, content-type: %s\n", r.Status, r.ContentType)
	}
	for _, c := range r.SetCookies {
		fmt.Fprintf(&b, "  Set-Cookie %s\n", c)
	}
	for _, f := range r.Fields {
		fmt.Fprintf(&b, "  field %s\n", f)
	}
	return b.String()
}

// Probe performs a GET on the Amazon site with the session and describes
// the answer. It is a diagnostic: secrets are reduced to their length, a
// short non-secret prefix, and which stored cookie, if any, holds the same
// value.
func (c *Client) Probe(ctx context.Context, path string) ProbeResult {
	r := ProbeResult{Path: path}
	ctx, cancel := context.WithTimeout(ctx, c.apiLimit)
	defer cancel()
	u := *c.base
	if p, q, ok := strings.Cut(path, "?"); ok {
		u.Path, u.RawQuery = p, q
	} else {
		u.Path = path
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		r.Err = err.Error()
		return r
	}
	req.Header.Set("User-Agent", c.userAgent)
	req.Header.Set("Accept", "application/json, text/html;q=0.9, */*;q=0.8")
	req.Header.Set("Accept-Language", "fr-FR,fr;q=0.9,en;q=0.8")
	if sid := c.store.Get("session-id"); sid != "" {
		req.Header.Set(sessionHeader, sid)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		r.Err = scrub(err.Error())
		return r
	}
	defer resp.Body.Close()
	r.Status = resp.StatusCode
	r.ContentType = resp.Header.Get("Content-Type")
	for _, ck := range resp.Cookies() {
		desc := ck.Name
		if ck.Domain != "" {
			desc += " domain=" + ck.Domain
		}
		if ck.Path != "" {
			desc += " path=" + ck.Path
		}
		if !ck.Expires.IsZero() {
			desc += " expires=" + ck.Expires.UTC().Format(time.RFC3339)
		}
		if ck.MaxAge != 0 {
			desc += " max-age=" + strconv.Itoa(ck.MaxAge)
		}
		if ck.Value == "" {
			desc += " (empty value)"
		}
		r.SetCookies = append(r.SetCookies, desc)
	}
	if strings.Contains(r.ContentType, "json") {
		var body map[string]any
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err == nil {
			r.Fields = c.describeFields(body)
		}
	}
	return r
}

// scrub removes query strings from URLs quoted in an error message: signed
// URLs carry credentials.
func scrub(msg string) string {
	fields := strings.Fields(msg)
	for i, f := range fields {
		if u, err := url.Parse(strings.Trim(f, `"`)); err == nil && u.Host != "" && u.RawQuery != "" {
			fields[i] = strings.Replace(f, "?"+u.RawQuery, "?…", 1)
		}
	}
	return strings.Join(fields, " ")
}

func (c *Client) describeFields(body map[string]any) []string {
	cookies := c.store.Snapshot()
	keys := make([]string, 0, len(body))
	for k := range body {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		switch v := body[k].(type) {
		case string:
			desc := fmt.Sprintf("%s: string, %d chars", k, len(v))
			if p, _, ok := strings.Cut(v, "|"); ok && len(p) <= 6 {
				desc += ", starts with " + p + "|"
			}
			for name, value := range cookies {
				if value != "" && strings.Trim(value, `"`) == v {
					desc += ", same value as cookie " + name
				}
			}
			out = append(out, desc)
		case float64:
			out = append(out, fmt.Sprintf("%s: number %v", k, v)) // numbers (lifetimes, counts) are not secret
		case bool:
			out = append(out, fmt.Sprintf("%s: bool %v", k, v))
		case nil:
			out = append(out, k+": null")
		default:
			out = append(out, fmt.Sprintf("%s: %T", k, v))
		}
	}
	return out
}
