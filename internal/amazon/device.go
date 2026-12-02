package amazon

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Device registration, as Amazon's mobile apps do it. The user signs in
// once in a browser; Amazon then hands out a refresh token that stays valid
// until the device is removed from the account, and that can be exchanged
// at any time for fresh website cookies. The app identity is that of the
// Audible iOS app, whose registration flow is public (github.com/mkb79/Audible).
const (
	deviceType    = "A2CZJZGLK2JJVM"
	appName       = "Audible"
	appVersion    = "4.60"
	osVersion     = "26.2"
	swVersion     = "46000856"
	deviceAppName = "Audible for iPhone"
)

type marketplace struct{ country, id string }

// marketplaces maps an Amazon site (fr, de, co.uk...) to the values the
// sign-in page expects.
var marketplaces = map[string]marketplace{
	"fr":     {"fr", "A2728XDNODOQ8T"},
	"de":     {"de", "AN7V1F1VY261K"},
	"com":    {"us", "AF2M0KC94RCEA"},
	"co.uk":  {"uk", "A2I9A3Q2GNFNGQ"},
	"ca":     {"ca", "A2CQZ5RBY40XE"},
	"it":     {"it", "A2N7FU2W2BU2ZC"},
	"com.au": {"au", "AN7EY7DTAW63G"},
	"in":     {"in", "AJO3FBRUE6J4S"},
	"co.jp":  {"jp", "A1QAP3MOU4173J"},
	"es":     {"es", "ALMIKO4SZCSAR"},
	"com.br": {"br", "A10J1VAYUDTYRN"},
}

// Device is what must be kept to stay signed in.
type Device struct {
	TLD          string    `json:"tld"`
	Serial       string    `json:"serial"`
	RefreshToken string    `json:"refresh_token"`
	Registered   time.Time `json:"registered"`
}

// DeviceEndpoints are the hosts involved. Production values come from
// DeviceEndpointsFor; tests point them at a fake server.
type DeviceEndpoints struct {
	API          string // https://api.amazon.fr
	Site         string // https://www.amazon.fr
	CookieDomain string // .amazon.fr
}

func DeviceEndpointsFor(tld string) DeviceEndpoints {
	return DeviceEndpoints{
		API:          "https://api.amazon." + tld,
		Site:         "https://www.amazon." + tld,
		CookieDomain: ".amazon." + tld,
	}
}

// DeviceLogin is one sign-in attempt: the serial and the PKCE verifier must
// be the same when the URL is shown and when the code is redeemed.
type DeviceLogin struct {
	TLD      string
	Serial   string
	Verifier string
}

func randomString(n int, alphabet string) (string, error) {
	out := make([]byte, n)
	for i := range out {
		k, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", err
		}
		out[i] = alphabet[k.Int64()]
	}
	return string(out), nil
}

