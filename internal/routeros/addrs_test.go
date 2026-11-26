package routeros

import (
	"context"
	"errors"
	"net/netip"
	"testing"
)

func TestClientAddrsAreTargetAndSource(t *testing.T) {
	f := &Fleet{Domain: "example.com", Allow: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")},
		Lookup: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("127.0.0.7")}, nil
		}}
	c, err := f.Client("switch1", "u", "p")
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Addrs(context.Background())
	if err != nil || len(got) < 1 || got[0] != netip.MustParseAddr("127.0.0.7") {
		t.Fatalf("%v %v", got, err)
	}
	if len(got) != 2 || !got[1].IsLoopback() {
		t.Errorf("the source address of a loopback target is a loopback address: %v", got)
	}
}

func TestClientAddrsFailClosed(t *testing.T) {
	f := &Fleet{Domain: "example.com", Lookup: func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("no dns") }}
	c, _ := f.Client("switch1", "u", "p")
	if _, err := c.Addrs(context.Background()); err == nil {
		t.Error("a lookup error must be an error")
	}
}
