package config

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// fixHost pins the host facts the percentage and "all" forms are
// computed from, so the expected values do not depend on the machine
// the tests run on.
func fixHost(t *testing.T) {
	t.Helper()
	mem, tasks, numa, cpus := sdPhysicalMemory, sdSystemTasksMax, sdNUMAMaxNode, sdNUMANodeCPUs
	t.Cleanup(func() { sdPhysicalMemory, sdSystemTasksMax, sdNUMAMaxNode, sdNUMANodeCPUs = mem, tasks, numa, cpus })
	sdNUMANodeCPUs = func(n uint) (string, error) {
		if n > 2 {
			return "", os.ErrNotExist
		}
		return []string{"0-3,8-11", "4-7", ""}[n], nil // node 2 is memory alone
	}
	sdPhysicalMemory = func() (uint64, error) { return 8 << 30, nil }
	sdSystemTasksMax = func() (uint64, error) { return 32767, nil }
	sdNUMAMaxNode = func() (int, error) { return 1, nil }
}

// convertService converts a [Service] body and returns the emitted
// slinit lines and the warnings.
func convertService(t *testing.T, body string) ([]string, []SystemdWarning) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "probe.service")
	if err := os.WriteFile(p, []byte("[Service]\nExecStart=/bin/true\n"+body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, warns, err := ConvertSystemdUnit(p)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	var buf bytes.Buffer
	EmitSlinitFile(&buf, cfg)
	if _, err := Parse(bytes.NewReader(buf.Bytes()), "probe", p); err != nil {
		t.Fatalf("emitted file does not parse: %v\n%s", err, buf.String())
	}
	return strings.Split(buf.String(), "\n"), warns
}

func TestSystemdResourceMappings(t *testing.T) {
	fixHost(t)
	const sl = "Slice=system.slice\n" // a cgroup of its own: no cgroupNote
	cases := []struct {
		name, body string
		want       []string // emitted lines
		absent     []string // keys (or "key = file") that must not be emitted
		warn       string   // a WARN must contain this; "" means no WARN
	}{
		// memory: sizes, percentages, infinity, reset
		// DelegateSubgroup=: the main process's child cgroup; a name
		// that would collide with a kernel file is ignored, as systemd
		// ignores it.
		{"DelegateSubgroup", sl + "Delegate=yes\nDelegateSubgroup=supervisor\n", []string{"delegate-subgroup = supervisor"}, nil, ""},
		{"DelegateSubgroup reset", sl + "DelegateSubgroup=a\nDelegateSubgroup=\n", nil, []string{"delegate-subgroup"}, ""},
		{"DelegateSubgroup kernel name", sl + "DelegateSubgroup=cgroup.procs\n", nil, []string{"delegate-subgroup"}, "cgroup.procs"},
		{"MemoryMax size", sl + "MemoryMax=512M\n", []string{"cgroup-memory-max = 536870912"}, nil, ""},
		{"MemoryMax fraction", sl + "MemoryMax=1.5G\n", []string{"cgroup-memory-max = 1610612736"}, nil, ""},
		{"MemoryMax sum", sl + "MemoryMax=1G 512M\n", []string{"cgroup-memory-max = 1610612736"}, nil, ""},
		{"MemoryMax bytes", sl + "MemoryMax=4096\n", []string{"cgroup-memory-max = 4096"}, nil, ""},
		{"MemoryMax percent", sl + "MemoryMax=50%\n", []string{"cgroup-memory-max = 4294967296"}, nil, ""},
		{"MemoryMax permille", sl + "MemoryMax=125‰\n", []string{"cgroup-memory-max = 1073741824"}, nil, ""},
		{"MemoryHigh two decimals", sl + "MemoryHigh=12.5%\n", []string{"cgroup-memory-high = 1073741824"}, nil, ""},
		{"MemoryMax infinity", sl + "MemoryMax=infinity\n", nil, []string{"cgroup-memory-max"}, ""},
		{"MemoryMax reset", sl + "MemoryMax=1G\nMemoryMax=\n", nil, []string{"cgroup-memory-max"}, ""},
		{"MemoryMax last wins", sl + "MemoryMax=1G\nMemoryMax=2G\n", []string{"cgroup-memory-max = 2147483648"}, nil, ""},
		{"MemoryMax zero", sl + "MemoryMax=0\n", nil, []string{"cgroup-memory-max"}, "MemoryMax=0 ignored"},
		{"MemoryMax lower-case suffix", sl + "MemoryMax=512m\n", nil, []string{"cgroup-memory-max"}, "MemoryMax=512m ignored"},
		{"MemoryMax over 100%", sl + "MemoryMax=150%\n", nil, []string{"cgroup-memory-max"}, "MemoryMax=150% ignored"},
		{"MemorySwapMax zero", sl + "MemorySwapMax=0\n", []string{"cgroup-swap-max = 0"}, nil, ""},
		{"MemoryLow infinity", sl + "MemoryLow=infinity\n", []string{"cgroup-memory-low = max"}, nil, ""},
		{"MemoryMin zero is the default", sl + "MemoryMin=0\n", nil, []string{"cgroup-memory-min"}, ""},
		{"MemoryZSwapMax", sl + "MemoryZSwapMax=1G\nMemoryZSwapWriteback=no\n",
			[]string{"cgroup-setting = memory.zswap.max 1073741824", "cgroup-setting = memory.zswap.writeback 0"}, nil, ""},
		{"MemoryZSwapWriteback yes is the default", sl + "MemoryZSwapWriteback=no\nMemoryZSwapWriteback=yes\n",
			nil, []string{"cgroup-setting = memory.zswap.writeback"}, ""},

		// MemoryLimit= as systemd 257 applied it
		{"MemoryLimit alone", sl + "MemoryLimit=1G\n", []string{"cgroup-memory-max = 1073741824"}, nil, ""},
		{"MemoryLimit then MemoryMax", sl + "MemoryLimit=1G\nMemoryMax=2G\n", []string{"cgroup-memory-max = 2147483648"}, nil, ""},
		{"MemoryMax then MemoryLimit", sl + "MemoryMax=2G\nMemoryLimit=1G\n", []string{"cgroup-memory-max = 2147483648"}, nil, ""},
		{"MemoryLimit yields to MemoryHigh", sl + "MemoryLimit=1G\nMemoryHigh=512M\n",
			[]string{"cgroup-memory-high = 536870912"}, []string{"cgroup-memory-max"}, ""},
		{"MemoryLimit back after MemoryHigh reset", sl + "MemoryLimit=1G\nMemoryHigh=512M\nMemoryHigh=\n",
			[]string{"cgroup-memory-max = 1073741824"}, []string{"cgroup-memory-high"}, ""},

		// tasks
		{"TasksMax", sl + "TasksMax=100\n", []string{"cgroup-pids-max = 100"}, nil, ""},
		{"TasksMax percent", sl + "TasksMax=15%\n", []string{"cgroup-pids-max = 4915"}, nil, ""},
		{"TasksMax infinity", sl + "TasksMax=100\nTasksMax=infinity\n", nil, []string{"cgroup-pids-max"}, ""},
		{"TasksMax zero", sl + "TasksMax=0\n", nil, []string{"cgroup-pids-max"}, "TasksMax=0 ignored"},

		// CPU weight, CPUShares= as systemd 257 applied it
		{"CPUWeight", sl + "CPUWeight=200\n", []string{"cgroup-cpu-weight = 200"}, nil, ""},
		{"StartupCPUWeight", sl + "StartupCPUWeight=20\nCPUWeight=200\n", []string{"startup-cpu-weight = 20", "cgroup-cpu-weight = 200"}, nil, ""},
		{"StartupIOWeight", sl + "StartupIOWeight=10\n", []string{"startup-io-weight = 10"}, nil, ""},
		{"StartupMemoryHigh", sl + "StartupMemoryHigh=1G\n", []string{"startup-memory-high = 1073741824"}, nil, ""},
		{"StartupMemoryMax infinity", sl + "StartupMemoryMax=infinity\n", []string{"startup-memory-max = max"}, nil, ""},
		{"StartupMemorySwapMax 0", sl + "StartupMemorySwapMax=0\n", []string{"startup-swap-max = 0"}, nil, ""},
		{"StartupCPUWeight empty", sl + "StartupCPUWeight=20\nStartupCPUWeight=\n", nil, []string{"startup-cpu-weight"}, ""},
		{"StartupMemoryMax empty", sl + "StartupMemoryMax=\n", []string{"startup-memory-max = max"}, nil, ""},
		{"StartupMemoryLow empty", sl + "StartupMemoryLow=\n", []string{"startup-memory-low = 0"}, nil, ""},
		{"CPUWeight idle", sl + "CPUWeight=idle\n", []string{"cgroup-setting = cpu.idle 1"}, []string{"cgroup-cpu-weight"}, ""},
		{"CPUWeight idle then number", sl + "CPUWeight=idle\nCPUWeight=50\n",
			[]string{"cgroup-cpu-weight = 50"}, []string{"cgroup-setting = cpu.idle"}, ""},
		{"CPUWeight out of range", sl + "CPUWeight=10001\n", nil, []string{"cgroup-cpu-weight"}, "CPUWeight=10001 ignored"},
		{"CPUShares", sl + "CPUShares=2048\n", []string{"cgroup-cpu-weight = 200"}, nil, ""},
		{"CPUShares clamps to 1", sl + "CPUShares=2\n", []string{"cgroup-cpu-weight = 1"}, nil, ""},
		{"CPUShares yields to CPUWeight", sl + "CPUWeight=50\nCPUShares=2048\n", []string{"cgroup-cpu-weight = 50"}, nil, ""},
		{"CPUWeight reset uncovers CPUShares", sl + "CPUShares=2048\nCPUWeight=50\nCPUWeight=\n",
			[]string{"cgroup-cpu-weight = 200"}, nil, ""},

		// cpu.max
		{"CPUQuota", sl + "CPUQuota=50%\n", []string{"cgroup-cpu-max = 50000 100000"}, nil, ""},
		{"CPUQuota over one CPU", sl + "CPUQuota=200%\n", []string{"cgroup-cpu-max = 200000 100000"}, nil, ""},
		{"CPUQuota then period", sl + "CPUQuota=50%\nCPUQuotaPeriodSec=10ms\n", []string{"cgroup-cpu-max = 5000 10000"}, nil, ""},
		{"period then CPUQuota", sl + "CPUQuotaPeriodSec=10ms\nCPUQuota=50%\n", []string{"cgroup-cpu-max = 5000 10000"}, nil, ""},
		{"period clamped up for a small quota", sl + "CPUQuotaPeriodSec=500us\nCPUQuota=50%\n", []string{"cgroup-cpu-max = 1000 2000"}, nil, ""},
		{"tiny quota", sl + "CPUQuota=0.05%\n", []string{"cgroup-cpu-max = 1000 1000000"}, nil, ""},
		{"period alone", sl + "CPUQuotaPeriodSec=10ms\n", nil, []string{"cgroup-cpu-max"}, ""},
		{"CPUQuota reset", sl + "CPUQuota=50%\nCPUQuota=\n", nil, []string{"cgroup-cpu-max"}, ""},
		{"CPUQuota zero", sl + "CPUQuota=0%\n", nil, []string{"cgroup-cpu-max"}, "CPUQuota=0% ignored"},
		{"CPUQuota no percent", sl + "CPUQuota=50\n", nil, []string{"cgroup-cpu-max"}, "CPUQuota=50 ignored"},

		// io.weight, BlockIOWeight= as systemd 257 applied it
		{"IOWeight", sl + "IOWeight=500\n", []string{"cgroup-io-weight = 500"}, nil, ""},
		{"BlockIOWeight", sl + "BlockIOWeight=1000\n", []string{"cgroup-io-weight = 200"}, nil, ""},
		{"BlockIOWeight yields to IOWeight", sl + "BlockIOWeight=1000\nIOWeight=50\n", []string{"cgroup-io-weight = 50"}, nil, ""},
		{"BlockIOWeight out of range", sl + "BlockIOWeight=5\n", nil, []string{"cgroup-io-weight"}, "BlockIOWeight=5 ignored"},

		// ioprio
		{"IOSchedulingClass alone", "IOSchedulingClass=idle\n", []string{"ioprio = idle:4"}, nil, ""},
		{"IOSchedulingPriority alone", "IOSchedulingPriority=7\n", []string{"ioprio = best-effort:7"}, nil, ""},
		{"class then priority", "IOSchedulingClass=realtime\nIOSchedulingPriority=2\n", []string{"ioprio = realtime:2"}, nil, ""},
		{"priority then class", "IOSchedulingPriority=2\nIOSchedulingClass=realtime\n", []string{"ioprio = realtime:2"}, nil, ""},
		{"class none is the default", "IOSchedulingPriority=2\nIOSchedulingClass=none\n", []string{"ioprio = best-effort:4"}, nil, ""},
		{"ioprio reset", "IOSchedulingClass=idle\nIOSchedulingPriority=\n", nil, []string{"ioprio"}, ""},
		{"bad class", "IOSchedulingClass=fast\n", nil, []string{"ioprio"}, "IOSchedulingClass=fast ignored"},
		{"bad priority", "IOSchedulingPriority=8\n", nil, []string{"ioprio"}, "IOSchedulingPriority=8 ignored"},

		// scheduling
		{"fifo alone runs at 1", "CPUSchedulingPolicy=fifo\n", []string{"sched-policy = fifo", "sched-priority = 1"}, nil, ""},
		{"rr and priority", "CPUSchedulingPriority=50\nCPUSchedulingPolicy=rr\n", []string{"sched-policy = rr", "sched-priority = 50"}, nil, ""},
		{"other clamps priority", "CPUSchedulingPriority=50\nCPUSchedulingPolicy=other\n",
			[]string{"sched-policy = other"}, []string{"sched-priority"}, ""},
		{"batch", "CPUSchedulingPolicy=batch\n", []string{"sched-policy = batch"}, nil, ""},
		{"policy reset", "CPUSchedulingPolicy=fifo\nCPUSchedulingPolicy=\n", nil, []string{"sched-policy", "sched-priority"}, ""},
		{"ext", "CPUSchedulingPolicy=ext\n", nil, []string{"sched-policy"}, "CPUSchedulingPolicy=ext ignored"},
		{"slinit alias is not systemd's", "CPUSchedulingPolicy=realtime\n", nil, []string{"sched-policy"}, "ignored"},
		// slinit's default is yes: a no is written out.
		{"policy without reset-on-fork", "CPUSchedulingPolicy=fifo\n", []string{"sched-policy = fifo"}, []string{"sched-reset-on-fork"}, ""},
		{"policy, no then yes", "CPUSchedulingPolicy=rr\nCPUSchedulingResetOnFork=no\nCPUSchedulingResetOnFork=yes\n", []string{"sched-reset-on-fork = yes"}, []string{"sched-reset-on-fork = no"}, ""},
		{"policy, reset-on-fork no", "CPUSchedulingResetOnFork=no\nCPUSchedulingPolicy=rr\n", []string{"sched-reset-on-fork = no"}, []string{"sched-reset-on-fork = yes"}, ""},
		{"policy, reset-on-fork yes", "CPUSchedulingPolicy=rr\nCPUSchedulingResetOnFork=yes\n", []string{"sched-reset-on-fork = yes"}, []string{"sched-reset-on-fork = no"}, ""},
		{"policy taken back", "CPUSchedulingResetOnFork=no\nCPUSchedulingPolicy=rr\nCPUSchedulingPolicy=\n", nil, []string{"sched-"}, ""},
		{"reset-on-fork", "CPUSchedulingResetOnFork=on\n", []string{"sched-reset-on-fork = yes"}, nil, ""},
		{"reset-on-fork no", "CPUSchedulingResetOnFork=no\n", nil, []string{"sched-reset-on-fork"}, ""},
		{"reset-on-fork bad", "CPUSchedulingResetOnFork=maybe\n", nil, []string{"sched-reset-on-fork"}, "ignored"},

		// NUMA
		{"NUMA", "NUMAPolicy=bind\nNUMAMask=0-1\n", []string{"numa-mempolicy = bind", "numa-nodes = 0-1"}, nil, ""},
		{"NUMA mask first", "NUMAMask=0 1\nNUMAPolicy=interleave\n", []string{"numa-mempolicy = interleave", "numa-nodes = 0-1"}, nil, ""},
		{"NUMAMask alone does nothing", "NUMAMask=0\n", nil, []string{"numa-nodes", "numa-mempolicy"}, ""},
		{"NUMAMask all", "NUMAPolicy=bind\nNUMAMask=all\n", []string{"numa-nodes = 0-1"}, nil, ""},
		{"NUMAPolicy local", "NUMAPolicy=local\n", []string{"numa-mempolicy = local"}, []string{"numa-nodes"}, ""},
		{"NUMAPolicy local with a mask", "NUMAMask=0\nNUMAPolicy=local\nNUMAMask=1\n", []string{"numa-mempolicy = local"}, []string{"numa-nodes"}, ""},
		{"NUMAPolicy default with a mask", "NUMAPolicy=default\nNUMAMask=0\n", []string{"numa-mempolicy = default"}, []string{"numa-nodes"}, ""},
		{"NUMAPolicy bad", "NUMAPolicy=spread\n", nil, []string{"numa-mempolicy"}, "NUMAPolicy=spread ignored"},

		// CPU sets
		{"CPUAffinity adds up", "CPUAffinity=0 2-3\nCPUAffinity=5\n", []string{"cpu-affinity = 0,2-3,5"}, nil, ""},
		{"CPUAffinity reset", "CPUAffinity=0\nCPUAffinity=\nCPUAffinity=1\n", []string{"cpu-affinity = 1"}, nil, ""},
		{"CPUAffinity bad word skipped", "CPUAffinity=0,x,2\n", []string{"cpu-affinity = 0,2"}, nil, `"x" is no CPU`},
		{"CPUAffinity numa", "CPUAffinity=numa\nNUMAPolicy=bind\nNUMAMask=0 2\n", []string{"cpu-affinity = 0-3,8-11"}, nil, ""},
		{"CPUAffinity numa after the mask", "NUMAMask=0-1\nCPUAffinity=6\nCPUAffinity=numa\n", []string{"cpu-affinity = 0-11"}, []string{"numa-nodes"}, ""},
		{"CPUAffinity numa replaced", "NUMAMask=0\nCPUAffinity=numa\nCPUAffinity=6\n", []string{"cpu-affinity = 6"}, nil, ""},
		{"CPUAffinity numa without a mask", "CPUAffinity=numa\n", nil, []string{"cpu-affinity"}, "names no node with CPUs"},
		{"CPUAffinity numa of memory", "CPUAffinity=numa\nNUMAMask=2\n", nil, []string{"cpu-affinity"}, "names no node with CPUs"},
		{"CPUAffinity numa of no node", "CPUAffinity=numa\nNUMAMask=3\n", nil, []string{"cpu-affinity"}, "the CPUs of NUMA node 3"},
		{"AllowedCPUs", sl + "AllowedCPUs=0 2\n", []string{"cgroup-cpuset-cpus = 0,2"}, nil, ""},
		{"AllowedMemoryNodes", sl + "AllowedMemoryNodes=0-1\n", []string{"cgroup-cpuset-mems = 0-1"}, nil, ""},
		{"StartupAllowedCPUs alone", sl + "StartupAllowedCPUs=0\n", []string{"startup-allowed-cpus = 0"}, []string{"cgroup-cpuset-cpus"}, ""},
		{"StartupAllowedCPUs reset", sl + "StartupAllowedCPUs=0\nStartupAllowedCPUs=\n", nil, []string{"startup-allowed-cpus"}, ""},
		{"StartupAllowedCPUs with steady", sl + "StartupAllowedCPUs=0\nAllowedCPUs=0-3\n",
			[]string{"startup-allowed-cpus = 0", "cgroup-cpuset-cpus = 0-3"}, nil, ""},
		{"steady then StartupAllowedCPUs", sl + "AllowedCPUs=0-3\nStartupAllowedCPUs=0\n",
			[]string{"startup-allowed-cpus = 0", "cgroup-cpuset-cpus = 0-3"}, nil, ""},
		{"StartupAllowedMemoryNodes with steady", sl + "AllowedMemoryNodes=0-1\nStartupAllowedMemoryNodes=0\n",
			[]string{"startup-allowed-memory-nodes = 0", "cgroup-cpuset-mems = 0-1"}, nil, ""},
		{"CPUSetPartition", sl + "CPUSetPartition=root\n", []string{"cpuset-partition = root"}, nil, ""},
		{"CPUSetPartition bad", sl + "CPUSetPartition=shared\n", nil, []string{"cpuset-partition"}, "ignored"},

		// process attributes
		{"CoredumpFilter default", "CoredumpFilter=default\n", []string{"coredump-filter = 0x33"}, nil, ""},
		{"CoredumpFilter names add up", "CoredumpFilter=private-anonymous\nCoredumpFilter=shared-dax\n", []string{"coredump-filter = 0x101"}, nil, ""},
		{"CoredumpFilter number is hex", "CoredumpFilter=33\n", []string{"coredump-filter = 0x33"}, nil, ""},
		{"CoredumpFilter all", "CoredumpFilter=all\n", []string{"coredump-filter = 0xffffffff"}, nil, ""},
		{"CoredumpFilter reset", "CoredumpFilter=all\nCoredumpFilter=\n", nil, []string{"coredump-filter"}, ""},
		{"CoredumpFilter bad", "CoredumpFilter=stack\n", nil, []string{"coredump-filter"}, "CoredumpFilter=stack ignored"},
		{"MemoryKSM", "MemoryKSM=yes\n", []string{"memory-ksm = yes"}, nil, ""},
		{"MemoryKSM unset", "MemoryKSM=yes\nMemoryKSM=\n", nil, []string{"memory-ksm"}, ""},
		{"MemoryTHP disable", "MemoryTHP=disable\n", []string{"memory-thp = never"}, nil, ""},
		{"MemoryTHP system", "MemoryTHP=disable\nMemoryTHP=system\n", nil, []string{"memory-thp"}, ""},
		{"MemoryTHP madvise", "MemoryTHP=madvise\n", nil, []string{"memory-thp"}, "MemoryTHP=madvise ignored"},
		{"directory quota", "CacheDirectoryQuota=1G\n", []string{"cache-directory-quota = 1073741824"}, nil, ""},
		{"directory quota percent", "StateDirectoryQuota=10%\n", nil, []string{"state-directory-quota"}, "ignored"},
		{"directory quota off", "LogsDirectoryQuota=1G\nLogsDirectoryQuota=off\n", nil, []string{"logs-directory-quota"}, ""},
		{"directory accounting", "StateDirectoryAccounting=yes\n", []string{"state-directory-accounting = yes"}, nil, ""},

		// pressure: the service watches its own (export), not slinit
		{"MemoryPressureWatch", sl + "MemoryPressureWatch=on\n", []string{"memory-pressure-export = yes"}, []string{"memory-pressure-watch"}, ""},
		{"CPUPressureWatch skip", sl + "CPUPressureWatch=skip\n", []string{"cpu-pressure-export = skip"}, nil, ""},
		{"IOPressureWatch no", sl + "IOPressureWatch=false\n", []string{"io-pressure-export = no"}, nil, ""},
		{"MemoryPressureWatch reset", sl + "MemoryPressureWatch=no\nMemoryPressureWatch=\n", nil, []string{"memory-pressure-export"}, ""},
		{"MemoryPressureWatch bad", sl + "MemoryPressureWatch=maybe\n", nil, []string{"memory-pressure-export"}, "ignored"},
		{"MemoryPressureThresholdSec", "MemoryPressureThresholdSec=150ms\n", []string{"memory-pressure-threshold = 150000us"}, nil, ""},
		{"MemoryPressureThresholdSec infinity", "MemoryPressureThresholdSec=1s\nMemoryPressureThresholdSec=infinity\n", nil, []string{"memory-pressure-threshold"}, ""},
		{"IOPressureThresholdSec zero", "IOPressureThresholdSec=0\n", []string{"io-pressure-threshold = 1us"}, nil, ""},
		{"CPUPressureThresholdSec bad", "CPUPressureThresholdSec=soon\n", nil, []string{"cpu-pressure-threshold"}, "ignored"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lines, warns := convertService(t, c.body)
			for _, w := range c.want {
				if !slices.Contains(lines, w) {
					t.Errorf("missing %q in:\n%s", w, strings.Join(lines, "\n"))
				}
			}
			for _, a := range c.absent {
				for _, l := range lines {
					if strings.HasPrefix(l, a+" ") || strings.HasPrefix(l, a+" =") {
						t.Errorf("unexpected %q", l)
					}
				}
			}
			var got []string
			for _, w := range warns {
				if w.Level == "WARN" {
					got = append(got, w.Msg)
				}
			}
			switch {
			case c.warn == "" && len(got) > 0:
				t.Errorf("unexpected WARN: %q", got)
			case c.warn != "" && !slices.ContainsFunc(got, func(m string) bool { return strings.Contains(m, c.warn) }):
				t.Errorf("no WARN containing %q in %q", c.warn, got)
			}
		})
	}
}

