package api

import (
	"net/url"
	"testing"
)

func TestParseWait(t *testing.T) {
	cases := map[string]bool{"": false, "1": true, "true": true, "TRUE": true, "0": false, "yes": false}
	for in, want := range cases {
		q := url.Values{}
		if in != "" {
			q.Set("wait", in)
		}
		if got := parseWait(q); got != want {
			t.Fatalf("wait=%q got %v want %v", in, got, want)
		}
	}
}
