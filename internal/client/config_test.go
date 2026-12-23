package client

import "testing"

func TestValidateHTTPSURLs(t *testing.T) {
	base := func() *Config {
		c := &Config{Account: 1, Token: "t"}
		c.setDefaults()
		return c
	}
	if err := base().validate(); err != nil {
		t.Fatalf("defaults: %v", err)
	}
	for name, mut := range map[string]func(*Config){
		"http api_url":       func(c *Config) { c.APIURL = "http://example.com" },
		"api_url userinfo":   func(c *Config) { c.APIURL = "https://u:p@example.com" },
		"http cn_update_url": func(c *Config) { c.CNUpdateURL = "http://example.com/x" },
		"cn_update_url junk": func(c *Config) { c.CNUpdateURL = "example.com/x" },
	} {
		c := base()
		mut(c)
		if err := c.validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c := base()
	c.APIURL = "https://example.com"
	if err := c.validate(); err != nil {
		t.Errorf("https api_url: %v", err)
	}
}
