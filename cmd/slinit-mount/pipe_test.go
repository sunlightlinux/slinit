package main

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/autofs"
)

// A pipe whose kernel end is closed is readable for ever, with nothing in
// it. The mount point stayed in the loop, which span and logged without a
// pause.
func TestClosedPipeLeavesTheLoop(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	epfd, err := unix.EpollCreate1(unix.EPOLL_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(epfd)
	fd := int(r.Fd())
	if err := unix.EpollCtl(epfd, unix.EPOLL_CTL_ADD, fd, &unix.EpollEvent{Events: unix.EPOLLIN, Fd: int32(fd)}); err != nil {
		t.Fatal(err)
	}
	am := &autofs.AutofsMount{}
	mi := &mountInfo{am: am, unit: &autofs.MountUnit{Name: "data", Where: "/data"}}
	abandoned := 0
	d := &daemon{
		logger: quietLogger(), epfd: epfd, fdMap: map[int]*mountInfo{fd: mi},
		activeMounts: []*autofs.AutofsMount{am},
		abandon:      func(*autofs.AutofsMount) { abandoned++ },
	}
	buf := make([]byte, autofs.V5PacketSize)

	packet := make([]byte, autofs.V5PacketSize)
	packet[0], packet[4], packet[8] = 5, autofs.PktTypeMissingDirect, 9
	if _, err := w.Write(packet); err != nil {
		t.Fatal(err)
	}
	if pkt := d.readPacket(fd, mi, buf); pkt == nil || pkt.WaitQueueToken != 9 {
		t.Fatalf("packet: %+v", pkt)
	}

	w.Close()
	if pkt := d.readPacket(fd, mi, buf); pkt != nil {
		t.Fatalf("a packet from a closed pipe: %+v", pkt)
	}
	events := make([]unix.EpollEvent, 1)
	if n, err := unix.EpollWait(epfd, events, 0); err != nil || n != 0 {
		t.Errorf("the loop is woken again for the closed pipe (%d, %v)", n, err)
	}
	if len(d.fdMap) != 0 || len(d.activeMounts) != 0 || abandoned != 1 {
		t.Errorf("still known: %d pipes, %d mounts; abandoned %d times", len(d.fdMap), len(d.activeMounts), abandoned)
	}
}
