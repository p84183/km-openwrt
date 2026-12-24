package main

// The web form: running without -config (a double-click) serves a
// form on 127.0.0.1 under a random token path and opens the browser.
// It builds the same config the CLI reads, runs the same
// installConfig flow, and can save the config to
// ./kmvpn-installer.json for the next run to prefill from. Secrets
// are never rendered into the page itself. The
// exceptions are the root and account passwords, which prefill
// returns so their fields can show them (behind eye toggles)
// instead of staying blank; they still never appear in the page
// source, a URL, or a log, and only reach the page over the
// token-guarded loopback API. The form
// has no feed token field (the default feed is public): a saved
// config's feed_token is neither reused nor written back by the
// form; it stays available to the CLI config for private feeds.

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/p84183/km-openwrt/internal/api"
	"github.com/p84183/km-openwrt/internal/settingsfile"
)

//go:embed form.html
var formHTML []byte

const defaultConfigPath = "kmvpn-installer.json"

type installFunc func(c *config, password, knownHosts string, out io.Writer, confirm func(addr, fingerprint string) bool) error

type webServer struct {
	token      string
	knownHosts string
	configPath string
	install    installFunc
	fetchLines func(ctx context.Context) ([]api.Line, error)
	newAPI     func(apiURL string) *api.Client // for "quota" (tests swap it)
	srv        *http.Server
	lines      []api.Line // cached after the first successful fetch

	mu        sync.Mutex
	draft     map[string]string // last form state the page sent, memory only, for refresh
	saved     *config           // config loaded at startup / last saved, for prefill and secret reuse
	loadErr   string            // why the existing config could not be loaded, shown on the page
	running   bool
	done      bool
	success   bool
	err       string
	log       []string
	pendingFP string // host key fingerprint awaiting confirmation
	pendingIn string // its router address
	pendingCh chan bool
}

func newWebServer(knownHosts, configPath string, install installFunc) (*webServer, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	w := &webServer{token: hex.EncodeToString(b), knownHosts: knownHosts, configPath: configPath, install: install,
		// Like scripts/update-lines.sh (the app before login):
		// GetLines needs no account, Account=0, on the official
		// https API address. The form cannot change that address,
		// and no password is involved at all.
		fetchLines: func(ctx context.Context) ([]api.Line, error) {
			return api.New("", false, 2, "zh_tw", "1.9").GetLines(ctx, 0)
		},
		newAPI: func(apiURL string) *api.Client { return api.New(apiURL, false, 2, "zh_tw", "1.9") }}
	if _, err := os.Stat(configPath); err == nil {
		// Parse and validate, but a hand-written file may
		// legitimately have no settings yet: prefill its fields
		// instead of calling it corrupt.
		c, err := parseConfig(configPath)
		if err == nil {
			err = validateConfig(c, false)
		}
		if err != nil {
			w.loadErr = err.Error() // corrupt config: show it, let the form overwrite
		} else {
			w.saved = c
		}
	}
	return w, nil
}

// runWeb serves the form until the user closes it from the page.
func runWeb(knownHosts string, out io.Writer) error {
	w, err := newWebServer(knownHosts, defaultConfigPath, installConfig)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0") // loopback only, random port
	if err != nil {
		return err
	}
	// Assign srv before the browser can reach the page, so an
	// immediate close cannot be answered before Serve starts.
	w.srv = &http.Server{Handler: w.handler(), ReadHeaderTimeout: 10 * time.Second}
	url := "http://" + ln.Addr().String() + "/" + w.token + "/"
	fmt.Fprintf(out, "kmvpn 安裝器 %s\n安裝表單: %s\n（只在本機開啟，裝完在頁面按「關閉」結束）\n", version, url)
	if err := openBrowser(url); err != nil {
		fmt.Fprintf(out, "無法自動開啟瀏覽器，請自己貼上上面的網址\n")
	}
	if err := w.srv.Serve(ln); err != http.ErrServerClosed {
		return err
	}
	return nil
}

func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}

