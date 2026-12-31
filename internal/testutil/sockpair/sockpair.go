// Package sockpair connects a fake server to the code under test the way a
// Unix socket does, with a buffer in the kernel. net.Pipe has none: a JSON
// decoder may stop before the final newline, and then the writer waits for a
// reader that is itself waiting to write.
package sockpair

import (
	"net"
	"os"
	"syscall"
)

// New returns the two ends of a connected Unix stream socket.
func New() (a, b net.Conn, err error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, nil, os.NewSyscallError("socketpair", err)
	}
	fa, fb := os.NewFile(uintptr(fds[0]), "sockpair-a"), os.NewFile(uintptr(fds[1]), "sockpair-b")
	// FileConn works on a copy, so both files close here.
	defer fa.Close()
	defer fb.Close()
	if a, err = net.FileConn(fa); err != nil {
		return nil, nil, err
	}
	if b, err = net.FileConn(fb); err != nil {
		a.Close()
		return nil, nil, err
	}
	return a, b, nil
}
