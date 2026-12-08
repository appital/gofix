// Copyright (c) quickfixengine.org  All rights reserved.
//
// This file may be distributed under the terms of the quickfixengine.org
// license as defined by quickfixengine.org and appearing in the file
// LICENSE included in the packaging of this file.
//
// This file is provided AS IS with NO WARRANTY OF ANY KIND, INCLUDING
// THE WARRANTY OF DESIGN, MERCHANTABILITY AND FITNESS FOR A
// PARTICULAR PURPOSE.
//
// See http://www.quickfixengine.org/LICENSE for licensing information.
//
// Contact ask@quickfixengine.org if any conditions of this licensing
// are not clear to you.

package gofix

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/appital/gofix/config"

	proxyproto "github.com/pires/go-proxyproto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAcceptor_Start(t *testing.T) {
	sessionSettings := NewSessionSettings()
	sessionSettings.Set(config.BeginString, BeginStringFIX42)
	sessionSettings.Set(config.SenderCompID, "sender")
	sessionSettings.Set(config.TargetCompID, "target")

	settingsWithTCPProxy := NewSettings()
	settingsWithTCPProxy.GlobalSettings().Set("UseTCPProxy", "Y")

	settingsWithNoTCPProxy := NewSettings()
	settingsWithNoTCPProxy.GlobalSettings().Set("UseTCPProxy", "N")

	genericSettings := NewSettings()

	const (
		GenericListener = iota
		ProxyListener
	)

	acceptorStartTests := []struct {
		name         string
		settings     *Settings
		listenerType int
	}{
		{"with TCP proxy set", settingsWithTCPProxy, ProxyListener},
		{"with no TCP proxy set", settingsWithNoTCPProxy, GenericListener},
		{"no TCP proxy configuration set", genericSettings, GenericListener},
	}

	for _, tt := range acceptorStartTests {
		t.Run(tt.name, func(t *testing.T) {
			tt.settings.GlobalSettings().Set("SocketAcceptPort", "5001")
			if _, err := tt.settings.AddSession(sessionSettings); err != nil {
				assert.Nil(t, err)
			}

			acceptor, err := NewAcceptor(&benchApp{}, NewMemoryStoreFactory(), StaticSettings(tt.settings), NewNullLogFactory(), WithRegistry(NewRegistry()))
			require.NoError(t, err)
			if _, err := startForTest(t, acceptor); err != nil {
				assert.NotNil(t, err)
			}
			assert.Len(t, acceptor.listeners, 1)

			for _, listener := range acceptor.listeners {
				if tt.listenerType == ProxyListener {
					_, ok := listener.(*proxyproto.Listener)
					assert.True(t, ok)
				}

				if tt.listenerType == GenericListener {
					_, ok := listener.(*net.TCPListener)
					assert.True(t, ok)
				}
			}
		})
	}
}

func TestAcceptor_SetTLSConfig(t *testing.T) {
	sessionSettings := NewSessionSettings()
	sessionSettings.Set(config.BeginString, BeginStringFIX42)
	sessionSettings.Set(config.SenderCompID, "sender")
	sessionSettings.Set(config.TargetCompID, "target")

	genericSettings := NewSettings()

	genericSettings.GlobalSettings().Set("SocketAcceptPort", "5001")
	_, err := genericSettings.AddSession(sessionSettings)
	require.NoError(t, err)

	acceptor, err := NewAcceptor(&benchApp{}, NewMemoryStoreFactory(), StaticSettings(genericSettings), NewNullLogFactory(), WithRegistry(NewRegistry()))
	require.NoError(t, err)
	// example of a customized tls.Config that loads the certificates dynamically by the `GetCertificate` function
	// as opposed to the Certificates slice, that is static in nature, and is only populated once and needs application restart to reload the certs.
	customizedTLSConfig := tls.Config{
		Certificates: []tls.Certificate{},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			cert, err := tls.LoadX509KeyPair("_test_data/localhost.crt", "_test_data/localhost.key")
			if err != nil {
				return nil, err
			}
			return &cert, nil
		},
	}

	acceptor.SetTLSConfig(&customizedTLSConfig)
	_, err = startForTest(t, acceptor)
	assert.NoError(t, err)
	assert.Len(t, acceptor.listeners, 1)

	conn, err := tls.Dial("tcp", "localhost:5001", &tls.Config{
		InsecureSkipVerify: true,
	})
	require.NoError(t, err)
	assert.NotNil(t, conn)
	defer conn.Close()
}

