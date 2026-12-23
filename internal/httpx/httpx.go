// Package httpx is the shared HTTPS policy for every outbound request
// that can carry a secret (API password/token, feed token) or decide
// what code runs (feed packages, the mainland IP list): the URL itself
// must be https, and a redirect may not downgrade it or carry the
// secret to another host.
package httpx

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// CheckURL requires an https URL with a host and no userinfo (userinfo
// would put a password in the URL itself). The error never echoes the
// URL: a rejected one may carry that password, and errors reach logs.
func CheckURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil ||
		strings.ContainsAny(raw, " \t\r\n'\"`\\") {
		return fmt.Errorf("必須是 https:// 網址（不含帳號密碼）")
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
		// host only in these messages: the target's userinfo/query
		// may carry the password/token (Do strips the url.Error
		// wrapper that would repeat the full URL into logs)
		if len(via) >= 10 {
			return fmt.Errorf("redirect 次數太多")
		}
		if req.URL.Scheme != "https" || req.URL.User != nil {
			return fmt.Errorf("拒絕非 https 的 redirect: %s", req.URL.Host)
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

// Do is c.Do with the url.Error wrapper stripped: it repeats the
// full URL (the redirect target's, for a refused redirect), whose
// userinfo/query may carry the password/token into logs. Every
// request through Client must go through Do.
func Do(c *http.Client, req *http.Request) (*http.Response, error) {
	resp, err := c.Do(req)
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return resp, err
}
