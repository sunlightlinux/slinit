package service

import (
	"os"
	"sync"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

const defaultLogBufMax = 8192

// LogBuffer manages a bounded in-memory buffer that captures service output.
// It is safe for concurrent use: the reader goroutine writes, and the control
// handler reads. This replaces dinit's log_output_watcher + log_buffer.
type LogBuffer struct {
	mu      sync.Mutex
	buf     []byte
	bufMax  int
	pipeR   *os.File // read end of the pipe (parent keeps)
	pipeW   *os.File // write end of the pipe (passed to child, then closed in parent)
	doneCh  chan struct{}
	running bool
	readR   *os.File // the pipe the running reader reads
}

// NewLogBuffer creates a LogBuffer with the given max size.
func NewLogBuffer(maxSize int) *LogBuffer {
	if maxSize <= 0 {
		maxSize = defaultLogBufMax
	}
	// buf grows with what is written: most services write a few lines.
	return &LogBuffer{bufMax: maxSize}
}

// CreatePipe creates an os.Pipe and returns the write end for passing to
// ExecParams.OutputPipe. The caller MUST call CloseWriteEnd() after
// StartProcess() returns.
func (lb *LogBuffer) CreatePipe() (*os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	lb.pipeR = r
	lb.pipeW = w
	return w, nil
}

// CloseWriteEnd closes the parent's copy of the write end after fork.
// This is essential: the pipe won't get EOF until all write-end fds are closed.
func (lb *LogBuffer) CloseWriteEnd() {
	if lb.pipeW != nil {
		lb.pipeW.Close()
		lb.pipeW = nil
	}
}

// abandonPipe closes both ends of a pipe CreatePipe made for a start
// that failed, so that no reader was started on it.
func (lb *LogBuffer) abandonPipe() {
	lb.CloseWriteEnd()
	if lb.pipeR != nil {
		lb.pipeR.Close()
		lb.pipeR = nil
	}
}

// StartReader starts the goroutine that reads from the pipe into the buffer.
func (lb *LogBuffer) StartReader() {
	if lb.pipeR == nil {
		return
	}
	lb.mu.Lock()
	if lb.running && lb.readR == lb.pipeR {
		// Already reading this pipe — avoid duplicate readers. A
		// reader still on the previous pipe (a restart, with the old
		// process's child holding its write end) does not count:
		// nothing would read the new one.
		lb.mu.Unlock()
		return
	}
	lb.doneCh = make(chan struct{})
	lb.running = true
	lb.readR = lb.pipeR
	// Capture pipeR and doneCh so the goroutine always uses its own references,
	// even if a restart creates a new pipe/channel before this goroutine finishes.
	pipeR := lb.pipeR
	doneCh := lb.doneCh
	lb.mu.Unlock()
	crashguard.Go2("service.StartReader/readLoop", lb.readLoop, pipeR, doneCh)
}

// readLoop reads from pipeR into buf, respecting bufMax.
// When buffer is full, excess data is read and discarded (matching dinit behavior).
func (lb *LogBuffer) readLoop(pipeR *os.File, doneCh chan struct{}) {
	defer func() {
		pipeR.Close()
		lb.mu.Lock()
		if lb.doneCh == doneCh {
			lb.running = false
			lb.readR = nil
		}
		lb.mu.Unlock()
		close(doneCh)
	}()

	tmp := make([]byte, 4096)
	for {
		n, err := pipeR.Read(tmp)
		if n > 0 {
			lb.mu.Lock()
			remaining := lb.bufMax - len(lb.buf)
			if remaining > 0 {
				toAppend := n
				if toAppend > remaining {
					toAppend = remaining
				}
				lb.addLocked(tmp[:toAppend])
			}
			// else: buffer full, discard (matches dinit proc-service.cc:267-278)
			lb.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// addLocked appends p, for which there is room. It grows buf itself: append
// rounds up, to 75 MiB for a full buffer of 64 MiB. Caller holds lb.mu.
func (lb *LogBuffer) addLocked(p []byte) {
	if need := len(lb.buf) + len(p); need > cap(lb.buf) {
		grown := make([]byte, len(lb.buf), min(max(need, 2*cap(lb.buf)), lb.bufMax))
		copy(grown, lb.buf)
		lb.buf = grown
	}
	lb.buf = append(lb.buf, p...)
}

// GetBuffer returns a copy of the current buffer contents.
func (lb *LogBuffer) GetBuffer() []byte {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	if len(lb.buf) == 0 {
		return nil
	}
	result := make([]byte, len(lb.buf))
	copy(result, lb.buf)
	return result
}

// GetBufferAndClear returns the buffer contents and clears the buffer.
func (lb *LogBuffer) GetBufferAndClear() []byte {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	result := lb.buf
	lb.buf = nil
	return result
}

// AppendRestartMarker appends a restart notification message to the buffer.
func (lb *LogBuffer) AppendRestartMarker() {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	if len(lb.buf) == 0 {
		return
	}
	msg := "(slinit: note: service restarted)\n"
	if lb.buf[len(lb.buf)-1] != '\n' {
		msg = "\n" + msg
	}
	remaining := lb.bufMax - len(lb.buf)
	if remaining < len(msg) {
		return
	}
	lb.addLocked([]byte(msg))
}

// WriteTestData writes data directly to the buffer (for testing only).
func (lb *LogBuffer) WriteTestData(data []byte) {
	lb.mu.Lock()
	defer lb.mu.Unlock()
	lb.buf = append(lb.buf, data...)
}

// Close stops the reader and cleans up resources.
func (lb *LogBuffer) Close() {
	if lb.pipeW != nil {
		lb.pipeW.Close()
		lb.pipeW = nil
	}
	if lb.pipeR != nil {
		lb.pipeR.Close()
		lb.pipeR = nil
		// readLoop will see EOF and exit
	}
	lb.mu.Lock()
	running := lb.running
	doneCh := lb.doneCh
	lb.mu.Unlock()
	if doneCh != nil && running {
		<-doneCh
	}
}
