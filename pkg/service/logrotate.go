package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/safepath"
	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/process"
	"golang.org/x/sys/unix"
)

// defaultReadBufferSize is the fallback read-chunk size used by
// readLoop when the operator did not configure log-read-buffer-size.
// Matches the historical hardcoded value; large enough to consume a
// typical burst of structured log lines in one Read() syscall.
const defaultReadBufferSize = 4096

// rotatorMaxLine bounds the line readLoop buffers when log-max-line-length
// is not set; a longer line goes out in pieces this size. Without it,
// output that never contains a newline grew the line buffer for as long
// as the service kept writing, all of it held in PID 1. The journal's own
// message cap, so a piece is never cut again on its way there.
const rotatorMaxLine = journal.MaxMessageLen

// LogRotator manages logfile writing with rotation, filtering, and post-rotate processing.
// Inspired by runit's svlogd but using dinit-compatible config keys.
type LogRotator struct {
	mu sync.Mutex

	// Config
	filePath  string
	filePerms os.FileMode
	fileUID   int
	fileGID   int
	maxSize   int64         // rotate when file exceeds this size (0 = no size limit)
	maxFiles  int           // keep at most this many rotated files (0 = unlimited)
	minFiles  int           // svlogd Nmin: drain rotated files down to this count on ENOSPC (0 = disabled)
	rotateInt time.Duration // rotate at this interval (0 = no time rotation)
	processor []string      // command to run on rotated file
	includes  []*regexp.Regexp
	excludes  []*regexp.Regexp

	// run-as, working-dir and environment for processor; nil = slinit's own
	prepareProc func(context.Context, *exec.Cmd) error

	// s6-log-style regex selection chain. Each entry carries a
	// polarity (+ = include, - = exclude) and a compiled regex.
	// Evaluated left-to-right per line; the LAST-MATCHED verdict
	// wins. Empty chain (or `matchAny=false`) → include the line.
	// Mutually exclusive with includes/excludes above (loader
	// enforces the invariant).
	selectChain []selectEntry

	// Rate limiter (token bucket). rateInterval==0 means disabled.
	rateInterval     time.Duration
	rateBurst        int
	rateTokens       float64          // current available tokens
	rateLastRefill   time.Time        // last time we refilled the bucket
	rateDropped      uint64           // lines dropped and not yet reported
	rateDropReported bool             // a run of drops is under way: its "hit" notice is out
	rateReportAt     time.Time        // when the run's last notice was logged
	rateMu           sync.Mutex       // guards the notice state above; never held across I/O, so Close may take it
	rateNow          func() time.Time // the clock; nil is time.Now (tests set one)

	// Severity filter. levelMax == -1 means disabled. 0..7 follow
	// syslog levels: 0=emerg (most severe) .. 7=debug (least).
	levelMax int

	// svlogd -r / -R sanitization. When sanitizeChar != 0, control
	// bytes (< 0x20, plus 0x7F) other than LF are replaced with
	// sanitizeChar. sanitizeExtra[b] flags additional bytes to
	// replace — populated from the log-sanitize-extra config.
	sanitizeChar  byte
	sanitizeExtra [256]bool

	// svlogd -l: max line length in bytes. 0 disables. When active,
	// content longer than maxLineLen is truncated to maxLineLen bytes
	// then marked with '+' before the newline. A no-newline overflow
	// also flips readLoop into discard-until-'\n' mode so unbounded
	// input can't balloon lineBuf.
	maxLineLen int

	// svlogd -t/-tt/-ttt: timestamp mode prepended to every line.
	// "" = disabled. Others: "tai64n", "human", "iso8601".
	tsMode string
	// svlogd log/config p<prefix>: static per-line prefix, emitted
	// after the timestamp (if any). Includes the trailing space.
	linePrefix []byte

	// svlogd -b: bytes per pipe Read() call in readLoop. 0 means
	// "use the built-in default" (defaultReadBufferSize).
	readBufSize int

	// svlogd u/U: UDP syslog forwarder. nil = disabled. When set,
	// every line that survives the filter chain is also emitted as
	// a syslog packet; failures on the UDP send do not backpressure
	// the local write path.
	forwarder *SyslogForwarder

	// sink is an additional destination every accepted line is copied
	// to, alongside the file. It exists so `logfile` and
	// `output-logger` can both be honoured: the service writes to this
	// rotator, and the rotator feeds the logger command's stdin. Nil
	// when no second destination is configured.
	sink io.Writer

	// s6-log-style priority alert channel. alertFilePath="" disables.
	// When enabled, lines with syslog priority <= alertLevel are ALSO
	// written to the alert file. Opened lazily on first matching line;
	// close is handled in readLoop's defer alongside the main file.
	alertFilePath string
	alertLevel    int
	alertFile     *os.File
	// alertOpenFailed and fileOpenFailed: the last open of the alert
	// file, or of the log file, failed and was reported. Every line
	// tries again, so a path that is usable once more (a descriptor
	// came free, a filesystem was remounted) is used; only the first
	// failure in a row is logged, or the daemon log got one per line.
	alertOpenFailed bool
	fileOpenFailed  bool
	// The same for writes to them.
	alertWrites, fileWrites writeState

	// openFiles holds the log-file and alert-file as last opened, for
	// Close to read without mu: a reader blocked writing to a FIFO
	// whose reader stopped reading holds mu (see Close).
	openFiles [2]atomic.Pointer[os.File]

	// See logturn.go. turn is set before StartReader.
	turn    logTurn
	phase   atomic.Int32
	quit    chan struct{} // closed when phase becomes rotatorDropped
	retired atomic.Bool
	cutAt   atomic.Pointer[time.Time] // write deadline of openFiles, once retired

	// State
	file           *os.File
	currentSize    int64
	lastRotate     time.Time
	rotateRetryAt  time.Time // no size rotation before it: the last rename failed
	rotateTimer    *time.Timer
	enospcReported bool // one-shot: we already logged the ENOSPC drain event
	pipeR          *os.File
	pipeW          *os.File
	doneCh         chan struct{}
	running        bool
	serviceName    string
	getPID         func() int
	logger         interface {
		Info(string, ...interface{})
		Error(string, ...interface{})
	}

	// journalPID/journalFields cache getPID's last value as the
	// SLINIT_TARGET_PID field of journal line events, shared by the
	// events (see emitJournalLogLineFields). Under mu.
	journalPID    int
	journalFields map[string]string

	// Journal metadata (syslog-identifier, syslog-level,
	// syslog-level-prefix, log-extra-fields). defaultLevel is the level
	// of a line that names none (6, info, unless syslog-level).
	syslogIdent   string
	defaultLevel  int
	noLevelPrefix bool
	extraFields   map[string]string

	// Batched writes, used by readLoop for the lines of one read chunk
	// (processLine called from anywhere else writes each line at once).
	// batching is the reader goroutine's own. pend holds the bytes of
	// accepted lines not yet written to file, pendEnds where each line
	// ends in it; both under mu, and only ever for a regular file
	// (fileRegular, under mu), whose O_APPEND writes do not split.
	// Whoever takes mu to look at the file writes them first
	// (flushPendLocked), so file, rotation and size tracking see what
	// per-line writes left. journalQ holds the lines' journal events,
	// sent after their file write, by the reader only.
	batching    bool
	fileRegular bool
	pend        []byte
	pendEnds    []int
	journalQ    []journalLine
	journalBuf  []byte
	// hurry tells the reader that that of the next run waits for it.
	hurry journal.Hurry

	// writeFile writes to the log file; nil is (*os.File).Write. Tests
	// set it to inject short writes and ENOSPC.
	writeFile func(*os.File, []byte) (int, error)
}

// journalLine is one line event in LogRotator.journalQ; its message is
// journalBuf[off:end].
type journalLine struct {
	level    int
	fields   map[string]string
	off, end int
}