func (w *webServer) handler() http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		// DNS-rebinding guard: only our own loopback Host is served.
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil || (host != "127.0.0.1" && host != "localhost") {
			http.Error(rw, "forbidden", http.StatusForbidden)
			return
		}
		rest, ok := strings.CutPrefix(r.URL.Path, "/"+w.token+"/")
		if !ok {
			http.NotFound(rw, r)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && origin != "http://"+r.Host {
			http.Error(rw, "forbidden", http.StatusForbidden)
			return
		}
		rw.Header().Set("Cache-Control", "no-store")
		rw.Header().Set("Referrer-Policy", "no-referrer") // the token is in the path
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		rw.Header().Set("Content-Security-Policy",
			"default-src 'self'; img-src data:; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		switch {
		case rest == "" && r.Method == http.MethodGet:
			rw.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = rw.Write(bytes.ReplaceAll(formHTML, []byte("{{VERSION}}"), []byte(html.EscapeString(version))))
		case rest == "prefill" && r.Method == http.MethodGet:
			writeJSON(rw, http.StatusOK, w.prefill())
		case rest == "lines" && r.Method == http.MethodGet:
			w.handleLines(rw, r)
		case rest == "quota" && r.Method == http.MethodPost:
			w.handleQuota(rw, r)
		case rest == "install" && r.Method == http.MethodPost:
			w.handleInstall(rw, r)
		case rest == "status" && r.Method == http.MethodGet:
			writeJSON(rw, http.StatusOK, w.status())
		case rest == "hostkey" && r.Method == http.MethodPost:
			w.handleHostKey(rw, r)
		case rest == "save" && r.Method == http.MethodPost:
			w.handleSave(rw, r)
		case rest == "draft" && r.Method == http.MethodPost:
			w.handleDraft(rw, r)
		case rest == "close" && r.Method == http.MethodPost:
			w.handleClose(rw)
		default:
			http.NotFound(rw, r)
		}
	})
}

func writeJSON(rw http.ResponseWriter, code int, v any) {
	rw.Header().Set("Content-Type", "application/json; charset=utf-8")
	rw.WriteHeader(code)
	_ = json.NewEncoder(rw).Encode(v)
}

func writeErr(rw http.ResponseWriter, code int, err error) {
	writeJSON(rw, code, map[string]string{"error": err.Error()})
}

// settingsFields is the part of the shared settings document the
// form manages; everything else is left to the router's values.
type settingsFields struct {
	Enabled     bool
	Account     string
	Password    string
	LineID      int
	ServerID    int
	Mode        string
	KillSwitch  bool
	DNSRedirect bool
	BlockIPv6   bool
	NTPDirect   bool
}

func parseSettings(raw json.RawMessage) settingsFields {
	// Form defaults: smart mode, VPN on after install; protections
	// match LuCI. Saved values below override, incl. global/false.
	f := settingsFields{Enabled: true, Mode: "smart", KillSwitch: true, BlockIPv6: true, NTPDirect: true}
	var s struct {
		Settings struct {
			VPN struct {
				Enabled     *bool   `json:"enabled"`
				Account     *string `json:"account"`
				Password    *string `json:"password"`
				LineID      *int    `json:"line_id"`
				ServerID    *int    `json:"server_id"`
				Mode        *string `json:"mode"`
				KillSwitch  *bool   `json:"kill_switch"`
				DNSRedirect *bool   `json:"dns_redirect"`
				BlockIPv6   *bool   `json:"block_ipv6"`
				NTPDirect   *bool   `json:"ntp_direct"`
			} `json:"vpn"`
		} `json:"settings"`
	}
	if json.Unmarshal(raw, &s) != nil {
		return f
	}
	v := s.Settings.VPN
	if v.Enabled != nil {
		f.Enabled = *v.Enabled
	}
	if v.Account != nil {
		f.Account = *v.Account
	}
	if v.Password != nil {
		f.Password = *v.Password
	}
	if v.LineID != nil {
		f.LineID = *v.LineID
	}
	if v.ServerID != nil {
		f.ServerID = *v.ServerID
	}
	if v.Mode != nil && (*v.Mode == "global" || *v.Mode == "smart") {
		f.Mode = *v.Mode // anything else keeps the default, not a blank select
	}
	if v.KillSwitch != nil {
		f.KillSwitch = *v.KillSwitch
	}
	if v.DNSRedirect != nil {
		f.DNSRedirect = *v.DNSRedirect
	}
	if v.BlockIPv6 != nil {
		f.BlockIPv6 = *v.BlockIPv6
	}
	if v.NTPDirect != nil {
		f.NTPDirect = *v.NTPDirect
	}
	return f
}

