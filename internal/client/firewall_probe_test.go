package client

import (
	"errors"
	"testing"
)

func TestProbeSummary(t *testing.T) {
	multi := errors.New("nft: exit status 1 /tmp/kmvpn-1.nft:5:3-40: Error: Could not process rule: No space left on device\n\t\tiifname != { \"br-lan\" } drop\n\t\t^^^^^^\n/tmp/kmvpn-1.nft:12:8-18: Error: Could not process rule: No such file or directory\n\ttype nat hook postrouting\n\t^^^^")
	for _, c := range []struct {
		err  error
		want string
	}{
		{multi, "Could not process rule: No space left on device; 1 more errors"},
		{errors.New("nft: exit status 1 /tmp/x.nft:1:1-2: Error: syntax error\nline\n^"), "syntax error"},
		{errors.New("nft: open: permission denied\nsecond"), "nft: open: permission denied"},
	} {
		if got := probeSummary(c.err); got != c.want {
			t.Errorf("probeSummary = %q, want %q", got, c.want)
		}
	}
}