func TestAcceptor_SetCallback(t *testing.T) {
	sessionSettings := NewSessionSettings()
	sessionSettings.Set(config.BeginString, BeginStringFIX42)
	sessionSettings.Set(config.SenderCompID, "sender")
	sessionSettings.Set(config.TargetCompID, "target")

	genericSettings := NewSettings()

	genericSettings.GlobalSettings().Set("SocketAcceptPort", "5001")
	_, err := genericSettings.AddSession(sessionSettings)
	require.NoError(t, err)

	acceptor, err := NewAcceptor(&benchApp{}, NewMemoryStoreFactory(), StaticSettings(genericSettings), NewNullLogFactory(), WithRegistry(NewRegistry()))
	require.NoError(t, err)
	// example of a customized tls.Config that loads the certificates dynamically by the `GetCertificate` function
	// as opposed to the Certificates slice, that is static in nature, and is only populated once and needs application restart to reload the certs.
	customizedTLSConfig := tls.Config{
		Certificates: []tls.Certificate{},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			cert, err := tls.LoadX509KeyPair("_test_data/localhost.crt", "_test_data/localhost.key")
			if err != nil {
				return nil, err
			}
			return &cert, nil
		},
	}

	didUseCallback := false
	acceptor.SetTLSConfig(&customizedTLSConfig)
	acceptor.SetNewListenerCallback(func(address string, tlsConfig *tls.Config) (net.Listener, error) {
		didUseCallback = true
		assert.Equal(t, &customizedTLSConfig, tlsConfig)
		return tls.Listen("tcp", address, tlsConfig)
	})
	_, err = startForTest(t, acceptor)
	assert.NoError(t, err)
	assert.Len(t, acceptor.listeners, 1)

	conn, err := tls.Dial("tcp", "localhost:5001", &tls.Config{
		InsecureSkipVerify: true,
	})
	require.NoError(t, err)
	assert.NotNil(t, conn)
	assert.True(t, didUseCallback)
	defer conn.Close()
}

// TestAcceptor_RunRetryReloadsTLSConfig checks that a Run retried after a
// failed start builds its TLS configuration again from the settings it loads,
// rather than reusing the configuration the failed Run built.
func TestAcceptor_RunRetryReloadsTLSConfig(t *testing.T) {
	const port = 5011

	settingsWithTLSVersion := func(minVersion string) *Settings {
		settings := NewSettings()
		settings.GlobalSettings().Set(config.SocketAcceptPort, strconv.Itoa(port))
		settings.GlobalSettings().Set(config.HeartBtInt, "30")
		settings.GlobalSettings().Set(config.SocketUseSSL, "Y")
		settings.GlobalSettings().Set(config.SocketMinimumTLSVersion, minVersion)

		sessionSettings := NewSessionSettings()
		sessionSettings.Set(config.BeginString, BeginStringFIX42)
		sessionSettings.Set(config.SenderCompID, "sender")
		sessionSettings.Set(config.TargetCompID, "target")
		_, err := settings.AddSession(sessionSettings)
		require.NoError(t, err)
		return settings
	}

	source := newTestSource(settingsWithTLSVersion("TLS12"))
	acceptor, err := NewAcceptor(&benchApp{}, NewMemoryStoreFactory(), source.load, NewNullLogFactory(), WithRegistry(NewRegistry()))
	require.NoError(t, err)

	var seen []*tls.Config
	acceptor.SetNewListenerCallback(func(address string, tlsConfig *tls.Config) (net.Listener, error) {
		seen = append(seen, tlsConfig)
		if len(seen) == 1 {
			return nil, errors.New("listen failed")
		}
		return net.Listen("tcp", address)
	})

	_, err = startForTest(t, acceptor)
	require.Error(t, err)
	require.Len(t, seen, 1)
	require.NotNil(t, seen[0])
	assert.Equal(t, uint16(tls.VersionTLS12), seen[0].MinVersion)

	// The failed Run's TLS config must not be kept: the retry loads the
	// settings again and builds the TLS config from them.
	source.set(settingsWithTLSVersion("TLS13"))
	_, err = startForTest(t, acceptor)
	require.NoError(t, err)
	require.Len(t, seen, 2)
	require.NotNil(t, seen[1])
	assert.Equal(t, uint16(tls.VersionTLS13), seen[1].MinVersion)
}

