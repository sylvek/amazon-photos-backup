package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"amazon-photos-backup/internal/amazon"
)

// errDeviceRevoked means the refresh token itself was refused: the device
// was removed from the account, and only a new device login helps.
var errDeviceRevoked = errors.New("the registered device was removed from the Amazon account; run login-device again")

func (c Config) devicePath() string { return filepath.Join(c.StateDir, "device.json") }

func (c Config) deviceTLD() string {
	if c.TLD != "" {
		return c.TLD
	}
	return "fr"
}

func (c Config) deviceEndpoints(tld string) amazon.DeviceEndpoints {
	if c.BaseURL != "" { // tests
		return amazon.DeviceEndpoints{API: c.BaseURL, Site: c.BaseURL, CookieDomain: ".amazon." + tld}
	}
	return amazon.DeviceEndpointsFor(tld)
}

// loadDevice returns the registered device, or nil when there is none.
func loadDevice(cfg Config) (*amazon.Device, error) {
	data, err := os.ReadFile(cfg.devicePath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var dev amazon.Device
	if err := json.Unmarshal(data, &dev); err != nil || dev.RefreshToken == "" {
		return nil, fmt.Errorf("%s is unreadable; run login-device again", cfg.devicePath())
	}
	return &dev, nil
}

func saveDevice(cfg Config, dev amazon.Device) error {
	data, err := json.MarshalIndent(dev, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(cfg.StateDir, ".device-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), cfg.devicePath())
}

// canRenew says whether a session refused during a run should be renewed
// right away from the registered device.
func (d *Daemon) canRenew() bool {
	after := d.RenewAfter
	if after <= 0 {
		after = 10 * time.Minute
	}
	if !errors.Is(d.lastErr, amazon.ErrAuth) || errors.Is(d.lastErr, errDeviceRevoked) {
		return false
	}
	dev, err := loadDevice(d.Config)
	return err == nil && dev != nil && !d.lastRenewal.IsZero() && time.Since(d.lastRenewal) >= after
}

// LoginDevice registers this service as a device on the Amazon account,
// the way Amazon's mobile apps do, after the user signs in once in a
// browser. From then on, fresh cookies are obtained automatically.
func LoginDevice(ctx context.Context, cfg Config, in io.Reader, out io.Writer) error {
	tld := cfg.deviceTLD()
	dl, err := amazon.NewDeviceLogin(tld)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, `1. Open this address in a browser (any computer or phone):

%s

2. Sign in to Amazon (password, then the code if Amazon asks for one).
3. You end up on a page that looks like an error ("page not found").
   That is expected. Copy the full address of that page from the address bar.
4. Paste it here and press Enter:
`, dl.URL())
	line, err := bufio.NewReaderSize(in, 64<<10).ReadString('\n')
	if err != nil && line == "" {
		return fmt.Errorf("nothing was pasted: %w", err)
	}
	code, err := amazon.ParseAuthorizationCode(line)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	ep := cfg.deviceEndpoints(tld)
	reg, err := dl.Register(ctx, ep, code)
	if err != nil {
		return fmt.Errorf("%w (the code can only be used once and expires after a few minutes: start again)", err)
	}
	undo := func(cause error) error {
		if derr := amazon.Deregister(ctx, ep, reg.AccessToken); derr != nil {
			return fmt.Errorf("%w; the device could not be removed automatically (%v): remove \"Audible for iPhone\" from Your devices on Amazon", cause, derr)
		}
		return fmt.Errorf("%w; the device was removed from your account again, nothing was saved", cause)
	}

	// Check the whole chain before keeping anything: fresh cookies from
	// the refresh token, then Amazon Photos itself.
	cookies, err := amazon.ExchangeCookies(ctx, ep, reg.Device.RefreshToken)
	if err != nil {
		return undo(fmt.Errorf("the device was registered but Amazon does not renew its cookies: %w", err))
	}
	store := amazon.NewStore(cfg.cookiePath())
	if err := store.Load(); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	check := amazon.NewStore(filepath.Join(os.TempDir(), "unused"))
	check.Replace(store.Snapshot())
	check.Merge(cookies)
	base, err := cfg.baseURL(cookies)
	if err != nil {
		return undo(err)
	}
	client, err := amazon.NewClient(amazon.Options{BaseURL: base, Store: check, UserAgent: cfg.UserAgent, Retries: 2})
	if err != nil {
		return undo(err)
	}
	if err := client.KeepAlive(ctx); err != nil && errors.Is(err, amazon.ErrAuth) {
		return undo(fmt.Errorf("Amazon Photos refuses the device's session: %w", err))
	}
	if err := client.Check(ctx); err != nil {
		if errors.Is(err, amazon.ErrAuth) {
			return undo(fmt.Errorf("Amazon Photos refuses the device's session: %w", err))
		}
		return undo(fmt.Errorf("could not check the session with Amazon Photos: %w", err))
	}

	if err := saveDevice(cfg, reg.Device); err != nil {
		return undo(err)
	}
	store.Replace(check.Snapshot())
	if err := store.Save(); err != nil {
		return err
	}
	fmt.Fprintf(out, "\nDevice registered and Amazon Photos accepts its session. %s\n"+
		"From now on the service renews its cookies by itself. To revoke this access, remove\n"+
		"\"%s\" from Your devices on Amazon.\n", strings.TrimSpace(base), "Audible for iPhone")
	return nil
}
