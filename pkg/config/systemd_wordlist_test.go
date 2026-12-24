package config

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/seccomp"
)

// sdModel is a list directive as systemd reads it: extract_first_word and
// the parsers of load-fragment.c, for the names of one small universe.
type sdModel struct {
	key      string
	names    [3]string // of which the lines are made
	setting  string    // the slinit setting
	unquote  bool
	relax    bool
	comma    bool
	caps     bool            // parse_capability_set
	ns       bool            // config_parse_namespace_flags
	lazyKind bool            // the kind is read again while the list is empty
	allowed  map[string]bool // now allowed of names; nil: the initial state
	set      bool
	allow    bool
}

// words is extract_first_word over v; ok is false for -EINVAL, with the
// words before it.
func (m *sdModel) words(v string) (words []string, ok bool) {
	seps := " \t"
	if m.comma {
		seps += ","
	}
	i := 0
	for {
		for i < len(v) && strings.IndexByte(seps, v[i]) >= 0 {
			i++
		}
		if i == len(v) {
			return words, true
		}
		w, quote := "", byte(0)
	word:
		for ; ; i++ {
			switch {
			case i == len(v):
				if quote != 0 && !m.relax {
					return words, false
				}
				break word
			case v[i] == '\\':
				if i++; i == len(v) {
					if !m.relax {
						return words, false
					}
					break word
				}
				w += v[i : i+1]
			case quote != 0 && v[i] == quote:
				quote = 0
			case quote == 0 && m.unquote && (v[i] == '"' || v[i] == '\''):
				quote = v[i]
			case quote == 0 && strings.IndexByte(seps, v[i]) >= 0:
				break word
			default:
				w += v[i : i+1]
			}
		}
		words = append(words, w)
	}
}

// ifaceName is ifname_valid_full, for the words of this test.
func ifaceName(w string) bool {
	return w != "" && !strings.ContainsAny(w, " \t/:%")
}

func (m *sdModel) all(v bool) map[string]bool {
	a := map[string]bool{}
	for _, n := range m.names {
		a[n] = v
	}
	return a
}

func (m *sdModel) line(v string) {
	if v == "" {
		m.set, m.allowed = false, nil
		if m.caps {
			m.set, m.allowed = true, m.all(false)
		}
		return
	}
	text, invert := strings.CutPrefix(v, "~")
	words, ok := m.words(text)
	known := slices.DeleteFunc(slices.Clone(words), func(w string) bool {
		return !slices.Contains(m.names[:], w) && !(m.lazyKind && ifaceName(w))
	})
	switch {
	case m.caps:
		initial := !m.set || m.key == "AmbientCapabilities" && !slices.Contains([]bool{m.allowed[m.names[0]], m.allowed[m.names[1]], m.allowed[m.names[2]]}, true)
		if len(known) == 0 || initial {
			m.allowed = m.all(invert)
		}
		m.set = true
	case m.ns:
		if !ok || len(known) != len(words) {
			return // -EINVAL: the line is ignored
		}
		if !m.set {
			m.allowed = m.all(invert)
		}
		m.set = true
	default:
		if m.key == "RestrictAddressFamilies" && !ok {
			return
		}
		if !m.set {
			if m.lazyKind && len(known) == 0 {
				return
			}
			m.set, m.allow, m.allowed = true, !invert, m.all(invert)
		}
	}
	for _, w := range known {
		m.allowed[w] = !invert
	}
}

func (m *sdModel) result() map[string]bool {
	if m.allowed == nil {
		return m.all(m.key != "AmbientCapabilities")
	}
	return m.allowed
}

// slinitAllows reads the converted file: which of the names it allows.
func (m *sdModel) slinitAllows(t *testing.T, out string) map[string]bool {
	var vals []string
	for _, l := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(l, " ="); ok && strings.TrimSuffix(k, " +") == m.setting {
			vals = append(vals, strings.TrimSpace(v))
		}
	}
	if len(vals) == 0 {
		return m.all(m.key != "AmbientCapabilities")
	}
	got := map[string]bool{}
	switch m.key {
	case "RestrictNamespaces":
		for _, n := range m.names {
			got[n] = vals[0] == "no" || slices.Contains(strings.Fields(vals[0]), n)
		}
	case "RestrictAddressFamilies":
		for _, n := range m.names {
			num, _ := seccomp.AddressFamily(n)
			got[n] = slices.Contains(strings.Fields(vals[0]), n) || slices.Contains(strings.Fields(vals[0]), strconv.Itoa(num))
		}
	case "CapabilityBoundingSet", "AmbientCapabilities":
		for _, n := range m.names {
			got[n] = slices.Contains(strings.Fields(vals[0]), strings.ToLower(n))
		}
	case "SystemCallFilter", "IOUringFilter", "RestrictNetworkInterfaces":
		// Lines fold in slinit's own setting as they do in systemd.
		f := sdModel{names: m.names, comma: true, lazyKind: m.lazyKind}
		for _, v := range vals {
			f.line(v)
		}
		got = f.result()
	default:
		t.Fatal(m.key)
	}
	return got
}

