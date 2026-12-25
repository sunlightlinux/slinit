package process

import (
	"reflect"
	"testing"
)

// The scripts of busybox's klogd and ntpd give "^cap_syslog" and
// "^cap_sys_time,^cap_net_bind_service".
func TestParseDaemonCapabilities(t *testing.T) {
	const bind, time = uintptr(10), uintptr(25)
	for _, c := range []struct {
		in                string
		ambient, bounding []uintptr
	}{
		{"cap_sys_time", []uintptr{time}, []uintptr{time}},
		{"^cap_sys_time,^cap_net_bind_service", []uintptr{time, bind}, nil},
		{"^cap_sys_time cap_net_bind_service", []uintptr{time, bind}, []uintptr{time, bind}},
		{"", nil, nil},
	} {
		ambient, bounding, err := ParseDaemonCapabilities(c.in)
		if err != nil || !reflect.DeepEqual(ambient, c.ambient) || !reflect.DeepEqual(bounding, c.bounding) {
			t.Errorf("%q: ambient %v, bounding %v, error %v; want %v and %v", c.in, ambient, bounding, err, c.ambient, c.bounding)
		}
	}
	// "!" and "%" ask for something else, and must not be taken for it.
	for _, in := range []string{"!cap_sys_time", "%cap_sys_time", "^", "^nonsense"} {
		if a, _, err := ParseDaemonCapabilities(in); err == nil {
			t.Errorf("%q accepted as %v", in, a)
		}
	}
}