func TestAcceptor_TCPProxy(t *testing.T) {
	const proxyHeader = "PROXY TCP4 192.0.2.10 127.0.0.1 40000 5001\r\n"

	logon := func() []byte {
		msg := NewMessage()
		msg.Header.
			SetField(tagBeginString, FIXString(BeginStringFIX42)).
			SetField(tagSenderCompID, FIXString("target")).
			SetField(tagTargetCompID, FIXString("sender")).
			SetField(tagSendingTime, FIXUTCTimestamp{Time: time.Now()}).
			SetField(tagMsgSeqNum, FIXInt(1)).
			SetField(tagMsgType, FIXString(msgTypeLogon))
		msg.Body.
			SetField(tagEncryptMethod, FIXString("0")).
			SetField(tagHeartBtInt, FIXInt(30))
		return msg.build()
	}

	startAcceptor := func(t *testing.T) (*Acceptor, SessionID) {
		sessionSettings := NewSessionSettings()
		sessionSettings.Set(config.BeginString, BeginStringFIX42)
		sessionSettings.Set(config.SenderCompID, "sender")
		sessionSettings.Set(config.TargetCompID, "target")
		sessionSettings.Set(config.HeartBtInt, "30")

		settings := NewSettings()
		settings.GlobalSettings().Set(config.SocketAcceptPort, "5001")
		settings.GlobalSettings().Set(config.UseTCPProxy, "Y")
		sessionID, err := settings.AddSession(sessionSettings)
		require.NoError(t, err)

		acceptor, err := NewAcceptor(&benchApp{}, NewMemoryStoreFactory(), StaticSettings(settings), NewNullLogFactory())
		require.NoError(t, err)
		_, err = startForTest(t, acceptor)
		require.NoError(t, err)
		return acceptor, sessionID
	}

	t.Run("connection with PROXY header reports the client address", func(t *testing.T) {
		acceptor, sessionID := startAcceptor(t)

		conn, err := net.Dial("tcp", "127.0.0.1:5001")
		require.NoError(t, err)
		defer conn.Close()
		_, err = conn.Write(append([]byte(proxyHeader), logon()...))
		require.NoError(t, err)

		assert.Eventually(t, func() bool {
			addr, ok := acceptor.RemoteAddr(sessionID)
			return ok && addr.String() == "192.0.2.10:40000"
		}, 2*time.Second, 10*time.Millisecond)
	})

	t.Run("connection without PROXY header is rejected", func(t *testing.T) {
		acceptor, sessionID := startAcceptor(t)

		conn, err := net.Dial("tcp", "127.0.0.1:5001")
		require.NoError(t, err)
		defer conn.Close()
		_, err = conn.Write(logon())
		require.NoError(t, err)

		// The acceptor closes the connection without answering the logon.
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(2*time.Second)))
		_, err = conn.Read(make([]byte, 1))
		assert.ErrorIs(t, err, io.EOF)

		_, ok := acceptor.RemoteAddr(sessionID)
		assert.False(t, ok)
	})
}

// startDynamicAcceptor starts an acceptor on port 5001 that accepts dynamic
// sessions, giving each one its own qualifier.
func startDynamicAcceptor(t *testing.T) (*Acceptor, func()) {
	t.Helper()

	sessionSettings := NewSessionSettings()
	sessionSettings.Set(config.BeginString, BeginStringFIX42)
	sessionSettings.Set(config.SenderCompID, "sender")
	sessionSettings.Set(config.TargetCompID, "target")

	settings := NewSettings()
	settings.GlobalSettings().Set(config.SocketAcceptPort, "5001")
	settings.GlobalSettings().Set(config.HeartBtInt, "30")
	settings.GlobalSettings().Set(config.LogoutTimeout, "1")
	settings.GlobalSettings().Set(config.DynamicSessions, "Y")
	settings.GlobalSettings().Set(config.DynamicQualifier, "Y")
	_, err := settings.AddSession(sessionSettings)
	require.NoError(t, err)

	acceptor, err := NewAcceptor(&benchApp{}, NewMemoryStoreFactory(), StaticSettings(settings), NewNullLogFactory())
	require.NoError(t, err)
	stop, err := startForTest(t, acceptor)
	require.NoError(t, err)
	return acceptor, stop
}

