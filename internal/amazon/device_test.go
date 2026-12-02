package amazon_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"testing"

	"amazon-photos-backup/internal/amazon"
	"amazon-photos-backup/internal/amazon/amazontest"
)

func TestDeviceLoginURL(t *testing.T) {
	dl, err := amazon.NewDeviceLogin("fr")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dl.URL())
	if err != nil {
		t.Fatal(err)
	}
	if u.Host != "www.amazon.fr" || u.Path != "/ap/signin" {
		t.Errorf("sign-in URL = %s", u)
	}
	q := u.Query()
	sum := sha256.Sum256([]byte(dl.Verifier))
	want := map[string]string{
		"openid.oa2.client_id":             "device:" + hex.EncodeToString([]byte(dl.Serial+"#A2CZJZGLK2JJVM")),
		"openid.oa2.code_challenge":        base64.RawURLEncoding.EncodeToString(sum[:]),
		"openid.oa2.code_challenge_method": "S256",
		"openid.oa2.response_type":         "code",
		"openid.return_to":                 "https://www.amazon.fr/ap/maplanding",
		"openid.assoc_handle":              "amzn_audible_ios_fr",
		"marketPlaceId":                    "A2728XDNODOQ8T",
		"openid.oa2.scope":                 "device_auth_access",
		"pageId":                           "amzn_audible_ios",
	}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	if len(dl.Serial) != 40 || len(dl.Verifier) < 43 {
		t.Errorf("serial %d chars, verifier %d chars", len(dl.Serial), len(dl.Verifier))
	}
	other, _ := amazon.NewDeviceLogin("fr")
	if other.Serial == dl.Serial || other.Verifier == dl.Verifier {
		t.Errorf("serial and verifier must be random")
	}
	if _, err := amazon.NewDeviceLogin("xx"); err == nil {
		t.Errorf("unknown site accepted")
	}
}

func TestParseAuthorizationCode(t *testing.T) {
	good := map[string]string{
		"https://www.amazon.fr/ap/maplanding?openid.oa2.authorization_code=ANxyz123&openid.mode=id_res": "ANxyz123",
		"  https://www.amazon.fr/ap/maplanding?a=b&openid.oa2.authorization_code=ANabc  \n":             "ANabc",
		"ANdirect": "ANdirect",
	}
	for in, want := range good {
		got, err := amazon.ParseAuthorizationCode(in)
		if err != nil || got != want {
			t.Errorf("ParseAuthorizationCode(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "https://www.amazon.fr/ap/maplanding?openid.mode=cancel", "https://www.amazon.fr/ap/signin?x=1", "not a code"} {
		if got, err := amazon.ParseAuthorizationCode(bad); err == nil {
			t.Errorf("ParseAuthorizationCode(%q) = %q, want error", bad, got)
		}
	}
}

func deviceEndpoints(f *amazontest.Fake) amazon.DeviceEndpoints {
	return amazon.DeviceEndpoints{API: f.URL(), Site: f.URL(), CookieDomain: ".amazon.fr"}
}

func TestRegisterExchangeDeregister(t *testing.T) {
	f := amazontest.New(t)
	ctx := context.Background()
	dl, _ := amazon.NewDeviceLogin("fr")
	ep := deviceEndpoints(f)

	if _, err := dl.Register(ctx, ep, "wrong-code"); err == nil {
		t.Fatal("a wrong code was accepted")
	}
	reg, err := dl.Register(ctx, ep, "good-code")
	if err != nil {
		t.Fatal(err)
	}
	if reg.Device.RefreshToken == "" || reg.Device.Serial != dl.Serial || reg.AccessToken == "" {
		t.Errorf("registration = %+v", reg)
	}
	if reg.Cookies["at-acbfr"] != "minted-1" {
		t.Errorf("cookies = %v, want unquoted at-acbfr", reg.Cookies)
	}

	cookies, err := amazon.ExchangeCookies(ctx, ep, reg.Device.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if cookies["at-acbfr"] != "minted-2" || cookies["ubid-acbfr"] != "ubid-1" {
		t.Errorf("exchanged cookies = %v", cookies)
	}

	if err := amazon.Deregister(ctx, ep, reg.AccessToken); err != nil {
		t.Fatal(err)
	}
	_, err = amazon.ExchangeCookies(ctx, ep, reg.Device.RefreshToken)
	if !errors.Is(err, amazon.ErrAuth) {
		t.Errorf("exchange after deregistration: got %v, want ErrAuth", err)
	}
	if err != nil && strings.Contains(err.Error(), reg.Device.RefreshToken) {
		t.Errorf("error leaks the refresh token: %v", err)
	}
}