// Bounds on what one batch holds before it is written out: a read
// chunk can be up to 1MB and its lines' decoration makes it larger.
const (
	rotatorBatchBytes = 64 << 10
	rotatorBatchLines = 1024
)

// LogRotatorConfig holds configuration for a LogRotator.
type LogRotatorConfig struct {
	FilePath   string
	FilePerms  os.FileMode
	FileUID    int
	FileGID    int
	MaxSize    int64
	MaxFiles   int
	MinFiles   int // svlogd Nmin: floor for ENOSPC drain (0 = disabled)
	RotateTime time.Duration
	Processor  []string
	Includes   []string
	Excludes   []string
	// Select is the s6-log-style chain (see LogRotator.selectChain).
	// Each token is `+regex` or `-regex`; `+*`/`-*` are match-all
	// shortcuts. Must be empty if Includes/Excludes are set.
	Select      []string
	ServiceName string
	// GetPID returns the current PID of the service whose stdout this
	// rotator captures. Called once per emitted journal event so
	// short-format renderers can display the actual producer PID in
	// `unit[PID]:` (defaulting to _PID = the emitter, i.e. slinit
	// itself, was misleading — every event looked like it came from
	// PID 1). Nil callback (or PID<=0) → SLINIT_TARGET_PID field
	// simply not stashed and the renderer falls back to _PID.
	GetPID func() int
	// Rate limit: drop lines exceeding RateBurst per RateInterval.
	// Both must be > 0 for the limiter to engage.
	RateInterval time.Duration
	RateBurst    int
	// Severity filter: 0..7 (syslog), -1 to disable.
	LogLevelMax int
	// Journal metadata; see LogRotator.syslogIdent. DefaultLevel < 0
	// is info.
	SyslogIdent   string
	DefaultLevel  int
	NoLevelPrefix bool
	ExtraFields   map[string]string
	// svlogd -r: replacement byte for control chars (0 = disabled).
	SanitizeChar byte
	// svlogd -R: bytes to additionally sanitize (each becomes SanitizeChar).
	// If SanitizeExtra is non-empty and SanitizeChar is 0, the default
	// replacement '_' is used.
	SanitizeExtra []byte
	// svlogd -l: hard cap on line length in bytes (0 = disabled).
	MaxLineLength int
	// svlogd -t/-tt/-ttt: line timestamp mode. Accepts "tai64n",
	// "human", "iso8601", or "" (disabled).
	TimestampMode string
	// svlogd log/config p<prefix>: static per-line prefix. Emitted
	// after any timestamp and before the line content. A trailing
	// space is added automatically at load time if omitted.
	LinePrefix string
	// svlogd -b: bytes per pipe Read() call. 0 selects the built-in
	// 4096-byte default; the parser bounds explicit values to
	// [512..1MB] before they reach us.
	ReadBufferSize int

	// svlogd u/U: attach a UDP syslog forwarder. LogRotator takes
	// ownership: the connection is closed when the rotator closes.
	// nil = disabled.
	Forwarder *SyslogForwarder

	// Sink receives a copy of every accepted line, after filtering and
	// rate limiting, in addition to the file. Used for an
	// `output-logger` command running beside a `logfile`.
	Sink io.Writer

	// s6-log-style priority alert channel. When AlertFilePath is non-
	// empty, every line whose syslog priority is <= AlertLevel is
	// ALSO written to AlertFilePath (in addition to the main sink).
	// Independent of LogLevelMax: alert routing happens even when the
	// main sink drops the line. -1 disables. AlertFilePath inherits
	// the main file's perms/uid/gid — no separate knob in MVP.
	AlertFilePath string
	AlertLevel    int

	Logger interface {
		Info(string, ...interface{})
		Error(string, ...interface{})
	}

	// PrepareProcessor gives the log-processor command the service's
	// run-as, working directory and environment (prepareHookCmd); it ran
	// as root. With an error, do not run it. Nil
	// leaves the command as slinit's own.
	PrepareProcessor func(context.Context, *exec.Cmd) error
}

// NewLogRotator creates a new LogRotator with the given configuration.
func NewLogRotator(cfg LogRotatorConfig) (*LogRotator, error) {
	lr := &LogRotator{
		filePath:     cfg.FilePath,
		filePerms:    cfg.FilePerms,
		fileUID:      cfg.FileUID,
		fileGID:      cfg.FileGID,
		maxSize:      cfg.MaxSize,
		maxFiles:     cfg.MaxFiles,
		minFiles:     cfg.MinFiles,
		rotateInt:    cfg.RotateTime,
		processor:    cfg.Processor,
		prepareProc:  cfg.PrepareProcessor,
		serviceName:  cfg.ServiceName,
		getPID:       cfg.GetPID,
		logger:       cfg.Logger,
		quit:         make(chan struct{}),
		lastRotate:   time.Now(),
		rateInterval: cfg.RateInterval,
		rateBurst:    cfg.RateBurst,
		levelMax:     cfg.LogLevelMax,
		syslogIdent:  cfg.SyslogIdent,
		defaultLevel: 6,
		extraFields:  cfg.ExtraFields,
	}
	lr.noLevelPrefix = cfg.NoLevelPrefix
	if cfg.DefaultLevel >= 0 && cfg.DefaultLevel <= 7 {
		lr.defaultLevel = cfg.DefaultLevel
	}
	// Without a pid the line fields are the extra fields alone.
	lr.journalFields = lr.lineFields("")
	if cfg.RateInterval > 0 && cfg.RateBurst > 0 {
		lr.rateTokens = float64(cfg.RateBurst)
		lr.rateLastRefill = time.Now()
	}
	if cfg.SanitizeChar != 0 || len(cfg.SanitizeExtra) > 0 {
		lr.sanitizeChar = cfg.SanitizeChar
		if lr.sanitizeChar == 0 {
			lr.sanitizeChar = '_'
		}
		for _, b := range cfg.SanitizeExtra {
			lr.sanitizeExtra[b] = true
		}
	}
	if cfg.MaxLineLength > 0 {
		lr.maxLineLen = cfg.MaxLineLength
	}
	if cfg.TimestampMode != "" {
		lr.tsMode = cfg.TimestampMode
	}
	if cfg.LinePrefix != "" {
		p := cfg.LinePrefix
		if !strings.HasSuffix(p, " ") {
			p += " "
		}
		lr.linePrefix = []byte(p)
	}
	if cfg.ReadBufferSize > 0 {
		lr.readBufSize = cfg.ReadBufferSize
	}
	if cfg.Forwarder != nil {
		lr.forwarder = cfg.Forwarder
	}
	lr.sink = cfg.Sink
	lr.alertFilePath = cfg.AlertFilePath
	if cfg.AlertLevel < 0 || cfg.AlertFilePath == "" {
		lr.alertLevel = -1
	} else {
		lr.alertLevel = cfg.AlertLevel
	}
	if lr.filePerms == 0 {
		lr.filePerms = 0600
	}

	if err := lr.compileFilters(cfg.Includes, cfg.Excludes, cfg.Select); err != nil {
		return nil, err
	}

	return lr, nil
}

// CheckLogFilters says what keeps the log-include, log-exclude and
// log-select patterns of a service from being used, or nil.
func CheckLogFilters(includes, excludes, sel []string) error {
	return new(LogRotator).compileFilters(includes, excludes, sel)
}