// dynamicLogon builds a logon for a session the acceptor only knows dynamically.
func dynamicLogon() []byte {
	msg := NewMessage()
	msg.Header.
		SetField(tagBeginString, FIXString(BeginStringFIX42)).
		SetField(tagSenderCompID, FIXString("dynamic-client")).
		SetField(tagTargetCompID, FIXString("dynamic-server")).
		SetField(tagSendingTime, FIXUTCTimestamp{Time: time.Now()}).
		SetField(tagMsgSeqNum, FIXInt(1)).
		SetField(tagMsgType, FIXString(msgTypeLogon))
	msg.Body.
		SetField(tagEncryptMethod, FIXString("0")).
		SetField(tagHeartBtInt, FIXInt(30))
	return msg.build()
}

func TestAcceptor_DynamicQualifierConcurrentLogons(t *testing.T) {
	const connections = 20

	acceptor, _ := startDynamicAcceptor(t)

	// Every connection logs on with the same CompIDs at once, so each one relies
	// on the dynamic qualifier to get its own session.
	var wg sync.WaitGroup
	for range connections {
		wg.Go(func() {
			conn, err := net.Dial("tcp", "127.0.0.1:5001")
			if !assert.NoError(t, err) {
				return
			}
			t.Cleanup(func() { conn.Close() })
			_, err = conn.Write(dynamicLogon())
			assert.NoError(t, err)
		})
	}
	wg.Wait()

	assert.Eventually(t, func() bool {
		for q := 1; q <= connections; q++ {
			sessionID := SessionID{
				BeginString:  BeginStringFIX42,
				SenderCompID: "dynamic-server",
				TargetCompID: "dynamic-client",
				Qualifier:    strconv.Itoa(q),
			}
			if _, ok := acceptor.RemoteAddr(sessionID); !ok {
				return false
			}
		}
		return true
	}, 5*time.Second, 10*time.Millisecond)
}

func TestAcceptor_StopClosesConnections(t *testing.T) {
	acceptor, stop := startDynamicAcceptor(t)

	// One connection never sends a logon, so it is still waiting for its first
	// message when the acceptor stops.
	idle, err := net.Dial("tcp", "127.0.0.1:5001")
	require.NoError(t, err)
	defer idle.Close()

	loggedOn, err := net.Dial("tcp", "127.0.0.1:5001")
	require.NoError(t, err)
	defer loggedOn.Close()
	_, err = loggedOn.Write(dynamicLogon())
	require.NoError(t, err)

	sessionID := SessionID{
		BeginString:  BeginStringFIX42,
		SenderCompID: "dynamic-server",
		TargetCompID: "dynamic-client",
		Qualifier:    "1",
	}
	require.Eventually(t, func() bool {
		_, ok := acceptor.RemoteAddr(sessionID)
		return ok
	}, 2*time.Second, 10*time.Millisecond)

	stopped := make(chan struct{})
	go func() {
		stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("acceptor did not shut down after its context was cancelled")
	}

	// Stop only returns once every connection has been handled, so both have
	// been closed by now.
	for _, conn := range []net.Conn{idle, loggedOn} {
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(time.Second)))
		_, err := io.Copy(io.Discard, conn)
		assert.NoError(t, err, "connection should have been closed by the acceptor")
	}
}

func TestCheckDynamicSessionID(t *testing.T) {
	valid := SessionID{BeginString: BeginStringFIX42, SenderCompID: "SERVER", TargetCompID: "client_1.a-b", TargetSubID: "DESK2"}
	assert.NoError(t, checkDynamicSessionID(valid))

	for _, mutate := range []func(*SessionID){
		func(id *SessionID) { id.TargetCompID = "/../../../tmp/x" },
		func(id *SessionID) { id.TargetCompID = `..\x` },
		func(id *SessionID) { id.TargetSubID = "a/b" },
		func(id *SessionID) { id.SenderLocationID = "a b" },
		func(id *SessionID) { id.BeginString = "FIX.4.2\n" },
		func(id *SessionID) { id.TargetCompID = "" },
		func(id *SessionID) { id.TargetCompID = strings.Repeat("A", maxDynamicSessionIDLength+1) },
	} {
		id := valid
		mutate(&id)
		assert.Error(t, checkDynamicSessionID(id), "%#v", id)
	}
}

// recordingStoreFactory is a memory store factory that records the SessionIDs
// it creates stores for.
type recordingStoreFactory struct {
	mu      sync.Mutex
	created []SessionID
}

func (f *recordingStoreFactory) Create(sessionID SessionID, settings *SessionSettings) (MessageStore, error) {
	f.mu.Lock()
	f.created = append(f.created, sessionID)
	f.mu.Unlock()
	return NewMemoryStoreFactory().Create(sessionID, settings)
}

