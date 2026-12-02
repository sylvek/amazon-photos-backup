package daemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amazon-photos-backup/internal/amazon"
	"amazon-photos-backup/internal/amazon/amazontest"
)

const pastedURL = "https://www.amazon.fr/ap/maplanding?openid.oa2.authorization_code=good-code&openid.mode=id_res\n"

func loginDevice(t *testing.T, cfg Config) string {
	t.Helper()
	var out bytes.Buffer
	if err := LoginDevice(context.Background(), cfg, strings.NewReader(pastedURL), &out); err != nil {
		t.Fatalf("login-device: %v\n%s", err, out.String())
	}
	return out.String()
}

func TestLoginDeviceSavesDeviceAndCookies(t *testing.T) {
	f := amazontest.New(t)
	cfg := testConfig(t, f)
	out := loginDevice(t, cfg)

	if !strings.Contains(out, "https://www.amazon.fr/ap/signin?") {
		t.Errorf("sign-in URL not shown:\n%s", out)
	}
	if !strings.Contains(out, "Amazon Photos accepts") {
		t.Errorf("success not confirmed:\n%s", out)
	}
	for _, secret := range []string{"Atnr|", "refresh-1", "minted-"} {
		if strings.Contains(out, secret) {
			t.Errorf("output leaks %q", secret)
		}
	}
	fi, err := os.Stat(filepath.Join(cfg.StateDir, "device.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("device.json missing or not 0600: %v", err)
	}
	if _, err := Once(context.Background(), cfg, quiet); err != nil {
		t.Fatalf("backup after device login: %v", err)
	}
}

func TestLoginDeviceUndoesWhenPhotosRefuses(t *testing.T) {
	f := amazontest.New(t)
	f.RejectDeviceCookies = true
	cfg := testConfig(t, f)
	var out bytes.Buffer
	err := LoginDevice(context.Background(), cfg, strings.NewReader(pastedURL), &out)
	if err == nil || !strings.Contains(err.Error(), "Amazon Photos refuses") {
		t.Fatalf("got %v, want a clear refusal", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.StateDir, "device.json")); err == nil {
		t.Errorf("device saved although it does not work")
	}
	f.Update(func(f *amazontest.Fake) {
		if f.Deregistrations != 1 {
			t.Errorf("the useless device was not removed from the account (%d deregistrations)", f.Deregistrations)
		}
	})
}

func TestLoginDeviceRejectsBadPaste(t *testing.T) {
	f := amazontest.New(t)
	cfg := testConfig(t, f)
	err := LoginDevice(context.Background(), cfg, strings.NewReader("https://www.amazon.fr/ap/signin?oops\n"), &bytes.Buffer{})
	if err == nil {
		t.Fatal("a paste without code was accepted")
	}
	f.Update(func(f *amazontest.Fake) {
		if f.Registrations != 0 {
			t.Errorf("registered despite a bad paste")
		}
	})
}

func TestDeviceModeRenewsExpiredSession(t *testing.T) {
	f := amazontest.New(t)
	f.AddNode("id-a", "a.jpg", "2023-05-01T10:00:00Z", []byte("AAA"))
	cfg := testConfig(t, f)
	loginDevice(t, cfg)
	if _, err := Once(context.Background(), cfg, quiet); err != nil {
		t.Fatal(err)
	}
	// Amazon stops accepting the token, as it does after about two days.
	f.Update(func(f *amazontest.Fake) { f.ValidAT = "something-else" })
	f.AddNode("id-b", "b.jpg", "2023-06-01T10:00:00Z", []byte("BBB"))
	if _, err := Once(context.Background(), cfg, quiet); err != nil {
		t.Fatalf("expired token not renewed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.BackupDir, "2023", "06", "b.jpg")); err != nil {
		t.Errorf("new photo not backed up after renewal")
	}
	if st, _ := LoadStatus(cfg); st.State != StateOK {
		t.Errorf("state = %q, want ok", st.State)
	}
}

func TestDeviceRevokedIsAuthRequired(t *testing.T) {
	f := amazontest.New(t)
	cfg := testConfig(t, f)
	loginDevice(t, cfg)
	f.Update(func(f *amazontest.Fake) { f.RefreshToken = "" }) // removed from "Your devices"
	_, err := Once(context.Background(), cfg, quiet)
	if !errors.Is(err, amazon.ErrAuth) {
		t.Fatalf("got %v, want ErrAuth", err)
	}
	if st, _ := LoadStatus(cfg); st.State != StateAuthRequired {
		t.Errorf("state = %q, want auth_required", st.State)
	}
}

func TestDeviceModeRecoversWhenTokenDiesMidRun(t *testing.T) {
	f := amazontest.New(t)
	for _, id := range []string{"n0", "n1", "n2", "n3", "n4", "n5"} {
		f.AddNode(id, id+".jpg", "2023-05-01T10:00:00Z", []byte("content "+id))
	}
	cfg := testConfig(t, f)
	cfg.Concurrency = 1
	loginDevice(t, cfg)
	f.Update(func(f *amazontest.Fake) { f.ExpireAfter = 2 })

	d := &Daemon{Config: cfg, Log: quiet, AuthPoll: 10 * time.Millisecond, RenewAfter: time.Nanosecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	waitFor(t, "all files despite the expiry", func() bool {
		matches, _ := filepath.Glob(filepath.Join(cfg.BackupDir, "2023", "05", "*.jpg"))
		return len(matches) == 6
	})
	cancel()
	<-done
}