func NewDeviceLogin(tld string) (*DeviceLogin, error) {
	if _, ok := marketplaces[tld]; !ok {
		return nil, fmt.Errorf("device sign-in is not supported for amazon.%s", tld)
	}
	serial, err := randomString(40, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789")
	if err != nil {
		return nil, err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	return &DeviceLogin{TLD: tld, Serial: serial, Verifier: base64.RawURLEncoding.EncodeToString(raw)}, nil
}

func (d *DeviceLogin) clientID() string {
	return hex.EncodeToString([]byte(d.Serial + "#" + deviceType))
}

// URL is the sign-in page to open in a browser.
func (d *DeviceLogin) URL() string {
	m := marketplaces[d.TLD]
	sum := sha256.Sum256([]byte(d.Verifier))
	q := url.Values{
		"openid.oa2.response_type":         {"code"},
		"openid.oa2.code_challenge_method": {"S256"},
		"openid.oa2.code_challenge":        {base64.RawURLEncoding.EncodeToString(sum[:])},
		"openid.return_to":                 {"https://www.amazon." + d.TLD + "/ap/maplanding"},
		"openid.assoc_handle":              {"amzn_audible_ios_" + m.country},
		"openid.identity":                  {"http://specs.openid.net/auth/2.0/identifier_select"},
		"pageId":                           {"amzn_audible_ios"},
		"accountStatusPolicy":              {"P1"},
		"openid.claimed_id":                {"http://specs.openid.net/auth/2.0/identifier_select"},
		"openid.mode":                      {"checkid_setup"},
		"openid.ns.oa2":                    {"http://www.amazon.com/ap/ext/oauth/2"},
		"openid.oa2.client_id":             {"device:" + d.clientID()},
		"openid.ns.pape":                   {"http://specs.openid.net/extensions/pape/1.0"},
		"marketPlaceId":                    {m.id},
		"openid.oa2.scope":                 {"device_auth_access"},
		"forceMobileLayout":                {"true"},
		"openid.ns":                        {"http://specs.openid.net/auth/2.0"},
		"openid.pape.max_auth_age":         {"0"},
	}
	return "https://www.amazon." + d.TLD + "/ap/signin?" + q.Encode()
}

// ParseAuthorizationCode takes the address of the page the browser ended on
// after signing in (or the bare code) and returns the authorization code.
func ParseAuthorizationCode(pasted string) (string, error) {
	s := strings.TrimSpace(pasted)
	if s == "" {
		return "", errors.New("nothing was pasted")
	}
	if !strings.Contains(s, "://") {
		if strings.ContainsAny(s, " /?&=") {
			return "", errors.New("this is neither the address of the final page nor a code")
		}
		return s, nil
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("cannot read the pasted address: %w", err)
	}
	code := u.Query().Get("openid.oa2.authorization_code")
	if code == "" {
		return "", errors.New("the pasted address has no authorization code: copy the address of the page shown after signing in (it contains /ap/maplanding)")
	}
	return code, nil
}

// Registration is the outcome of a successful device registration.
type Registration struct {
	Device      Device
	AccessToken string            // short-lived; used only to undo the registration
	Cookies     map[string]string // website cookies for the site
}

var deviceHTTP = &http.Client{Timeout: 60 * time.Second}

// amazonError extracts Amazon's error code from an auth API answer.
func amazonError(body []byte) string {
	var e struct {
		Response struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		} `json:"response"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &e) == nil {
		if e.Response.Error.Code != "" {
			return strings.TrimSpace(e.Response.Error.Code + " " + e.Response.Error.Message)
		}
		if e.Message != "" {
			return e.Message
		}
	}
	return strings.Join(strings.Fields(string(body[:min(len(body), 200)])), " ")
}

func post(ctx context.Context, url, contentType string, body []byte, header http.Header) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Accept", "application/json")
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := deviceHTTP.Do(req)
	if err != nil {
		return nil, 0, scrubErr(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return data, resp.StatusCode, err
}

// scrubErr drops anything after the URL in transport errors, which could
// otherwise echo form values.
func scrubErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s %s: %v", ue.Op, strings.SplitN(ue.URL, "?", 2)[0], ue.Err)
	}
	return err
}

type cookieList []struct {
	Name  string `json:"Name"`
	Value string `json:"Value"`
}

func (l cookieList) addTo(m map[string]string) {
	for _, c := range l {
		if c.Name != "" {
			m[c.Name] = strings.ReplaceAll(c.Value, `"`, "")
		}
	}
}

