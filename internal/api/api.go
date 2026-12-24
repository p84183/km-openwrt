// Package api is a client for the KM member HTTP API
// (km-android: network/api/KmService.kt, utils/ApiUrlBuilder.kt).
package api

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/p84183/km-openwrt/internal/httpx"
)

const BaseDomain = "https://kmvpn.net"

type Client struct {
	// APIURL is the API host (default kmvpn.net).
	APIURL string
	// Fallback also tries the monthly md5 domains and kmvpn.net when APIURL
	// fails (Md5DomainManager / ApiServerValidator in the apps).
	Fallback   bool
	ClientType int
	Lang       string
	Version    string
	HTTP       *http.Client

	current string
}

func New(apiURL string, fallback bool, clientType int, lang, version string) *Client {
	apiURL = strings.TrimRight(apiURL, "/")
	if apiURL == "" {
		apiURL = BaseDomain
	}
	return &Client{
		APIURL:     apiURL,
		Fallback:   fallback,
		ClientType: clientType,
		Lang:       lang,
		Version:    version,
		HTTP:       &http.Client{Timeout: 10 * time.Second},
	}
}

type envelope struct {
	Status int             `json:"Status"`
	Data   json.RawMessage `json:"Data"`
	Msg    string          `json:"Msg"`
}

// APIError is returned when the API answers with Status != 1 and no data.
type APIError struct {
	Status int
	Msg    string
}

func (e *APIError) Error() string { return fmt.Sprintf("api status=%d msg=%s", e.Status, e.Msg) }

// Text is err for people: the server's own words when it refused.
func Text(err error) string {
	var ae *APIError
	if errors.As(err, &ae) && ae.Msg != "" {
		return ae.Msg
	}
	return err.Error()
}

type Account struct {
	ID    int    `json:"Account"`
	Token string `json:"Token"`
}

type Server struct {
	LineServerID     int    `json:"LineServerId"`
	ServerName       string `json:"ServerName"`
	ServerNameEN     string `json:"ServerNameEN"`
	ServerIP         string `json:"ServerIP"`
	UDPPort          int    `json:"UdpPort"`
	TCPPort          int    `json:"TcpPort"`
	ProtocolPriority string `json:"ProtocolPriority"`
}

