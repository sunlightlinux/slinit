package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestCheckNamespaceConfigClean(t *testing.T) {
	desc := &config.ServiceDescription{Type: service.TypeProcess}
	e, w := checkNamespaceConfig(desc, "test")
	if e != 0 || w != 0 {
		t.Errorf("clean config: errors=%d warnings=%d, want 0/0", e, w)
	}
}

func TestCheckNamespaceConfigUidMapWithoutUser(t *testing.T) {
	desc := &config.ServiceDescription{
		Type:            service.TypeProcess,
		NamespaceUidMap: []config.IDMapping{{ContainerID: 0, HostID: 1000, Size: 1}},
	}
	e, _ := checkNamespaceConfig(desc, "test")
	if e != 1 {
		t.Errorf("uid-map without namespace-user: errors=%d, want 1", e)
	}
}

func TestCheckNamespaceConfigGidMapWithoutUser(t *testing.T) {
	desc := &config.ServiceDescription{
		Type:            service.TypeProcess,
		NamespaceGidMap: []config.IDMapping{{ContainerID: 0, HostID: 1000, Size: 1}},
	}
	e, _ := checkNamespaceConfig(desc, "test")
	if e != 1 {
		t.Errorf("gid-map without namespace-user: errors=%d, want 1", e)
	}
}

func TestCheckNamespaceConfigUserWithoutMaps(t *testing.T) {
	desc := &config.ServiceDescription{
		Type:          service.TypeProcess,
		NamespaceUser: true,
	}
	_, w := checkNamespaceConfig(desc, "test")
	if w != 2 {
		t.Errorf("namespace-user without maps: warnings=%d, want 2", w)
	}
}

func TestCheckNamespaceConfigUserWithMaps(t *testing.T) {
	desc := &config.ServiceDescription{
		Type:            service.TypeProcess,
		NamespaceUser:   true,
		NamespaceUidMap: []config.IDMapping{{ContainerID: 0, HostID: 1000, Size: 65536}},
		NamespaceGidMap: []config.IDMapping{{ContainerID: 0, HostID: 1000, Size: 65536}},
	}
	e, w := checkNamespaceConfig(desc, "test")
	if e != 0 || w != 0 {
		t.Errorf("valid user ns config: errors=%d warnings=%d, want 0/0", e, w)
	}
}

func TestCheckNamespaceConfigPidWithoutMount(t *testing.T) {
	desc := &config.ServiceDescription{
		Type:         service.TypeProcess,
		NamespacePID: true,
	}
	_, w := checkNamespaceConfig(desc, "test")
	if w < 1 {
		t.Errorf("pid-ns without mount-ns: warnings=%d, want >=1", w)
	}
}

func TestCheckNamespaceConfigPidWithMount(t *testing.T) {
	desc := &config.ServiceDescription{
		Type:           service.TypeProcess,
		NamespacePID:   true,
		NamespaceMount: true,
	}
	e, w := checkNamespaceConfig(desc, "test")
	if e != 0 || w != 0 {
		t.Errorf("pid+mount ns: errors=%d warnings=%d, want 0/0", e, w)
	}
}

func TestCheckNamespaceConfigOnInternalService(t *testing.T) {
	desc := &config.ServiceDescription{
		Type:         service.TypeInternal,
		NamespacePID: true,
	}
	_, w := checkNamespaceConfig(desc, "test")
	if w < 1 {
		t.Errorf("ns on internal: warnings=%d, want >=1", w)
	}
}

func TestCheckNamespaceConfigOnTriggeredService(t *testing.T) {
	desc := &config.ServiceDescription{
		Type:           service.TypeTriggered,
		NamespaceMount: true,
	}
	_, w := checkNamespaceConfig(desc, "test")
	if w < 1 {
		t.Errorf("ns on triggered: warnings=%d, want >=1", w)
	}
}

func TestFindMappingOverlapNone(t *testing.T) {
	maps := []config.IDMapping{
		{ContainerID: 0, HostID: 1000, Size: 100},
		{ContainerID: 100, HostID: 2000, Size: 100},
	}
	if o := findMappingOverlap(maps); o != "" {
		t.Errorf("non-overlapping maps reported overlap: %s", o)
	}
}

