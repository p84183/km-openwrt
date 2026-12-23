package httpx

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCheckURL(t *testing.T) {
	for _, u := range []string{"https://example.com/x", "https://example.com:8443"} {
		if err := CheckURL(u); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	for _, u := range []string{"http://example.com", "https://user:pass@example.com",
		"https:///x", "ftp://example.com", "", "https://exa mple.com"} {
		err := CheckURL(u)
		if err == nil {
			t.Errorf("%q accepted", u)
		} else if strings.Contains(err.Error(), "pass") {
			t.Errorf("error echoes the password: %v", err)
		}
	}
}

// redirector answers /start with a redirect to target and records the
// Authorization header the final handler saw.
func redirector(t *testing.T, target string, sawAuth *string) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		*sawAuth = r.Header.Get("Authorization")
		fmt.Fprint(w, "ok")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func get(t *testing.T, c *http.Client, url string) error {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer secret")
	resp, err := Do(c, req)
	if err == nil {
		resp.Body.Close()
	}
	return err
}

func TestRedirectPolicy(t *testing.T) {
	var auth string
	// same-host https redirect is fine and keeps the header
	srv := redirector(t, "/final", &auth)
	if err := get(t, Client(srv.Client(), true), srv.URL+"/start"); err != nil {
		t.Errorf("same-host: %v", err)
	}
	if auth != "Bearer secret" {
		t.Errorf("same-host auth = %q", auth)
	}

	// downgrade to http is refused in both modes, and the error must
	// not carry the redirect target's userinfo/query secrets to logs
	srv = redirector(t, "http://user:pass@example.com/final?Token=SECRET", &auth)
	for _, same := range []bool{true, false} {
		err := get(t, Client(srv.Client(), same), srv.URL+"/start")
		if err == nil || !strings.Contains(err.Error(), "https") {
			t.Errorf("downgrade sameHost=%v: %v", same, err)
		} else if strings.Contains(err.Error(), "SECRET") ||
			strings.Contains(err.Error(), "pass") {
			t.Errorf("downgrade error leaks the secret: %v", err)
		}
	}

	// cross-host https: refused for sameHost, allowed without the
	// token. Redirect example.com -> sub.example.com on purpose: the
	// standard library keeps Authorization for a subdomain, so only
	// httpx's own header drop can pass this. Dial the test server
	// under both names (its certificate covers neither subdomain,
	// hence InsecureSkipVerify; the dial is pinned to the server).
	srv = redirector(t, "", &auth)
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	addr := srv.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "https://sub.example.com/final?Token=SECRET", http.StatusFound)
			return
		}
		auth = r.Header.Get("Authorization")
		fmt.Fprint(w, "ok")
	})
	base := &http.Client{Transport: tr}
	if err := get(t, Client(base, true), "https://example.com/start"); err == nil {
		t.Error("cross-host accepted in same-host mode")
	} else if strings.Contains(err.Error(), "SECRET") {
		t.Errorf("cross-host error leaks the secret: %v", err)
	}
	auth = "unset"
	if err := get(t, Client(base, false), "https://example.com/start"); err != nil {
		t.Errorf("cross-host feed mode: %v", err)
	}
	if auth != "" {
		t.Errorf("token carried to other host: %q", auth)
	}
}