// prefill returns the form values from the saved config. The root
// and account passwords are returned so the page can prefill
// their fields (see the package comment).
func (w *webServer) prefill() map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, statErr := os.Stat(w.configPath)
	out := map[string]any{
		"config_exists": statErr == nil,
		"load_error":    w.loadErr,
	}
	if w.saved == nil {
		if w.draft != nil {
			out["draft"] = w.draft
		}
		return out
	}
	f := parseSettings(w.saved.Settings)
	out["router"] = w.saved.Router
	out["ssh_port"] = w.saved.SSHPort
	out["account"] = f.Account
	out["line_id"] = f.LineID
	out["server_id"] = f.ServerID
	out["mode"] = f.Mode
	out["enabled"] = f.Enabled
	out["kill_switch"] = f.KillSwitch
	out["dns_redirect"] = f.DNSRedirect
	out["block_ipv6"] = f.BlockIPv6
	out["ntp_direct"] = f.NTPDirect
	out["root_password"] = w.saved.RootPassword
	out["password"] = f.Password
	out["feed_url"] = w.saved.FeedURL // shown on the page, not silently reused
	if w.draft != nil {
		out["draft"] = w.draft
	}
	return out
}

// draftFields is the form state kept in memory so a page refresh
// restores what was typed, passwords included. Memory only: never
// written to a file, gone when the installer exits.
var draftFields = []string{
	"router", "ssh_port", "root_password", "root_password_prefilled",
	"account", "password", "password_prefilled", "line", "line_id",
	"server_id", "manual_line", "mode", "enabled", "kill_switch",
	"dns_redirect", "block_ipv6", "ntp_direct",
}

func (w *webServer) handleDraft(rw http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(rw, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeErr(rw, http.StatusBadRequest, fmt.Errorf("表單格式錯誤"))
		return
	}
	d := make(map[string]string, len(draftFields))
	for _, k := range draftFields {
		d[k] = r.Form.Get(k)
	}
	w.mu.Lock()
	w.draft = d
	w.mu.Unlock()
	writeJSON(rw, http.StatusOK, map[string]bool{"ok": true})
}