func TestFindMappingOverlapDetected(t *testing.T) {
	maps := []config.IDMapping{
		{ContainerID: 0, HostID: 1000, Size: 100},
		{ContainerID: 50, HostID: 2000, Size: 100},
	}
	if o := findMappingOverlap(maps); o == "" {
		t.Error("overlapping maps not detected")
	}
}

func TestFindMappingOverlapAdjacent(t *testing.T) {
	maps := []config.IDMapping{
		{ContainerID: 0, HostID: 1000, Size: 100},
		{ContainerID: 100, HostID: 2000, Size: 50},
	}
	if o := findMappingOverlap(maps); o != "" {
		t.Errorf("adjacent (non-overlapping) maps reported overlap: %s", o)
	}
}

func TestCheckNamespaceOverlappingUidMaps(t *testing.T) {
	desc := &config.ServiceDescription{
		Type:          service.TypeProcess,
		NamespaceUser: true,
		NamespaceUidMap: []config.IDMapping{
			{ContainerID: 0, HostID: 1000, Size: 65536},
			{ContainerID: 100, HostID: 2000, Size: 100},
		},
		NamespaceGidMap: []config.IDMapping{
			{ContainerID: 0, HostID: 1000, Size: 65536},
		},
	}
	e, _ := checkNamespaceConfig(desc, "test")
	if e != 1 {
		t.Errorf("overlapping uid maps: errors=%d, want 1", e)
	}
}

// --- consumer-of validation tests ---

// makeSvcFile writes a small service description into dir/name.
func makeSvcFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
}

func TestCheckConsumerOfMissingProducer(t *testing.T) {
	dir := t.TempDir()
	// Note: no producer file written; consumer references "ghost".
	e, w := checkConsumerOf([]string{dir}, "consumer", "ghost")
	if e != 1 {
		t.Errorf("missing producer: errors=%d, want 1", e)
	}
	if w != 0 {
		t.Errorf("missing producer: warnings=%d, want 0", w)
	}
}

func TestCheckConsumerOfWrongType(t *testing.T) {
	dir := t.TempDir()
	makeSvcFile(t, dir, "prod", "type = internal\n")
	e, _ := checkConsumerOf([]string{dir}, "consumer", "prod")
	// Two errors expected: wrong type AND missing log-type=pipe.
	if e < 1 {
		t.Errorf("wrong-type producer: errors=%d, want >=1", e)
	}
}

func TestCheckConsumerOfMissingPipeLogType(t *testing.T) {
	dir := t.TempDir()
	makeSvcFile(t, dir, "prod",
		"type = process\ncommand = /bin/true\n")
	e, _ := checkConsumerOf([]string{dir}, "consumer", "prod")
	if e != 1 {
		t.Errorf("missing log-type=pipe: errors=%d, want 1", e)
	}
}

func TestCheckConsumerOfHappyPath(t *testing.T) {
	dir := t.TempDir()
	makeSvcFile(t, dir, "prod",
		"type = process\ncommand = /bin/true\nlog-type = pipe\n")
	e, w := checkConsumerOf([]string{dir}, "consumer", "prod")
	if e != 0 || w != 0 {
		t.Errorf("valid producer: errors=%d warnings=%d, want 0/0", e, w)
	}
}

// --- findServiceDesc @arg handling ---

func TestFindServiceDescSubstitutesServiceArg(t *testing.T) {
	dir := t.TempDir()
	// Base template file: command references $1.
	makeSvcFile(t, dir, "getty",
		"type = process\ncommand = /sbin/agetty tty$1\n")

	desc, path := findServiceDesc([]string{dir}, "getty@1")
	if desc == nil {
		t.Fatalf("findServiceDesc returned nil for getty@1")
	}
	if path == "" {
		t.Fatalf("findServiceDesc returned empty path for getty@1")
	}
	if len(desc.Command) != 2 || desc.Command[1] != "tty1" {
		t.Errorf("expected command [/sbin/agetty tty1], got %v", desc.Command)
	}
}

func TestFindServiceDescPlainNameUnchanged(t *testing.T) {
	dir := t.TempDir()
	makeSvcFile(t, dir, "svc",
		"type = process\ncommand = /bin/true\n")

	desc, _ := findServiceDesc([]string{dir}, "svc")
	if desc == nil {
		t.Fatalf("findServiceDesc returned nil for svc")
	}
	if len(desc.Command) != 1 || desc.Command[0] != "/bin/true" {
		t.Errorf("expected command [/bin/true], got %v", desc.Command)
	}
}

