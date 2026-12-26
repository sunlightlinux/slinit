# Stability commitments

This document says what slinit promises not to break, for how long, and
what it does instead when something has to change. It is written for
distributions and image builders deciding whether they can pin a
version, and for contributors deciding whether a change is allowed in
the release they are aiming at.

It applies from the first release that ships this file. Releases before
that were made without a written policy; the known deviations are listed
under [History](#history) so nobody has to discover them.

Which versions receive fixes is covered separately, in
[SECURITY.md](SECURITY.md#supported-versions).

## The short version

- **4.0 is the first long-term-support line, and it breaks nothing.** A
  service file, script or `slinitctl` that works with 3.22 works with
  every 4.x. On the 4.0 line, patch releases carry fixes only — see
  [Long-term support](#long-term-support).
- **The control protocol stays at `CPVersion=7` throughout 4.x.** New
  commands can be added in a minor; existing ones do not change shape or
  meaning.
- **Service directives are not removed or reinterpreted within a major
  version.** A directive that is going away is deprecated first, keeps
  working with a warning, and is removed no earlier than the next major.
- **Service files are forward-compatible, not backward-compatible.** A
  file that loads on 3.2.0 loads on every later 3.x and every 4.x, as
  one that loaded on 2.3.0 did on every later 2.x. A file that uses a directive
  introduced in 3.0.7 fails to load on 3.0.6 — see
  [Service configuration](#service-configuration).
- **Metric names are an interface.** A name served at `/metrics` is not
  removed or renamed within a major version, and keeps its type — see
  [Metrics](#metrics).
- **The Go packages under `pkg/` are not a public API.** Import them at
  your own risk.

## Versioning

slinit uses [Semantic Versioning 2.0.0](https://semver.org/spec/v2.0.0.html),
applied to the *stable surfaces* listed below. The Go package layout is
not one of them.

| Release | May contain |
|---------|-------------|
| **MAJOR** (`3.0.0`) | Incompatible changes to a stable surface: removing a deprecated directive, command or flag, or changing what an existing one does. Always listed under `Removed` or `Changed` in the CHANGELOG, with the migration. |
| **MINOR** (`2.4.0`) | Everything a patch may contain, plus deprecations and new subsystems. |
| **PATCH** (`2.3.7`) | Bug fixes, and *additive* changes: a new optional directive, a new control-protocol command, a new `slinitctl` subcommand or flag. Nothing that already works changes behaviour. On a long-term-support line (`4.0.x`), bug and security fixes only. |

Outside a long-term-support line, additive changes are allowed in patch
releases because slinit ships
small, frequent releases and holding every new directive for a minor
bump would hold back fixes that ride along with it. The cost is the one
stated above: a service file that uses a new directive needs at least
the version that introduced it. If you pin to a minor line, write
service files against the oldest patch you deploy, and check them with
that version's `slinit-check`.

A change that corrects slinit to match its own documentation, or to
match dinit where slinit claims dinit compatibility, is a bug fix, not
a behaviour change. If existing setups could be relying on the wrong
behaviour, it is still called out under `Changed`, with what to do, and
it goes in a minor release rather than a patch.

## Stable surfaces

### Control protocol

The binary protocol spoken over the control socket, by `slinitctl` and
by anything else that implements it (`pkg/control/protocol.go`).

- `CPVersion` stays `7` and `MinCompatVersion` stays `1` throughout
  **4.x**, as it did across 2.x and 3.x. 4.0.0 does not change it.
- Existing command codes and reply codes keep their numbers, payload
  layout and meaning. Commands 0–30 and replies 50–79 are dinit's and
  keep the numbers of dinit's `cp_cmd` / `cp_rply` enums. The packet
  framing is slinit's own (dinit has no length prefix), so this is not
  wire compatibility; `slinitctl` speaks dinit's framing when it finds
  a dinit daemon (since 3.17.0).
- New commands are added with new code numbers. A daemon that does not
  know a command answers `RplyBadReq`, so a newer client talking to an
  older daemon gets a clean error, not a hang or a misread reply.
- Any `slinitctl` works against any daemon of the same major version for
  the commands both know, and across 2.x, 3.x and 4.x as well, since all
  three speak CPVersion 7. This has been true in practice since CPVersion
  reached 7; it is now a promise.
- When a command's shape has to change, it gets a *new* code and the old
  one keeps working. `CmdEnableServiceV7` (29) and `CmdRmDepV7` (30)
  sit beside the dinit originals this way.
- A reply may grow a *trailing* block, never a wider field in the middle.
  A client that predates the block stops reading where it always did and
  ignores the rest; a newer client finding no block leaves those fields
  zero and must treat zero as "the daemon cannot say", not as a value.
  `RplyBootTime` carries two such blocks — soft-reboot bookkeeping, and
  the per-service start instants `analyze plot` draws. Widening an entry
  inside a repeated array is *not* allowed: it moves every entry after
  it and an older client misparses the whole array rather than stopping
  cleanly.

### Service configuration

The directives documented in `slinit-service(5)`, their operators (`=`
and `:`), their accepted values, and what they do.

- A directive is not removed, renamed or given a new meaning within a
  major version.
- Aliases stay aliases. `termsignal`, `rlimit-addrspace` and
  `run-in-cgroup` are dinit spellings kept for compatibility and are
  covered by the same rule.
- A directive slinit does not recognise is a **load error**, not a
  silent skip (`pkg/config/parser.go`). That is deliberate: a typo in a
  hardening directive should stop the service, not start it unhardened.
  It is also why service files are only forward-compatible.
- New directives are listed in the CHANGELOG under the version that
  introduced them, and `slinit-service(5)` marks each one with a
  `(since X.Y.Z)` note so the page alone tells you the oldest slinit a
  configuration will run on. A test enforces it: a directive the parser
  accepts that is neither in the pre-2.4.2 baseline nor marked in the
  man page fails the build. Directives that predate the convention
  carry no marker and are available in 2.4.2 and every release after it.
- The load directories (`/etc/slinit.d` and the others in `slinit(8)`)
  and the `@include`, `@include-opt` and `@meta` lines are stable in the
  same sense.

### Command line

- `slinit`'s options and the kernel command-line keys it reads, as
  documented in `slinit(8)`.
- `slinitctl`'s subcommands and flags, as documented in `slinitctl(8)`.
- `slinitctl`'s exit statuses: `0` success, `1` failure, `2` usage
  error (and, for `is-newer-than` / `is-older-than`, a path that cannot
  be examined), and the systemctl codes its systemctl-compatible verbs
  return as systemctl does (since 4.6.0: `is-active` exits `3` when no
  listed service is active, `is-enabled` `4` when there is no such
  service, or its file or the service it is enabled from cannot be
  read). A subcommand that exits `0` today on an outcome does not start
  exiting non-zero on the same outcome, or the reverse, outside a major
  release — except under [Exceptions](#exceptions).
- `slinitctl show`'s `Key=Value` output: keys are not removed or
  renamed; new keys may appear. Parse it by key, not by line number.
- `slinitctl list --json`, `status --json` and `analyze security
  --json` (since 4.15.0): keys are
  not removed or renamed, and keep their meaning; new keys may appear,
  and a key with no value is left out. Parse by key.
- The same applies to the companion tools with a man page in
  `doc/man/`, for their documented flags and exit statuses.

### Metrics

The Prometheus exposition served at `/metrics` by `--metrics-listen`
(`pkg/metrics`). Anyone scraping it builds dashboards and alerting
rules on the names, which makes them an interface rather than an
implementation detail.

- A metric name is not removed or renamed within a major version, and
  a metric keeps its type. New metrics and new labels may appear.
- A counter — every name ending `_total` — stays monotonic across the
  life of the process, as Prometheus requires. It resets to zero on
  restart and never otherwise.
- The current set is `slinit_build_info`, `slinit_boot_ready`,
  `slinit_boot_kernel_seconds`, `slinit_boot_userspace_seconds`,
  `slinit_services`, `slinit_service_up`, `slinit_service_failed`,
  `slinit_service_startup_seconds`, `slinit_service_restarts_total`,
  `slinit_restarts_total`, `slinit_watchdog_restarts_total`,
  `slinit_recovered_panics_total`.
- `/status` (since 3.0.7) serves the same state as JSON. Its field
  names follow the same rule as metric names: not removed or renamed
  within a major version, and a field keeps its type; new fields may
  appear. An optional field (`pid`, `start_failed`, `uptime_seconds`)
  is omitted rather than zero when it does not apply; `pid` is given
  only to a unix-socket peer that is root or the manager's own user
  (since 4.17.0).
- The endpoint is off unless `--metrics-listen` is given. Turning it on
  is not a promise that the process serves anything else over HTTP; the
  only paths are `/metrics`, `/status` and `/`.

### On-disk formats

- **Journal files.** A newer reader reads every file an older writer
  produced, in both the JSONL format and the binary `SLJRNL01` format.
  JSONL fields may be added, never removed or retyped. The binary
  format evolves through its header flags: a writer that needs an
  incompatible change sets a new `IncompatFlags` bit, and readers refuse
  files carrying a bit they do not know (`pkg/journalbin/format.go`).
- **Persisted state** that slinit reads back across a restart or an
  upgrade (for example the persisted shutdown intent, and the
  soft-reboot snapshot) stays readable by later versions within the
  major. The snapshot is JSON with named fields, so a field may be
  added; a reader ignores what it does not know and an absent field
  means what its zero value meant before it existed.
- **Container results.** `/run/slinit/container-results/exitcode` and
  `.../haltcode`, written by `slinit -o` as it goes down, are read by
  whatever supervises the container. The file names, and the meaning of
  what is in them, are stable within the major. The exit code follows
  the same rule as `slinitctl`'s: an outcome that writes `0` today does
  not start writing non-zero, except under [Exceptions](#exceptions) —
  v2.3.8 changed one such outcome and is recorded below.

### Compatibility surfaces owned by other projects

slinit implements some interfaces that another project defines:
`org.freedesktop.login1` and `org.freedesktop.systemd1` on D-Bus
(`slinit-logind`), `org.freedesktop.timedate1`, `hostname1` and
`locale1` (`slinit-timedated`, `slinit-hostnamed`, `slinit-localed`,
since 3.19.0) with systemd's polkit action ids, the
`/run/systemd/{sessions,users,seats}` records libelogind reads, the
dinit protocol range above, dinit's service file syntax where slinit
claims it, and the OpenRC command shims (`rc-service`, `rc-update`,
`rc-status`).

For these, the upstream project's definition is the contract, not
slinit's current behaviour. A change that brings slinit closer to
upstream is a fix, even if something had started depending on the
difference. Such changes are still called out under `Changed` when they
are visible, as the move from "every login1 session is always active"
to activity following the foreground VT was.

## Long-term support

3.x was the development line: features arrived in minors and, as
additive changes, in patches. **4.0 is the first long-term-support
(LTS) release.** It is 3.22 frozen, not a break: nothing documented in
3.22 changes, nothing is removed, and no protocol version moves, so
moving from 3.22 to 4.0 needs no change to service files, scripts or
clients.

- **The 4.0 line (`4.0.x`) takes fixes only:** bug fixes and security
  fixes. No new directive, option, command, flag or subsystem, not even
  an additive one. The rules above for what a fix may change still
  apply, the [Exceptions](#exceptions) included.
- **New features resume in 4.1**, starting with more of systemd's
  service-manager surface, under the ordinary rules for minor and patch
  releases. A 4.1 release is not an LTS release.
- **How long 4.0 is supported:** until the next LTS line is released,
  and for six months after it, so there is always an overlap to move
  over in. [SECURITY.md](SECURITY.md#supported-versions) lists the
  lines that receive fixes.
- **What 4.0 promises is what 3.22 documents.** Every commitment in
  this file holds for the whole 4.x major, LTS line or not.

## Not covered

- **Go packages.** Everything under `pkg/` and `cmd/` is internal to
  slinit, even where Go would let you import it. The module path has no
  `/v2` suffix, so the 2.x tags are not usable as Go module versions in
  the first place. Packages move, change signature or disappear in any
  release.
- **Human-readable output**: the wording of `slinitctl status`, `list`
  and similar, log and journal messages, `--help` text, colours and
  alignment. Scripts should use exit statuses, `slinitctl show`,
  `list --json` and `status --json`, or the control protocol.
- **Timing and performance**, beyond not regressing without reason.
- **Private runtime state**, such as `/run/slinit-logind/*.json` and the
  internals of the control socket's directory.
- **Tests, demos and tooling**: `tests/`, `demo/`, `tools/`.
- **Anything undocumented.** If a behaviour is not in a man page, the
  README or this file, it is not promised. Ask for it to be documented
  if you depend on it.

## Deprecation

When a stable interface has to go:

1. It is marked deprecated in a **minor** release, with the replacement,
   in the CHANGELOG and in its man page.
2. It keeps working. Using it produces a warning from `slinit-check`
   and in the daemon log, so the operator hears about it before the
   removal rather than at it. Nothing is deprecated today, so nothing
   warns today — but the machinery is in place, which is the part that
   had to exist before the first deprecation rather than with it.
   Marking one is a table entry in `pkg/features/provenance.go`
   (`DeprecatedSince` + `ReplacedBy`); a test fails until the CHANGELOG
   and `slinit-service(5)` say so too.
3. It is removed no earlier than the **next major** release, and at
   least one minor release after the deprecation.

## How the commitments are enforced

Both of the commitments this section used to list are now in place,
as of 2.4.2:

| Commitment | How it is kept |
|------------|----------------|
| `slinit-service(5)` marks each new directive with the version it appeared in | `TestNewDirectivesCarrySinceMarker`. Everything slinit accepts today predates the convention and is listed in a baseline file; anything added from now on must be documented *and* marked, or the build fails. |
| A deprecated directive warns from `slinit-check` and in the daemon log | The parser consults the feature registry and calls a hook the two consumers wire to their own output. Nothing is marked deprecated yet, and `TestNothingIsDeprecatedYet` fails the moment something is — to force the CHANGELOG and man-page note the rule above requires. |

Neither had teeth before, and it showed: `no-boot-marker` was added in
v2.2.9 and was still missing from `slinit-service(5)` entirely at
v2.4.0.

## Exceptions

Two kinds of change may break a stable surface in any release, patch
releases included:

- **Security fixes.** If keeping the old behaviour keeps the
  vulnerability, the behaviour changes. v2.3.6's journald fix is the
  model: a sender that exits before its `/proc` snapshot now gets empty
  `_COMM`/`_EXE`/`_CMDLINE` instead of the values it claimed, because
  the claimed values were forgeable.
- **Behaviour that loses data or takes the machine down**, where the old
  behaviour cannot reasonably have been relied on.

Either way, the change is listed under `Security` or `Changed` with a
`Compat` note saying exactly what differs.

## History

Changes this policy would not have allowed:

- **v4.24.1 changed the default respawn period of `slinit-supervise-daemon`
  in a patch.** It went from 12 to 120 seconds, so a daemon that crashes
  every few seconds is given up on after ten respawns where it used to be
  restarted without end, and the stepped delay starts over only after 120
  seconds up. Under the rules above a changed default belongs in a minor.
  It is a patch because the tool's defaults are documented as OpenRC's,
  OpenRC made the same change (ae3f7ad7a8), and what the old default did
  with the limit was not to apply it. `--respawn-period 12` is the old
  behaviour.

- **v4.24.0 changed exit statuses and three other things, in a minor.**
  Each corrects a wrong answer, and each is in the CHANGELOG, most with a
  *Compat* note:

  - `slinitctl` exits 1 where it exited 0 with the work not done: a second
    service that does not exist, a word that is no `KEY=VALUE` after the
    first in `setenv`, a bad value beside good ones in `set-property`,
    `run --unit` with a name that is taken. It and eight companion tools
    also exit 1 when their output is lost, as on a full disk.
  - `slinit-mount` exits 0, with a warning, where one of several `.mount`
    files is bad; it exited 1 and mounted none.
  - `slinitctl getallenv` prints a value that holds a newline or another
    control character in `$'...'`, as systemctl does; every other value is
    printed as before.
  - `namespace-net` and `namespace-ipc` bring a mount namespace, for a `/sys`
    and a `/dev/mqueue` of their own; the manual said that they do not.
    `namespace-mount = no` keeps the old way.

  By the letter of the rules these wait for a major. They went in 4.24.0
  because the old status told a script that something had been done which
  had not, and because a service with a network of its own saw the host's
  interfaces.

- **v4.0.7 brought what 4.1 to 4.24 fixed onto the LTS line, in one
  patch, and not all of it is a security fix.** It has 43 entries
  under *Security*, 267 under *Fixed* and 2 under *Changed*, taken
  from `main` in eight batches on 2026-12-25 and 2026-12-26; it adds no
  directive, option, command or flag. Most of what a working setup can
  notice comes with a security fix, which the [Exceptions](#exceptions)
  allow: a sandbox path follows only root's links, `/` is refused as a
  sandbox mount, a `dynamic-user` start is refused on a directory
  another running service uses, and so on. These do not, and by this
  policy they belonged in a minor:

  - a value from `env-dir` or an environment generator replaces an
    earlier entry of the same name, and an env-file is limited to 1 MiB;
  - `failure-action` fires for a boot service that cannot be started,
    where it was dropped in silence, so `reboot` there reboots at
    every boot;
  - a `start` whose hard dependency is on its way down brings the
    dependency up again, and a stop waits for a dependent that came up
    meanwhile;
  - a reload that changes `cgroup` or `slice` of a running service
    takes effect at the next start;
  - a service on a `tty-path` no longer waits for the line's carrier;
  - a start without `dynamic-user` takes over a directory owned by a
    UID of the pool, an administrator's account in that range included.

  They shipped on 4.0.x because each removes a fault from the line
  people run. The release's first
  paragraphs are a *Compat* note that lists them with the security
  changes, and say what was not tried before the cut: the changes to
  the end of a shutdown had run in tests and virtual machines only.
  Bringing 310 fixes at once had its own cost, found before the cut
  and not after: one fix of the first batch came without the commit
  that later corrected it on `main` and left setuid and setgid on a
  file whose owner a tmpfiles line changed, and another broke a start
  that hides `/proc` under `protect-system`. A search of `main` for
  the later corrections of every fix brought found both, and both
  were closed. That search is now part of bringing a fix to the line.

- **v4.0.3 and v4.0.4 carried behaviour changes onto the LTS line, in
  patches, on purpose.** Both followed audits of the whole tree. 4.0.3
  has 23 entries under *Changed* and 4.0.4 has 13: each fixes a fault,
  but in a way a working setup could notice (several of 4.0.4's refuse
  a FIFO where slinit expects a file, which used to freeze PID 1). By
  this policy they belonged in 4.1. They shipped on 4.0.x because they
  remove real bugs from the line people run, and each carries a
  *Compat* note in the CHANGELOG saying what differs; both entries say
  in their first paragraph that they are an exception. The cost showed
  at once: 4.0.4 also reserved OS threads at start-up, and as PID 1 of
  a container with a small pids limit it asked for more than the limit
  allowed and exited. 4.0.5 fixed that the same day. The container
  suite, whose cases 18 and 26 catch that regression, was not run by
  CI when 4.0.4 was cut; it is since v4.15.0 on `main` and since
  2026-12-24 on `lts/v4.0`.

- **v3.2.0 made a stop wait for its stop-command, in a minor.** The
  main process exiting is not the stop having finished, so slinit was
  reporting STOPPED while a stop-command's cleanup was still running —
  measured at five seconds of false STOPPED. By the letter of the rules
  that is a bug fix: STOPPED is documented as meaning stopped, and
  `stop-timeout` is documented as bounding the stop, which it now
  actually does. The argument for a patch is the v3.1.1 one, that only
  a service whose stop-command outlives its main process is affected
  and for those the old STOPPED was simply false, so nothing that
  worked stops working.

  It went in a minor anyway, because what changes is not only
  correctness but **duration**: `slinitctl stop` returns later, and a
  shutdown takes as long as the slowest stop-command still running. A
  timing-sensitive caller could be relying on the early return, and
  "a setup could be relying on it" is the test this policy applies.
  Correctness arguments do not override it. It is in v3.2.0's `Changed`
  section with a Compat note.

- **v2.3.9 reclaimed a stopped service's cgroup directory in a patch.**
  slinit creates those directories and had never removed them; leaving
  them behind leaked one per `slinitctl run --slice=NAME`, whose
  transient units never reuse a name. Nothing documented promised the
  directory would outlive the service, so by the letter of the rules
  this is a leak fix rather than a behaviour change — but an external
  script that wrote into a stopped service's cgroup would now find it
  gone, and "a setup could be relying on it" is the test this policy
  actually applies. It belonged in a minor. It is in v2.3.9's `Changed`
  section with what to check.

  The same release's one-second grace for an in-flight stop-command is
  *not* listed here: `shutdown <kind> now` is documented as being
  impatient with a slow stop, and killing the cleanup script that a
  detached daemon depends on was never what that promised.

- **v3.1.1 made a service with an unhonourable `mlockall` refuse to
  start, in a patch.** By the reasoning that called the hardening
  fail-open fix a minor, a change from "starts" to "does not start"
  belongs in one. The argument for a patch is that only a service whose
  memory was never actually locked can be affected — the preload it
  needed could not load — so nothing that worked stops working. That is
  a judgement about what "works" means, not a rule, which is why it is
  written down here. It is in v3.1.1's `Changed` section with a Compat
  note.

- **v3.0.6 made `Requisite=` refuse to start in a patch.** The unit
  translator had mapped it to `Requires=`, which starts the dependency
  instead of requiring it to be up already — the directive inverted. A
  unit that started because slinit was starting its precondition for it
  now fails unless that precondition is running. Correcting a mapping to
  match the thing it maps is a bug fix by the first rule, but existing
  setups could be relying on the unit starting, so by the test this
  policy applies it belonged in a minor. It is in v3.0.6's `Changed`
  section with a Compat note saying what to do if `Requires=` was what
  was meant.

- **v3.0.5 honours `logfile` and `output-logger` together in a patch.**
  Each used to claim `log-type` only while it was unset, so whichever
  came first in the file won and the other was parsed and then silently
  never used. Correcting that makes both directives do what they say,
  which the first rule calls a bug fix — but a service that named both
  now spawns a logger process it did not spawn before, or writes a file
  it did not write, and "a setup could be relying on it" is the test
  this policy applies. It belonged in a minor. It was released as 3.0.5
  deliberately; the entry says so at the top and puts the change in its
  `Changed` section with what to check.

- **v3.2.1 is a patch carrying two behaviour changes.** A process that
  survived a soft reboot is now killed before the re-exec, and a
  successful stop-command is followed by SIGTERM rather than the SIGKILL
  v3.2.0 shipped. Under the rules above both belong in a minor. They
  were released as 3.2.1 deliberately; the CHANGELOG entry says so at
  the top and both are in its `Changed` section.

  The soft-reboot sweep is the weaker of the two to argue. What it
  removes is not a feature but a failure mode: survival was a race
  against the re-exec, the survivor was unknown to the new PID 1 and
  unsupervised, and when it did happen it broke the following boot by
  holding a port. "A setup could be relying on it" is the test this
  policy applies, and a setup cannot rely on a race that sometimes
  fails the next boot. Soft reboot is also documented as re-running the
  boot and as the equivalent of `systemctl soft-reboot`, which kills
  every process; not sweeping was a divergence from what slinit claims.
  Nothing documented process survival.

  The SIGTERM change restores what every release through v3.1.10 did.
  v3.2.0 shipped the SIGKILL without announcing it — that entry
  describes how the signal is reported, not that the signal changed —
  so this corrects a four-day-old unannounced change rather than
  altering long-standing behaviour. A service that wants the immediate
  kill asks with `term-signal = KILL`.

- **v2.3.8 is a patch carrying two behaviour changes.** A container that
  is told to stop a service and ends up with nothing running exits 0
  where it used to exit 1, and `slinitctl shutdown <kind> now` kills the
  services instead of being a synonym for the plain form. Under the
  rules above both belong in a minor. They were released as 2.3.8
  deliberately; the CHANGELOG entry says so at the top, and both are in
  its `Changed` section.

Changes made before this policy that it would not have allowed:

- **v2.3.5 changed `slinitctl start` in a patch release.** It used to
  return as soon as the daemon accepted the request; it now waits for
  the outcome and exits non-zero on a failed start. It was a dinit
  parity fix, but scripts that relied on the immediate return, and
  `triggered` services in particular, needed `--no-wait`. Under this
  policy it would have gone in a minor release with the same `Changed`
  note.
- **The v2.3.0 CHANGELOG says an older parser silently skips an
  unrecognised directive.** It does not: an unknown directive has been a
  load error since the parser was written. The forward-only
  compatibility described under
  [Service configuration](#service-configuration) is how it has always
  behaved.
