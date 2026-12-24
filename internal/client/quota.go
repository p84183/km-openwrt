package client

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/p84183/km-openwrt/internal/api"
)

// quotaEvery: the daemon asks again on a reconnect only after this long
const quotaEvery = 10 * time.Minute

// Quota is <state_dir>/quota.json: the remaining days and data, for LuCI.
type Quota struct {
	api.Left
	Updated int64 `json:"updated"`
}

// FetchQuota asks the API how much is left and saves it to quota.json.
func FetchQuota(ctx context.Context, a *api.Client, cfg *Config, token string) (Quota, error) {
	l, err := a.LeftDayAndData(ctx, cfg.Account, token)
	if err != nil {
		return Quota{}, err
	}
	q := Quota{l, time.Now().Unix()}
	b, _ := json.Marshal(q)
	return q, writeState(cfg.StateDir, "quota.json", b, 0o644)
}

// RefreshQuota is "kmvpn quota" (LuCI's refresh button). It runs beside
// the daemon or without it and never brings the VPN up. It uses the
// configured token or the one the daemon last got (token file), and logs
// in with the password, as a daemon start does, only when it has neither
// or the API refuses it. An API refusal comes back as the server's text.
func RefreshQuota(ctx context.Context, cfg *Config) (Quota, error) {
	q, err := refreshQuota(ctx, cfg)
	var ae *api.APIError
	if errors.As(err, &ae) && ae.Msg != "" {
		err = errors.New(ae.Msg)
	}
	return q, err
}

func refreshQuota(ctx context.Context, cfg *Config) (Quota, error) {
	a := newAPI(cfg)
	token := cfg.Token
	if token == "" {
		b, _ := os.ReadFile(filepath.Join(cfg.StateDir, "token"))
		token = strings.TrimSpace(string(b))
	}
	if token != "" {
		q, err := FetchQuota(ctx, a, cfg, token)
		var ae *api.APIError
		if err == nil || cfg.Password == "" || !errors.As(err, &ae) {
			return q, err
		}
	}
	if cfg.Password == "" {
		return Quota{}, errors.New("沒有可用的 token，請設定密碼或 token")
	}
	acc, err := a.Login(ctx, cfg.Account, cfg.Password)
	if err != nil {
		return Quota{}, err
	}
	_ = saveToken(cfg.StateDir, acc.Token)
	return FetchQuota(ctx, a, cfg, acc.Token)
}

// a variable so tests can trust their TLS server
var newAPI = func(cfg *Config) *api.Client {
	return api.New(cfg.APIURL, cfg.DomainFallback, cfg.ClientType, cfg.Lang, cfg.AppVersion)
}

// saveToken keeps the token from a password login in the state dir
// (tmpfs, root only), so "kmvpn quota" does not log in again.
func saveToken(dir, token string) error {
	return writeState(dir, "token", []byte(token), 0o600)
}

// writeState replaces <dir>/<name> in one step; the tmp name carries the
// pid, as the daemon and "kmvpn quota" may write at the same time.
func writeState(dir, name string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := filepath.Join(dir, name)
	tmp := path + ".tmp." + strconv.Itoa(os.Getpid())
	err := os.WriteFile(tmp, b, mode)
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}