// wordListSpellings are values made of the names ① and ② (and ③) in every
// way of quoting that came to mind.
func wordListSpellings() []string {
	words := []string{
		`①`, `~①`, `"①"`, `'①'`, `"~①"`, `'~①'`, `~"①"`, `~'①'`, `"~"①`, `~~①`, `\~①`, `\①`, `"\~①"`, `" ①"`, `" ~①"`, `"① "`, `"~① "`,
		`'"①"'`, `"'~①'"`, `"\"~①\""`, `""`, `~""`, `" "`, `~`, `"~"`, `,①`, `,~①`, `"①,②"`, `"~①,②"`, `~"①,②"`, `"① ②"`, `~"① ②"`, `"~① ②"`,
		`\x20~①`, `\x7e①`, `"①`, `~"①`, `"~①`, `x`, `~x`, `"①"②`, `""~①`, `""①`, `①""`, `"'~①`, `①\ ②`, `,`, `/x`,
	}
	var out []string
	for _, w := range words {
		out = append(out, w)
		for _, sep := range []string{" ", ",", "  "} {
			for _, next := range []string{`②`, `"②"`, `~②`, `"~②"`, `②"`, `"②'"`, `""`} {
				out = append(out, w+sep+next)
			}
		}
	}
	return out
}

// Whatever the spelling, slinit never allows what systemd does not, but for
// one plain pair of quotes round the whole value, which slinit takes off.
// It may refuse the unit, or allow less. (systemd 261 and 262 allow less than
// the model: they stop at the first address family they do not know.)
func TestSystemdWordListsNoMoreOpen(t *testing.T) {
	models := []sdModel{
		{key: "RestrictAddressFamilies", names: [3]string{"AF_UNIX", "AF_INET", "AF_INET6"}, setting: "restrict-address-families", unquote: true, comma: true},
		{key: "CapabilityBoundingSet", names: [3]string{"CAP_CHOWN", "CAP_KILL", "CAP_SETUID"}, setting: "capability-bounding-set", unquote: true, relax: true, caps: true},
		{key: "AmbientCapabilities", names: [3]string{"CAP_CHOWN", "CAP_KILL", "CAP_SETUID"}, setting: "capabilities", unquote: true, relax: true, caps: true},
		{key: "SystemCallFilter", names: [3]string{"mount", "swapon", "reboot"}, setting: "system-call-filter", comma: true},
		{key: "IOUringFilter", names: [3]string{"readv", "writev", "fsync"}, setting: "io-uring-filter", unquote: true, comma: true},
		{key: "RestrictNamespaces", names: [3]string{"net", "user", "mnt"}, setting: "restrict-namespaces", ns: true},
		{key: "RestrictNetworkInterfaces", names: [3]string{"eth0", "eth1", "lo"}, setting: "restrict-network-interfaces", unquote: true, comma: true, lazyKind: true},
	}
	spellings := wordListSpellings()
	for _, m := range models {
		t.Run(m.key, func(t *testing.T) {
			fill := strings.NewReplacer("①", m.names[0], "②", m.names[1], "③", m.names[2])
			var same, less, refused, plain int
			for _, s := range spellings {
				v := strings.TrimSpace(s)
				pair := len(v) > 1 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] && !strings.ContainsAny(v[1:len(v)-1], `"'\`)
				if pair && strings.TrimSpace(v[1:len(v)-1]) != "" {
					plain++
					continue
				}
				v = fill.Replace(v)
				// Alone, after a line, and before lines of both kinds.
				for _, lines := range [][]string{{v}, {"③", v}, {"~③", v}, {v, "③"}, {v, "~③"}, {v, "", "③"}, {"① ③", v, "~③"}} {
					sd, text := m, ""
					for i, l := range lines {
						lines[i] = fill.Replace(l)
						sd.line(lines[i])
						text += fmt.Sprintf("%s=%s\n", m.key, lines[i])
					}
					out, ok := convertServiceLines(t, text)
					if !ok {
						refused++
						if len(lines) == 3 && lines[1] == "" {
							t.Errorf("refused, although reset:\n%s", text)
						}
						if len(lines) == 1 {
							t.Logf("refused: %s", text)
						}
						continue
					}
					want, got := sd.result(), m.slinitAllows(t, out)
					stricter := false
					for _, n := range m.names {
						if got[n] && !want[n] {
							t.Errorf("%s is allowed, not so in systemd:\n%s-> %s", n, text, out)
						}
						stricter = stricter || want[n] && !got[n]
					}
					if stricter {
						less++
						if len(lines) == 1 {
							t.Logf("stricter: %s  want %v got %v", text, want, got)
						}
					} else {
						same++
					}
				}
			}
			t.Logf("%d spellings (%d plain pairs left out): %d the same, %d stricter, %d refused", len(spellings), plain, same, less, refused)
		})
	}
}

// A line whose quotes do not balance is no reason to refuse the unit where
// it confines nothing: systemd leaves a Delegate= out, and takes the words of
// a SecureBits= up to there, which replace those of the line before.
func TestSystemdUnbalancedQuotesLoad(t *testing.T) {
	for lines, want := range map[string]string{
		"Delegate=\"cpu":                              "",
		"Delegate=cpu\nDelegate=memory \"pids":        "delegate = cpu",
		"SecureBits=noroot \"keep-caps":               "securebits = noroot",
		"SecureBits=keep-caps\nSecureBits=\"noroot":   "",
		"SecureBits=keep-caps\nSecureBits=noroot \"x": "securebits = noroot",
	} {
		got, ok := convertServiceLines(t, lines+"\n")
		var set []string
		for _, l := range strings.Split(got, "\n") {
			if strings.HasPrefix(l, "delegate") || strings.HasPrefix(l, "securebits") {
				set = append(set, l)
			}
		}
		if !ok || strings.Join(set, "|") != want {
			t.Errorf("%s: loaded %v, %q, want %q", lines, ok, set, want)
		}
	}
}

// A comma does not separate capabilities: ",~CAP_KILL" is one name nobody
// knows, and the set is empty.
func TestSystemdCapabilityCommaTilde(t *testing.T) {
	got, ok := convertServiceLines(t, "CapabilityBoundingSet=,~CAP_KILL\n")
	if !ok || !strings.Contains(got, "capability-bounding-set = none\n") {
		t.Errorf("loaded %v:\n%s", ok, got)
	}
}

// RestrictAddressFamilies=none starts over, as an empty line does.
func TestSystemdAddressFamiliesNoneResets(t *testing.T) {
	const bad = "RestrictAddressFamilies=\"~AF_UNIX\" AF_INET\n"
	if _, ok := convertServiceLines(t, bad); ok {
		t.Error("taken without the later line")
	}
	got, ok := convertServiceLines(t, bad+"RestrictAddressFamilies=none\n")
	if !ok || !strings.Contains(got, "restrict-address-families =") {
		t.Errorf("loaded %v:\n%s", ok, got)
	}
}

// A capability is named as systemd names it, or it is ignored: "kill" is no
// CAP_KILL, and 010 is octal. What a deny-list takes away may be more.
func TestSystemdCapabilityNames(t *testing.T) {
	for v, want := range map[string]string{
		"kill":               "none",
		"CAP_CHOWN kill":     "cap_chown",
		"cap_kill":           "cap_kill",
		"CAP_CHOWN,CAP_KILL": "none",
		"5":                  "cap_kill",
		"010":                "cap_setpcap",
		"0x5 41":             "cap_kill",
	} {
		got, ok := convertServiceLines(t, "CapabilityBoundingSet="+v+"\n")
		if !ok || !strings.Contains(got, "capability-bounding-set = "+want+"\n") {
			t.Errorf("CapabilityBoundingSet=%s: loaded %v, want %s:\n%s", v, ok, want, got)
		}
		got, ok = convertServiceLines(t, "AmbientCapabilities="+v+"\n")
		if !ok || strings.Contains(got, "\ncapabilities = "+want+"\n") != (want != "none") || want == "none" && strings.Contains(got, "\ncapabilities =") {
			t.Errorf("AmbientCapabilities=%s: loaded %v, want %s:\n%s", v, ok, want, got)
		}
	}
	for _, v := range []string{"~kill", "~CAP_KILL", "~5", "~0x5"} {
		got, ok := convertServiceLines(t, "CapabilityBoundingSet="+v+"\n")
		if !ok || strings.Contains(got, "cap_kill") || !strings.Contains(got, "cap_chown") {
			t.Errorf("CapabilityBoundingSet=%s: loaded %v:\n%s", v, ok, got)
		}
	}
}
