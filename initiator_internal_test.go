package gofix

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// closeTrackingConn records whether it has been closed.
type closeTrackingConn struct {
	net.Conn
	closed atomic.Bool
}

func (c *closeTrackingConn) Close() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

// loopbackDialer dials a TCP connection on the loopback interface, passing
// the server's end to serve and closing it once serve returns, and records the
// connections it dials. It uses TCP rather than net.Pipe because a write to a
// net.Pipe waits for the other end to read it, and in a TLS 1.3 handshake the
// client and server can both be writing at once, for example the dummy
// ChangeCipherSpec records after a HelloRetryRequest.
type loopbackDialer struct {
	serve func(server net.Conn)

	mu    sync.Mutex
	conns []*closeTrackingConn
}

func (d *loopbackDialer) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	defer listener.Close()

	var dialer net.Dialer
	client, err := dialer.DialContext(ctx, "tcp", listener.Addr().String())
	if err != nil {
		return nil, err
	}
	server, err := listener.Accept()
	if err != nil {
		client.Close()
		return nil, err
	}
	go func() {
		defer server.Close()
		d.serve(server)
	}()

	conn := &closeTrackingConn{Conn: client}
	d.mu.Lock()
	d.conns = append(d.conns, conn)
	d.mu.Unlock()
	return conn, nil
}

func (d *loopbackDialer) lastConn() *closeTrackingConn {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.conns[len(d.conns)-1]
}

// silentServer reads what the client sends and never replies, like a server
// that accepts TCP but never answers the TLS handshake.
func silentServer(server net.Conn) {
	_, _ = io.Copy(io.Discard, server)
}

func newConnectTestSession() *session {
	return &session{log: nullLog{}, admin: make(chan any), done: make(chan struct{})}
}

// connectSessionWithin runs connectSession and fails the test if it has not
// returned within a second.
func connectSessionWithin(ctx context.Context, t *testing.T, s *session, dialer *loopbackDialer, address string, tlsConfig *tls.Config, handshakeTimeout time.Duration) *sessionConn {
	t.Helper()
	result := make(chan *sessionConn, 1)
	go func() {
		result <- connectSession(ctx, s, dialer, address, tlsConfig, handshakeTimeout)
	}()
	select {
	case conn := <-result:
		return conn
	case <-time.After(time.Second):
		t.Fatal("connectSession did not return")
		return nil
	}
}

func TestConnectSessionClosesConnOnFailedHandshake(t *testing.T) {
	dialer := &loopbackDialer{serve: func(server net.Conn) {
		_, _ = server.Write([]byte("not a TLS server\r\n"))
		silentServer(server)
	}}

	// The timeout is longer than connectSessionWithin waits, so the failure
	// must come from the reply, not the timeout.
	conn := connectSessionWithin(context.Background(), t, newConnectTestSession(), dialer, "localhost:5001", &tls.Config{}, time.Minute)

	assert.Nil(t, conn)
	assert.True(t, dialer.lastConn().closed.Load(), "connection should be closed")
}

func TestConnectSessionTimesOutHandshake(t *testing.T) {
	dialer := &loopbackDialer{serve: silentServer}

	conn := connectSessionWithin(context.Background(), t, newConnectTestSession(), dialer, "localhost:5001", &tls.Config{}, 50*time.Millisecond)

	assert.Nil(t, conn)
	assert.True(t, dialer.lastConn().closed.Load(), "connection should be closed")
}

// Stopping the initiator cancels ctx, which must end a handshake even with no
// timeout, or Initiator.Stop waits for it for ever.
func TestConnectSessionCancelStopsHandshake(t *testing.T) {
	dialer := &loopbackDialer{serve: silentServer}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)

	conn := connectSessionWithin(ctx, t, newConnectTestSession(), dialer, "localhost:5001", &tls.Config{}, 0)

	assert.Nil(t, conn)
	assert.True(t, dialer.lastConn().closed.Load(), "connection should be closed")
}

func TestConnectSessionClosesConnWhenSessionCannotConnect(t *testing.T) {
	dialer := &loopbackDialer{serve: silentServer}
	s := newConnectTestSession()
	close(s.done)

	conn := connectSessionWithin(context.Background(), t, s, dialer, "localhost:5001", nil, time.Second)

	assert.Nil(t, conn)
	assert.True(t, dialer.lastConn().closed.Load(), "connection should be closed")
}

// Each attempt must verify the server against the host it dialed, not the
// first host the session tried.
func TestConnectSessionServerNamePerAddress(t *testing.T) {
	serverNames := make(chan string, 2)
	dialer := &loopbackDialer{serve: func(server net.Conn) {
		tlsServer := tls.Server(server, &tls.Config{
			GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
				serverNames <- hello.ServerName
				return nil, errors.New("refused")
			},
		})
		_ = tlsServer.Handshake()
		_ = tlsServer.Close()
	}}
	tlsConfig := &tls.Config{}
	s := newConnectTestSession()

	require.Nil(t, connectSessionWithin(context.Background(), t, s, dialer, "primary.example:5001", tlsConfig, time.Second))
	require.Nil(t, connectSessionWithin(context.Background(), t, s, dialer, "backup.example:5001", tlsConfig, time.Second))

	assert.Equal(t, "primary.example", <-serverNames)
	assert.Equal(t, "backup.example", <-serverNames)
	assert.Empty(t, tlsConfig.ServerName, "the session's tls.Config should not be changed")
}

// An initiator warns in the session log when its TLS handshake completes
// without post-quantum key exchange.
func TestConnectSessionWarnsWithoutPostQuantumKeyExchange(t *testing.T) {
	certificate, err := tls.LoadX509KeyPair("_test_data/localhost.crt", "_test_data/localhost.key")
	require.NoError(t, err)

	for _, tt := range []struct {
		name   string
		curves []tls.CurveID
		warn   bool
	}{
		{name: "post-quantum"},
		{name: "classical", curves: []tls.CurveID{tls.X25519}, warn: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dialer := &loopbackDialer{serve: func(server net.Conn) {
				tlsServer := tls.Server(server, &tls.Config{Certificates: []tls.Certificate{certificate}, CurvePreferences: tt.curves})
				if tlsServer.Handshake() == nil {
					_, _ = io.Copy(io.Discard, tlsServer)
				}
				_ = tlsServer.Close()
			}}
			log := &textLog{}
			s := newConnectTestSession()
			s.log = log
			// The session cannot connect, so connectSession returns once
			// the handshake is done.
			close(s.done)

			conn := connectSessionWithin(context.Background(), t, s, dialer, "localhost:5001", &tls.Config{InsecureSkipVerify: true}, time.Second)

			assert.Nil(t, conn)
			if tt.warn {
				assert.Contains(t, log.String(), "Warning: TLS connection does not use post-quantum key exchange (version TLS 1.3, key exchange X25519,")
			} else {
				assert.NotContains(t, log.String(), "Warning:")
			}
		})
	}
}