func TestAcceptor_DynamicSessionRefusesUnsafeID(t *testing.T) {
	sessionSettings := NewSessionSettings()
	sessionSettings.Set(config.BeginString, BeginStringFIX42)
	sessionSettings.Set(config.SenderCompID, "SERVER")
	sessionSettings.Set(config.TargetCompID, "CLIENT")

	settings := NewSettings()
	settings.GlobalSettings().Set(config.SocketAcceptPort, "5002")
	settings.GlobalSettings().Set(config.HeartBtInt, "30")
	settings.GlobalSettings().Set(config.LogoutTimeout, "1")
	settings.GlobalSettings().Set(config.DynamicSessions, "Y")
	_, err := settings.AddSession(sessionSettings)
	require.NoError(t, err)

	stores := &recordingStoreFactory{}
	acceptor, err := NewAcceptor(&benchApp{}, stores, StaticSettings(settings), NewNullLogFactory(), WithRegistry(NewRegistry()))
	require.NoError(t, err)
	_, err = startForTest(t, acceptor)
	require.NoError(t, err)

	conn, err := net.Dial("tcp", "127.0.0.1:5002")
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })

	logon := NewMessage()
	logon.Header.
		SetField(tagBeginString, FIXString(BeginStringFIX42)).
		SetField(tagSenderCompID, FIXString("/../../../tmp/x")).
		SetField(tagTargetCompID, FIXString("SERVER")).
		SetField(tagSendingTime, FIXUTCTimestamp{Time: time.Now()}).
		SetField(tagMsgSeqNum, FIXInt(1)).
		SetField(tagMsgType, FIXString(msgTypeLogon))
	logon.Body.
		SetField(tagEncryptMethod, FIXString("0")).
		SetField(tagHeartBtInt, FIXInt(30))
	_, err = conn.Write(logon.build())
	require.NoError(t, err)

	// The acceptor closes the connection without answering once it has
	// refused the session.
	require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
	_, err = conn.Read(make([]byte, 1024))
	require.ErrorIs(t, err, io.EOF)

	stores.mu.Lock()
	defer stores.mu.Unlock()
	for _, id := range stores.created {
		assert.NotEqual(t, "/../../../tmp/x", id.TargetCompID, "store created for %v", id)
	}
}

