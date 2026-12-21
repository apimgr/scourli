package engine

import "testing"

func TestRedditUserAgentUsesCanonicalServerIdentity(t *testing.T) {
	engine := NewReddit()
	if got, want := engine.userAgent(), UserAgent; got != want {
		t.Errorf("userAgent() = %q, want %q", got, want)
	}
}