func (lr *LogRotator) compileFilters(includes, excludes, sel []string) error {
	// Compile include/exclude patterns
	for _, pat := range includes {
		re, err := regexp.Compile(pat)
		if err != nil {
			return fmt.Errorf("invalid log-include pattern '%s': %w", pat, err)
		}
		lr.includes = append(lr.includes, re)
	}
	for _, pat := range excludes {
		re, err := regexp.Compile(pat)
		if err != nil {
			return fmt.Errorf("invalid log-exclude pattern '%s': %w", pat, err)
		}
		lr.excludes = append(lr.excludes, re)
	}
	// Compile the s6-log-style selection chain.
	for _, tok := range sel {
		if len(tok) < 2 || (tok[0] != '+' && tok[0] != '-') {
			return fmt.Errorf(
				"log-select token must start with '+' or '-': %q", tok)
		}
		pattern := tok[1:]
		// `+*` / `-*` are match-all shortcuts — Go's regexp uses `.*`
		// for that, but `*` alone is a syntax error. Special-case
		// so users don't have to remember two conventions.
		if pattern == "*" {
			pattern = ".*"
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return fmt.Errorf("invalid log-select regex %q: %w", tok, err)
		}
		lr.selectChain = append(lr.selectChain, selectEntry{
			include: tok[0] == '+',
			re:      re,
		})
	}
	return nil
}

// selectEntry is one link in the s6-log-style selection chain.
type selectEntry struct {
	include bool // true = "+regex" (include on match), false = "-regex" (exclude)
	re      *regexp.Regexp
}

// CreatePipe creates a pipe and returns the write end for the child process.
func (lr *LogRotator) CreatePipe() (*os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	lr.pipeR = r
	lr.pipeW = w
	return w, nil
}

// CloseWriteEnd closes the parent's copy of the write end after fork.
func (lr *LogRotator) CloseWriteEnd() {
	if lr.pipeW != nil {
		lr.pipeW.Close()
		lr.pipeW = nil
	}
}

// StartReader starts the goroutine that reads from the pipe and writes to the logfile.
func (lr *LogRotator) StartReader() {
	if lr.pipeR == nil {
		return
	}
	lr.mu.Lock()
	if lr.running {
		lr.mu.Unlock()
		return
	}
	lr.doneCh = make(chan struct{})
	lr.running = true
	pipeR := lr.pipeR
	doneCh := lr.doneCh
	lr.mu.Unlock()

	crashguard.Go2("service.StartReader/readLoop", lr.readInTurn, pipeR, doneCh)
}

// startRotateTimer starts the time-based rotation, if there is one.
func (lr *LogRotator) startRotateTimer() {
	if lr.rotateInt <= 0 {
		return
	}
	lr.mu.Lock()
	defer lr.mu.Unlock()
	lr.rotateTimer = crashguard.AfterFunc("service.StartReader timer", lr.rotateInt, func() {
		lr.mu.Lock()
		defer lr.mu.Unlock()
		lr.timedRotateLocked()
		if lr.rotateTimer != nil {
			lr.rotateTimer.Reset(lr.rotateInt)
		}
	})
}

// readLoop reads lines from pipeR, filters them, and writes to the logfile.
func (lr *LogRotator) readLoop(pipeR *os.File, doneCh chan struct{}) {
	defer func() {
		pipeR.Close()
		lr.mu.Lock()
		if lr.file != nil {
			lr.file.Close()
			lr.file = nil
		}
		if lr.alertFile != nil {
			lr.alertFile.Close()
			lr.alertFile = nil
		}
		if lr.rotateTimer != nil {
			lr.rotateTimer.Stop()
			lr.rotateTimer = nil
		}
		lr.running = false
		// Close, which sets it to nil, does not wait once running is false.
		fwd := lr.forwarder
		lr.mu.Unlock()
		// Nothing is left to send. Kept for the next start's Close, the
		// UDP socket of a stopped service stayed open.
		fwd.Close()
		if lr.retired.Load() {
			lr.rateFlush()
		}
		close(doneCh)
	}()

	bufSize := lr.readBufSize
	if bufSize <= 0 {
		bufSize = defaultReadBufferSize
	}
	buf := make([]byte, bufSize)
	var lineBuf []byte
	// A sink and a forwarder get each line as it is processed; keep
	// the file writes in step with them by not batching at all.
	lr.batching = lr.sink == nil && lr.forwarder == nil
	// discarding == true means we already emitted a truncated line
	// for the current input line and are now dropping bytes until we
	// see the terminating '\n'. Guards against a runaway producer
	// ballooning lineBuf beyond maxLineLen.
	discarding := false
	var src io.Reader = pipeR

	for {
		n, err := src.Read(buf)
		if n > 0 {
			data := buf[:n]
			for len(data) > 0 {
				if discarding {
					idx := bytes.IndexByte(data, '\n')
					if idx < 0 {
						data = nil // whole chunk was mid-overflow
						continue
					}
					// Newline found — recover and move on.
					discarding = false
					data = data[idx+1:]
					continue
				}

				idx := bytes.IndexByte(data, '\n')
				if lr.maxLineLen <= 0 {
					// No log-max-line-length: pass an over-long line
					// on in pieces of rotatorMaxLine bytes, as
					// readLines does, rather than buffering it whole.
					end := len(data)
					if idx >= 0 {
						end = idx
					}
					if room := rotatorMaxLine - len(lineBuf); end > room {
						lineBuf = append(lineBuf, data[:room]...)
						lr.processLine(lineBuf)
						lineBuf = lineBuf[:0]
						data = data[room:]
						continue
					}
				}
				if idx >= 0 {
					lineBuf = append(lineBuf, data[:idx+1]...)
					lr.processLine(lr.capLine(lineBuf))
					lineBuf = lineBuf[:0]
					data = data[idx+1:]
					continue
				}

				// No newline in this chunk — append and check overflow.
				lineBuf = append(lineBuf, data...)
				data = nil
				if lr.maxLineLen > 0 && len(lineBuf) > lr.maxLineLen {
					lr.processLine(lr.capLine(lineBuf))
					lineBuf = lineBuf[:0]
					discarding = true
				}
			}
			lr.flushBatch()
		}
		if err != nil {
			if src == pipeR && errors.Is(err, os.ErrDeadlineExceeded) {
				src = buffered(pipeR) // retired
				continue
			}
			// Flush remaining partial line (unless we're in discard mode
			// and the producer died without ever emitting '\n').
			if !discarding && len(lineBuf) > 0 {
				lr.processLine(lr.capLine(lineBuf))
				lr.flushBatch()
			}
			return
		}
	}
}

// capLine implements the svlogd -l truncation semantic. Lines whose
// content (not counting the trailing '\n') is <= maxLineLen are
// returned unchanged. Longer lines are truncated to the first
// maxLineLen bytes and marked with a '+' before the newline so the
// operator can tell at a glance the line was clipped. When called
// during a mid-line overflow (no trailing '\n' in the buffer yet) we
// still emit a well-formed line with '+\n' at the end.
func (lr *LogRotator) capLine(line []byte) []byte {
	if lr.maxLineLen <= 0 {
		return line
	}
	hasNL := len(line) > 0 && line[len(line)-1] == '\n'
	content := line
	if hasNL {
		content = line[:len(line)-1]
	}
	if len(content) <= lr.maxLineLen {
		return line
	}
	out := make([]byte, 0, lr.maxLineLen+2)
	out = append(out, content[:lr.maxLineLen]...)
	out = append(out, '+', '\n')
	return out
}