func TestFindServiceDescPrefersFullNameOverBase(t *testing.T) {
	dir := t.TempDir()
	// Both files present: the full-name file should win over the template.
	makeSvcFile(t, dir, "getty",
		"type = process\ncommand = /sbin/agetty tty$1\n")
	makeSvcFile(t, dir, "getty@1",
		"type = process\ncommand = /sbin/agetty console\n")

	desc, _ := findServiceDesc([]string{dir}, "getty@1")
	if desc == nil {
		t.Fatalf("findServiceDesc returned nil for getty@1")
	}
	if len(desc.Command) != 2 || desc.Command[1] != "console" {
		t.Errorf("expected full-name file to win (command [/sbin/agetty console]), got %v", desc.Command)
	}
}

// A run-as process.ResolveRunAs rejects means the service never starts;
// slinit-check said nothing about it.
func TestCheckRunAs(t *testing.T) {
	for _, c := range []struct {
		spec      string
		errs, wns int
	}{
		{"", 0, 0},
		{"root", 0, 0},
		{"root:root", 0, 0},
		{":wheel", 1, 0},
		{"foo:bar:audio:video", 1, 0},
		{"nosuchuser-slinit-check", 0, 1},
	} {
		e, w := checkRunAs(&config.ServiceDescription{RunAs: c.spec}, "test")
		if e != c.errs || w != c.wns {
			t.Errorf("run-as %q: errors=%d warnings=%d, want %d/%d", c.spec, e, w, c.errs, c.wns)
		}
	}
}

// A run-as inside the dynamic-user range, on a service that is not
// dynamic-user: the pool may hand the same ID to another service.
func TestCheckRunAsInPool(t *testing.T) {
	lo, hi := service.DynamicUIDRange()
	for _, c := range []struct {
		uid, gid uint32
		wns      int
	}{
		{0, 0, 0},
		{1000, 1000, 0},
		{lo - 1, lo - 1, 0},
		{lo, 100, 1},
		{0, hi, 1},
		{hi, hi, 1},
		{hi + 1, hi + 1, 0},
	} {
		if w := checkRunAsInPool("test", "u:g", c.uid, c.gid); w != c.wns {
			t.Errorf("run-as %d:%d: %d warnings; want %d", c.uid, c.gid, w, c.wns)
		}
	}
	// The dynamic UID wins at runtime: nothing to say about run-as.
	if e, w := checkRunAs(&config.ServiceDescription{RunAs: "root", DynamicUser: true}, "test"); e != 0 || w != 0 {
		t.Errorf("dynamic-user service with run-as root: errors=%d warnings=%d; want none", e, w)
	}
}

// dynamic-user on a machine with fs.protected_hardlinks = 0: the
// service can link other users' files into its directories. One
// warning; none with the sysctl on, unreadable, or without dynamic-user.
func TestCheckProtectedHardlinks(t *testing.T) {
	saved, savedErr := protectedHardlinksPath, stderr
	defer func() { protectedHardlinksPath, stderr = saved, savedErr }()
	sysctl := filepath.Join(t.TempDir(), "protected_hardlinks")
	protectedHardlinksPath = sysctl
	dyn := &config.ServiceDescription{DynamicUser: true}
	for _, c := range []struct {
		value string // "" leaves the file out
		desc  *config.ServiceDescription
		want  int
	}{
		{"0\n", dyn, 1},
		{"1\n", dyn, 0},
		{"", dyn, 0},
		{"0\n", &config.ServiceDescription{}, 0},
	} {
		os.Remove(sysctl)
		if c.value != "" {
			if err := os.WriteFile(sysctl, []byte(c.value), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		var out strings.Builder
		stderr = util.EscapeWriter{W: &out}
		if w := checkProtectedHardlinks(c.desc, "svc"); w != c.want {
			t.Errorf("fs.protected_hardlinks %q, dynamic-user %v: %d warnings; want %d", c.value, c.desc.DynamicUser, w, c.want)
		}
		if said := strings.Contains(out.String(), "fs.protected_hardlinks is 0"); said != (c.want == 1) {
			t.Errorf("fs.protected_hardlinks %q, dynamic-user %v: output %q", c.value, c.desc.DynamicUser, out.String())
		}
	}
}