func TestAcceptor_MessageSizeAndReadTimeoutSettings(t *testing.T) {
	tests := []struct {
		setting string
		value   string
		valid   bool
	}{
		{config.MaxMessageSize, "2048", true},
		{config.MaxMessageSize, "0", false},
		{config.MaxMessageSize, "-1", false},
		{config.MaxMessageSize, "a", false},
		{config.SocketReadTimeout, "500ms", true},
		{config.SocketReadTimeout, "5", true},
		{config.SocketReadTimeout, "0", false},
		{config.SocketReadTimeout, "-1s", false},
		{config.SocketReadTimeout, "a", false},
	}

	for _, test := range tests {
		t.Run(test.setting+"="+test.value, func(t *testing.T) {
			settings := NewSettings()
			settings.GlobalSettings().Set(config.SocketAcceptPort, "5003")
			settings.GlobalSettings().Set(test.setting, test.value)

			acceptor, err := NewAcceptor(&benchApp{}, NewMemoryStoreFactory(), StaticSettings(settings), NewNullLogFactory())
			require.NoError(t, err)
			_, err = startForTest(t, acceptor)
			if test.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestAcceptor_FirstMessageLimits(t *testing.T) {
	logon := func() []byte {
		msg := NewMessage()
		msg.Header.
			SetField(tagBeginString, FIXString(BeginStringFIX42)).
			SetField(tagSenderCompID, FIXString("target")).
			SetField(tagTargetCompID, FIXString("sender")).
			SetField(tagSendingTime, FIXUTCTimestamp{Time: time.Now()}).
			SetField(tagMsgSeqNum, FIXInt(1)).
			SetField(tagMsgType, FIXString(msgTypeLogon))
		msg.Body.
			SetField(tagEncryptMethod, FIXString("0")).
			SetField(tagHeartBtInt, FIXInt(30))
		return msg.build()
	}

	// startAcceptor starts an acceptor on port 5003 with the given global and
	// session settings, and connects to it.
	startAcceptor := func(t *testing.T, global, session map[string]string) (*Acceptor, SessionID, net.Conn) {
		sessionSettings := NewSessionSettings()
		sessionSettings.Set(config.BeginString, BeginStringFIX42)
		sessionSettings.Set(config.SenderCompID, "sender")
		sessionSettings.Set(config.TargetCompID, "target")
		sessionSettings.Set(config.HeartBtInt, "30")
		for k, v := range session {
			sessionSettings.Set(k, v)
		}

		settings := NewSettings()
		settings.GlobalSettings().Set(config.SocketAcceptPort, "5003")
		for k, v := range global {
			settings.GlobalSettings().Set(k, v)
		}
		sessionID, err := settings.AddSession(sessionSettings)
		require.NoError(t, err)

		acceptor, err := NewAcceptor(&benchApp{}, NewMemoryStoreFactory(), StaticSettings(settings), NewNullLogFactory(), WithRegistry(NewRegistry()))
		require.NoError(t, err)
		_, err = startForTest(t, acceptor)
		require.NoError(t, err)

		conn, err := net.Dial("tcp", "127.0.0.1:5003")
		require.NoError(t, err)
		t.Cleanup(func() { conn.Close() })
		return acceptor, sessionID, conn
	}

	// requireClosed checks the acceptor closes conn without answering, well
	// before the test's own deadline.
	requireClosed := func(t *testing.T, conn net.Conn) {
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(5*time.Second)))
		_, err := conn.Read(make([]byte, 1))
		require.ErrorIs(t, err, io.EOF)
	}

	t.Run("connection that sends nothing is closed", func(t *testing.T) {
		_, _, conn := startAcceptor(t, map[string]string{config.SocketReadTimeout: "200ms"}, nil)

		start := time.Now()
		requireClosed(t, conn)
		assert.Less(t, time.Since(start), 2*time.Second)
	})

	t.Run("BodyLength over the global limit closes the connection", func(t *testing.T) {
		_, _, conn := startAcceptor(t, map[string]string{config.MaxMessageSize: "1024"}, nil)

		_, err := conn.Write([]byte("8=FIX.4.2\x019=2000000000\x0135=A\x01"))
		require.NoError(t, err)
		requireClosed(t, conn)
	})

	t.Run("Logon over the session limit closes the connection", func(t *testing.T) {
		msg := logon()
		acceptor, sessionID, conn := startAcceptor(t, nil, map[string]string{config.MaxMessageSize: strconv.Itoa(len(msg) - 1)})

		_, err := conn.Write(msg)
		require.NoError(t, err)
		requireClosed(t, conn)

		_, ok := acceptor.RemoteAddr(sessionID)
		assert.False(t, ok)
	})

	t.Run("Logon within the limits is accepted", func(t *testing.T) {
		msg := logon()
		acceptor, sessionID, conn := startAcceptor(t,
			map[string]string{config.SocketReadTimeout: "200ms"},
			map[string]string{config.MaxMessageSize: strconv.Itoa(len(msg))})

		_, err := conn.Write(msg)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			_, ok := acceptor.RemoteAddr(sessionID)
			return ok
		}, 2*time.Second, 10*time.Millisecond)

		// The first-message deadline no longer applies once logged on.
		time.Sleep(400 * time.Millisecond)
		_, ok := acceptor.RemoteAddr(sessionID)
		assert.True(t, ok)
	})
}