// formConfig builds the installer config from the submitted form.
// There is no feed token: any saved one is dropped, not reused or
// written back (CLI config keeps it).
// The root and account passwords are prefilled, so blank means
// the user cleared the field and the saved value is not reused;
// an untouched prefilled value (root_password_prefilled=1 /
// password_prefilled=1, cleared by the page on any edit) is
// likewise refused unless it still equals the saved password for
// the same router and port (root) or the same account (account),
// so a stale tab cannot silently carry an old password to another
// router/account or over a newer saved one. The markers are not
// an attacker boundary — whoever holds the form token can read
// the prefill anyway — they only distinguish "carried over
// untouched" from "typed on purpose".
func formConfig(v url.Values, saved *config) (*config, error) {
	port := 22
	if s := strings.TrimSpace(v.Get("ssh_port")); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			return nil, fmt.Errorf("SSH port 要是數字")
		}
		port = n
	}
	// The line menu submits LuCI's values: "0" automatic, "<LineId>"
	// a country (any of its lines, server_id 0), "<LineId>-<server>"
	// one specific server. Without it (fetch failed) the manual
	// line_id/server_id inputs are used instead.
	lineID, serverID := 0, 0
	if sel := strings.TrimSpace(v.Get("line")); sel != "" {
		parts := strings.Split(sel, "-")
		if len(parts) > 2 {
			return nil, fmt.Errorf("線路選擇格式錯誤")
		}
		var err error
		if lineID, err = strconv.Atoi(parts[0]); err != nil || lineID < 0 || lineID > 2147483647 {
			return nil, fmt.Errorf("線路選擇格式錯誤")
		}
		if len(parts) == 2 {
			if serverID, err = strconv.Atoi(parts[1]); err != nil || serverID < 0 || serverID > 2147483647 {
				return nil, fmt.Errorf("線路選擇格式錯誤")
			}
		}
	} else {
		for name, dst := range map[string]*int{"line_id": &lineID, "server_id": &serverID} {
			if s := strings.TrimSpace(v.Get(name)); s != "" {
				n, err := strconv.Atoi(s)
				if err != nil || n < 0 || n > 2147483647 {
					return nil, fmt.Errorf("%s 要是 0 以上的數字（0 = 自動）", name)
				}
				*dst = n
			}
		}
	}
	mode := v.Get("mode")
	if mode != "global" && mode != "smart" {
		return nil, fmt.Errorf("模式要是全域或智能")
	}
	check := func(name string) bool { return v.Get(name) == "on" || v.Get(name) == "true" }
	c := &config{
		Router:       strings.TrimSpace(v.Get("router")),
		SSHPort:      port,
		RootPassword: v.Get("root_password"),
	}
	account := strings.TrimSpace(v.Get("account"))
	// Same rule as settingsfile.Validate, checked here so the form
	// rejects it now instead of the router after installing.
	if len(account) > 16 || strings.IndexFunc(account, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return nil, fmt.Errorf("KM 帳號要是最多 16 位的數字")
	}
	password := v.Get("password")
	if saved != nil {
		c.FeedURL = saved.FeedURL // no form field; keep the saved one
		if v.Get("root_password_prefilled") == "1" && c.RootPassword != "" &&
			(c.RootPassword != saved.RootPassword || c.Router != saved.Router || c.SSHPort != saved.SSHPort) {
			return nil, fmt.Errorf("已儲存的 root 密碼或路由器位址/SSH port 已變更，請清空 root 密碼欄位後重新輸入（預填的密碼不會自動帶過去）")
		}
		if f := parseSettings(saved.Settings); v.Get("password_prefilled") == "1" && password != "" &&
			(password != f.Password || account != f.Account) {
			return nil, fmt.Errorf("已儲存的 KM 密碼或帳號已變更，請清空 KM 密碼欄位後重新輸入（預填的密碼不會自動帶過去）")
		}
	}
	if c.RootPassword == "" {
		return nil, fmt.Errorf("root 密碼要填（網頁表單無法在終端機詢問）")
	}
	enabled := check("enabled")
	if enabled && (account == "" || password == "") {
		return nil, fmt.Errorf("VPN 開啟時帳號與密碼要填")
	}
	vpn := map[string]any{
		"enabled": enabled, "line_id": lineID, "server_id": serverID, "mode": mode,
		"kill_switch": check("kill_switch"), "dns_redirect": check("dns_redirect"),
		"block_ipv6": check("block_ipv6"), "ntp_direct": check("ntp_direct"),
	}
	if account != "" {
		vpn["account"] = account
	}
	if password != "" {
		vpn["password"] = password
	}
	settings, err := json.Marshal(map[string]any{
		"format": "kmvpn-settings", "version": 1,
		"secrets_included": password != "",
		"settings":         map[string]any{"vpn": vpn, "update": map[string]any{}},
	})
	if err != nil {
		return nil, err
	}
	c.Settings = settings
	if err := validateConfig(c, true); err != nil {
		return nil, err
	}
	return c, nil
}