// processLine filters and writes a single line to the logfile.
// Uses regexp.Match on raw bytes to avoid string conversion allocations.
func (lr *LogRotator) processLine(line []byte) {
	if len(line) == 0 {
		return
	}

	// Trim trailing newline for matching (without allocation)
	matchLine := line
	if matchLine[len(matchLine)-1] == '\n' {
		matchLine = matchLine[:len(matchLine)-1]
	}

	// s6-log-style selection chain (evaluated left-to-right; the
	// LAST-MATCHED verdict wins). Include as default when no chain
	// entry matches. Chain mode is mutually exclusive with the
	// include/exclude pair — the loader enforces that at load time.
	if len(lr.selectChain) > 0 {
		include := true
		for _, e := range lr.selectChain {
			if e.re.Match(matchLine) {
				include = e.include
			}
		}
		if !include {
			return
		}
	} else {
		// Apply include filters (if any, line must match at least one)
		if len(lr.includes) > 0 {
			matched := false
			for _, re := range lr.includes {
				if re.Match(matchLine) {
					matched = true
					break
				}
			}
			if !matched {
				return
			}
		}

		// Apply exclude filters (if any match, skip the line)
		for _, re := range lr.excludes {
			if re.Match(matchLine) {
				return
			}
		}
	}

	// Compute the syslog priority once when either the main level
	// gate or the alert channel needs it. Extraction cost is a handful
	// of byte comparisons; doing it once keeps the two decisions
	// consistent (both read the same prefix on the same line) even if
	// the alert channel later grows more knobs.
	lineLevel := lr.defaultLevel
	if lr.levelMax >= 0 || lr.alertLevel >= 0 {
		lineLevel = lr.levelOf(matchLine)
	}

	// Rate limiter (token bucket). When the bucket is empty the line
	// is dropped and a single "rate limit hit" notice is emitted.
	// Deliberately BEFORE the alert-channel write and the levelMax
	// gate: the rate limit protects both sinks, otherwise a runaway
	// service could still swamp the alert file while its main log is
	// dropped. Also matches the systemd-style rate-limit contract
	// (rate limit is a shared quota, not a per-sink quota).
	if lr.rateInterval > 0 && lr.rateBurst > 0 && !lr.rateAllow() {
		return
	}

	// svlogd -r/-R: replace unwanted bytes before the write. We mutate
	// `line` in place — readLoop hands us a slice from its own buffer
	// that is discarded after this call, so the mutation is not visible
	// elsewhere and no copy is needed.
	if lr.sanitizeChar != 0 {
		lr.sanitizeInPlace(line)
	}

	// svlogd -t/-tt/-ttt + p<prefix>: assemble the outbound record as
	// [timestamp] [prefix] content. We only allocate when at least one
	// of the two is configured; the plain-line hot path stays zero-copy.
	out := line
	if lr.tsMode != "" || len(lr.linePrefix) > 0 {
		out = lr.decorateLine(line)
	}

	// The journal emit runs after mu is released (defers run last-in
	// first-out): it is a socket send, and it held up rotation and
	// every other user of mu for each line. Only this rotator's reader
	// goroutine calls processLine, so its lines still reach the journal
	// in the order they reach the file.
	emitLine := false
	var emitLevel int
	var emitFields map[string]string
	journalMsg := matchLine
	defer func() {
		if !emitLine {
			return
		}
		if !lr.batching {
			emitJournalLogLineIdent(lr.serviceName, lr.syslogIdent, emitLevel, journalMsg, emitFields, &lr.hurry)
			return
		}
		off := len(lr.journalBuf)
		lr.journalBuf = append(lr.journalBuf, journalMsg...)
		lr.journalQ = append(lr.journalQ, journalLine{emitLevel, emitFields, off, len(lr.journalBuf)})
		if len(lr.journalQ) >= rotatorBatchLines || len(lr.journalBuf) >= rotatorBatchBytes {
			lr.flushBatch()
		}
	}()

	lr.mu.Lock()
	defer lr.mu.Unlock()

	// Alert channel: mirror high-severity lines to the alert file
	// BEFORE the levelMax gate — routing there is independent of what
	// the main sink decides. Failures don't affect the main write.
	if lr.alertLevel >= 0 && lineLevel <= lr.alertLevel {
		lr.flushPendLocked()
		lr.writeAlertLocked(out)
	}

	// Severity gate for the MAIN sink: drop lines with a syslog
	// priority above the configured maximum. The alert write above is
	// unaffected — that's the point of routing critical events to a
	// separate channel even when the main log is quieted down.
	if lr.levelMax >= 0 && lineLevel > lr.levelMax {
		return
	}

	// Open file if needed. A rotator with no path is journal-only
	// (log-type = journal): no file to open, and the write below is
	// skipped once the line is forwarded and queued for the journal.
	// One whose file cannot be opened (a full or read-only filesystem,
	// no free descriptor) still goes to the other destinations, as one
	// whose write fails does.
	if lr.file == nil && lr.filePath != "" {
		_ = lr.openFileLocked()
	}

	// Check size-based rotation. Pending lines count as written; if
	// this line would not fit, write them out first, as their size
	// was not added for any that failed.
	if lr.maxSize > 0 && lr.currentSize+lr.fileWrites.owed()+int64(len(lr.pend)+len(out)) > lr.maxSize &&
		!time.Now().Before(lr.rotateRetryAt) {
		lr.flushPendLocked()
		if lr.currentSize+lr.fileWrites.owed()+int64(len(out)) > lr.maxSize {
			lr.rotateLocked()
		}
	}

	// UDP syslog forward: fire-and-forget copy to the remote receiver.
	// Runs on the read goroutine — the send is non-blocking and any
	// UDP-level failure is coalesced into a periodic warning inside
	// the forwarder itself, so a downed remote never stalls the
	// local write. The first line of a destination named by host
	// waits here for its lookup, so the pipe holds the lines behind it.
	if lr.forwarder != nil {
		lr.forwarder.Send(out)
	}

	// Second destination, if any. Errors are deliberately dropped: the
	// sink is a pipe to a logger command, that command is supervised
	// and restarted elsewhere (loggersupervise.go). The write blocks
	// while the logger is behind, so a slow logger gets every line and
	// a stopped one holds up this reader — the service's backpressure,
	// as on 4.0.2. A restart stops the old logger before Close() so
	// that a blocked write fails with EPIPE instead of holding queueMu.
	if lr.sink != nil {
		_, _ = lr.sink.Write(out)
	}

	// Journal emit — mirror the accepted line into the structured
	// event bus. Fires alongside file/UDP writes so slinit-journalctl
	// sees the same lines as `tail -f` on the logfile. Uses
	// TransportStdout since this is captured service output (as
	// opposed to state transitions from record.go, which use
	// TransportDriver). Ensure `lineLevel` reflects the real syslog
	// level even when neither levelMax nor alertLevel triggered the
	// earlier extraction — journal callers care about priority.
	if len(matchLine) > 0 {
		if lr.levelMax < 0 && lr.alertLevel < 0 {
			lineLevel = lr.levelOf(matchLine)
		}
		pid := 0
		if lr.getPID != nil {
			pid = lr.getPID()
		}
		if lr.retired.Load() { // looked at after getPID, which may be the next run's
			pid = lr.journalPID
		}
		if pid != lr.journalPID {
			pidStr := ""
			if pid > 0 {
				pidStr = strconv.Itoa(pid)
			}
			lr.journalPID, lr.journalFields = pid, lr.lineFields(pidStr)
		}
		// The "<N>" a line's level came from is not part of its text in
		// the journal, as systemd strips it (SyslogLevelPrefix=yes).
		if !lr.noLevelPrefix {
			if n := levelPrefixLen(matchLine); n > 0 {
				journalMsg = matchLine[n:]
			}
		}
		// A program that logs to stderr as to a terminal (sshd -e) ends
		// its lines in "\r\n". The file keeps the bytes as written; the
		// journal message does not carry the "\r", which every reader
		// then showed as "\x0d" at the end of the line.
		journalMsg = bytes.TrimRight(journalMsg, "\r")
		emitLine, emitLevel, emitFields = true, lineLevel, lr.journalFields
	}

	if lr.file == nil {
		return // no logfile, or not opened
	}
	if lr.batching && lr.fileRegular {
		lr.pend = append(lr.pend, out...)
		lr.pendEnds = append(lr.pendEnds, len(lr.pend))
		if len(lr.pend) >= rotatorBatchBytes {
			lr.flushPendLocked()
		}
		return
	}
	lr.writeLineLocked(out)
}