// The emitted lines reach the service description slinit runs: the
// direct loader's path, SystemdUnitToServiceDescription.
func TestSystemdResourceDescription(t *testing.T) {
	fixHost(t)
	p := filepath.Join(t.TempDir(), "probe.service")
	body := "[Service]\nExecStart=/bin/true\nSlice=system.slice\n" +
		"MemoryMax=512M\nMemoryZSwapMax=1G\nTasksMax=100\nCPUQuota=50%\nCPUWeight=idle\n" +
		"AllowedCPUs=0-3\nStartupAllowedCPUs=0\n" +
		"IOSchedulingClass=best-effort\nIOSchedulingPriority=6\n" +
		"CPUSchedulingPolicy=fifo\nCPUAffinity=1,3\nNUMAPolicy=bind\nNUMAMask=0\nCoredumpFilter=default\n"
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	desc, err := SystemdUnitToServiceDescription(p, "probe")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []CgroupSetting{
		{File: "memory.max", Value: "536870912"}, {File: "memory.zswap.max", Value: "1073741824"}, {File: "pids.max", Value: "100"},
		{File: "cpu.max", Value: "50000 100000"}, {File: "cpu.idle", Value: "1"}, {File: "cpuset.cpus", Value: "0-3"},
	} {
		if !slices.Contains(desc.CgroupSettings, want) {
			t.Errorf("CgroupSettings %v lacks %v", desc.CgroupSettings, want)
		}
	}
	if !slices.Contains(desc.StartupCgroups, CgroupSetting{File: "cpuset.cpus", Value: "0"}) {
		t.Errorf("StartupCgroups = %v", desc.StartupCgroups)
	}
	if desc.IOPrio != "best-effort:6" {
		t.Errorf("IOPrio = %q", desc.IOPrio)
	}
	if c, l := parseIOPrio(desc.IOPrio); c != 2 || l != 6 {
		t.Errorf("parseIOPrio(%q) = %d:%d", desc.IOPrio, c, l)
	}
	if !desc.SchedPolicySet || desc.SchedPolicy != 1 || desc.SchedPriority != 1 {
		t.Errorf("sched = %v/%d/%d, want SCHED_FIFO at 1", desc.SchedPolicySet, desc.SchedPolicy, desc.SchedPriority)
	}
	if !slices.Equal(desc.CPUAffinity, []uint{1, 3}) {
		t.Errorf("CPUAffinity = %v", desc.CPUAffinity)
	}
	if !desc.NumaMempolicySet || !slices.Equal(desc.NumaNodes, []uint{0}) {
		t.Errorf("NUMA = %v %v", desc.NumaMempolicySet, desc.NumaNodes)
	}
	if desc.CoredumpFilter != "0x33" {
		t.Errorf("CoredumpFilter = %q", desc.CoredumpFilter)
	}
}

