package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/bpfiface"
)

// warnInterfacesOfOtherNetns reports the interfaces restrict-network-interfaces
// and bind-network-interface name beside namespace-net. They are looked up in
// slinit's network namespace and known to the filter by their numbers there;
// in the service's own namespace a number is another interface's, or nobody's.
// No reason to refuse the service, as network-namespace-path is: lo has the
// same number everywhere, and an interface moved into the namespace keeps its
// number if that is free there.
func warnInterfacesOfOtherNetns(name string, desc *ServiceDescription) {
	if OnServiceWarning == nil || !desc.NamespaceNet {
		return
	}
	warn := func(setting string, ifaces []string) {
		ifaces = slices.DeleteFunc(ifaces, func(n string) bool { return n == "" || n == "lo" })
		if len(ifaces) > 0 {
			OnServiceWarning(name, fmt.Sprintf("%s = %s beside namespace-net (PrivateNetwork=): the interfaces are looked up in "+
				"slinit's network namespace, and only lo is sure to have the same number in the service's own; another "+
				"interface made there may be taken for one of these", setting, strings.Join(ifaces, " ")))
		}
	}
	var list bpfiface.List
	for _, l := range desc.RestrictNetworkInterfaces {
		_ = list.Add(l) // the parser has checked it
	}
	warn("restrict-network-interfaces", slices.Clone(list.Names))
	warn("bind-network-interface", []string{desc.BindNetworkInterface})
}