// flushBatch writes the pending lines to file and sends their journal
// events. Reader goroutine only, without mu.
func (lr *LogRotator) flushBatch() {
	lr.mu.Lock()
	lr.flushPendLocked()
	lr.mu.Unlock()
	for _, e := range lr.journalQ {
		emitJournalLogLineIdent(lr.serviceName, lr.syslogIdent, e.level, lr.journalBuf[e.off:e.end], e.fields, &lr.hurry)
	}
	lr.journalQ = lr.journalQ[:0]
	lr.journalBuf = lr.journalBuf[:0]
}

// flushPendLocked writes the pending lines with one write. If that
// fails, each line's outcome is what its own write would have had: the
// lines the write covered succeeded, the one it stopped in (or at the
// start of) failed with its error, and each line after it is written on its own. Must be
// called with mu held.
func (lr *LogRotator) flushPendLocked() {
	if len(lr.pend) == 0 {
		return
	}
	pend, ends := lr.pend, lr.pendEnds
	lr.pend, lr.pendEnds = pend[:0], ends[:0]
	n, err := lr.fileWrite(pend)
	if err == nil {
		return
	}
	start := 0
	for _, end := range ends {
		line := pend[start:end]
		switch {
		case end <= n:
			lr.fileWrites.failed = false
		case start <= n: // the line whose write the error came from
			lr.writeFailedLocked(line, n-start, err)
		default:
			lr.writeLineLocked(line)
		}
		start = end
	}
}

// writeState is what the writes of lines to a file have come to.
type writeState struct {
	failed bool // the last one failed, and that was logged
	torn   bool // the file ends in part of a line
}

// owed is how much the next write adds to the file before its lines.
func (st *writeState) owed() int64 {
	if st.torn {
		return 1
	}
	return 0
}

// write writes b, whole lines, with w, and returns how much of b it wrote
// and how much the file grew. A full filesystem takes part of a line: what
// follows starts a line of its own.
func (st *writeState) write(w func([]byte) (int, error), b []byte) (n, grown int, err error) {
	if st.torn {
		if n, err := w([]byte{'\n'}); err != nil {
			return 0, n, err
		}
		st.torn, grown = false, 1
	}
	n, err = w(b)
	if err != nil && n > 0 && b[n-1] != '\n' {
		st.torn = true
	}
	return n, grown + n, err
}

// fileWrite writes whole lines to the log file. Must be called with mu
// held.
func (lr *LogRotator) fileWrite(b []byte) (int, error) {
	n, grown, err := lr.fileWrites.write(lr.rawFileWrite, b)
	lr.currentSize += int64(grown)
	if err == nil {
		lr.fileWrites.failed = false
	}
	return n, err
}

func (lr *LogRotator) rawFileWrite(b []byte) (int, error) {
	if lr.writeFile != nil {
		return lr.writeFile(lr.file, b)
	}
	return lr.file.Write(b)
}

// writeLineLocked writes one line to the log file. Must be called with
// mu held.
func (lr *LogRotator) writeLineLocked(out []byte) {
	if n, err := lr.fileWrite(out); err != nil {
		lr.writeFailedLocked(out, n, err)
	}
}

// writeFailedLocked handles a line whose write failed with err after the
// file got done bytes of it. Must be called with mu held.
func (lr *LogRotator) writeFailedLocked(line []byte, done int, err error) {
	// svlogd Nmin analogue: if the filesystem is full, or the files'
	// owner is over quota, and we have rotated files we can sacrifice,
	// drain oldest ones down to minFiles and retry the write once. Better a shorter log history
	// than a lost stream of live events. We deliberately do NOT loop
	// on retries — a persistent ENOSPC after the drain means the
	// current-file writes themselves are the problem (large lines,
	// tiny partition), which retry cannot fix.
	if lr.minFiles > 0 && (errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)) &&
		lr.freeSpaceLocked() {
		torn := lr.fileWrites.torn
		if done > 0 {
			lr.fileWrites.torn = false // the rest of the line goes after its start
		} // else the part the file ends in is an earlier line's
		n, err2 := lr.fileWrite(line[done:])
		if err2 == nil {
			return
		}
		if n == 0 && done > 0 {
			lr.fileWrites.torn = torn
		}
		err = err2
	}
	if lr.file == nil {
		return // not open, and that was logged
	}
	if !lr.fileWrites.failed && lr.logger != nil {
		lr.logger.Error(
			"Service '%s': logfile write failed (%s): %v; lines are lost to it until it can be written",
			lr.serviceName, lr.filePath, err)
	}
	lr.fileWrites.failed = true
}

// decorateLine returns a new buffer of the form:
//
//	[timestamp ][prefix ]content\n
//
// with the trailing '\n' preserved when line already had one. The
// helper is only called when at least one of tsMode / linePrefix is
// configured, so it's fine to allocate a fresh slice each call.
func (lr *LogRotator) decorateLine(line []byte) []byte {
	hasNL := len(line) > 0 && line[len(line)-1] == '\n'
	content := line
	if hasNL {
		content = line[:len(line)-1]
	}

	ts := lr.formatTimestamp()
	// Reserve upper bound; ts + space + prefix + content + \n.
	out := make([]byte, 0, len(ts)+len(lr.linePrefix)+len(content)+2)
	if len(ts) > 0 {
		out = append(out, ts...)
		out = append(out, ' ')
	}
	if len(lr.linePrefix) > 0 {
		out = append(out, lr.linePrefix...)
	}
	out = append(out, content...)
	out = append(out, '\n')
	return out
}

// formatTimestamp returns the mode-appropriate timestamp bytes, or a
// nil/empty slice when timestamping is off. The three modes mirror
// svlogd -t / -tt / -ttt: an external tai64n-format token; a
// human-readable UTC form; and a strict ISO 8601 UTC form.
func (lr *LogRotator) formatTimestamp() []byte {
	now := time.Now().UTC()
	switch lr.tsMode {
	case "tai64n":
		// tai64n bytes: '@' + 16 hex digits (seconds w/ TAI epoch
		// offset 2^62 + 10 leap seconds), then 8 hex digits of nanos.
		// The leap-second table is baked into the offset constant so
		// the result matches daemontools' tai64n for a monotonic UTC
		// read on modern kernels — good enough for log stitching, not
		// suitable for high-precision timekeeping research.
		const tai64nEpoch = uint64(0x4000000000000000) + 10
		secs := tai64nEpoch + uint64(now.Unix())
		nanos := uint32(now.Nanosecond())
		buf := make([]byte, 0, 1+16+8)
		buf = append(buf, '@')
		buf = fmt.Appendf(buf, "%016x%08x", secs, nanos)
		return buf
	case "human":
		// YYYY-MM-DD_HH:MM:SS.µs — svlogd -tt style.
		return []byte(now.Format("2006-01-02_15:04:05.000000"))
	case "iso8601":
		// YYYY-MM-DDTHH:MM:SS.µsZ — sortable, strict-parse friendly.
		return []byte(now.Format("2006-01-02T15:04:05.000000Z"))
	}
	return nil
}

// sanitizeInPlace replaces control bytes (< 0x20, plus 0x7F DEL) and
// bytes flagged in sanitizeExtra with sanitizeChar. LF (0x0A) is always
// preserved so the log stays line-oriented; TAB (0x09) is preserved
// because operators expect indentation to survive (svlogd itself
// treats \t as a control char, but that trips up too many log formats
// so we diverge here — see log-sanitize-extra to add \t back).
func (lr *LogRotator) sanitizeInPlace(buf []byte) {
	for i, b := range buf {
		if b == '\n' || b == '\t' {
			continue
		}
		if b < 0x20 || b == 0x7F || lr.sanitizeExtra[b] {
			buf[i] = lr.sanitizeChar
		}
	}
}