// Without slice= or cgroup= the cgroup settings landed in the daemon's
// shared --cgroup-path or nowhere, with a WARN saying so. A unit that
// sets them now gets the slice systemd puts it in (system.slice; for a
// user instance app.slice), with a NOTE, and none once the unit has a
// Slice= of its own, wherever in the unit.
func TestSystemdResourceNeedsOwnCgroup(t *testing.T) {
	fixHost(t)
	count := func(warns []SystemdWarning) int {
		n := 0
		for _, w := range warns {
			if strings.Contains(w.Msg, "cgroup of the service's own") {
				if w.Level != "NOTE" {
					t.Errorf("%s: %s", w.Level, w.Msg)
				}
				n++
			}
		}
		return n
	}
	has := func(lines []string, want string) bool {
		for _, l := range lines {
			if l == want {
				return true
			}
		}
		return false
	}
	out, w := convertService(t, "MemoryMax=1G\nTasksMax=10\nCPUWeight=20\n")
	if count(w) != 1 || !has(out, "slice = system.slice") {
		t.Errorf("no Slice=: %d notes, want 1, and slice = system.slice: %v\n%s", count(w), w, strings.Join(out, "\n"))
	}
	if out, w := convertService(t, "Slice=system.slice\nMemoryMax=1G\n"); count(w) != 0 || !has(out, "slice = system.slice") {
		t.Errorf("with Slice=: %d notes, want 0", count(w))
	}
	// Slice= after the settings (or in a drop-in) counts too: the check
	// runs once the whole unit is read.
	if out, w := convertService(t, "MemoryMax=1G\nSlice=apps.slice\n"); count(w) != 0 || has(out, "slice = system.slice") {
		t.Errorf("with a later Slice=: %d notes, want 0\n%s", count(w), strings.Join(out, "\n"))
	}
	if out, w := convertService(t, "CPUAffinity=0\nIOSchedulingClass=idle\n"); count(w) != 0 || has(out, "slice = system.slice") {
		t.Errorf("process attributes need no cgroup, got %d notes", count(w))
	}
	// The managed-oom kill, which needs a cgroup of the service's own,
	// is kept on the one the resource settings brought.
	if out, _ := convertService(t, "MemoryMax=1G\nManagedOOMMemoryPressure=kill\n"); !has(out, "managed-oom-memory-pressure = kill") {
		t.Errorf("managed-oom kill dropped beside the slice:\n%s", strings.Join(out, "\n"))
	}

	p := filepath.Join(t.TempDir(), "probe.service")
	if err := os.WriteFile(p, []byte("[Service]\nExecStart=/bin/true\nMemoryMax=1G\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := ConvertSystemdUnitFor(testUserScope(t, nil), p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := cfg.hasMapped("slice"); v != "app.slice" {
		t.Errorf("user instance: slice = %q, want app.slice", v)
	}
}

// The gaps and ignored directives answer as classified: a confining gap
// with a WARN, a behavioural one with a NOTE, an ignored one silently.
func TestSystemdResourceGapsAndIgnored(t *testing.T) {
	for _, c := range []struct{ body, level, text string }{
		{"BlockIOReadBandwidth=/dev/sda 1M\n", "NOTE", "removed in systemd 258"},
		{"StartupMemoryZSwapMax=1G\n", "NOTE", "zswap"},
		{"OOMRules=heavy\n", "NOTE", "oomd rulesets"},
	} {
		_, warns := convertService(t, c.body)
		if !slices.ContainsFunc(warns, func(w SystemdWarning) bool {
			return w.Level == c.level && strings.Contains(w.Msg, c.text)
		}) {
			t.Errorf("%s: want a %s containing %q, got %v", strings.TrimSpace(c.body), c.level, c.text, warns)
		}
	}
	for _, body := range []string{"MemoryAccounting=yes\n", "CPUAccounting=yes\n", "NetClass=auto\n", "DefaultMemoryLow=1G\n"} {
		if _, warns := convertService(t, body); len(warns) != 0 {
			t.Errorf("%s: ignored, want no warning, got %v", strings.TrimSpace(body), warns)
		}
	}
}

// The value grammars against the systemd parsers they copy.
func TestSystemdResourceGrammars(t *testing.T) {
	for in, want := range map[string]uint64{
		"0": 0, "1K": 1024, "1.5K": 1536, "10.M": 10 << 20, "1G 512M": 1<<30 + 512<<20, "2B": 2, "1E": 1 << 60,
	} {
		if got, err := sdParseSize(in); err != nil || got != want {
			t.Errorf("sdParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "1k", "512M 1G", "1G 1G", "-1", "1Gx", "x", "20E"} {
		if got, err := sdParseSize(in); err == nil {
			t.Errorf("sdParseSize(%q) = %d, want an error", in, got)
		}
	}
	for in, want := range map[string]int{"50%": 5000, "12.5%": 1250, "12.34%": 1234, "5‰": 50, "5.5‰": 55, "7‱": 7, "0%": 0, "100%": 10000} {
		if got, ok, err := sdPermyriad(in, true); err != nil || !ok || got != want {
			t.Errorf("sdPermyriad(%q) = %d, %v, %v; want %d", in, got, ok, err, want)
		}
	}
	for _, in := range []string{"05%", "+5%", "1.234%", "5.%", "1.5‱", "101%", "x%"} {
		if _, ok, err := sdPermyriad(in, true); !ok || err == nil {
			t.Errorf("sdPermyriad(%q): want an error", in)
		}
	}
	if _, ok, _ := sdPermyriad("512M", true); ok {
		t.Errorf("sdPermyriad(512M) claims a percentage")
	}
	for in, want := range map[string]uint64{"10ms": 10000, "1s": 1e6, "1": 1e6, "500us": 500, "1.5s": 1500000} {
		if got, ok := sdTimespanUsec(in); !ok || got != want {
			t.Errorf("sdTimespanUsec(%q) = %d, %v; want %d", in, got, ok, want)
		}
	}
}

// The cross-field rules of slinit's loader (validateDesc) are where a
// mapping of scheduling or NUMA settings would turn a unit systemd runs
// into one slinit refuses: a bare CPUSchedulingPolicy=fifo (systemd runs
// it at priority 1) and a NUMAMask= without NUMAPolicy= (systemd ignores
// the mask). Both must load; a priority without an rt policy, which
// systemd fails at sched_setattr, is refused.
func TestSystemdResourceLoaderValidation(t *testing.T) {
	fixHost(t)
	dl := NewDirLoader(service.NewServiceSet(&testConsumerLogger{}), nil)
	for body, ok := range map[string]bool{
		"CPUSchedulingPolicy=fifo\n":                         true,
		"CPUSchedulingPriority=20\nCPUSchedulingPolicy=rr\n": true,
		"NUMAMask=0\n":                  true,
		"NUMAPolicy=bind\nNUMAMask=0\n": true,
		"CPUSchedulingPriority=20\n":    false,
		"CPUSchedulingPriority=0\n":     true,
		"CPUSchedulingPolicy=rr\nCPUSchedulingPolicy=\nCPUSchedulingPriority=20\n": false,
		"CPUSchedulingPriority=20\nCPUSchedulingPolicy=batch\n":                    true,
	} {
		p := writeUnit(t, t.TempDir(), "probe.service", "[Service]\nExecStart=/bin/true\n"+body)
		desc, err := SystemdUnitToServiceDescription(p, "probe")
		if (err == nil) != ok {
			t.Errorf("%s: %v, want ok=%v", strings.TrimSpace(body), err, ok)
		}
		if err == nil {
			if err := dl.validateDesc("probe", desc); err != nil {
				t.Errorf("%s: validateDesc = %v", strings.TrimSpace(body), err)
			}
		}
	}
}

// Delegate=yes delegates the service's own cgroup, which every systemd
// service has; slinit delegates nothing without slice= or cgroup=, and
// docker.service got `delegate = yes` alone. Loaded directly the unit
// gets systemd's slice, best-effort; a converted file cannot say
// best-effort, and a slice that cannot be made fails a delegating
// service's start, so the file keeps `delegate` alone and a note says
// what to add.
func TestSystemdDelegateGetsACgroup(t *testing.T) {
	load := func(lines string) *ServiceDescription {
		t.Helper()
		p := filepath.Join(t.TempDir(), "x.service")
		if err := os.WriteFile(p, []byte("[Service]\nExecStart=/bin/true\n"+lines), 0o644); err != nil {
			t.Fatal(err)
		}
		desc, err := SystemdUnitToServiceDescription(p, "x")
		if err != nil {
			t.Fatalf("%q: %v", lines, err)
		}
		return desc
	}
	for _, tc := range []struct {
		lines             string
		slice, fileSlice  string
		bestEffort, noted bool
	}{
		{"Delegate=yes\n", "system.slice", "", true, true},
		{"Delegate=cpu memory\n", "system.slice", "", true, true},
		{"Delegate=yes\nSlice=machine.slice\n", "machine.slice", "machine.slice", false, false},
		{"Delegate=no\n", "", "", false, false},
		{"Delegate=yes\nDelegate=no\n", "", "", false, false},
		// Resource settings imply the slice in a file too, as since 4.15.0.
		{"Delegate=yes\nMemoryMax=1G\n", "system.slice", "system.slice", true, false},
		// A filter's slice is the filter's: it must not be skipped
		// (systemd-udevd: Delegate=pids with IPAddressDeny=any).
		{"Delegate=pids\nIPAddressDeny=any\n", "system.slice", "system.slice", false, false},
		{"IPAddressDeny=any\nDelegate=pids\n", "system.slice", "system.slice", false, false},
		{"Delegate=yes\nDeviceAllow=/dev/null r\n", "system.slice", "system.slice", false, false},
	} {
		desc := load(tc.lines)
		if desc.Slice != tc.slice || desc.sliceImplied != tc.bestEffort {
			t.Errorf("%q loaded: slice = %q best-effort = %v, want %q %v", tc.lines, desc.Slice, desc.sliceImplied, tc.slice, tc.bestEffort)
		}
		file, warns := convertWarns(t, "[Service]\nExecStart=/bin/true\n"+tc.lines)
		if file.Slice != tc.fileSlice {
			t.Errorf("%q converted: slice = %q, want %q", tc.lines, file.Slice, tc.fileSlice)
		}
		noted := slices.ContainsFunc(warns, func(w SystemdWarning) bool {
			return strings.Contains(w.Msg, "add `slice = system.slice` where the cgroup tree is writable")
		})
		if noted != tc.noted {
			t.Errorf("%q: advice to add the slice printed = %v, want %v: %v", tc.lines, noted, tc.noted, warns)
		}
	}
	// A slice the converter wrote for something else is fatal with
	// Delegate= in the file, and the note says so; the unit's own slice and
	// a filter's are meant to be.
	const fatal = "in a converted file the start fails"
	for lines, want := range map[string]bool{
		"ExitType=cgroup\nDelegate=yes\n":                    true,
		"Delegate=cpu\nExitType=cgroup\n":                    true,
		"Delegate=yes\nMemoryMax=1G\n":                       true,
		"ExitType=cgroup\n":                                  false,
		"ExitType=cgroup\nDelegate=no\n":                     false,
		"ExitType=cgroup\nDelegate=yes\nSlice=own.slice\n":   false,
		"ExitType=cgroup\nDelegate=yes\nIPAddressDeny=any\n": false,
		"MemoryMax=1G\nDelegate=yes\nSlice=own.slice\n":      false,
	} {
		_, warns := convertWarns(t, "[Service]\nExecStart=/bin/true\n"+lines)
		if got := slices.ContainsFunc(warns, func(w SystemdWarning) bool {
			return w.Level == "NOTE" && strings.Contains(w.Msg, fatal)
		}); got != want {
			t.Errorf("%q: the fatal slice noted = %v, want %v: %v", lines, got, want, warns)
		}
	}
	if _, warns, err := SystemdProperties([]string{"Delegate=yes", "MemoryMax=1G"}); err != nil ||
		slices.ContainsFunc(warns, func(w SystemdWarning) bool { return strings.Contains(w.Msg, fatal) }) {
		t.Errorf("properties: %v %v; want no note about a file", warns, err)
	}
	// A property mapped on its own makes no unit, no slice and no advice.
	lines, warns, err := SystemdProperties([]string{"Delegate=yes"})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if strings.HasPrefix(l, "slice") {
			t.Errorf("SystemdProperties(Delegate=yes) emits %q", l)
		}
	}
	for _, w := range warns {
		if strings.Contains(w.Msg, "Loaded directly") {
			t.Errorf("SystemdProperties(Delegate=yes) notes %q", w.Msg)
		}
	}
}

// A real-time unit without CPUSchedulingResetOnFork= is told once that its
// children do not keep the policy, as they do in systemd.
func TestSystemdSchedResetDefaultNoted(t *testing.T) {
	for lines, want := range map[string]int{
		"CPUSchedulingPolicy=fifo":                               1,
		"CPUSchedulingPolicy=rr\nCPUSchedulingPriority=9":        1,
		"CPUSchedulingPolicy=fifo\nCPUSchedulingResetOnFork=no":  0,
		"CPUSchedulingResetOnFork=yes\nCPUSchedulingPolicy=fifo": 0,
		"CPUSchedulingPolicy=batch":                              0,
		"CPUSchedulingPolicy=other":                              0,
		"CPUSchedulingPolicy=fifo\nCPUSchedulingPolicy=":         0,
	} {
		_, warns, _ := lcConvert(t, lines)
		got := 0
		for _, w := range warns {
			if w.Level == "NOTE" && strings.Contains(w.Msg, "in systemd they keep the policy") {
				got++
			}
		}
		if got != want {
			t.Errorf("%q: noted %d times, want %d: %v", lines, got, want, warns)
		}
	}
}
