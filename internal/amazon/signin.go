package amazon

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// SigninReport describes what happened when a request was allowed to go
// through Amazon's sign-in page, as a browser would. It holds no values.
type SigninReport struct {
	Hops         []string // "302 www.amazon.fr/ap/signin (Set-Cookie: a, b)"
	Renewed      bool     // Amazon issued a new auth cookie
	PasswordForm bool     // Amazon asked for a password
	Challenge    bool     // Amazon asked for a code, a captcha or another check
	Err          string
}

func (r SigninReport) String() string {
	var b strings.Builder
	for _, h := range r.Hops {
		fmt.Fprintf(&b, "  %s\n", h)
	}
	if r.Err != "" {
		fmt.Fprintf(&b, "  error: %s\n", r.Err)
	}
	switch {
	case r.Renewed:
		b.WriteString("  result: at-acbfr renewed without any password\n")
	case r.PasswordForm:
		b.WriteString("  result: Amazon asks for the password\n")
	case r.Challenge:
		b.WriteString("  result: Amazon asks for a verification (code or captcha)\n")
	default:
		b.WriteString("  result: no new auth cookie\n")
	}
	return b.String()
}

// authCookie reports whether a cookie name is one of Amazon's access tokens.
func authCookie(name string) bool {
	return strings.HasPrefix(name, "at-acb") || name == "at_main" || name == "at-main"
}

// FollowSignin requests path and follows every redirect, the sign-in page
// included, the way a browser does. With "keep me signed in", Amazon may
// answer the sign-in page with a fresh access token and send the browser
// back, without asking for anything.
func (c *Client) FollowSignin(ctx context.Context, path string) SigninReport {
	var r SigninReport
	ctx, cancel := context.WithTimeout(ctx, c.apiLimit)
	defer cancel()
	before := map[string]string{}
	for name, value := range c.store.Snapshot() {
		if authCookie(name) {
			before[name] = value
		}
	}
	hc := &http.Client{
		Jar:       c.http.Jar,
		Transport: c.http.Transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // followed by hand, to record each hop
		},
	}
	next, err := c.base.Parse(path)
	if err != nil {
		r.Err = err.Error()
		return r
	}
	var body []byte
	for hop := 0; hop < 15; hop++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, next.String(), nil)
		if err != nil {
			r.Err = err.Error()
			return r
		}
		req.Header.Set("User-Agent", c.userAgent)
		req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
		req.Header.Set("Accept-Language", "fr-FR,fr;q=0.9,en;q=0.8")
		if c.allowed(next) {
			if sid := c.store.Get("session-id"); sid != "" {
				req.Header.Set(sessionHeader, sid)
			}
		}
		resp, err := hc.Do(req)
		if err != nil {
			r.Err = scrub(err.Error())
			return r
		}
		var names []string
		for _, ck := range resp.Cookies() {
			names = append(names, ck.Name)
		}
		hopDesc := fmt.Sprintf("%d %s%s", resp.StatusCode, next.Host, next.Path)
		if len(names) > 0 {
			hopDesc += " (Set-Cookie: " + strings.Join(names, ", ") + ")"
		}
		r.Hops = append(r.Hops, hopDesc)
		loc := resp.Header.Get("Location")
		if resp.StatusCode >= 300 && resp.StatusCode < 400 && loc != "" {
			resp.Body.Close()
			if next, err = next.Parse(loc); err != nil {
				r.Err = err.Error()
				return r
			}
			continue
		}
		body, _ = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		break
	}
	for name, value := range c.store.Snapshot() {
		if authCookie(name) && value != "" && value != before[name] {
			r.Renewed = true
			r.Hops = append(r.Hops, name+" renewed")
		}
	}
	lower := bytes.ToLower(body)
	r.PasswordForm = bytes.Contains(lower, []byte(`type="password"`)) || bytes.Contains(lower, []byte("ap_password"))
	for _, marker := range []string{"captcha", "auth-mfa", "otpcode", "cvf", "verification"} {
		if bytes.Contains(lower, []byte(marker)) {
			r.Challenge = true
		}
	}
	return r
}