// configBytes renders the config file, secrets included.
func configBytes(c *config) ([]byte, error) {
	out := *c
	out.FeedToken = "" // the form never writes a feed token
	b, err := json.MarshalIndent(&out, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// saveConfig writes the config file 0600 (best effort on Windows)
// via a temp file in the same directory, so a crash cannot leave a
// half-written file with secrets in it.
func saveConfig(path string, c *config) error {
	b, err := configBytes(c)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".kmvpn-installer-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// handleLines serves the latest line list for the menu, grouped by
// country like LuCI: each line (country) followed by its servers.
// Fetching needs no account (Account=0); on failure the page falls
// back to manual line_id entry and shows the reason.
func (w *webServer) handleLines(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	lines := w.lines
	w.mu.Unlock()
	if lines == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		fetched, err := w.fetchLines(ctx)
		// 200 with an error field: the page falls back to manual
		// entry, this is an expected path, not a server failure.
		if err != nil {
			writeJSON(rw, http.StatusOK, map[string]any{"error": fmt.Sprintf("抓取線路失敗: %v", err)})
			return
		}
		if len(fetched) == 0 {
			writeJSON(rw, http.StatusOK, map[string]any{"error": "抓取線路失敗: API 沒有回傳任何線路"})
			return
		}
		lines = fetched
		w.mu.Lock()
		w.lines = lines
		w.mu.Unlock()
	}
	type server struct {
		ServerID int    `json:"server_id"`
		Name     string `json:"name"`
	}
	type line struct {
		LineID  int      `json:"line_id"`
		Name    string   `json:"name"`
		Country string   `json:"country"`
		Servers []server `json:"servers"`
	}
	out := make([]line, 0, len(lines))
	for _, l := range lines {
		name := l.LineName
		if name == "" {
			name = l.LineNameEN
		}
		entry := line{LineID: l.LineID, Name: name, Country: l.LineImage}
		for i, srv := range l.Servers {
			sname := srv.ServerName
			if sname == "" {
				sname = srv.ServerNameEN
			}
			if sname == "" {
				sname = fmt.Sprintf("線路 %d", i+1)
			}
			entry.Servers = append(entry.Servers, server{srv.LineServerID, sname})
		}
		out = append(out, entry)
	}
	writeJSON(rw, http.StatusOK, map[string]any{"lines": out})
}

// handleQuota is the form's "查詢剩餘流量": it logs in with the form's
// account and password (or uses the saved token of that account) on the
// API the saved settings point at, like "kmvpn quota" on the router.
// The password/token stay in this process; the page gets only the answer.
func (w *webServer) handleQuota(rw http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(rw, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeErr(rw, http.StatusBadRequest, fmt.Errorf("表單格式錯誤"))
		return
	}
	account, password := strings.TrimSpace(r.Form.Get("account")), r.Form.Get("password")
	var token, apiURL string
	w.mu.Lock()
	if w.saved != nil {
		if f, err := settingsfile.Parse(w.saved.Settings); err == nil {
			v := f.Settings.VPN
			if v.Account != nil && *v.Account == account && v.Token != nil {
				token = *v.Token
			}
			if v.APIURL != nil {
				apiURL = *v.APIURL
			}
		}
	}
	w.mu.Unlock()
	n, err := strconv.Atoi(account)
	if err != nil || n <= 0 || (password == "" && token == "") {
		writeErr(rw, http.StatusBadRequest, fmt.Errorf("請先填 KM 帳號和密碼"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	a := w.newAPI(apiURL)
	if password != "" {
		acc, err := a.Login(ctx, n, password)
		if err != nil {
			writeErr(rw, http.StatusBadGateway, fmt.Errorf("登入失敗：%s", api.Text(err)))
			return
		}
		token = acc.Token
	}
	l, err := a.LeftDayAndData(ctx, n, token)
	if err != nil {
		writeErr(rw, http.StatusBadGateway, fmt.Errorf("查詢失敗：%s", api.Text(err)))
		return
	}
	writeJSON(rw, http.StatusOK, l)
}

func (w *webServer) parseForm(rw http.ResponseWriter, r *http.Request) (*config, bool) {
	r.Body = http.MaxBytesReader(rw, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeErr(rw, http.StatusBadRequest, fmt.Errorf("表單格式錯誤"))
		return nil, false
	}
	w.mu.Lock()
	saved := w.saved
	w.mu.Unlock()
	c, err := formConfig(r.Form, saved)
	if err != nil {
		writeErr(rw, http.StatusBadRequest, err)
		return nil, false
	}
	return c, true
}

func (w *webServer) handleInstall(rw http.ResponseWriter, r *http.Request) {
	c, ok := w.parseForm(rw, r)
	if !ok {
		return
	}
	w.mu.Lock()
	if w.running {
		w.mu.Unlock()
		writeErr(rw, http.StatusConflict, fmt.Errorf("安裝進行中"))
		return
	}
	w.running, w.done, w.success, w.err, w.log = true, false, false, "", nil
	w.mu.Unlock()
	go func() {
		err := w.install(c, c.RootPassword, w.knownHosts, &logWriter{w}, w.confirmHostKey)
		w.mu.Lock()
		w.running, w.done, w.success = false, true, err == nil
		if err != nil {
			w.err = err.Error()
		}
		w.mu.Unlock()
	}()
	writeJSON(rw, http.StatusAccepted, map[string]bool{"ok": true})
}

// confirmHostKey blocks the SSH handshake until the page confirms
// or rejects the first-seen fingerprint (or 5 minutes pass).
func (w *webServer) confirmHostKey(addr, fingerprint string) bool {
	ch := make(chan bool, 1)
	w.mu.Lock()
	w.pendingIn, w.pendingFP, w.pendingCh = addr, fingerprint, ch
	w.mu.Unlock()
	ok := false
	select {
	case ok = <-ch:
	case <-time.After(5 * time.Minute):
	}
	w.mu.Lock()
	w.pendingIn, w.pendingFP, w.pendingCh = "", "", nil
	if ok {
		w.log = append(w.log, fmt.Sprintf("已確認路由器 SSH host key 指紋 %s（%s）", fingerprint, addr))
	}
	w.mu.Unlock()
	return ok
}

func (w *webServer) handleHostKey(rw http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(rw, r.Body, 4<<10)
	_ = r.ParseForm()
	w.mu.Lock()
	ch := w.pendingCh
	w.mu.Unlock()
	if ch == nil {
		writeErr(rw, http.StatusConflict, fmt.Errorf("沒有等待確認的 host key"))
		return
	}
	select {
	case ch <- r.Form.Get("confirm") == "1":
	default:
	}
	writeJSON(rw, http.StatusOK, map[string]bool{"ok": true})
}

func (w *webServer) handleSave(rw http.ResponseWriter, r *http.Request) {
	c, ok := w.parseForm(rw, r)
	if !ok {
		return
	}
	if _, err := os.Stat(w.configPath); err == nil && r.Form.Get("overwrite") != "1" {
		writeJSON(rw, http.StatusConflict, map[string]any{
			"error":  fmt.Sprintf("%s 已存在，覆蓋前請確認", w.configPath),
			"exists": true,
		})
		return
	}
	if err := saveConfig(w.configPath, c); err != nil {
		writeErr(rw, http.StatusInternalServerError, fmt.Errorf("寫入 %s 失敗: %w", w.configPath, err))
		return
	}
	w.mu.Lock()
	// The in-memory config is what was just submitted, so a later
	// prefilled secret fields match this save's secrets.
	w.saved = c
	w.loadErr = ""
	w.mu.Unlock()
	writeJSON(rw, http.StatusOK, map[string]any{"ok": true, "path": w.configPath})
}

func (w *webServer) handleClose(rw http.ResponseWriter) {
	w.mu.Lock()
	running := w.running
	w.mu.Unlock()
	if running {
		writeErr(rw, http.StatusConflict, fmt.Errorf("安裝進行中，不能關閉"))
		return
	}
	writeJSON(rw, http.StatusOK, map[string]bool{"ok": true})
	if w.srv != nil {
		// Shutdown, not Close: it waits for this handler to flush
		// the response instead of cutting the connection under it.
		go func() { _ = w.srv.Shutdown(context.Background()) }()
	}
}

func (w *webServer) status() map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[string]any{
		"running": w.running, "done": w.done, "success": w.success,
		"error": w.err, "log": w.log,
	}
	if w.pendingFP != "" {
		out["host_key"] = map[string]string{"addr": w.pendingIn, "fingerprint": w.pendingFP}
	}
	return out
}

// logWriter turns install output into page log lines.
type logWriter struct{ w *webServer }

func (l *logWriter) Write(p []byte) (int, error) {
	l.w.mu.Lock()
	defer l.w.mu.Unlock()
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		if line == "" || len(l.w.log) >= 500 {
			continue
		}
		if r := []rune(line); len(r) > 1000 {
			line = string(r[:1000]) // status polls the whole log; bound each line
		}
		l.w.log = append(l.w.log, line)
	}
	return len(p), nil
}
