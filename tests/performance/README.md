# slinit Performance Benchmarks

Three-tier benchmark suite. Each tier answers a different question and
runs on different infrastructure — separated so an operator running
just one tier doesn't drag the others along.

## `runtime/` — in-process microbenchmarks

Go `testing.B` benchmarks against the hot paths of slinit's core
libraries: config parser, service-set operations, dependency
resolution, control-protocol wire encoding. No external processes,
no fork/exec, no fs writes beyond `t.TempDir()`. Sub-microsecond
resolution.

Answers: "did this refactor slow the parser?", "does adding a new
directive add allocations?", "how does control-socket encoding scale
with N services?"

Run: `go test -bench=. -benchmem ./tests/performance/runtime/`

See [runtime/README.md](runtime/README.md) for the per-benchmark list.

## `demo/` — QEMU cold-boot + memory footprint

Bash scripts that drive `demo/run.sh` (or a minimal-service variant),
capture `slinitctl boot-time` output, and read `/proc/1/status` for
PID-1 memory footprint. Comparable numbers to the systemd-alternatives
literature ("systemd 1.8s / dinit 0.7s / runit 0.4s cold boot" etc.).

Answers: "how does slinit boot compared to systemd/dinit on the same
hardware?", "what's PID-1 RSS after boot with N services?", "does
tag X regress boot time vs tag Y?"

Requires: `qemu-system-x86_64`. Run from repo root:
`./tests/performance/demo/cold-boot.sh`

Five harnesses shipped:
- `cold-boot.sh` — boot of the full demo service set; reports median and p95
- `minimal-boot.sh` — single-service boot for parity-comparison with
  dinit / runit / s6 published numbers
- `fork-exec-throughput.sh` — N mock services (default N=50); per-svc
  fork+exec+wait cost
- `pid1-footprint.sh` — PID-1 RSS + VmPeak after N-second idle wait,
  for a steady-state (post-GC-settle) reading
- `softreboot-cycle.sh` — repeated `slinitctl shutdown softreboot now`
  inside one QEMU boot, timing each round trip and checking that every
  service comes back each time

See [demo/README.md](demo/README.md) for the full comparison table
and interpretation.

## `ssh/` — live-VM end-to-end latency

Bash scripts driven against a running VM over SSH (same pattern as
`tests/acceptance/ssh/`). Measures user-visible operation latency:
`slinitctl start`, `slinitctl status`, `slinit-journalctl -n 100`,
enable/disable round-trip. Uses the acceptance harness's VM
provisioning so operators only need one VM running.

Answers: "how fast does `slinitctl start` return after the service
reaches STARTED?", "does `slinit-journalctl -f` add latency to
concurrent emits?", "how does enable/disable round-trip compare to
`systemctl enable`?"

> **Numbers before and after the `slinitctl start` wait change are not
> comparable.** `start` used to return as soon as the daemon accepted
> the request, so the `CtlStart_*` cases measured an IPC round-trip.
> It now waits for the service to reach a terminal state — which is
> what the question above was always asking — so those figures include
> service startup and are expected to be substantially larger. Use
> `slinitctl --no-wait start` if you specifically want the old
> accept-latency measurement.

Requires: ssh access to a slinit VM (same env-var contract as
`tests/acceptance/ssh/`: `ACCEPTANCE_HOST` / `_PORT` / `_USER`).

Currently **93 cases** covering the full control-surface hot path —
all slinitctl read/write ops, journal read/write/filter variants,
concurrency scaling from 1 to 128 clients, lifecycle scaling
(1/2/4/8/16/20-way), long-tail latency, reader/writer racing,
fair-share latency under heavy background load, OpenRC compat
shims, specialised feature setup costs (PSI / cgroup / fd-store),
parser stress, and dep-tree scaling.

See [ssh/README.md](ssh/README.md) for the full case list and the
architectural findings extracted from them.

`580` + `600` used to be gated behind `SLINIT_ALLOW_DISRUPTIVE=1`
after panicking PID 1 on v2.2.6; the gate was retired once both were
verified on v3.1.1, so they now run with the rest. One case (`810`
socket-activation-on-demand) is a documented SKIP pending semantics
review.

## Comparing `slinitctl` start-up between two builds

Every `slinitctl` call starts a new process, so a slower start-up shows
up in every case of the `ssh/` suite. To compare two builds directly:

- `GODEBUG=inittrace=1 slinitctl --version` gives the cost of each
  package's init. Its `@` times start at `runtime.main`, so they leave
  out exec and the runtime's own bootstrap.
- For the whole call, spawn each binary a few thousand times,
  alternating between the two, and read the child's user and system
  CPU from `wait4`. A difference in user time is Go code (init, runtime);
  one in system time is the kernel.
- **Turn transparent huge pages off for the children**
  (`prctl(PR_SET_THP_DISABLE)` in the launcher, inherited across exec)
  when the host runs THP `always`. There, whether a build's BSS gets a
  2 MB huge page depends on where the linker happens to put the data
  segment. That one zero-fill cost ~0.1 ms per call on a build whose
  user time matched 4.0.6's exactly (2026-12-01, openSUSE host). The
  Sunlight kernel defaults to THP `madvise`.
- `strace -T` cannot see this: the extra time is a page fault, not a
  syscall, and strace's own overhead is larger than the difference.