// writeAlertLocked writes a decorated line to the s6-log-style priority
// alert channel, opening the file lazily on first use. An open that
// fails is logged once until one succeeds (alertOpenFailed) and never
// propagates to the main sink — the alert file is a best-effort
// secondary output, not a hard dependency of the log pipeline. Must
// be called with lr.mu held.
func (lr *LogRotator) writeAlertLocked(out []byte) {
	if lr.alertFilePath == "" {
		return
	}
	if lr.alertFile == nil {
		f, err := openSafeFile(lr.alertFilePath,
			unix.O_WRONLY|unix.O_CREAT|unix.O_APPEND|unix.O_NONBLOCK, lr.filePerms)
		if err != nil {
			if !lr.alertOpenFailed && lr.logger != nil {
				lr.logger.Error(
					"Service '%s': alert-file open failed (%s): %v; its lines are lost until it can be opened",
					lr.serviceName, lr.alertFilePath, err)
			}
			lr.alertOpenFailed = true
			return
		}
		lr.alertOpenFailed = false
		// Match the main sink's ownership policy so operators can
		// downgrade permissions on the file without slinit racing to
		// re-chown it back on every rotation.
		if lr.fileUID >= 0 || lr.fileGID >= 0 {
			_ = f.Chown(lr.fileUID, lr.fileGID)
		}
		lr.alertFile = f
		lr.opened(1, f)
	}
	// Each line is tried, so the channel works again as soon as the file
	// can be written; a line in the daemon log for each that could not
	// be would fill what room is left there.
	_, _, err := lr.alertWrites.write(lr.alertFile.Write, out)
	if err != nil && !lr.alertWrites.failed && lr.logger != nil {
		lr.logger.Error(
			"Service '%s': alert-file write failed: %v; its lines are lost until it can be written",
			lr.serviceName, err)
	}
	lr.alertWrites.failed = err != nil
}

// openFileLocked opens the logfile for appending. Must be called with mu held.
//
// O_NOFOLLOW prevents an attacker (or a buggy service writing to a shared
// /var/log path) from replacing the logfile with a symlink to /etc/passwd
// or similar — slinit runs as root so a followed symlink would be an
// arbitrary write primitive. fchown on the open fd (instead of path-based
// os.Chown) closes the same TOCTOU window for the chown step.
//
// O_NONBLOCK: a FIFO at the path with no reader fails with ENXIO instead
// of blocking the open with mu held, and with it the rotators of the runs
// that follow (logturn.go). The alert file is opened the same way.
func (lr *LogRotator) openFileLocked() error {
	f, err := openSafeFile(lr.filePath, unix.O_WRONLY|unix.O_CREAT|unix.O_APPEND|unix.O_NONBLOCK, lr.filePerms)
	if err != nil {
		if !lr.fileOpenFailed && lr.logger != nil {
			lr.logger.Error(
				"Service '%s': logfile open failed (%s): %v; lines are lost to it until it can be opened",
				lr.serviceName, lr.filePath, err)
		}
		lr.fileOpenFailed = true
		return err
	}
	lr.fileOpenFailed = false
	if lr.fileUID >= 0 || lr.fileGID >= 0 {
		_ = f.Chown(lr.fileUID, lr.fileGID)
	}
	// Get current file size
	info, err := f.Stat()
	if err == nil {
		lr.currentSize = info.Size()
		if lr.currentSize == 0 {
			lr.fileWrites.torn = false // a new file
		}
	}
	lr.fileRegular = err == nil && info.Mode().IsRegular()
	lr.file = f
	lr.opened(0, f)
	return nil
}

// timedRotateLocked is the time-triggered rotation: a file that
// got nothing since it was opened is left alone. Renaming it would add an
// empty file to the rotated set and, with log-max-files, prune a real one
// to make room, so a quiet service lost its history one interval at a time.
func (lr *LogRotator) timedRotateLocked() {
	lr.flushPendLocked()
	if lr.file != nil && lr.currentSize == 0 {
		lr.lastRotate = time.Now()
		return
	}
	lr.rotateLocked()
}

// rotateRetryInterval is how long a logfile that could not be renamed
// grows past log-max-size before a size rotation is tried again.
const rotateRetryInterval = time.Minute

// rotateLocked rotates the logfile. Must be called with mu held.
func (lr *LogRotator) rotateLocked() {
	if lr.file == nil {
		return
	}
	lr.flushPendLocked()
	lr.file.Close()
	lr.file = nil
	lr.currentSize = 0
	lr.lastRotate = time.Now()
	// Fresh rotation cycle → arm the one-shot ENOSPC warning for the
	// next drain event, so an operator sees the disk-pressure signal
	// again if the newly-created file fills up.
	lr.enospcReported = false

	// Rename current to timestamped file. Nanosecond precision (matching
	// s6-log's tai64n scheme) so back-to-back rotations under a tight
	// max-size + high-throughput producer don't collide: rename(2) on
	// Linux atomically REPLACES the destination if it exists, so a
	// second-precision suffix would silently clobber the first rotated
	// file. Nanoseconds make same-tick collisions effectively impossible
	// under mutex serialization.
	rotatedName := fmt.Sprintf("%s.%s", lr.filePath, lr.lastRotate.Format("20060102-150405.000000000"))

	// Prune BEFORE the rename, down to maxFiles-1, so the rename brings
	// the count to exactly maxFiles. Pruning after the rename left a
	// window with maxFiles+1 rotated files on disk; under a fast
	// producer with a small max-size that window is open a large
	// fraction of the time and any external observer sees the limit
	// violated.
	if lr.maxFiles > 0 {
		lr.cleanOldFilesLocked(lr.maxFiles - 1)
	}

	if err := lr.renameRotatedLocked(rotatedName); err != nil {
		if lr.logger != nil {
			lr.logger.Error("Service '%s': logfile rotate rename failed: %v", lr.serviceName, err)
		}
		// Go on in the same file, past its size, and leave size rotation
		// alone for a while. Without the reopen the line that asked for
		// the rotation was lost, and so was every one after it: each
		// opened the file, found it too big and failed the rename again,
		// with an error in the daemon log.
		lr.rotateRetryAt = time.Now().Add(rotateRetryInterval)
		lr.openFileLocked()
		return
	}

	// Run log processor on rotated file
	if len(lr.processor) > 0 {
		crashguard.Go1("service.rotateLocked/runProcessor", lr.runProcessor, rotatedName)
	}

	// Reopen current logfile
	lr.openFileLocked()
}

// freeSpaceLocked implements svlogd's Nmin ENOSPC recovery. When the
// current write hits a full filesystem, we aggressively delete rotated
// files (oldest first) until only minFiles remain. Returns true if at
// least one file was removed, so the caller can meaningfully retry
// the write. A one-shot warning is emitted per drain event so the
// operator sees the disk-pressure signal in the daemon log without
// getting a flood of the same message on subsequent lines. Must be
// called with mu held.
func (lr *LogRotator) freeSpaceLocked() bool {
	dfd, base, entries, err := lr.openLogDir()
	if err != nil {
		return false
	}
	defer unix.Close(dfd)

	var rotated []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if isRotatedName(e.Name(), base) {
			rotated = append(rotated, e.Name())
		}
	}

	if len(rotated) <= lr.minFiles {
		// Nothing to reclaim — either no rotated files or already at
		// the floor. The caller will not retry; the write is lost.
		return false
	}

	// Oldest first (filenames start with a sortable timestamp).
	sort.Strings(rotated)
	toRemove := len(rotated) - lr.minFiles

	removed := 0
	for i := 0; i < toRemove; i++ {
		if err := unix.Unlinkat(dfd, rotated[i], 0); err == nil {
			removed++
		}
	}

	if removed > 0 && !lr.enospcReported && lr.logger != nil {
		lr.logger.Error(
			"Service '%s': ENOSPC on logfile; drained %d rotated file(s) toward minimum %d",
			lr.serviceName, removed, lr.minFiles)
		lr.enospcReported = true
	}
	return removed > 0
}

