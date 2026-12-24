package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/p84183/km-openwrt/internal/api"
)

// "kmvpn quota": the daemon's token first, a password login only when
// there is none or the API refuses it; the API's refusal text is shown.
func TestRefreshQuota(t *testing.T) {
	var calls []string
	good := "tk1"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		calls = append(calls, strings.TrimPrefix(r.URL.Path, "/Member/")+":"+q.Get("Token"))
		switch {
		case r.URL.Path == "/Member/Login" && q.Get("LoginPwd") == "pw":
			fmt.Fprintf(w, `{"Status":1,"Data":{"Account":42,"Token":%q}}`, good)
		case r.URL.Path == "/Member/GetLeftDayAndData" && q.Get("Token") == good:
			fmt.Fprint(w, `{"Status":1,"Data":{"LeftDayStr":"30天","LeftDataStr":"9.5GB"}}`)
		default:
			fmt.Fprint(w, `{"Status":0,"Msg":"登入已失效"}`)
		}
	}))
	defer srv.Close()
	old := newAPI
	defer func() { newAPI = old }()
	newAPI = func(cfg *Config) *api.Client {
		a := old(cfg)
		a.HTTP = srv.Client()
		return a
	}
	cfg := &Config{Account: 42, Password: "pw", APIURL: srv.URL, StateDir: t.TempDir()}
	cfg.setDefaults()
	run := func(want ...string) Quota {
		t.Helper()
		calls = nil
		q, err := RefreshQuota(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(calls, " ") != strings.Join(want, " ") {
			t.Fatalf("calls %v, want %v", calls, want)
		}
		return q
	}

	// VPN never ran: log in, keep the token (root only) and the answer
	q := run("Login:", "GetLeftDayAndData:tk1")
	if q.Days != "30天" || q.Data != "9.5GB" || q.Updated == 0 {
		t.Fatalf("quota %+v", q)
	}
	if fi, err := os.Stat(filepath.Join(cfg.StateDir, "token")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("token file %v %v", fi, err)
	}
	var saved Quota
	b, _ := os.ReadFile(filepath.Join(cfg.StateDir, "quota.json"))
	if json.Unmarshal(b, &saved) != nil || saved != q {
		t.Fatalf("quota.json %s", b)
	}
	// the saved (or daemon's) token: no new login
	run("GetLeftDayAndData:tk1")
	// refused: log in once more
	good = "tk2"
	run("GetLeftDayAndData:tk1", "Login:", "GetLeftDayAndData:tk2")

	// token only: no login, the server's text comes back
	cfg.Password, cfg.Token = "", "bad"
	if _, err := RefreshQuota(context.Background(), cfg); err == nil || api.Text(err) != "登入已失效" {
		t.Fatalf("err %v", err)
	}
}
