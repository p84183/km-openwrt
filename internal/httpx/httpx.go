// Package httpx is the shared HTTPS policy for every outbound request
// that can carry a secret (API password/token, feed token) or decide
// what code runs (feed packages, the mainland IP list): the URL itself
// must be https, and a redirect may not downgrade it or carry the
// secret to another host.
package httpx

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// CheckURL requires an https URL with a host and no userinfo (userinfo
// would put a password in the URL itself).
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil ||
		strings.ContainsAny(raw, " \t\r\n'\"`\\") {
		return fmt.Errorf("%q 必須是 https:// 網址（不含帳號密碼）", raw)
	}
	return nil
}

// Client returns a copy of c (nil = a plain client) whose redirects
// stay on https. With sameHost the redirect must also stay on the
// original host (API, cnip: the request itself carries the secret in
// its query, so another host must never see it). Without it (feed:
// GitHub redirects downloads to a storage host) a cross-host redirect
// is allowed but the Authorization header is dropped, so the token
// only ever goes to the configured host.
func Client(c *http.Client, sameHost bool) *http.Client {
	out := &http.Client{}
	if c != nil {
		*out = *c
	}
	out.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return fmt.Errorf("redirect 次數太多")
		}
		if req.URL.Scheme != "https" || req.URL.User != nil {
			return fmt.Errorf("拒絕非 https 的 redirect: %s", req.URL.Redacted())
		}
		if req.URL.Host != via[0].URL.Host {
			if sameHost {
				return fmt.Errorf("拒絕 redirect 到其他主機: %s", req.URL.Host)
			}
			req.Header.Del("Authorization")
		}
		return nil
	}
	return out
}
