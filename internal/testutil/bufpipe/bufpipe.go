// Package bufpipe is net.Pipe for a JSON peer. A plain net.Pipe write returns
// only when the other end has read every byte, and a JSON decoder may stop
// before the final newline: then the writer waits for a reader that is itself
// waiting to write. Here a read takes the whole write at once.
package bufpipe

import (
	"bufio"
	"net"
)

// maxWrite is more than any fake sends in one write.
const maxWrite = 1 << 20

type conn struct {
	net.Conn
	r *bufio.Reader
}

func (c conn) Read(p []byte) (int, error) { return c.r.Read(p) }

// New returns the two ends of an in-memory connection. Deadlines, Close and the
// ordering between a write and its read are those of net.Pipe.
func New() (net.Conn, net.Conn) {
	a, b := net.Pipe()
	return conn{a, bufio.NewReaderSize(a, maxWrite)}, conn{b, bufio.NewReaderSize(b, maxWrite)}
}