// isRotatedName reports whether name is a rotated copy of the logfile
// base: base, a dot and the "YYYYMMDD-HHMMSS" stamp rotateLocked appends
// (plus whatever a log processor adds after it). A bare "base." prefix
// also matched another service's logfile that merely starts with ours
// ("app" and "app.log"), and pruned it.
func isRotatedName(name, base string) bool {
	rest, ok := strings.CutPrefix(name, base+".")
	if !ok || len(rest) < 15 || rest[8] != '-' {
		return false
	}
	for i := 0; i < 15; i++ {
		if i != 8 && (rest[i] < '0' || rest[i] > '9') {
			return false
		}
	}
	return true
}

// cleanOldFilesLocked removes the oldest rotated files until at most
// keep remain. Must be called with mu held.
func (lr *LogRotator) cleanOldFilesLocked(keep int) {
	dfd, base, entries, err := lr.openLogDir()
	if err != nil {
		return
	}
	defer unix.Close(dfd)

	var rotated []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if isRotatedName(e.Name(), base) {
			rotated = append(rotated, e.Name())
		}
	}

	if len(rotated) <= keep {
		return
	}

	// Sort ascending (oldest first)
	sort.Strings(rotated)

	// Remove oldest files
	toRemove := len(rotated) - keep
	for i := 0; i < toRemove; i++ {
		unix.Unlinkat(dfd, rotated[i], 0)
	}
}

// openSafeFile is os.OpenFile for a path named in a service description,
// opened as openLogFile opens a log-file: through no symlink at the leaf
// and none a service's user could have planted on the way (safepath).
func openSafeFile(path string, flags int, perm os.FileMode) (*os.File, error) {
	fd, err := safepath.OpenFileFor(path, flags, uint32(perm.Perm()), pathSelf())
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

// openLogDir opens the log-file's directory as openSafeFile resolves it,
// for the rotation to rename and remove in by name (renameat, unlinkat):
// a service user who swaps a directory on the path for a symlink after
// the open does not have root rename or delete files in its target. It
// returns the descriptor, the log-file's base name and the directory's
// entries.
func (lr *LogRotator) openLogDir() (int, string, []os.DirEntry, error) {
	pfd, base, err := safepath.OpenParentFor(lr.filePath, pathSelf())
	if err != nil {
		return -1, "", nil, err
	}
	// The O_PATH descriptor serves the *at calls; reading the entries
	// needs one opened for reading, of the same directory.
	rfd, err := unix.Openat(pfd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		unix.Close(pfd)
		return -1, "", nil, err
	}
	d := os.NewFile(uintptr(rfd), filepath.Dir(lr.filePath))
	entries, err := d.ReadDir(-1)
	d.Close()
	if err != nil {
		unix.Close(pfd)
		return -1, "", nil, err
	}
	return pfd, base, entries, nil
}

// renameRotatedLocked renames the log-file to rotatedName (same
// directory) relative to the directory openLogDir resolves.
func (lr *LogRotator) renameRotatedLocked(rotatedName string) error {
	pfd, base, err := safepath.OpenParentFor(lr.filePath, pathSelf())
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	if err := unix.Renameat(pfd, base, pfd, filepath.Base(rotatedName)); err != nil {
		return &os.LinkError{Op: "rename", Old: lr.filePath, New: rotatedName, Err: err}
	}
	return nil
}

// runProcessor runs the log processor command on a rotated file.
func (lr *LogRotator) runProcessor(rotatedFile string) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	args := make([]string, len(lr.processor)-1, len(lr.processor))
	copy(args, lr.processor[1:])
	args = append(args, rotatedFile)

	cmd := exec.CommandContext(ctx, lr.processor[0], args...)
	if lr.prepareProc != nil {
		if err := lr.prepareProc(ctx, cmd); err != nil {
			if lr.logger != nil {
				lr.logger.Error("Service '%s': log-processor not run on %s: %v",
					lr.serviceName, rotatedFile, err)
			}
			return
		}
	}
	if lr.logger != nil {
		lr.logger.Info("Service '%s': running log-processor on %s", lr.serviceName, rotatedFile)
	}
	if err := process.RunAdhoc(cmd); err != nil {
		if lr.logger != nil {
			lr.logger.Error("Service '%s': log-processor failed: %v", lr.serviceName, err)
		}
	}
}

// Close stops the reader and cleans up resources. What the pipe still
// holds is lost, and the reader's write in progress is waited for: for the
// rotator of a run that has ended, use retire.
func (lr *LogRotator) Close() {
	lr.drop()
	lr.rateFlush()
	// The reader may be inside the forwarder's first-line lookup of a
	// host name, holding lr.mu; Close runs under queueMu on a restart
	// and must not wait for a resolver that does not answer.
	lr.forwarder.abortLookup()
	// The reader may also be blocked writing to the output-logger,
	// holding lr.mu: a logger that stopped reading (a wrapper's child
	// that survived it, or one that called setsid) keeps that write
	// waiting for good. Cut it off so the reader can finish; the line
	// is lost to the logger only — the logfile already has it.
	if d, ok := lr.sink.(interface{ SetWriteDeadline(time.Time) error }); ok {
		_ = d.SetWriteDeadline(time.Now())
	}
	// Likewise a log-file or alert-file that is a FIFO whose reader
	// stopped reading; the line is lost to it.
	for i := range lr.openFiles {
		if f := lr.openFiles[i].Load(); f != nil {
			_ = f.SetWriteDeadline(time.Now())
		}
	}
	if lr.pipeW != nil {
		lr.pipeW.Close()
		lr.pipeW = nil
	}
	if lr.pipeR != nil {
		lr.pipeR.Close()
		lr.pipeR = nil
	}
	lr.mu.Lock()
	running := lr.running
	doneCh := lr.doneCh
	lr.mu.Unlock()
	if doneCh != nil && running {
		<-doneCh
	}
	// The reader is done with the sink: close our write end, so the
	// output-logger sees EOF rather than only being killed.
	lr.closeSink()
	// Reader is drained; the UDP socket is exclusively ours to close.
	if lr.forwarder != nil {
		lr.forwarder.Close()
		lr.forwarder = nil
	}
}

// closeSink closes the write end of the output-logger's pipe. A line the
// reader still has for it is lost to the logger. Idempotent.
func (lr *LogRotator) closeSink() {
	if c, ok := lr.sink.(io.Closer); ok {
		_ = c.Close()
	}
}

// rateAllow takes a token for one line; false drops it. The log gets one
// "hit" notice when a run of drops begins and then at most one
// "suppressed N" summary per rateInterval while it goes on, counting
// every dropped line once: under a flood a token passes every
// interval/burst, and a notice for each would double the noise it
// guards against. The run ends at the first passing line a whole
// interval after its last notice, which also reports what is left.
func (lr *LogRotator) rateAllow() bool {
	ok := lr.tryConsumeRateToken()
	lr.rateMu.Lock()
	now := lr.clock()
	var notes []string
	switch {
	case !ok:
		lr.rateDropped++
		if !lr.rateDropReported {
			lr.rateDropReported, lr.rateReportAt = true, now
			notes = append(notes, fmt.Sprintf(
				"Service '%s': log-rate-limit hit (%d bursts/%s); dropping further lines",
				lr.serviceName, lr.rateBurst, lr.rateInterval))
		} else if now.Sub(lr.rateReportAt) >= lr.rateInterval {
			notes = append(notes, lr.rateSummaryLocked(now))
		}
	case lr.rateDropReported && now.Sub(lr.rateReportAt) >= lr.rateInterval:
		if lr.rateDropped > 0 {
			notes = append(notes, lr.rateSummaryLocked(now))
		}
		lr.rateDropReported = false
	}
	lr.rateMu.Unlock()
	if lr.logger != nil {
		for _, n := range notes {
			lr.logger.Info("%s", n)
		}
	}
	return ok
}

