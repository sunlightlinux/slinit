// Package control implements the control socket protocol for slinit,
// enabling runtime management of services via Unix domain sockets.
// The binary protocol is inspired by dinit's control protocol.
package control

import (
	"encoding/binary"
	"fmt"
	"io"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// encodeStatusFlags returns common status flags for a service.
func encodeStatusFlags(svc service.Service) uint8 {
	var flags uint8
	if svc.PID() > 0 {
		flags |= StatusFlagHasPID
	}
	if svc.Record().IsMarkedActive() {
		flags |= StatusFlagMarkedActive
	}
	if svc.Record().HasConsole() {
		flags |= StatusFlagHasConsole
	}
	if svc.Record().DidStartFail() {
		flags |= StatusFlagStartFailed
	}
	es := svc.GetExitStatus()
	if es.ExecFailed {
		flags |= StatusFlagExecFailed
	}
	if svc.Record().IsFailed() != StatusImpliesFailure(svc.State(), flags, svc.StopReason(), es.SiCode(), es.SiStatus()) {
		flags |= StatusFlagFailedFlip
	}
	return flags
}

// Shutdown flags, sent as an optional second byte of a CmdShutdown
// payload: [type(1)] [flags(1)?]. The byte is optional so the command
// keeps its original shape — a daemon that predates these flags reads
// the type and ignores the rest, which lands it on the ordinary
// graceful path.
//
// They say how much haste the operator is in, not what to do:
//
//	(none)             stop every service the usual way — SIGTERM,
//	                   then its stop-timeout, then SIGKILL
//	ShutdownFlagKill   SIGKILL the services at once, then the normal
//	                   sync + unmount + syscall
//	ShutdownFlagFast   skip the teardown entirely: sync and the
//	                   syscall, nothing else (what `reboot -f` does)
//	ShutdownFlagSuper  the syscall and nothing else — not even the
//	                   sync (what `reboot -ff` does)
const (
	ShutdownFlagKill  uint8 = 1 << 0
	ShutdownFlagFast  uint8 = 1 << 1
	ShutdownFlagSuper uint8 = 1 << 2
)

// Protocol versioning for slinit control protocol.
// CPVersion is the current protocol version implemented by this build.
// MinCompatVersion is the minimum version a peer must support.
// Version reply format: min_compat(2) + actual_version(2) = 4 bytes.
const (
	CPVersion        uint16 = 7
	MinCompatVersion uint16 = 1
)

// Command codes (client → server).
// Numbers 0–30 match dinit's cp_cmd enum (29 and 30 are its V7
// enable and remove-dependency commands, below).
const (
	CmdQueryVersion       uint8 = 0
	CmdFindService        uint8 = 1
	CmdLoadService        uint8 = 2
	CmdStartService       uint8 = 3
	CmdStopService        uint8 = 4
	CmdWakeService        uint8 = 5
	CmdReleaseService     uint8 = 6
	CmdUnpinService       uint8 = 7
	CmdListServices       uint8 = 8 // deprecated, use CmdListServices5
	CmdUnloadService      uint8 = 9
	CmdShutdown           uint8 = 10
	CmdAddDep             uint8 = 11
	CmdRmDep              uint8 = 12
	CmdQueryLoadMech      uint8 = 13
	CmdEnableService      uint8 = 14
	CmdQueryServiceName   uint8 = 15
	CmdReloadService      uint8 = 16
	CmdSetEnv             uint8 = 17
	CmdServiceStatus      uint8 = 18 // deprecated, use CmdServiceStatus5
	CmdSetTrigger         uint8 = 19
	CmdCatLog             uint8 = 20
	CmdSignal             uint8 = 21
	CmdQueryServiceDscDir uint8 = 22
	CmdCloseHandle        uint8 = 23
	CmdGetAllEnv          uint8 = 24
	CmdListServices5      uint8 = 25
	CmdServiceStatus5     uint8 = 26
	CmdListenEnv          uint8 = 27
	CmdServiceStatus6     uint8 = 28
	// Enable-service v7 variant: same wire request as CmdEnableService (14),
	// but the reply is [RplyServiceStatus][dep_exists(1B)][status_v6_buffer]
	// instead of a bare RplyACK. Lets the client learn the target's state
	// from the same round-trip that adds the dep, closing the tiny race
	// where `slinitctl enable X` on a service that was already STARTED
	// could report the pre-enable state. Matches dinit d7d843b.
	CmdEnableServiceV7 uint8 = 29
	// Remove-dep v7 variant: same wire request as CmdRmDep (12), but
	// the reply is [RplyServiceStatus][dep_exists(1B)][status_v6_buffer]
	// instead of a bare RplyACK. Lets the client learn the target's
	// state from the same round-trip that removed the dep, so
	// `slinitctl rm-dep`/`disable` can wait race-free for the target
	// to reach STOPPED (or report if it won't). Matches dinit 2b25539.
	CmdRmDepV7 uint8 = 30

	// slinit extensions (beyond dinit's range)
	CmdBootTime           uint8 = 40
	CmdDisableService     uint8 = 41
	CmdQueryDependents    uint8 = 42
	CmdPauseService       uint8 = 43
	CmdContinueService    uint8 = 44
	CmdOnceService        uint8 = 45
	CmdQueryDependencies  uint8 = 46
	CmdQueryDescription   uint8 = 47 // query human-readable service description
	CmdRunAction          uint8 = 48 // run an extra-command action
	CmdListActions        uint8 = 49 // list available extra-command actions
	CmdScheduleShutdown   uint8 = 35 // schedule a delayed shutdown (type + delay_secs)
	CmdCancelShutdown     uint8 = 36 // cancel a pending scheduled shutdown
	CmdQueryShutdown      uint8 = 37 // query pending shutdown status
	CmdReloadAll          uint8 = 38 // rescan all loaded service descriptions from disk
	CmdReloadSignal       uint8 = 39 // send the service's configured reload-signal to its main process
	CmdResetEnv           uint8 = 50 // clear all runtime setenv mutations for a service
	CmdQueryMetadata      uint8 = 51 // query author/version/usage metadata strings for a service
	CmdActivateProfile    uint8 = 52 // runsvchdir analogue: swap the active profile
	CmdQueryProfile       uint8 = 53 // report the currently active profile name
	CmdListProfiles       uint8 = 54 // enumerate every profile tag declared by loaded services
	CmdQueryBundleMembers uint8 = 55 // s6-rc analogue: names of a bundle's declared members
	CmdWallNotice         uint8 = 56 // LSB shutdown -k: broadcast a wall message without scheduling
	CmdResetFailed        uint8 = 57 // clear the startFailed flag on a specific service or all
	CmdFreezeService      uint8 = 58 // cgroup v2 freezer: write 1 to cgroup.freeze
	CmdThawService        uint8 = 59 // cgroup v2 freezer: write 0 to cgroup.freeze
	CmdJournalQuery       uint8 = 60 // slinit-journalctl: filter+limit → RplyJournalEntry* + RplyJournalDone
	CmdJournalSubscribe   uint8 = 61 // slinit-journalctl -f: server pushes RplyJournalEntry until connection close
	// Disable-service v7 variant: same wire request as CmdDisableService
	// (41), but the reply is [RplyServiceStatus][dep_exists(1B)][
	// status_v6_buffer] instead of a bare RplyACK. Slinit-native atomic
	// path (rm-dep + persistDisable + StopService in one round-trip)
	// with the V7 wait-for-stop semantic mirroring CmdEnableServiceV7 /
	// CmdRmDepV7. Distinct from CmdRmDepV7 (30) which is dinit-compat
	// but doesn't touch the on-disk waits-for.d symlink.
	CmdDisableServiceV7 uint8 = 62
	// Query the on-disk load directory for a specific service (returns
	// the path where its description file lives). Used by
	// slinitctl disable --dinit-compat to locate the waits-for.d
	// symlink it needs to remove after a CmdRmDepV7 sequence.
	CmdQueryServiceLoadDir uint8 = 63
	// Switch-root: replace / with a new-root filesystem, stop all
	// services, kill remaining processes, mount-move virtual FSes
	// into the new root, chroot, exec the new init. Only meaningful
	// when slinit runs as PID 1 from an initramfs. Payload wire
	// layout: [newroot_len(2, LE)][newroot_bytes][newinit_len(2, LE)]
	// [newinit_bytes]; newinit_len may be 0 to accept the /sbin/init
	// default. Server replies RplyACK before triggering the switch
	// (the connection will die when the exec fires); on precheck
	// failure it replies RplyBadReq with the failure text as
	// payload. finit-parity (`initctl switch_root`).
	CmdSwitchRoot uint8 = 64
	// Suspend: write "mem" (or the caller-supplied state) to
	// /sys/power/state, putting the system to sleep. finit-parity
	// (`initctl suspend`). Payload: [state_len(1)][state_bytes];
	// empty state defaults to "mem". Server replies RplyACK once
	// the write completes (which returns when the system wakes),
	// or RplyBadReq with the sysfs error text on failure.
	CmdSuspend uint8 = 65
	// systemd-show analogue: dump the full configuration + live state
	// of a service as a UTF-8 body of `Key=Value\n` lines. Payload:
	// [handle(4)]. Reply: RplyServiceShow with the rendered body.
	// The body format is stable enough for scripting (awk/grep) but
	// intentionally not versioned per-field — new keys append at the
	// end of the render, callers ignore keys they don't recognise.
	CmdServiceShow uint8 = 66
	// CmdStartAll starts every service that is not already STARTED.
	// slinit-native: dinit has no bulk start, so there is no opcode to
	// stay compatible with. Additive, per STABILITY.md.
	CmdStartAll uint8 = 67
	// CmdServiceRusage reports resource usage: launchd's
	// `launchctl getrusage`. Payload: [scope(1)], plus [handle(4)] when
	// scope is RusageScopeService. Reply: RplyServiceRusage with a
	// UTF-8 `Key=Value\n` body, same shape as CmdServiceShow.
	// Additive, per STABILITY.md.
	CmdServiceRusage uint8 = 68
	// CmdCleanService removes a stopped service's directories and fd
	// store: systemd's `systemctl clean`. Payload: [handle(4)][what(1)],
	// what a mask of the Clean* bits below. Reply: RplyCleanResult with
	// the removed paths, one per line (empty: nothing to remove), or
	// RplyNAK with the reason. Additive, per STABILITY.md.
	CmdCleanService uint8 = 69
	// CmdLogLevel reads or changes the daemon's log level at run time:
	// systemd's `systemctl log-level`. Payload: [op(1)], plus [level(1)]
	// (a logging.Level) when op is LogLevelSet, which sets the console
	// and the main log alike. Reply: RplyLogLevel with the levels in
	// force afterwards, or RplyBadReq for an unknown op or level.
	// Additive, per STABILITY.md.
	CmdLogLevel uint8 = 70
	// CmdSuspendUsing is CmdSuspend with elogind's SuspendByUsing= /
	// HibernateByUsing=: the sleep hooks run as for CmdSuspend, and
	// between them each program listed is run in turn instead of the
	// kernel write, until one exits 0; when none does, the state is
	// written after all. Payload: see EncodeSuspendUsing. Reply as
	// CmdSuspend. A new code rather than a block appended to
	// CmdSuspend's payload: a daemon that predates it answers
	// RplyBadReq with no text instead of sleeping without the
	// programs. Additive, per STABILITY.md.
	CmdSuspendUsing uint8 = 71
	// CmdSignalMain is CmdSignal for the main process alone, whatever
	// options = signal-process-only says: systemctl kill
	// --kill-whom=main. Payload and replies as CmdSignal. A new code
	// rather than a flag in CmdSignal's payload: a daemon that predates
	// it answers RplyBadReq instead of signalling every process.
	// Additive, per STABILITY.md.
	CmdSignalMain uint8 = 72
	// CmdServiceNeedsReload asks whether a reload of the service would
	// read something else than it was loaded from: handle(4), answered
	// with RplyServiceShow and the line NeedDaemonReload=yes or =no, or
	// an empty body when it cannot be told. Apart from CmdServiceShow
	// because it looks at files. Additive, per STABILITY.md.
	CmdServiceNeedsReload uint8 = 73
)

// Bounds of a CmdSuspendUsing request: elogind's lists are a few names
// long, and a path is at most PATH_MAX.
const (
	SuspendUsingMax     = 8
	SuspendUsingPathMax = 4095
)

// CmdLogLevel operations.
const (
	LogLevelQuery uint8 = 0
	LogLevelSet   uint8 = 1
)

// What CmdCleanService removes; systemctl clean --what's six kinds.
const (
	CleanRuntime       uint8 = 1 << 0
	CleanState         uint8 = 1 << 1
	CleanCache         uint8 = 1 << 2
	CleanLogs          uint8 = 1 << 3
	CleanConfiguration uint8 = 1 << 4
	CleanFDStore       uint8 = 1 << 5
	// CleanDefault is systemctl clean's default: what the next start
	// rebuilds.
	CleanDefault = CleanRuntime | CleanCache | CleanFDStore
	CleanAll     = CleanRuntime | CleanState | CleanCache | CleanLogs | CleanConfiguration | CleanFDStore
)

// Scopes for CmdServiceRusage. self and children are launchd's two
// arguments; service is slinit's per-service adaptation.
const (
	RusageScopeSelf     uint8 = 0
	RusageScopeChildren uint8 = 1
	RusageScopeService  uint8 = 2
)

// Reply codes (server → client).
// Numbers 50–79 match dinit's cp_rply enum for wire compatibility.
const (
	RplyACK             uint8 = 50
	RplyNAK             uint8 = 51
	RplyBadReq          uint8 = 52
	RplyOOM             uint8 = 53
	RplyServiceLoadErr  uint8 = 54
	RplyServiceOOM      uint8 = 55
	RplyCPVersion       uint8 = 58
	RplyServiceRecord   uint8 = 59
	RplyNoService       uint8 = 60
	RplyAlreadySS       uint8 = 61
	RplySvcInfo         uint8 = 62
	RplyListDone        uint8 = 63
	RplyLoaderMech      uint8 = 64 // dinit: LOADER_MECH
	RplyDependents      uint8 = 65 // dinit: DEPENDENTS
	RplyServiceName2    uint8 = 66 // dinit: SERVICENAME (from handle)
	RplyPinnedStopped   uint8 = 67
	RplyPinnedStarted   uint8 = 68
	RplyShuttingDown    uint8 = 69
	RplyServiceStatus   uint8 = 70
	RplyServiceDescErr  uint8 = 71
	RplyServiceLoadErr2 uint8 = 72
	RplySvcLog          uint8 = 73
	RplySignalNoPID     uint8 = 74
	RplySignalBadSig    uint8 = 75
	RplySignalErr       uint8 = 76
	RplyServiceDscDir   uint8 = 77 // dinit: SVCDSCDIR
	RplyEnvList         uint8 = 78 // dinit: ALLENV
	RplyPreACK          uint8 = 79 // dinit: PREACK

	// slinit extensions (beyond dinit's range)
	RplyBootTime        uint8 = 90
	RplyNotStopped      uint8 = 91
	RplyServiceName     uint8 = 92 // slinit query-name reply
	RplyDependencies    uint8 = 93 // forward dependencies (handle + dep type)
	RplyDescription     uint8 = 94 // slinit query-description reply
	RplyActionOutput    uint8 = 95 // output from extra-command action
	RplyActionList      uint8 = 96 // list of available actions
	RplyShutdownStatus  uint8 = 97 // scheduled shutdown status (type + remaining_secs)
	RplyReloadAllResult uint8 = 98 // reload-all summary (uint16 succeeded + uint16 failed + uint16 busy since 4.24.0, LE)
	RplyMetadata        uint8 = 99 // author/version/usage triplet (3× uint16 length-prefixed UTF-8)
	// Profile reply codes: originally 100/101/102 but that collided
	// with the InfoServiceEvent / InfoServiceEvent5 / InfoEnvEvent
	// push-notification codes just below, so `readReply` on the
	// client mistook every profile reply for an unsolicited push
	// event and skipped it — hanging every activate-profile /
	// list-profiles / active-profile call. Renumbered above the
	// push range (which is 100-102) so the two families never
	// overlap again.
	RplyProfile        uint8 = 110 // single length-prefixed string (active profile name; "" = none)
	RplyProfileList    uint8 = 111 // uint16 count + [uint16 len + name]*
	RplyActivateResult uint8 = 112 // active profile name + 3 lists (stopped/started/kept) all length-prefixed
	RplyBundleMembers  uint8 = 113 // uint16 count + [uint16 len + name]* (empty when not a bundle)
	RplyManualRefused  uint8 = 114 // systemd-style refuse-manual-start / refuse-manual-stop rejection
	RplyJournalEntry   uint8 = 115 // one JSONL-encoded Event; multiple per JournalQuery/Subscribe reply
	RplyJournalDone    uint8 = 116 // terminates a JournalQuery reply stream
	RplyJournalErr     uint8 = 117 // JournalQuery/Subscribe rejected (bad JSON filter, buffer unset, etc.)
	RplyServiceShow    uint8 = 118 // CmdServiceShow: UTF-8 body of `Key=Value\n` lines.
	// RplyStartAllResult: started(2) + skipped(2), LE. No failure count:
	// StartService is fire-and-forget and a start can fail long after the
	// sweep returns, so a synchronous figure would always read zero.
	// Failures show up in `slinitctl ls` and the log.
	RplyStartAllResult uint8 = 119
	// RplyServiceRusage: CmdServiceRusage's UTF-8 `Key=Value\n` body.
	RplyServiceRusage uint8 = 120
	// RplyCleanResult: CmdCleanService's removed paths, UTF-8, one per
	// line.
	RplyCleanResult uint8 = 121
	// RplyLogLevel answers CmdLogLevel: [console(1)][main(1)], each a
	// logging.Level.
	RplyLogLevel uint8 = 122
	// RplyBootTimePart carries a leading piece of a boot-time reply too
	// large for one packet (since 4.14.0; see BootTimePackets).
	RplyBootTimePart uint8 = 123

	// RplyJournalPart (since 4.23.0) carries the beginning of a journal
	// entry larger than a packet; the next part, or the RplyJournalEntry
	// with the end, follows. Sent only for a JournalQuery with Long set.
	RplyJournalPart uint8 = 124
)

// Info codes (server → client, unsolicited).
const (
	InfoServiceEvent  uint8 = 100
	InfoServiceEvent5 uint8 = 101
	InfoEnvEvent      uint8 = 102
)

// ServiceEvent codes (matches service.ServiceEvent).
const (
	SvcEventStarted        uint8 = 0
	SvcEventStopped        uint8 = 1
	SvcEventFailedStart    uint8 = 2
	SvcEventStartCancelled uint8 = 3
	SvcEventStopCancelled  uint8 = 4
	// PSI pressure-threshold-crossed events (additive; no protocol
	// version bump). Emitted when a service configured with
	// {memory,cpu,io}-pressure-watch has its cgroup v2 stall exceed
	// the configured threshold within the fixed 2-second window.
	SvcEventPressureMemory uint8 = 5
	SvcEventPressureCPU    uint8 = 6
	SvcEventPressureIO     uint8 = 7
)

// Status flags byte bits.
const (
	// StopFlagRestarting on CmdStopService: a start follows, so what survives a
	// restart should survive this stop. A started service the daemon restarts
	// by itself, with its dependents; the start that follows is answered ACK and
	// starts nothing again. When the start is over by then, its event is sent
	// once more.
	StopFlagRestarting uint8 = 1 << 3

	StatusFlagHasPID       uint8 = 1 << 0
	StatusFlagMarkedActive uint8 = 1 << 1
	StatusFlagWaitingDeps  uint8 = 1 << 2
	StatusFlagHasConsole   uint8 = 1 << 3
	StatusFlagStartFailed  uint8 = 1 << 4
	// StatusFlagExecFailed says the process never ran: setup or execve
	// failed, so the status's stage and errno fields carry the reason in
	// place of si_code/si_status.
	//
	// It exists because that layout switch could not be detected from the
	// payload. A client had to infer it from the stage field being
	// nonzero, and StageArrangeFDs is 0 — so a failure in the first stage
	// read as an ordinary exit and its errno was printed as an si_code. A
	// flag bit says it outright; clients that predate it keep their old
	// heuristic, since unknown bits are ignored.
	StatusFlagExecFailed uint8 = 1 << 5
	// StatusFlagFailedFlip says the service's failure-conditions turn the
	// verdict that StatusImpliesFailure reads from the rest of the status:
	// a clean exit that counts as a failure under process-stops, or a
	// failing one that does not under none. A daemon sets it only where
	// the two disagree, so with the default conditions it is never set,
	// and a daemon that predates it never sets it at all — either way
	// the client's reading of the status stands.
	StatusFlagFailedFlip uint8 = 1 << 6
)

// cldExited is siginfo's CLD_EXITED: si_status is then the exit code.
const cldExited = 1

// StatusImpliesFailure is what a status says about failure on its own,
// before failure-conditions: a start that failed, a stop for a failure
// reason, or a process that ended after starting other than by exiting
// with 0. A service stopped on request has not failed.
//
// dinit's is-failed reads the stop reason the same way; the clause for
// a terminated process is slinit's, since dinit reports such a stop as
// failed only through its (not yet released) failure-conditions.
func StatusImpliesFailure(state service.ServiceState, flags uint8, reason service.StoppedReason, siCode, siStatus int32) bool {
	if flags&StatusFlagStartFailed != 0 {
		return true
	}
	if state != service.StateStopped {
		return false
	}
	switch reason {
	case service.ReasonDepFailed, service.ReasonFailed, service.ReasonExecFailed, service.ReasonTimedOut:
		return true
	case service.ReasonTerminated:
		return siCode != cldExited || siStatus != 0
	}
	return false
}

// StatusShowsFailure is `slinitctl is-failed`'s verdict for a v5 status.
func StatusShowsFailure(st ServiceStatusInfo5) bool {
	implied := StatusImpliesFailure(st.State, st.Flags, service.StoppedReason(st.StopReason), st.SiCode, st.SiStatus)
	return implied != (st.Flags&StatusFlagFailedFlip != 0)
}

// Packet header: 1-byte command/reply + 2-byte payload length (little-endian).
// Maximum payload size.
const MaxPayloadSize = 65535

// CatLog request flags.
const CatLogFlagClear uint8 = 1 << 0

// WritePacket writes a packet: [type(1)][payloadLen(2)][payload(N)].
// Uses a single write call for small packets to reduce syscall overhead.
func WritePacket(w io.Writer, pktType uint8, payload []byte) error {
	pLen := len(payload)
	if pLen > MaxPayloadSize {
		return fmt.Errorf("payload too large: %d > %d", pLen, MaxPayloadSize)
	}
	// For small packets (<=256 bytes), combine header+payload into one write
	// to reduce syscall count. Most control packets are well under this limit.
	if pLen <= 256 {
		buf := make([]byte, 3+pLen)
		buf[0] = pktType
		binary.LittleEndian.PutUint16(buf[1:], uint16(pLen))
		copy(buf[3:], payload)
		_, err := w.Write(buf)
		return err
	}
	hdr := [3]byte{pktType}
	binary.LittleEndian.PutUint16(hdr[1:], uint16(pLen))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	if pLen > 0 {
		if _, err := w.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

// appendPacket appends one packet, framed as WritePacket frames it, to
// dst. The caller checks len(payload) <= MaxPayloadSize.
func appendPacket(dst []byte, pktType uint8, payload []byte) []byte {
	dst = append(dst, pktType, byte(len(payload)), byte(len(payload)>>8))
	return append(dst, payload...)
}

// ReadPacket reads a packet: [type(1)][payloadLen(2)][payload(N)].
func ReadPacket(r io.Reader) (pktType uint8, payload []byte, err error) {
	var hdr [3]byte
	if _, err = io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	pktType = hdr[0]
	pLen := binary.LittleEndian.Uint16(hdr[1:])
	if pLen > MaxPayloadSize {
		return 0, nil, fmt.Errorf("payload too large: %d", pLen)
	}
	if pLen > 0 {
		payload = make([]byte, pLen)
		if _, err = io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	return pktType, payload, nil
}

// EncodeServiceName encodes a service name as [len(2)][name(N)].
func EncodeServiceName(name string) []byte {
	b := make([]byte, 2+len(name))
	binary.LittleEndian.PutUint16(b, uint16(len(name)))
	copy(b[2:], name)
	return b
}

// DecodeServiceName decodes a service name from [len(2)][name(N)].
// Returns the name and number of bytes consumed.
//
// Rejects embedded NUL bytes at the wire layer: no on-disk loader
// (pkg/config's ValidateServiceName) accepts them, and letting them
// through to code paths that pass names to logging, journal fields,
// or filesystem lookups risks truncation-at-NUL surprises. Cheap
// defense-in-depth — one scan of the length-prefixed payload.
func DecodeServiceName(data []byte) (string, int, error) {
	if len(data) < 2 {
		return "", 0, fmt.Errorf("data too short for service name length")
	}
	nameLen := int(binary.LittleEndian.Uint16(data))
	if len(data) < 2+nameLen {
		return "", 0, fmt.Errorf("data too short for service name: need %d, have %d", 2+nameLen, len(data))
	}
	nameBytes := data[2 : 2+nameLen]
	for _, b := range nameBytes {
		if b == 0 {
			return "", 0, fmt.Errorf("service name contains NUL byte")
		}
	}
	return string(nameBytes), 2 + nameLen, nil
}

// EncodeMetadata encodes the author/version/usage triplet as three
// uint16-length-prefixed UTF-8 strings, in that order.
func EncodeMetadata(author, version, usage string) []byte {
	b := make([]byte, 0, 6+len(author)+len(version)+len(usage))
	b = append(b, EncodeServiceName(author)...)
	b = append(b, EncodeServiceName(version)...)
	b = append(b, EncodeServiceName(usage)...)
	return b
}

// DecodeMetadata decodes the triplet produced by EncodeMetadata.
func DecodeMetadata(data []byte) (author, version, usage string, err error) {
	off := 0
	for i, target := range []*string{&author, &version, &usage} {
		s, n, derr := DecodeServiceName(data[off:])
		if derr != nil {
			return "", "", "", fmt.Errorf("metadata field %d: %w", i, derr)
		}
		*target = s
		off += n
	}
	return author, version, usage, nil
}

// EncodeHandle encodes a uint32 handle.
func EncodeHandle(h uint32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, h)
	return b
}

// DecodeHandle decodes a uint32 handle from data.
func DecodeHandle(data []byte) (uint32, error) {
	if len(data) < 4 {
		return 0, fmt.Errorf("data too short for handle: need 4, have %d", len(data))
	}
	return binary.LittleEndian.Uint32(data), nil
}

// ServiceStatusInfo holds the status information for a service.
type ServiceStatusInfo struct {
	State       service.ServiceState
	TargetState service.ServiceState
	SvcType     service.ServiceType
	Flags       uint8
	PID         int32
	ExitStatus  int32
}

// EncodeServiceStatus encodes service status into bytes.
// Format: state(1) + target(1) + type(1) + flags(1) + pid(4) + exitStatus(4) = 12 bytes.
func EncodeServiceStatus(svc service.Service) []byte {
	buf := make([]byte, 12)
	encodeStatusInto(buf, svc)
	return buf
}

// encodeStatusInto writes 12-byte status encoding into buf (must be >= 12 bytes).
func encodeStatusInto(buf []byte, svc service.Service) {
	buf[0] = uint8(svc.State())
	buf[1] = uint8(svc.TargetState())
	buf[2] = uint8(svc.Type())
	buf[3] = encodeStatusFlags(svc)
	binary.LittleEndian.PutUint32(buf[4:], uint32(int32(svc.PID())))
	es := svc.GetExitStatus()
	binary.LittleEndian.PutUint32(buf[8:], uint32(es.ExitCode()))
}

// DecodeServiceStatus decodes service status from bytes.
func DecodeServiceStatus(data []byte) (ServiceStatusInfo, error) {
	if len(data) < 12 {
		return ServiceStatusInfo{}, fmt.Errorf("data too short for status: need 12, have %d", len(data))
	}
	return ServiceStatusInfo{
		State:       service.ServiceState(data[0]),
		TargetState: service.ServiceState(data[1]),
		SvcType:     service.ServiceType(data[2]),
		Flags:       data[3],
		PID:         int32(binary.LittleEndian.Uint32(data[4:])),
		ExitStatus:  int32(binary.LittleEndian.Uint32(data[8:])),
	}, nil
}

// --- Protocol v5 extended formats ---

// ServiceStatusInfo5 holds extended status information (v5 protocol).
type ServiceStatusInfo5 struct {
	State       service.ServiceState
	TargetState service.ServiceState
	Flags       uint8
	StopReason  uint8
	ExecStage   uint16
	SiCode      int32
	SiStatus    int32
}

// EncodeServiceStatus5 encodes extended service status into 14 bytes.
// Format: state(1) + target(1) + flags(1) + stopReason(1) + execStage(2) + siCode(4) + siStatus(4) = 14 bytes.
func EncodeServiceStatus5(svc service.Service) []byte {
	buf := make([]byte, 14)
	encodeStatus5Into(buf, svc)
	return buf
}

// encodeStatus5Into writes 14-byte v5 status encoding into buf (must be >= 14 bytes).
func encodeStatus5Into(buf []byte, svc service.Service) {
	buf[0] = uint8(svc.State())
	buf[1] = uint8(svc.TargetState())
	buf[2] = encodeStatusFlags(svc)
	buf[3] = uint8(svc.StopReason())

	es := svc.GetExitStatus()
	if es.ExecFailed {
		binary.LittleEndian.PutUint16(buf[4:], uint16(es.ExecStage))
		binary.LittleEndian.PutUint32(buf[6:], uint32(es.ExecErrno))
	} else {
		binary.LittleEndian.PutUint16(buf[4:], 0)
		binary.LittleEndian.PutUint32(buf[6:], uint32(es.SiCode()))
		binary.LittleEndian.PutUint32(buf[10:], uint32(es.SiStatus()))
	}
}

// DecodeServiceStatus5 decodes extended service status from 14 bytes.
func DecodeServiceStatus5(data []byte) (ServiceStatusInfo5, error) {
	if len(data) < 14 {
		return ServiceStatusInfo5{}, fmt.Errorf("data too short for status5: need 14, have %d", len(data))
	}
	return ServiceStatusInfo5{
		State:       service.ServiceState(data[0]),
		TargetState: service.ServiceState(data[1]),
		Flags:       data[2],
		StopReason:  data[3],
		ExecStage:   binary.LittleEndian.Uint16(data[4:]),
		SiCode:      int32(binary.LittleEndian.Uint32(data[6:])),
		SiStatus:    int32(binary.LittleEndian.Uint32(data[10:])),
	}, nil
}

// EncodeSvcInfo5 encodes a v5 service info entry for list command.
// Format: nameLen(2) + name(N) + statusV5(14).
func EncodeSvcInfo5(svc service.Service) []byte {
	name := svc.Name()
	buf := make([]byte, 2+len(name)+14)
	binary.LittleEndian.PutUint16(buf, uint16(len(name)))
	copy(buf[2:], name)
	encodeStatus5Into(buf[2+len(name):], svc)
	return buf
}

// DecodeSvcInfo5 decodes a v5 service info entry.
func DecodeSvcInfo5(data []byte) (SvcInfoEntry5, int, error) {
	name, n, err := DecodeServiceName(data)
	if err != nil {
		return SvcInfoEntry5{}, 0, err
	}
	if len(data) < n+14 {
		return SvcInfoEntry5{}, 0, fmt.Errorf("data too short for svc info5")
	}
	status, err := DecodeServiceStatus5(data[n:])
	if err != nil {
		return SvcInfoEntry5{}, 0, err
	}
	return SvcInfoEntry5{
		Name:   name,
		Status: status,
	}, n + 14, nil
}

// SvcInfoEntry5 holds v5 list info for one service.
type SvcInfoEntry5 struct {
	Name   string
	Status ServiceStatusInfo5
}

// EncodeServiceEvent5 encodes a v5 service event push notification.
// Format: handle(4) + event(1) + statusV5(14) = 19 bytes.
func EncodeServiceEvent5(handle uint32, event uint8, svc service.Service) []byte {
	buf := make([]byte, 19)
	binary.LittleEndian.PutUint32(buf, handle)
	buf[4] = event
	encodeStatus5Into(buf[5:], svc)
	return buf
}

// DecodeServiceEvent5 decodes a v5 service event.
func DecodeServiceEvent5(data []byte) (handle uint32, event uint8, status ServiceStatusInfo5, err error) {
	if len(data) < 19 {
		err = fmt.Errorf("data too short for service event5: need 19, have %d", len(data))
		return
	}
	handle = binary.LittleEndian.Uint32(data)
	event = data[4]
	status, err = DecodeServiceStatus5(data[5:])
	return
}

// SvcInfoEntry holds list info for one service.
type SvcInfoEntry struct {
	Name        string
	State       service.ServiceState
	TargetState service.ServiceState
	SvcType     service.ServiceType
	Flags       uint8
	PID         int32
}

// EncodeSvcInfo encodes a service info entry for list command.
// Format: nameLen(2) + name(N) + state(1) + target(1) + type(1) + flags(1) + pid(4).
func EncodeSvcInfo(svc service.Service) []byte {
	name := svc.Name()
	buf := make([]byte, 2+len(name)+8)
	binary.LittleEndian.PutUint16(buf, uint16(len(name)))
	copy(buf[2:], name)
	off := 2 + len(name)
	buf[off] = uint8(svc.State())
	buf[off+1] = uint8(svc.TargetState())
	buf[off+2] = uint8(svc.Type())
	buf[off+3] = encodeStatusFlags(svc)
	binary.LittleEndian.PutUint32(buf[off+4:], uint32(int32(svc.PID())))
	return buf
}

// DecodeSvcInfo decodes a service info entry.
func DecodeSvcInfo(data []byte) (SvcInfoEntry, int, error) {
	name, n, err := DecodeServiceName(data)
	if err != nil {
		return SvcInfoEntry{}, 0, err
	}
	if len(data) < n+8 {
		return SvcInfoEntry{}, 0, fmt.Errorf("data too short for svc info")
	}
	entry := SvcInfoEntry{
		Name:        name,
		State:       service.ServiceState(data[n]),
		TargetState: service.ServiceState(data[n+1]),
		SvcType:     service.ServiceType(data[n+2]),
		Flags:       data[n+3],
		PID:         int32(binary.LittleEndian.Uint32(data[n+4:])),
	}
	return entry, n + 8, nil
}

// --- Boot timing protocol ---

// BootTimeEntry holds timing data for one service.
type BootTimeEntry struct {
	Name      string
	StartupNs int64 // startup duration in nanoseconds
	State     service.ServiceState
	SvcType   service.ServiceType
	PID       int32

	// StartReqNs and StartedNs are absolute wall-clock instants
	// (UnixNano) for "start was requested" and "reached STARTED". A
	// duration alone says how long a service took; only these say *when*
	// it ran, which is what a timeline needs to place one service beside
	// another. They travel in a second optional tail (see EncodeBootTime)
	// and are zero when the daemon predates it, or when the service never
	// started. StartedNs alone is zero for a service still starting.
	StartReqNs int64
	StartedNs  int64
}

// BootTimeInfo holds the complete boot timing data.
type BootTimeInfo struct {
	// KernelUptimeNs is how long the kernel took to reach slinit on the
	// original boot, carried across soft reboots. Zero means unknown,
	// which a soft-rebooted daemon reports when the snapshot it restored
	// came from a slinit too old to record it.
	KernelUptimeNs int64
	BootStartNs    int64
	BootReadyNs    int64 // 0 if boot service hasn't reached STARTED yet
	BootSvcName    string
	Services       []BootTimeEntry

	// SoftReboots and StartUptimeNs travel in an optional tail; see
	// EncodeBootTime. Both are zero when the daemon predates the tail.
	SoftReboots   int
	StartUptimeNs int64
}

// bootTimeTailLen is the size of the first optional trailing block:
// softReboots(2) + startUptime(8).
const bootTimeTailLen = 10

// bootTimeStampsLen returns the size of the second optional trailing
// block for n services: count(2) + n * (startReq(8) + started(8)).
func bootTimeStampsLen(n int) int { return 2 + n*16 }

// EncodeBootTime encodes boot timing info into bytes.
// Wire format: kernelUptime(8) + bootStart(8) + bootReady(8) +
// nameLen(2) + name(N) + numSvcs(2) +
// [per svc: nameLen(2) + name(N) + startupNs(8) + state(1) + type(1) + pid(4)]
// + softReboots(2) + startUptime(8)
// + numStamps(2) + [per svc: startReqNs(8) + startedNs(8)]
//
// Everything after the service array is a trailing extension: a slinitctl
// that predates a tail stops reading and ignores it, and a newer slinitctl
// talking to an older daemon finds no tail and leaves those fields at
// zero — which reads as "fresh boot" and "no timestamps", the honest
// answers when the daemon cannot say otherwise.
//
// The timestamps are a parallel array rather than extra fields on each
// service entry because entries are fixed-layout: widening one would move
// every following entry and break a v7 client mid-array. Appending keeps
// the one-past-the-end rule that makes these tails safe.
func EncodeBootTime(info BootTimeInfo) []byte {
	// Calculate total size
	size := 8 + 8 + 8 + 2 + len(info.BootSvcName) + 2 +
		bootTimeTailLen + bootTimeStampsLen(len(info.Services))
	for _, s := range info.Services {
		size += 2 + len(s.Name) + 8 + 1 + 1 + 4
	}

	buf := make([]byte, size)
	off := 0

	binary.LittleEndian.PutUint64(buf[off:], uint64(info.KernelUptimeNs))
	off += 8
	binary.LittleEndian.PutUint64(buf[off:], uint64(info.BootStartNs))
	off += 8
	binary.LittleEndian.PutUint64(buf[off:], uint64(info.BootReadyNs))
	off += 8

	binary.LittleEndian.PutUint16(buf[off:], uint16(len(info.BootSvcName)))
	off += 2
	copy(buf[off:], info.BootSvcName)
	off += len(info.BootSvcName)

	binary.LittleEndian.PutUint16(buf[off:], uint16(len(info.Services)))
	off += 2

	for _, s := range info.Services {
		binary.LittleEndian.PutUint16(buf[off:], uint16(len(s.Name)))
		off += 2
		copy(buf[off:], s.Name)
		off += len(s.Name)
		binary.LittleEndian.PutUint64(buf[off:], uint64(s.StartupNs))
		off += 8
		buf[off] = uint8(s.State)
		off++
		buf[off] = uint8(s.SvcType)
		off++
		binary.LittleEndian.PutUint32(buf[off:], uint32(s.PID))
		off += 4
	}

	binary.LittleEndian.PutUint16(buf[off:], uint16(info.SoftReboots))
	off += 2
	binary.LittleEndian.PutUint64(buf[off:], uint64(info.StartUptimeNs))
	off += 8

	binary.LittleEndian.PutUint16(buf[off:], uint16(len(info.Services)))
	off += 2
	for _, s := range info.Services {
		binary.LittleEndian.PutUint64(buf[off:], uint64(s.StartReqNs))
		off += 8
		binary.LittleEndian.PutUint64(buf[off:], uint64(s.StartedNs))
		off += 8
	}

	return buf
}

// DecodeBootTime decodes boot timing info from bytes.
func DecodeBootTime(data []byte) (BootTimeInfo, error) {
	if len(data) < 28 {
		return BootTimeInfo{}, fmt.Errorf("data too short for boot time header")
	}

	var info BootTimeInfo
	off := 0

	info.KernelUptimeNs = int64(binary.LittleEndian.Uint64(data[off:]))
	off += 8
	info.BootStartNs = int64(binary.LittleEndian.Uint64(data[off:]))
	off += 8
	info.BootReadyNs = int64(binary.LittleEndian.Uint64(data[off:]))
	off += 8

	if len(data) < off+2 {
		return BootTimeInfo{}, fmt.Errorf("data too short for boot service name length")
	}
	nameLen := int(binary.LittleEndian.Uint16(data[off:]))
	off += 2
	if len(data) < off+nameLen {
		return BootTimeInfo{}, fmt.Errorf("data too short for boot service name")
	}
	info.BootSvcName = string(data[off : off+nameLen])
	off += nameLen

	if len(data) < off+2 {
		return BootTimeInfo{}, fmt.Errorf("data too short for service count")
	}
	numSvcs := int(binary.LittleEndian.Uint16(data[off:]))
	off += 2

	info.Services = make([]BootTimeEntry, 0, numSvcs)
	for i := 0; i < numSvcs; i++ {
		if len(data) < off+2 {
			return BootTimeInfo{}, fmt.Errorf("data too short for service %d name length", i)
		}
		sNameLen := int(binary.LittleEndian.Uint16(data[off:]))
		off += 2
		if len(data) < off+sNameLen+14 {
			return BootTimeInfo{}, fmt.Errorf("data too short for service %d", i)
		}
		entry := BootTimeEntry{
			Name:      string(data[off : off+sNameLen]),
			StartupNs: int64(binary.LittleEndian.Uint64(data[off+sNameLen:])),
			State:     service.ServiceState(data[off+sNameLen+8]),
			SvcType:   service.ServiceType(data[off+sNameLen+9]),
			PID:       int32(binary.LittleEndian.Uint32(data[off+sNameLen+10:])),
		}
		off += sNameLen + 14
		info.Services = append(info.Services, entry)
	}

	// Optional tail. Absent when the daemon predates it, in which case
	// both fields stay zero and the caller reports a plain boot.
	if len(data) < off+bootTimeTailLen {
		return info, nil
	}
	info.SoftReboots = int(binary.LittleEndian.Uint16(data[off:]))
	info.StartUptimeNs = int64(binary.LittleEndian.Uint64(data[off+2:]))
	off += bootTimeTailLen

	// Second optional tail: per-service start instants, in the same order
	// as the service array. A count that disagrees with that array means
	// the two do not describe the same services, so the block is dropped
	// whole rather than pairing timestamps with the wrong names.
	if len(data) < off+2 {
		return info, nil
	}
	numStamps := int(binary.LittleEndian.Uint16(data[off:]))
	off += 2
	if numStamps != len(info.Services) || len(data) < off+numStamps*16 {
		return info, nil
	}
	for i := 0; i < numStamps; i++ {
		info.Services[i].StartReqNs = int64(binary.LittleEndian.Uint64(data[off:]))
		info.Services[i].StartedNs = int64(binary.LittleEndian.Uint64(data[off+8:]))
		off += 16
	}

	return info, nil
}

// --- CatLog protocol ---

// EncodeCatLogRequest encodes a catlog request.
// Wire format: flags(1) + handle(4) = 5 bytes.
func EncodeCatLogRequest(handle uint32, clear bool) []byte {
	buf := make([]byte, 5)
	if clear {
		buf[0] = CatLogFlagClear
	}
	binary.LittleEndian.PutUint32(buf[1:], handle)
	return buf
}

// DecodeCatLogRequest decodes a catlog request.
func DecodeCatLogRequest(data []byte) (flags uint8, handle uint32, err error) {
	if len(data) < 5 {
		return 0, 0, fmt.Errorf("data too short for catlog request")
	}
	return data[0], binary.LittleEndian.Uint32(data[1:]), nil
}

// EncodeSvcLog encodes a service log response.
// Wire format: flags(1) + bufLen(4) + buffer(N).
func EncodeSvcLog(logData []byte) []byte {
	buf := make([]byte, 1+4+len(logData))
	buf[0] = 0 // flags reserved
	binary.LittleEndian.PutUint32(buf[1:], uint32(len(logData)))
	copy(buf[5:], logData)
	return buf
}

// DecodeSvcLog decodes a service log response.
func DecodeSvcLog(data []byte) (flags uint8, logData []byte, err error) {
	if len(data) < 5 {
		return 0, nil, fmt.Errorf("data too short for svc log")
	}
	flags = data[0]
	bufLen := binary.LittleEndian.Uint32(data[1:])
	if uint64(len(data)-5) < uint64(bufLen) {
		return 0, nil, fmt.Errorf("data too short for log buffer")
	}
	return flags, data[5 : 5+bufLen], nil
}

// --- SetEnv / GetAllEnv protocol ---

// EncodeSetEnv encodes a set-env request.
// Wire format: handle(4) + nameLen(2) + name + valueLen(2) + value.
// valueLen==0 means unset the variable, unless a byte setEnvEmpty
// follows: then it is set to the empty string (since 4.22.0). A daemon
// that predates the byte ignores it and unsets the variable, which is
// what it did for an empty value before.
func EncodeSetEnv(handle uint32, key, value string, unset bool) []byte {
	valBytes := []byte(value)
	if unset {
		valBytes = nil
	}
	buf := make([]byte, 4+2+len(key)+2+len(valBytes))
	binary.LittleEndian.PutUint32(buf, handle)
	binary.LittleEndian.PutUint16(buf[4:], uint16(len(key)))
	copy(buf[6:], key)
	off := 6 + len(key)
	binary.LittleEndian.PutUint16(buf[off:], uint16(len(valBytes)))
	copy(buf[off+2:], valBytes)
	if !unset && value == "" {
		buf = append(buf, setEnvEmpty)
	}
	return buf
}

// setEnvEmpty after a zero value length: the value is empty, not absent.
const setEnvEmpty = 1

// DecodeSetEnv decodes a set-env request.
// Returns handle, key, value, isUnset.
func DecodeSetEnv(data []byte) (handle uint32, key, value string, isUnset bool, err error) {
	if len(data) < 8 {
		return 0, "", "", false, fmt.Errorf("data too short for set-env")
	}
	handle = binary.LittleEndian.Uint32(data)
	nameLen := int(binary.LittleEndian.Uint16(data[4:]))
	if len(data) < 6+nameLen+2 {
		return 0, "", "", false, fmt.Errorf("data too short for set-env key")
	}
	key = string(data[6 : 6+nameLen])
	off := 6 + nameLen
	valueLen := int(binary.LittleEndian.Uint16(data[off:]))
	if valueLen == 0 {
		empty := len(data) > off+2 && data[off+2] == setEnvEmpty
		return handle, key, "", !empty, nil
	}
	if len(data) < off+2+valueLen {
		return 0, "", "", false, fmt.Errorf("data too short for set-env value")
	}
	value = string(data[off+2 : off+2+valueLen])
	return handle, key, value, false, nil
}

// EncodeEnvList encodes a getallenv reply.
// Wire format: count(2) + [nameLen(2) + name + valueLen(2) + value]*N.
func EncodeEnvList(env map[string]string) []byte {
	// Single-pass: grow buffer as we encode, avoiding double iteration.
	// Estimate 32 bytes per entry (typical KEY=value).
	buf := make([]byte, 2, 2+len(env)*32)
	binary.LittleEndian.PutUint16(buf, uint16(len(env)))
	var tmp [2]byte
	for k, v := range env {
		binary.LittleEndian.PutUint16(tmp[:], uint16(len(k)))
		buf = append(buf, tmp[:]...)
		buf = append(buf, k...)
		binary.LittleEndian.PutUint16(tmp[:], uint16(len(v)))
		buf = append(buf, tmp[:]...)
		buf = append(buf, v...)
	}
	return buf
}

// DecodeEnvList decodes a getallenv reply.
func DecodeEnvList(data []byte) (map[string]string, error) {
	if len(data) < 2 {
		return nil, fmt.Errorf("data too short for env list")
	}
	count := int(binary.LittleEndian.Uint16(data))
	off := 2
	env := make(map[string]string, count)
	for i := 0; i < count; i++ {
		if len(data) < off+2 {
			return nil, fmt.Errorf("data too short for env key %d", i)
		}
		kLen := int(binary.LittleEndian.Uint16(data[off:]))
		off += 2
		if len(data) < off+kLen+2 {
			return nil, fmt.Errorf("data too short for env key %d value", i)
		}
		key := string(data[off : off+kLen])
		off += kLen
		vLen := int(binary.LittleEndian.Uint16(data[off:]))
		off += 2
		if len(data) < off+vLen {
			return nil, fmt.Errorf("data too short for env value %d", i)
		}
		env[key] = string(data[off : off+vLen])
		off += vLen
	}
	return env, nil
}

// --- AddDep / RmDep protocol ---

// EncodeDepRequest encodes an add-dep or rm-dep request.
// Wire format: handleFrom(4) + handleTo(4) + depType(1).
func EncodeDepRequest(handleFrom, handleTo uint32, depType uint8) []byte {
	buf := make([]byte, 9)
	binary.LittleEndian.PutUint32(buf, handleFrom)
	binary.LittleEndian.PutUint32(buf[4:], handleTo)
	buf[8] = depType
	return buf
}

// DecodeDepRequest decodes an add-dep or rm-dep request.
func DecodeDepRequest(data []byte) (handleFrom, handleTo uint32, depType uint8, err error) {
	if len(data) < 9 {
		return 0, 0, 0, fmt.Errorf("data too short for dep request")
	}
	handleFrom = binary.LittleEndian.Uint32(data)
	handleTo = binary.LittleEndian.Uint32(data[4:])
	depType = data[8]
	return handleFrom, handleTo, depType, nil
}

// --- ServiceEvent protocol ---

// EncodeServiceEvent encodes a service event notification.
// Wire format: handle(4) + event(1) + status(12) = 17 bytes.
func EncodeServiceEvent(handle uint32, event uint8, svc service.Service) []byte {
	buf := make([]byte, 17)
	binary.LittleEndian.PutUint32(buf, handle)
	buf[4] = event
	encodeStatusInto(buf[5:], svc)
	return buf
}

// DecodeServiceEvent decodes a service event notification.
func DecodeServiceEvent(data []byte) (handle uint32, event uint8, status ServiceStatusInfo, err error) {
	if len(data) < 17 {
		return 0, 0, ServiceStatusInfo{}, fmt.Errorf("data too short for service event: need 17, have %d", len(data))
	}
	handle = binary.LittleEndian.Uint32(data)
	event = data[4]
	status, err = DecodeServiceStatus(data[5:])
	return handle, event, status, err
}

// --- EnvEvent protocol ---

// EnvEvent flags.
const (
	EnvEventFlagOverride uint8 = 1 // variable overrides a previous value
)

// EncodeEnvEvent encodes an env change notification.
// Wire format: flags(1) + varLen(2) + varString(N).
// varString is "KEY=VALUE" for set, "KEY" for unset.
func EncodeEnvEvent(varString string, override bool) []byte {
	buf := make([]byte, 1+2+len(varString))
	if override {
		buf[0] = EnvEventFlagOverride
	}
	binary.LittleEndian.PutUint16(buf[1:], uint16(len(varString)))
	copy(buf[3:], varString)
	return buf
}

// DecodeEnvEvent decodes an env change notification.
func DecodeEnvEvent(data []byte) (flags uint8, varString string, err error) {
	if len(data) < 3 {
		return 0, "", fmt.Errorf("data too short for env event")
	}
	flags = data[0]
	varLen := int(binary.LittleEndian.Uint16(data[1:]))
	if len(data) < 3+varLen {
		return 0, "", fmt.Errorf("data too short for env event value")
	}
	return flags, string(data[3 : 3+varLen]), nil
}

// --- Protocol v6 extended formats ---

// ServiceStatusInfo6 holds extended status with file modification timestamp (v6).
type ServiceStatusInfo6 struct {
	ServiceStatusInfo5
	LoadModTime int64 // Unix timestamp (seconds) of description file at load time
}

// EncodeServiceStatus6 encodes v6 service status into 22 bytes.
// Format: statusV5(14) + loadModTime(8) = 22 bytes.
func EncodeServiceStatus6(svc service.Service) []byte {
	buf := make([]byte, 22)
	copy(buf, EncodeServiceStatus5(svc))
	modTime := svc.Record().LoadModTime()
	if !modTime.IsZero() {
		binary.LittleEndian.PutUint64(buf[14:], uint64(modTime.Unix()))
	}
	return buf
}

// DecodeServiceStatus6 decodes v6 service status from 22 bytes.
func DecodeServiceStatus6(data []byte) (ServiceStatusInfo6, error) {
	if len(data) < 22 {
		return ServiceStatusInfo6{}, fmt.Errorf("data too short for status6: need 22, have %d", len(data))
	}
	s5, err := DecodeServiceStatus5(data)
	if err != nil {
		return ServiceStatusInfo6{}, err
	}
	return ServiceStatusInfo6{
		ServiceStatusInfo5: s5,
		LoadModTime:        int64(binary.LittleEndian.Uint64(data[14:])),
	}, nil
}

// EncodeStringList encodes a []string as [count(2)][len(2)][s]* using
// little-endian uint16. Reused by RplyProfileList and by the three
// name lists inside RplyActivateResult (stopped/started/kept). Empty
// list encodes as just the 2-byte count of 0.
func EncodeStringList(items []string) []byte {
	size := 2
	for _, s := range items {
		size += 2 + len(s)
	}
	buf := make([]byte, 0, size)
	countBytes := make([]byte, 2)
	binary.LittleEndian.PutUint16(countBytes, uint16(len(items)))
	buf = append(buf, countBytes...)
	for _, s := range items {
		lenBytes := make([]byte, 2)
		binary.LittleEndian.PutUint16(lenBytes, uint16(len(s)))
		buf = append(buf, lenBytes...)
		buf = append(buf, s...)
	}
	return buf
}

// DecodeStringList reverses EncodeStringList. Returns the parsed
// slice and the number of bytes consumed from data.
func DecodeStringList(data []byte) ([]string, int, error) {
	if len(data) < 2 {
		return nil, 0, fmt.Errorf("string list: too short for count")
	}
	n := int(binary.LittleEndian.Uint16(data))
	off := 2
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		if len(data) < off+2 {
			return nil, 0, fmt.Errorf("string list: too short for entry %d length", i)
		}
		sl := int(binary.LittleEndian.Uint16(data[off:]))
		off += 2
		if len(data) < off+sl {
			return nil, 0, fmt.Errorf("string list: too short for entry %d payload", i)
		}
		out = append(out, string(data[off:off+sl]))
		off += sl
	}
	return out, off, nil
}

// EncodeActivateResult packs the four fields of a profile activation
// response: the newly-active profile name plus the stopped/started/
// kept service lists. All four use the length-prefixed string(s)
// scheme so the client can decode in one pass.
func EncodeActivateResult(active string, stopped, started, kept []string) []byte {
	var buf []byte
	buf = append(buf, EncodeServiceName(active)...)
	buf = append(buf, EncodeStringList(stopped)...)
	buf = append(buf, EncodeStringList(started)...)
	buf = append(buf, EncodeStringList(kept)...)
	return buf
}

// DecodeActivateResult reverses EncodeActivateResult.
func DecodeActivateResult(data []byte) (active string, stopped, started, kept []string, err error) {
	active, n, err := DecodeServiceName(data)
	if err != nil {
		return "", nil, nil, nil, err
	}
	data = data[n:]
	stopped, n, err = DecodeStringList(data)
	if err != nil {
		return "", nil, nil, nil, err
	}
	data = data[n:]
	started, n, err = DecodeStringList(data)
	if err != nil {
		return "", nil, nil, nil, err
	}
	data = data[n:]
	kept, _, err = DecodeStringList(data)
	if err != nil {
		return "", nil, nil, nil, err
	}
	return active, stopped, started, kept, nil
}

// BootTimePackets frames an encoded boot-time reply. One that fits a
// packet is the single RplyBootTime it always was. A larger one - a few
// thousand services - could not be sent at all (the write failed and
// the connection closed); it now goes as RplyBootTimePart packets with
// the last piece in the closing RplyBootTime, and a client joins the
// payloads before decoding (ReadBootTime). The encoding itself is
// unchanged, and a client that predates the parts gets an unexpected
// reply where it used to get a closed connection.
func BootTimePackets(payload []byte) []byte {
	var buf []byte
	for len(payload) > MaxPayloadSize {
		buf = appendPacket(buf, RplyBootTimePart, payload[:MaxPayloadSize])
		payload = payload[MaxPayloadSize:]
	}
	return appendPacket(buf, RplyBootTime, payload)
}

// maxBootTimeReply bounds what ReadBootTime joins: far above any real
// service count (65535 services, the format's own limit, with long names).
const maxBootTimeReply = 64 << 20

// ReadBootTime reads a boot-time reply, single or in parts, with read,
// which returns the next reply's type and payload.
func ReadBootTime(read func() (uint8, []byte, error)) (BootTimeInfo, error) {
	var joined []byte
	for {
		rply, payload, err := read()
		if err != nil {
			return BootTimeInfo{}, err
		}
		switch rply {
		case RplyBootTimePart:
			if len(joined)+len(payload) > maxBootTimeReply {
				return BootTimeInfo{}, fmt.Errorf("boot-time reply larger than %d bytes", maxBootTimeReply)
			}
			joined = append(joined, payload...)
		case RplyBootTime:
			if joined != nil {
				payload = append(joined, payload...)
			}
			return DecodeBootTime(payload)
		default:
			return BootTimeInfo{}, fmt.Errorf("unexpected reply: %s", ReplyWord(rply))
		}
	}
}
