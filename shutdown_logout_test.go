package gofix

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/appital/gofix/config"
)

// rawPeer is the counterparty end of a FIX connection, driven by a test
// directly on the wire.
type rawPeer struct {
	t      *testing.T
	conn   net.Conn
	parser *parser
	sender string
	target string
	seqNum int
}

func newRawPeer(t *testing.T, conn net.Conn, sender, target string) *rawPeer {
	t.Cleanup(func() { conn.Close() })
	return &rawPeer{t: t, conn: conn, parser: newParser(bufio.NewReader(conn)), sender: sender, target: target, seqNum: 1}
}

func (p *rawPeer) send(msgType string) {
	p.t.Helper()
	msg := NewMessage()
	msg.Header.
		SetField(tagBeginString, FIXString(BeginStringFIX42)).
		SetField(tagSenderCompID, FIXString(p.sender)).
		SetField(tagTargetCompID, FIXString(p.target)).
		SetField(tagSendingTime, FIXUTCTimestamp{Time: time.Now()}).
		SetField(tagMsgSeqNum, FIXInt(p.seqNum)).
		SetField(tagMsgType, FIXString(msgType))
	if msgType == "A" {
		msg.Body.
			SetField(tagEncryptMethod, FIXString("0")).
			SetField(tagHeartBtInt, FIXInt(30))
	}
	p.seqNum++
	_, err := p.conn.Write(msg.build())
	require.NoError(p.t, err)
}

// read returns the type of the next message, or the error that ended the
// connection.
func (p *rawPeer) read() (string, error) {
	p.t.Helper()
	require.NoError(p.t, p.conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	raw, err := p.parser.ReadMessage()
	if err != nil {
		return "", err
	}
	msg := NewMessage()
	require.NoError(p.t, ParseMessage(msg, raw))
	msgType, err := msg.Header.GetString(tagMsgType)
	require.NoError(p.t, err)
	return msgType, nil
}

// expect reads messages until one of type msgType arrives, failing the test
// if the connection ends first.
func (p *rawPeer) expect(msgType string) {
	p.t.Helper()
	for {
		got, err := p.read()
		require.NoError(p.t, err, "connection ended waiting for 35=%v", msgType)
		if got == msgType {
			return
		}
	}
}

// readUntilClosed returns the types of the messages read until the
// connection ends.
func (p *rawPeer) readUntilClosed() []string {
	p.t.Helper()
	var types []string
	for {
		msgType, err := p.read()
		if err != nil {
			if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
				p.t.Fatalf("connection still open after %v", types)
			}
			return types
		}
		types = append(types, msgType)
	}
}

// Cancelling Run's context with a logged-on session sends the counterparty a
// Logout before the connection is closed.
func TestRunShutdownSendsLogout(t *testing.T) {
	for _, replyToLogout := range []bool{false, true} {
		t.Run(fmt.Sprintf("acceptor/reply=%v", replyToLogout), func(t *testing.T) {
			const port = 5011
			settings := lifecycleSettings("SERVER", "CLIENT", map[string]string{
				config.SocketAcceptPort: fmt.Sprint(port),
				config.HeartBtInt:       "30",
				config.LogoutTimeout:    "1",
			})
			acceptor, err := NewAcceptor(&lifecycleApp{}, NewMemoryStoreFactory(), StaticSettings(settings), NewNullLogFactory(), WithRegistry(NewRegistry()))
			require.NoError(t, err)
			stop, err := startForTest(t, acceptor)
			require.NoError(t, err)

			conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%v", port))
			require.NoError(t, err)
			peer := newRawPeer(t, conn, "CLIENT", "SERVER")
			peer.send("A")
			peer.expect("A")

			assertShutdownSendsLogout(t, peer, stop, replyToLogout)
		})

		t.Run(fmt.Sprintf("dynamic acceptor/reply=%v", replyToLogout), func(t *testing.T) {
			_, stop := startDynamicAcceptor(t)

			conn, err := net.Dial("tcp", "127.0.0.1:5001")
			require.NoError(t, err)
			peer := newRawPeer(t, conn, "dynamic-client", "dynamic-server")
			peer.send("A")
			peer.expect("A")

			assertShutdownSendsLogout(t, peer, stop, replyToLogout)
		})

		t.Run(fmt.Sprintf("initiator/reply=%v", replyToLogout), func(t *testing.T) {
			const port = 5012
			listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%v", port))
			require.NoError(t, err)
			defer listener.Close()

			settings := lifecycleSettings("CLIENT", "SERVER", map[string]string{
				config.SocketConnectHost: "127.0.0.1",
				config.SocketConnectPort: fmt.Sprint(port),
				config.HeartBtInt:        "30",
				config.ReconnectInterval: "1",
				config.LogoutTimeout:     "1",
			})
			initiator, err := NewInitiator(&lifecycleApp{}, NewMemoryStoreFactory(), StaticSettings(settings), NewNullLogFactory(), WithRegistry(NewRegistry()))
			require.NoError(t, err)
			stop, err := startForTest(t, initiator)
			require.NoError(t, err)

			conn, err := listener.Accept()
			require.NoError(t, err)
			peer := newRawPeer(t, conn, "SERVER", "CLIENT")
			peer.expect("A")
			peer.send("A")
			// The peer cannot see when the initiator has processed its Logon,
			// so wait for the heartbeat-free quiet that follows it.
			time.Sleep(100 * time.Millisecond)

			assertShutdownSendsLogout(t, peer, stop, replyToLogout)
		})
	}
}

// An initiator whose Logon has not been answered is not logged on, so
// cancelling Run's context disconnects it without sending a Logout.
func TestRunShutdownBeforeLogonReplyDisconnects(t *testing.T) {
	const port = 5013
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%v", port))
	require.NoError(t, err)
	defer listener.Close()

	settings := lifecycleSettings("CLIENT", "SERVER", map[string]string{
		config.SocketConnectHost: "127.0.0.1",
		config.SocketConnectPort: fmt.Sprint(port),
		config.HeartBtInt:        "30",
		config.LogonTimeout:      "10",
	})
	initiator, err := NewInitiator(&lifecycleApp{}, NewMemoryStoreFactory(), StaticSettings(settings), NewNullLogFactory(), WithRegistry(NewRegistry()))
	require.NoError(t, err)
	stop, err := startForTest(t, initiator)
	require.NoError(t, err)

	conn, err := listener.Accept()
	require.NoError(t, err)
	peer := newRawPeer(t, conn, "SERVER", "CLIENT")
	peer.expect("A")

	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()
	assert.Empty(t, peer.readUntilClosed(), "nothing should be sent after the Logon")
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}

// assertShutdownSendsLogout stops Run and checks that peer receives a Logout
// before its connection is closed, replying to it if reply is set.
func assertShutdownSendsLogout(t *testing.T, peer *rawPeer, stop func(), reply bool) {
	t.Helper()
	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()

	if reply {
		peer.expect("5")
		peer.send("5")
		assert.Empty(t, peer.readUntilClosed())
	} else {
		assert.Contains(t, peer.readUntilClosed(), "5", "no Logout before the connection closed")
	}

	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
}