// rateSummaryLocked is the "suppressed" notice for the lines dropped
// since the last one; the count starts again. lr.rateMu is held.
func (lr *LogRotator) rateSummaryLocked(now time.Time) string {
	n := lr.rateDropped
	lr.rateDropped, lr.rateReportAt = 0, now
	return fmt.Sprintf("Service '%s': suppressed %d log lines (log-rate-limit)", lr.serviceName, n)
}

// rateFlush reports the lines dropped and not yet reported, when the
// log is closed.
func (lr *LogRotator) rateFlush() {
	lr.rateMu.Lock()
	var note string
	if lr.rateDropped > 0 {
		note = lr.rateSummaryLocked(lr.clock())
	}
	lr.rateMu.Unlock()
	if note != "" && lr.logger != nil {
		lr.logger.Info("%s", note)
	}
}

func (lr *LogRotator) clock() time.Time {
	if lr.rateNow != nil {
		return lr.rateNow()
	}
	return time.Now()
}

// tryConsumeRateToken refills the token bucket based on elapsed time
// and consumes one token. Returns false when the bucket is empty.
// Refill rate is rateBurst tokens per rateInterval, capped at rateBurst.
func (lr *LogRotator) tryConsumeRateToken() bool {
	lr.mu.Lock()
	defer lr.mu.Unlock()
	now := lr.clock()
	if lr.rateLastRefill.IsZero() {
		lr.rateLastRefill = now
		lr.rateTokens = float64(lr.rateBurst)
	} else {
		elapsed := now.Sub(lr.rateLastRefill)
		if elapsed > 0 {
			refill := float64(lr.rateBurst) * elapsed.Seconds() / lr.rateInterval.Seconds()
			lr.rateTokens += refill
			if lr.rateTokens > float64(lr.rateBurst) {
				lr.rateTokens = float64(lr.rateBurst)
			}
			lr.rateLastRefill = now
		}
	}
	if lr.rateTokens >= 1 {
		lr.rateTokens -= 1
		return true
	}
	return false
}

// extractSyslogLevel returns the syslog level (0..7) for a log line.
// Precedence:
//  1. RFC 5424 `<N>` prefix — facility*8 + level, masked to level.
//  2. Uppercase keyword prefix — `EMERG:`, `ALERT:`, `CRIT:`, `ERR:` /
//     `ERROR:`, `WARN:` / `WARNING:`, `NOTICE:`, `INFO:`, `DEBUG:`.
//     Case-sensitive uppercase only + colon terminator — a plain
//     "info" word inside prose does NOT count. This mirrors what
//     most stdlib loggers (Go log.Printf, Python logging, java.util.
//     logging) emit by default, so `slinit-journalctl -p err`
//     against an app that logs `ERROR: connection refused` behaves
//     the way an operator expects.
//  3. Anything else → info (6) so plain text passes any threshold
//     >= 6.
//
// Filters that consume this (log-level-max, alert-level) get the
// same benefit as the journal emit path.
func extractSyslogLevel(line []byte) int {
	// RFC 5424 first.
	if len(line) >= 3 && line[0] == '<' {
		end := -1
		for i := 1; i < len(line) && i <= 4; i++ {
			if line[i] == '>' {
				end = i
				break
			}
			if line[i] < '0' || line[i] > '9' {
				return matchKeywordLevel(line)
			}
		}
		if end < 2 {
			return matchKeywordLevel(line)
		}
		n := 0
		for i := 1; i < end; i++ {
			n = n*10 + int(line[i]-'0')
		}
		return n & 7
	}
	return matchKeywordLevel(line)
}

// matchKeywordLevel returns the syslog level (0..7) for a line that
// starts with `KEYWORD:` where KEYWORD is one of the syslog severity
// names in uppercase. Returns 6 (info) when no keyword matches.
//
// Kept as a separate helper so it round-trips independently of the
// RFC 5424 path — tests can exercise each one in isolation.
func matchKeywordLevel(line []byte) int {
	// Length gate: shortest keyword is "ERR:" (4 chars) — 3 letters
	// plus colon; anything shorter cannot match.
	if len(line) < 4 {
		return 6
	}
	// Split on the first colon; scan bounded by the shortest useful
	// window (WARNING is 7 chars — cap at 8 to include colon).
	colon := -1
	for i := 0; i < len(line) && i <= 8; i++ {
		if line[i] == ':' {
			colon = i
			break
		}
	}
	if colon < 3 {
		return 6
	}
	// Compare against the fixed set. Kept as a switch (not a map)
	// to avoid an allocation on every log line — hot path in
	// systems with chatty services.
	switch string(line[:colon]) {
	case "EMERG":
		return 0
	case "ALERT":
		return 1
	case "CRIT":
		return 2
	case "ERR", "ERROR":
		return 3
	case "WARN", "WARNING":
		return 4
	case "NOTICE":
		return 5
	case "INFO":
		return 6
	case "DEBUG":
		return 7
	}
	return 6
}

// ParseLogLevel decodes a level keyword used by log-level-max. Returns
// -1 for empty / "off" / "none" / "any" (disabled), or 0..7 for valid
// syslog severities. Unknown keywords yield an error.
func ParseLogLevel(s string) (int, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "off", "none", "any":
		return -1, nil
	case "0", "emerg", "panic":
		return 0, nil
	case "1", "alert":
		return 1, nil
	case "2", "crit", "critical":
		return 2, nil
	case "3", "err", "error":
		return 3, nil
	case "4", "warn", "warning":
		return 4, nil
	case "5", "notice":
		return 5, nil
	case "6", "info":
		return 6, nil
	case "7", "debug":
		return 7, nil
	}
	return -1, fmt.Errorf("unknown log level %q (use emerg/alert/crit/err/warn/notice/info/debug or 0..7)", s)
}

// levelOf is the syslog level of a line: its "<N>" prefix unless
// syslog-level-prefix = no, else an ERROR:/WARN:-style keyword, else the
// default level (syslog-level, or info).
func (lr *LogRotator) levelOf(line []byte) int {
	if !lr.noLevelPrefix {
		if n := levelPrefixLen(line); n > 0 {
			return extractSyslogLevel(line)
		}
	}
	if lvl, ok := keywordLevel(line); ok {
		return lvl
	}
	return lr.defaultLevel
}

// levelPrefixLen is the length of a line's "<N>" level prefix (N of one
// to three digits), 0 when it has none.
func levelPrefixLen(line []byte) int {
	if len(line) < 3 || line[0] != '<' {
		return 0
	}
	for i := 1; i < len(line) && i <= 4; i++ {
		if line[i] == '>' {
			if i < 2 {
				return 0
			}
			return i + 1
		}
		if line[i] < '0' || line[i] > '9' {
			return 0
		}
	}
	return 0
}

// keywordLevel is matchKeywordLevel reporting whether a keyword matched,
// so a line without one can take the configured default.
func keywordLevel(line []byte) (int, bool) {
	lvl := matchKeywordLevel(line)
	if lvl != 6 {
		return lvl, true
	}
	// matchKeywordLevel's 6 is both "INFO:" and "no keyword".
	if len(line) >= 5 && string(line[:5]) == "INFO:" {
		return 6, true
	}
	return 0, false
}

// lineFields is the Fields map of the journal events of a line of
// output: the producing pid (SLINIT_TARGET_PID) and log-extra-fields.
func (lr *LogRotator) lineFields(pidStr string) map[string]string {
	f := targetPIDFields(pidStr)
	if len(lr.extraFields) == 0 {
		return f
	}
	out := make(map[string]string, len(f)+len(lr.extraFields))
	for k, v := range lr.extraFields {
		out[k] = v
	}
	for k, v := range f {
		out[k] = v
	}
	return out
}
