package gnmisrv

import (
	"strings"

	pb "github.com/openconfig/gnmi/proto/gnmi"
)

// leaf maps one OpenConfig leaf to one field of a RouterOS singleton resource.
type leaf struct {
	ocPath   string // "/system/config/hostname"
	resource string // REST resource, "system/identity"
	field    string // JSON field, "name"
	writable bool
}

// The whole exposed surface. Add rows here to expose more.
var leaves = []leaf{
	{"/system/config/hostname", "system/identity", "name", true},
	{"/system/state/hostname", "system/identity", "name", false},
}

func lookup(p *pb.Path) (leaf, bool) {
	s := pathString(p)
	for _, l := range leaves {
		if l.ocPath == s {
			return l, true
		}
	}
	return leaf{}, false
}

// pathString renders a gNMI path as "/a/b/c". List keys are not supported yet,
// so a path with keys never matches a leaf.
func pathString(p *pb.Path) string {
	var b strings.Builder
	for _, e := range p.GetElem() {
		if len(e.GetKey()) > 0 {
			b.WriteString("/" + e.GetName() + "[keyed]")
			continue
		}
		b.WriteString("/" + e.GetName())
	}
	return b.String()
}