// A peer that logs on and then stops reading, while sending messages the
// session must answer, is disconnected once a write has waited
// SocketWriteTimeout, rather than leaving the session waiting for ever to
// send; and the acceptor still stops.
func TestAcceptor_DisconnectsPeerThatStopsReading(t *testing.T) {
	sessionSettings := NewSessionSettings()
	sessionSettings.Set(config.BeginString, BeginStringFIX42)
	sessionSettings.Set(config.SenderCompID, "SERVER")
	sessionSettings.Set(config.TargetCompID, "CLIENT")

	settings := NewSettings()
	settings.GlobalSettings().Set(config.SocketAcceptPort, "5005")
	settings.GlobalSettings().Set(config.SocketWriteTimeout, "200ms")
	_, err := settings.AddSession(sessionSettings)
	require.NoError(t, err)

	log := &textLog{}
	acceptor, err := NewAcceptor(&benchApp{}, NewMemoryStoreFactory(), StaticSettings(settings), textLogFactory{log}, WithRegistry(NewRegistry()))
	require.NoError(t, err)
	stop, err := startForTest(t, acceptor)
	require.NoError(t, err)

	conn, err := net.Dial("tcp", "127.0.0.1:5005")
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	// Shrink what the connection buffers for us, so the session's sends
	// fill it quickly.
	require.NoError(t, conn.(*net.TCPConn).SetReadBuffer(4096))

	sendingTime := func() string { return "52=" + time.Now().UTC().Format("20060102-15:04:05.000") }
	_, err = conn.Write([]byte(wireMessage("8=FIX.4.2", "35=A", "49=CLIENT", "56=SERVER", "34=1", sendingTime(), "98=0", "108=30")))
	require.NoError(t, err)

	// Each TestRequest is answered with a Heartbeat that echoes its
	// TestReqID, which we never read.
	testReqID := strings.Repeat("x", 64<<10)
	sendErr := make(chan error, 1)
	go func() {
		for seqNum := 2; seqNum < 200; seqNum++ {
			msg := wireMessage("8=FIX.4.2", "35=1", "49=CLIENT", "56=SERVER", "34="+strconv.Itoa(seqNum), sendingTime(), "112="+testReqID)
			if _, err := conn.Write([]byte(msg)); err != nil {
				sendErr <- err
				return
			}
		}
		sendErr <- nil
	}()

	require.Eventually(t, func() bool {
		return strings.Contains(log.String(), "i/o timeout")
	}, 10*time.Second, 10*time.Millisecond, "the session's writes never timed out:\n%s", log.String())
	require.Eventually(t, func() bool {
		return strings.Contains(log.String(), "Disconnected")
	}, 5*time.Second, 10*time.Millisecond)

	stopDone := make(chan struct{})
	go func() {
		stop()
		close(stopDone)
	}()
	select {
	case <-stopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("acceptor did not shut down after its context was cancelled")
	}
}

// failingListener returns errs from Accept, one per call, before accepting
// from the listener it wraps.
type failingListener struct {
	net.Listener
	mu       sync.Mutex
	errs     []error
	accepted int
}

func (l *failingListener) Accept() (net.Conn, error) {
	l.mu.Lock()
	if len(l.errs) > 0 {
		err := l.errs[0]
		l.errs = l.errs[1:]
		l.mu.Unlock()
		return nil, err
	}
	l.mu.Unlock()
	conn, err := l.Listener.Accept()
	if err == nil {
		l.mu.Lock()
		l.accepted++
		l.mu.Unlock()
	}
	return conn, err
}

func (l *failingListener) acceptedCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.accepted
}

// globalEventLogFactory records the events logged to the global log.
type globalEventLogFactory struct {
	nullLogFactory
	mu     sync.Mutex
	events []string
}

func (f *globalEventLogFactory) Create(*SessionSettings) (Log, error) {
	return globalEventLog{factory: f}, nil
}

func (f *globalEventLogFactory) logged() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.events)
}

type globalEventLog struct {
	nullLog
	factory *globalEventLogFactory
}

func (l globalEventLog) OnEvent(s string) {
	l.factory.mu.Lock()
	defer l.factory.mu.Unlock()
	l.factory.events = append(l.factory.events, s)
}

func (l globalEventLog) OnEventf(format string, a ...any) { l.OnEvent(fmt.Sprintf(format, a...)) }

// newFailingAcceptor returns an acceptor listening on port whose listener
// returns errs from Accept before accepting connections.
func newFailingAcceptor(t *testing.T, port int, errs ...error) (*Acceptor, *failingListener, *globalEventLogFactory) {
	t.Helper()
	settings := lifecycleSettings("SERVER", "CLIENT", map[string]string{
		config.SocketAcceptPort: strconv.Itoa(port),
		config.HeartBtInt:       "30",
	})
	logs := &globalEventLogFactory{}
	acceptor, err := NewAcceptor(&benchApp{}, NewMemoryStoreFactory(), StaticSettings(settings), logs, WithRegistry(NewRegistry()))
	require.NoError(t, err)
	listener := &failingListener{errs: errs}
	acceptor.SetNewListenerCallback(func(address string, _ *tls.Config) (net.Listener, error) {
		l, err := net.Listen("tcp", address)
		listener.Listener = l
		return listener, err
	})
	return acceptor, listener, logs
}

