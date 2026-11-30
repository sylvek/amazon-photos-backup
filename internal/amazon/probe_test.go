package amazon_test

import (
	"context"
	"strings"
	"testing"

	"amazon-photos-backup/internal/amazon/amazontest"
)

func TestProbeDescribesWithoutValues(t *testing.T) {
	f := amazontest.New(t)
	f.RotateSessionID = true
	c, _ := newClient(t, f, f.Cookies())

	r := c.Probe(context.Background(), "/photos/auth/token")
	if r.Status != 200 || !strings.Contains(r.ContentType, "json") {
		t.Fatalf("probe = %+v", r)
	}
	text := r.String()
	for _, want := range []string{
		"access_token: string",
		"same value as cookie at-acbfr",
		"expires_in: number 3600",
		"Set-Cookie session-id",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("report lacks %q:\n%s", want, text)
		}
	}
	for _, secret := range []string{"valid-token", "rot-1", "111-2222222"} {
		if strings.Contains(text, secret) {
			t.Errorf("report leaks %q:\n%s", secret, text)
		}
	}
}

func TestProbeReportsSigninRedirect(t *testing.T) {
	f := amazontest.New(t)
	bad := f.Cookies()
	bad["at-acbfr"] = "expired"
	c, _ := newClient(t, f, bad)
	r := c.Probe(context.Background(), "/photos/")
	if r.Err == "" || !strings.Contains(r.String(), "sign-in") {
		t.Errorf("redirect to sign-in not reported: %s", r.String())
	}
}
