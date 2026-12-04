package boardsrv

import (
	"bufio"
	"net"
	"sync"
)

type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func newBufConn(c net.Conn, r *bufio.Reader) net.Conn {
	return &bufConn{Conn: c, r: r}
}

func (c *bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// singleListener yields one connection to http.Server. A later Accept blocks
// until that connection (or the listener) is closed, so Serve does not return
// and tear down the in-flight request.
type singleListener struct {
	c    net.Conn
	addr net.Addr
	once sync.Once
	done chan struct{}
}

func newSingleListener(c net.Conn) *singleListener {
	return &singleListener{c: c, addr: c.LocalAddr(), done: make(chan struct{})}
}

type notifyConn struct {
	net.Conn
	once sync.Once
	done chan struct{}
}

func (c *notifyConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { close(c.done) })
	return err
}

func (l *singleListener) Accept() (net.Conn, error) {
	var out net.Conn
	l.once.Do(func() {
		out = &notifyConn{Conn: l.c, done: l.done}
	})
	if out != nil {
		return out, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *singleListener) Close() error {
	select {
	case <-l.done:
	default:
		// close of done is owned by notifyConn; a second close is avoided.
		// If Accept never ran, close here so Serve can return.
		close(l.done)
	}
	return nil
}

func (l *singleListener) Addr() net.Addr { return l.addr }