// TestAcceptor_RetriesTemporaryAcceptErrors checks that an Accept error that
// may clear up by itself, such as running out of file descriptors, is logged
// and retried, rather than stopping the acceptor accepting connections.
func TestAcceptor_RetriesTemporaryAcceptErrors(t *testing.T) {
	const port = 5012
	emfile := &net.OpError{Op: "accept", Net: "tcp", Err: os.NewSyscallError("accept", syscall.EMFILE)}
	acceptor, listener, logs := newFailingAcceptor(t, port, emfile, emfile)
	run := runForTest(t, acceptor)
	select {
	case <-acceptor.Ready():
	case <-run.done:
		t.Fatalf("Run returned %v", run.err)
	}

	conn, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	require.NoError(t, err)
	defer conn.Close()
	require.Eventually(t, func() bool { return listener.acceptedCount() == 1 }, 2*time.Second, 10*time.Millisecond)

	var retried int
	for _, event := range logs.logged() {
		if strings.Contains(event, "retrying") && strings.Contains(event, "too many open files") {
			retried++
		}
	}
	assert.Equal(t, 2, retried)
	select {
	case <-run.done:
		t.Fatalf("Run returned %v", run.err)
	default:
	}
}

// TestAcceptor_RunReturnsAcceptError checks that an Accept error that is not
// temporary is logged and shuts the acceptor down, with Run returning it, so
// that the application can tell the acceptor has stopped accepting
// connections.
func TestAcceptor_RunReturnsAcceptError(t *testing.T) {
	const port = 5013
	broken := errors.New("listener broken")
	acceptor, _, logs := newFailingAcceptor(t, port, broken)
	run := runForTest(t, acceptor)

	select {
	case <-run.done:
		run.handled = true
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after Accept failed")
	}
	require.ErrorIs(t, run.err, broken)
	assert.True(t, isClosed(acceptor.Ready()))
	assert.True(t, slices.ContainsFunc(logs.logged(), func(event string) bool {
		return strings.Contains(event, "Stopped accepting connections") && strings.Contains(event, "listener broken")
	}))

	// The port is no longer open.
	_, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	assert.Error(t, err)
}

// sessionTextLogFactory gives every session log, but not the global log.
type sessionTextLogFactory struct {
	nullLogFactory
	log *textLog
}

func (f sessionTextLogFactory) CreateSessionLog(SessionID, *SessionSettings) (Log, error) {
	return f.log, nil
}

// An acceptor warns in the session log when a TLS connection logs on without
// post-quantum key exchange.
func TestAcceptorWarnsWithoutPostQuantumKeyExchange(t *testing.T) {
	const port = 5021

	for _, tt := range []struct {
		name   string
		curves []tls.CurveID
		warn   bool
	}{
		{name: "post-quantum"},
		{name: "classical", curves: []tls.CurveID{tls.X25519}, warn: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			settings := lifecycleSettings("SERVER", "CLIENT", map[string]string{
				config.SocketAcceptPort:      strconv.Itoa(port),
				config.SocketUseSSL:          "Y",
				config.SocketPrivateKeyFile:  "_test_data/localhost.key",
				config.SocketCertificateFile: "_test_data/localhost.crt",
			})
			log := &textLog{}
			acceptor, err := NewAcceptor(&benchApp{}, NewMemoryStoreFactory(), StaticSettings(settings), sessionTextLogFactory{log: log}, WithRegistry(NewRegistry()))
			require.NoError(t, err)
			stop, err := startForTest(t, acceptor)
			require.NoError(t, err)
			defer stop()

			conn, err := tls.Dial("tcp", "127.0.0.1:"+strconv.Itoa(port), &tls.Config{InsecureSkipVerify: true, CurvePreferences: tt.curves})
			require.NoError(t, err)
			defer conn.Close()

			sendingTime := "52=" + time.Now().UTC().Format("20060102-15:04:05.000")
			_, err = conn.Write([]byte(wireMessage("8=FIX.4.2", "35=A", "49=CLIENT", "56=SERVER", "34=1", sendingTime, "98=0", "108=30")))
			require.NoError(t, err)

			// The session logs the Logon once it has the connection, after
			// any warning.
			require.Eventually(t, func() bool {
				return strings.Contains(log.String(), "35=A")
			}, 5*time.Second, 10*time.Millisecond, "the session never received the Logon:\n%s", log.String())
			if tt.warn {
				assert.Contains(t, log.String(), "Warning: TLS connection does not use post-quantum key exchange (version TLS 1.3, key exchange X25519,")
			} else {
				assert.NotContains(t, log.String(), "Warning:")
			}
		})
	}
}