// Register redeems the authorization code and registers the device.
func (d *DeviceLogin) Register(ctx context.Context, ep DeviceEndpoints, code string) (Registration, error) {
	body, _ := json.Marshal(map[string]any{
		"requested_token_type": []string{"bearer", "mac_dms", "website_cookies", "store_authentication_cookie"},
		"cookies":              map[string]any{"website_cookies": []any{}, "domain": ep.CookieDomain},
		"registration_data": map[string]any{
			"domain":           "Device",
			"app_version":      appVersion,
			"device_serial":    d.Serial,
			"device_type":      deviceType,
			"device_name":      "%FIRST_NAME%%FIRST_NAME_POSSESSIVE_STRING%%DUPE_STRATEGY_1ST%" + deviceAppName,
			"os_version":       osVersion,
			"software_version": swVersion,
			"device_model":     "iPhone",
			"app_name":         appName,
		},
		"auth_data": map[string]any{
			"client_id":          d.clientID(),
			"authorization_code": code,
			"code_verifier":      d.Verifier,
			"code_algorithm":     "SHA-256",
			"client_domain":      "DeviceLegacy",
		},
		"requested_extensions": []string{"device_info", "customer_info"},
	})
	data, status, err := post(ctx, ep.API+"/auth/register", "application/json", body, nil)
	if err != nil {
		return Registration{}, fmt.Errorf("device registration: %w", err)
	}
	if status != http.StatusOK {
		return Registration{}, fmt.Errorf("device registration refused (HTTP %d): %s", status, amazonError(data))
	}
	var resp struct {
		Response struct {
			Success struct {
				Tokens struct {
					Bearer struct {
						AccessToken  string `json:"access_token"`
						RefreshToken string `json:"refresh_token"`
					} `json:"bearer"`
					WebsiteCookies cookieList `json:"website_cookies"`
				} `json:"tokens"`
			} `json:"success"`
		} `json:"response"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return Registration{}, fmt.Errorf("device registration: unexpected answer: %w", err)
	}
	tokens := resp.Response.Success.Tokens
	if tokens.Bearer.RefreshToken == "" {
		return Registration{}, errors.New("device registration: Amazon returned no refresh token")
	}
	reg := Registration{
		Device:      Device{TLD: d.TLD, Serial: d.Serial, RefreshToken: tokens.Bearer.RefreshToken, Registered: time.Now().UTC()},
		AccessToken: tokens.Bearer.AccessToken,
		Cookies:     map[string]string{},
	}
	tokens.WebsiteCookies.addTo(reg.Cookies)
	return reg, nil
}

// ExchangeCookies trades the refresh token for fresh website cookies. An
// error wrapping ErrAuth means the device is no longer registered.
func ExchangeCookies(ctx context.Context, ep DeviceEndpoints, refreshToken string) (map[string]string, error) {
	form := url.Values{
		"app_name":             {appName},
		"app_version":          {appVersion},
		"source_token":         {refreshToken},
		"requested_token_type": {"auth_cookies"},
		"source_token_type":    {"refresh_token"},
		"domain":               {ep.CookieDomain},
	}
	data, status, err := post(ctx, ep.Site+"/ap/exchangetoken/cookies", "application/x-www-form-urlencoded", []byte(form.Encode()), nil)
	if err != nil {
		return nil, fmt.Errorf("renewing cookies: %w", err)
	}
	if status == http.StatusBadRequest || status == http.StatusUnauthorized || status == http.StatusForbidden {
		return nil, fmt.Errorf("Amazon no longer accepts this device (HTTP %d %s): %w", status, amazonError(data), ErrAuth)
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("renewing cookies: HTTP %d %s", status, amazonError(data))
	}
	var resp struct {
		Response struct {
			Tokens struct {
				Cookies map[string]cookieList `json:"cookies"`
			} `json:"tokens"`
		} `json:"response"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("renewing cookies: unexpected answer: %w", err)
	}
	cookies := map[string]string{}
	for _, list := range resp.Response.Tokens.Cookies {
		list.addTo(cookies)
	}
	if len(cookies) == 0 {
		return nil, errors.New("renewing cookies: Amazon returned no cookies")
	}
	return cookies, nil
}

// Deregister removes the device from the account.
func Deregister(ctx context.Context, ep DeviceEndpoints, accessToken string) error {
	body, _ := json.Marshal(map[string]any{"deregister_all_existing_accounts": false})
	h := http.Header{}
	h.Set("x-amz-access-token", accessToken)
	data, status, err := post(ctx, ep.API+"/auth/deregister", "application/json", body, h)
	if err != nil {
		return fmt.Errorf("removing the device: %w", err)
	}
	if status != http.StatusOK {
		return fmt.Errorf("removing the device: HTTP %d %s", status, amazonError(data))
	}
	return nil
}