// Protocols returns the supported protocols ("udp"/"tcp") in priority order.
func (s Server) Protocols() []string {
	var out []string
	for _, p := range strings.Split(s.ProtocolPriority, ",") {
		p = strings.ToLower(strings.TrimSpace(p))
		// only udp/tcp exist, each at most once: a hostile or broken
		// priority string must not multiply the candidates
		if (p == "udp" || p == "tcp") && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}

type Line struct {
	LineID     int      `json:"LineId"`
	LineName   string   `json:"LineName"`
	LineNameEN string   `json:"LineNameEN"`
	LineImage  string   `json:"LineImage"`
	Servers    []Server `json:"Servers"`
}

// Account status codes of CheckAvailable (km-android AccountStat).
const (
	StatNotExist          = 1
	StatForbidden         = 2
	StatPremium           = 3
	StatDataRunOut        = 4
	StatDataAndFreeRunOut = 5
	StatTimeRunOut        = 6
	StatFreeModeExpire    = 7
)

var statText = map[int]string{
	StatNotExist:          "帳號不存在",
	StatForbidden:         "帳號已被停用",
	StatPremium:           "付費方案使用中",
	StatDataRunOut:        "流量已用完（免費模式）",
	StatDataAndFreeRunOut: "流量與免費額度皆已用完",
	StatTimeRunOut:        "時數已用完（免費模式）",
	StatFreeModeExpire:    "免費模式已到期",
}

func StatText(code int) string {
	if s, ok := statText[code]; ok {
		return s
	}
	return fmt.Sprintf("未知帳號狀態 %d", code)
}

type Available struct {
	Code           int      `json:"Code"`
	Value          int      `json:"Value"`
	MemberIP       string   `json:"MemberIP"`
	Servers        []Server `json:"Servers"`
	Timeout        int      `json:"Timeout"`
	TryTimes       int      `json:"TryTimes"`
	ServerPriority int      `json:"ServerPriority"` // 0=by server, 1=by protocol
}

// Usable mirrors AccountStat.isAvailableToUse().
func (a Available) Usable() bool {
	return a.Code == StatPremium || a.Code == StatDataRunOut || a.Code == StatTimeRunOut
}

// Domains returns the API hosts to try: APIURL alone, or with Fallback the
// last host that worked, APIURL, the monthly md5 domains, then kmvpn.net
// (Md5DomainManager.generateMd5Domain).
func (c *Client) Domains(now time.Time) []string {
	if !c.Fallback {
		return []string{c.APIURL}
	}
	var out []string
	add := func(d string) {
		for _, x := range out {
			if x == d {
				return
			}
		}
		out = append(out, d)
	}
	if c.current != "" {
		add(c.current)
	}
	add(c.APIURL)
	now = now.UTC()
	for week := 1; week <= 2; week++ {
		add(GenerateDomain(MonthlyKey(now.Year(), int(now.Month()), week)))
	}
	add(BaseDomain)
	return out
}

func MonthlyKey(year, month, week int) string {
	return fmt.Sprintf("km%dy-%02dm-%02d", year, month, week)
}

// GenerateDomain builds "https://NNN.<even chars of md5(key)>.xyz".
func GenerateDomain(key string) string {
	sum := md5.Sum([]byte(key))
	h := hex.EncodeToString(sum[:])
	var sb strings.Builder
	sb.WriteString("https://")
	for i := 0; i < 3; i++ {
		sb.WriteByte(byte('0' + rand.Intn(10)))
	}
	sb.WriteByte('.')
	for i := 0; i < len(h); i += 2 {
		sb.WriteByte(h[i])
	}
	sb.WriteString(".xyz")
	return sb.String()
}

func (c *Client) baseParams() url.Values {
	v := url.Values{}
	v.Set("ClientType", strconv.Itoa(c.ClientType))
	v.Set("Ajax", "1")
	v.Set("Lang", c.Lang)
	return v
}

// call tries every domain until one answers with a decodable envelope.
func (c *Client) call(ctx context.Context, path string, params url.Values, out any) error {
	var lastErr error
	for _, d := range c.Domains(time.Now()) {
		err := c.callOne(ctx, d, path, params, out)
		if err == nil {
			c.current = d
			return nil
		}
		var ae *APIError
		if errors.As(err, &ae) {
			// the server answered; another domain won't change the verdict
			c.current = d
			return err
		}
		lastErr = err
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return lastErr
}

func (c *Client) callOne(ctx context.Context, domain, path string, params url.Values, out any) error {
	// the query carries the password/token: https only, and a redirect
	// must stay on the same host (httpx)
	if err := httpx.CheckURL(domain); err != nil {
		return err
	}
	u := domain + path + "?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := httpx.Do(httpx.Client(c.HTTP, true), req)
	if err != nil {
		return fmt.Errorf("%s%s: %w", domain, path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("%s: http %d: bad json: %w", domain, resp.StatusCode, err)
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		if env.Status != 1 {
			return &APIError{Status: env.Status, Msg: env.Msg}
		}
		return nil
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(env.Data, out)
}

// Login exchanges account + password for a token (/Member/Login).
func (c *Client) Login(ctx context.Context, account int, password string) (Account, error) {
	p := c.baseParams()
	p.Set("Account", strconv.Itoa(account))
	p.Set("LoginPwd", password)
	var a Account
	err := c.call(ctx, "/Member/Login", p, &a)
	if err == nil && a.Token == "" {
		err = errors.New("login returned empty token")
	}
	return a, err
}

// CheckAccount validates a token (/Member/CheckAccount).
func (c *Client) CheckAccount(ctx context.Context, account int, token, deviceID string) (Account, error) {
	p := c.baseParams()
	p.Set("Account", strconv.Itoa(account))
	p.Set("Token", token)
	p.Set("DeviceId", deviceID)
	var a Account
	err := c.call(ctx, "/Member/CheckAccount", p, &a)
	return a, err
}

// GetLines lists the VPN lines (/Member/GetLines).
func (c *Client) GetLines(ctx context.Context, account int) ([]Line, error) {
	p := c.baseParams()
	p.Set("Account", strconv.Itoa(account))
	var lines []Line
	err := c.call(ctx, "/Member/GetLines", p, &lines)
	return lines, err
}

// Left is the remaining days and data, worded by the server.
type Left struct {
	Days string `json:"LeftDayStr"`
	Data string `json:"LeftDataStr"`
}

// LeftDayAndData asks how much is left (/Member/GetLeftDayAndData), as the
// apps do on their purchase page.
func (c *Client) LeftDayAndData(ctx context.Context, account int, token string) (Left, error) {
	p := c.baseParams()
	p.Set("Account", strconv.Itoa(account))
	p.Set("Token", token)
	var l Left
	err := c.call(ctx, "/Member/GetLeftDayAndData", p, &l)
	return l, err
}

// CheckAvailable asks which servers to use (/Member/CheckAvailable).
func (c *Client) CheckAvailable(ctx context.Context, account int, token string, lineID, serverID, identity int) (Available, error) {
	p := c.baseParams()
	p.Set("Account", strconv.Itoa(account))
	p.Set("Token", token)
	p.Set("LineId", strconv.Itoa(lineID))
	if serverID != 0 {
		p.Set("LineServerId", strconv.Itoa(serverID))
	}
	p.Set("Identity", strconv.Itoa(identity))
	p.Set("Version", c.Version)
	var a Available
	err := c.call(ctx, "/Member/CheckAvailable", p, &a)
	return a, err
}
