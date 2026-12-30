package cloud

import (
	"io"
	"net"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

// wsConn adapts a gorilla WebSocket into a net.Conn so yamux can run on top
// of it.
//
// Writes are serialized (gorilla forbids concurrent WriteMessage). Reads
// chain successive binary frames into a single byte stream so yamux sees a
// continuous transport. Text frames are never tunnel bytes: they carry
// messages from the Hub (see admission.go) and go to onText. An error from
// onText ends the transport, and with it the session.
type wsConn struct {
	ws      *websocket.Conn
	writeMu sync.Mutex
	reader  io.Reader // current-frame reader; nil means "fetch next frame"
	onText  func([]byte) error
}

// maxTextMessageBytes bounds a Hub text message; the rest is dropped.
const maxTextMessageBytes = 4096

func newWSConn(ws *websocket.Conn) *wsConn { return &wsConn{ws: ws} }

func (c *wsConn) Read(b []byte) (int, error) {
	for {
		if c.reader == nil {
			kind, r, err := c.ws.NextReader()
			if err != nil {
				return 0, err
			}
			if kind == websocket.TextMessage {
				if err := c.handleText(r); err != nil {
					return 0, err
				}
				continue
			}
			c.reader = r
		}
		n, err := c.reader.Read(b)
		if n > 0 {
			if err == io.EOF {
				c.reader = nil
				err = nil
			}
			return n, err
		}
		if err == io.EOF {
			c.reader = nil
			continue
		}
		return 0, err
	}
}

func (c *wsConn) handleText(r io.Reader) error {
	if c.onText == nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(r, maxTextMessageBytes))
	if err != nil {
		return err
	}
	return c.onText(data)
}

func (c *wsConn) Write(b []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.ws.WriteMessage(websocket.BinaryMessage, b); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (c *wsConn) Close() error                       { return c.ws.Close() }
func (c *wsConn) LocalAddr() net.Addr                { return c.ws.LocalAddr() }
func (c *wsConn) RemoteAddr() net.Addr               { return c.ws.RemoteAddr() }
func (c *wsConn) SetReadDeadline(t time.Time) error  { return c.ws.SetReadDeadline(t) }
func (c *wsConn) SetWriteDeadline(t time.Time) error { return c.ws.SetWriteDeadline(t) }
func (c *wsConn) SetDeadline(t time.Time) error {
	if err := c.ws.SetReadDeadline(t); err != nil {
		return err
	}
	return c.ws.SetWriteDeadline(t)
}

var _ net.Conn = (*wsConn)(nil)
