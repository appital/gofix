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
	"net"
	"os"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/appital/gofix/config"
)

type TLSTestSuite struct {
	suite.Suite
	settings                                   *Settings
	PrivateKeyFile, CertificateFile, CAFile    string
	PrivateKeyBytes, CertificateBytes, CABytes []byte
}

func TestTLSTestSuite(t *testing.T) {
	suite.Run(t, new(TLSTestSuite))
}

func (s *TLSTestSuite) SetupTest() {
	s.settings = NewSettings()
	s.PrivateKeyFile = "_test_data/localhost.key"
	s.CertificateFile = "_test_data/localhost.crt"
	s.CAFile = "_test_data/ca.crt"

	privateKeyBytes, err := os.ReadFile(s.PrivateKeyFile)
	s.Require().NoError(err)
	s.PrivateKeyBytes = privateKeyBytes

	certificateBytes, err := os.ReadFile(s.CertificateFile)
	s.Require().NoError(err)
	s.CertificateBytes = certificateBytes

	caBytes, err := os.ReadFile(s.CAFile)
	s.Require().NoError(err)
	s.CABytes = caBytes
}

func (s *TLSTestSuite) TestLoadTLSNoSettings() {
	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Nil(tlsConfig)
	s.Nil(err)
}

func (s *TLSTestSuite) TestLoadTLSMissingKeyOrCert() {
	s.settings.GlobalSettings().Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
	_, err := loadTLSConfig(s.settings.GlobalSettings())
	s.NotNil(err)
	s.EqualError(err, "Conditionally Required Setting: SocketCertificateFile")

	s.SetupTest()
	s.settings.GlobalSettings().Set(config.SocketCertificateFile, s.CertificateFile)
	_, err = loadTLSConfig(s.settings.GlobalSettings())
	s.NotNil(err)
	s.EqualError(err, "Conditionally Required Setting: SocketPrivateKeyFile")
}

func (s *TLSTestSuite) TestLoadTLSInvalidKeyOrCert() {
	s.settings.GlobalSettings().Set(config.SocketPrivateKeyFile, "blah")
	s.settings.GlobalSettings().Set(config.SocketCertificateFile, "foo")
	_, err := loadTLSConfig(s.settings.GlobalSettings())
	s.NotNil(err)
	s.EqualError(err, "failed to load key pair: open foo: no such file or directory")
}

func (s *TLSTestSuite) TestLoadTLSNoCA() {
	s.settings.GlobalSettings().Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
	s.settings.GlobalSettings().Set(config.SocketCertificateFile, s.CertificateFile)

	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Nil(err)
	s.NotNil(tlsConfig)

	s.Len(tlsConfig.Certificates, 1)
	s.Nil(tlsConfig.RootCAs)
	s.Nil(tlsConfig.ClientCAs)
	s.Equal(tls.RequireAndVerifyClientCert, tlsConfig.ClientAuth)
}

func (s *TLSTestSuite) TestLoadTLSWithBadCA() {
	s.settings.GlobalSettings().Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
	s.settings.GlobalSettings().Set(config.SocketCertificateFile, s.CertificateFile)
	s.settings.GlobalSettings().Set(config.SocketCAFile, "bar")

	_, err := loadTLSConfig(s.settings.GlobalSettings())
	s.NotNil(err)
	s.EqualError(err, "failed to read CA bundle: open bar: no such file or directory")
}

func (s *TLSTestSuite) TestLoadTLSWithCA() {
	s.settings.GlobalSettings().Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
	s.settings.GlobalSettings().Set(config.SocketCertificateFile, s.CertificateFile)
	s.settings.GlobalSettings().Set(config.SocketCAFile, s.CAFile)

	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Nil(err)
	s.NotNil(tlsConfig)

	s.Len(tlsConfig.Certificates, 1)
	s.NotNil(tlsConfig.RootCAs)
	s.NotNil(tlsConfig.ClientCAs)
	s.Equal(tls.RequireAndVerifyClientCert, tlsConfig.ClientAuth)
}

func (s *TLSTestSuite) TestLoadTLSWithOnlyCA() {
	s.settings.GlobalSettings().Set(config.SocketUseSSL, "Y")
	s.settings.GlobalSettings().Set(config.SocketCAFile, s.CAFile)

	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Nil(err)
	s.NotNil(tlsConfig)

	s.NotNil(tlsConfig.RootCAs)
	s.NotNil(tlsConfig.ClientCAs)
}

func (s *TLSTestSuite) TestLoadTLSWithoutSSLWithOnlyCA() {
	s.settings.GlobalSettings().Set(config.SocketCAFile, s.CAFile)

	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Nil(err)
	s.Nil(tlsConfig)
}

func (s *TLSTestSuite) TestLoadTLSAllowSkipClientCerts() {
	s.settings.GlobalSettings().Set(config.SocketUseSSL, "Y")

	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Nil(err)
	s.NotNil(tlsConfig)

	s.Equal(tls.NoClientCert, tlsConfig.ClientAuth)
}

func (s *TLSTestSuite) TestServerNameUseSSL() {
	s.settings.GlobalSettings().Set(config.SocketUseSSL, "Y")
	s.settings.GlobalSettings().Set(config.SocketServerName, "DummyServerNameUseSSL")

	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Nil(err)
	s.NotNil(tlsConfig)
	s.Equal("DummyServerNameUseSSL", tlsConfig.ServerName)
}

func (s *TLSTestSuite) TestServerNameWithCerts() {
	s.settings.GlobalSettings().Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
	s.settings.GlobalSettings().Set(config.SocketCertificateFile, s.CertificateFile)
	s.settings.GlobalSettings().Set(config.SocketServerName, "DummyServerNameWithCerts")

	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Nil(err)
	s.NotNil(tlsConfig)
	s.Equal("DummyServerNameWithCerts", tlsConfig.ServerName)
}

func (s *TLSTestSuite) TestInsecureSkipVerify() {
	s.settings.GlobalSettings().Set(config.SocketInsecureSkipVerify, "Y")

	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Nil(err)
	s.Nil(tlsConfig)
}

func (s *TLSTestSuite) TestInsecureSkipVerifyWithUseSSL() {
	s.settings.GlobalSettings().Set(config.SocketUseSSL, "Y")
	s.settings.GlobalSettings().Set(config.SocketInsecureSkipVerify, "Y")

	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Nil(err)
	s.NotNil(tlsConfig)

	s.True(tlsConfig.InsecureSkipVerify)
}

func (s *TLSTestSuite) TestInsecureSkipVerifyAndCerts() {
	s.settings.GlobalSettings().Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
	s.settings.GlobalSettings().Set(config.SocketCertificateFile, s.CertificateFile)
	s.settings.GlobalSettings().Set(config.SocketInsecureSkipVerify, "Y")

	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Nil(err)
	s.NotNil(tlsConfig)

	s.True(tlsConfig.InsecureSkipVerify)
	s.Len(tlsConfig.Certificates, 1)
}

func (s *TLSTestSuite) TestDefaultTLSConfig() {
	s.settings.GlobalSettings().Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
	s.settings.GlobalSettings().Set(config.SocketCertificateFile, s.CertificateFile)

	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Nil(err)
	s.NotNil(tlsConfig)
	s.Equal(uint16(tls.VersionTLS12), tlsConfig.MinVersion)
	s.Nil(tlsConfig.CurvePreferences)
}

func (s *TLSTestSuite) TestMinimumTLSVersion() {
	s.settings.GlobalSettings().Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
	s.settings.GlobalSettings().Set(config.SocketCertificateFile, s.CertificateFile)

	// TLS12
	s.settings.GlobalSettings().Set(config.SocketMinimumTLSVersion, "TLS12")
	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())

	s.Nil(err)
	s.NotNil(tlsConfig)
	s.Equal(uint16(tls.VersionTLS12), tlsConfig.MinVersion)

	// TLS13
	s.settings.GlobalSettings().Set(config.SocketMinimumTLSVersion, "TLS13")
	tlsConfig, err = loadTLSConfig(s.settings.GlobalSettings())

	s.Nil(err)
	s.NotNil(tlsConfig)
	s.Equal(uint16(tls.VersionTLS13), tlsConfig.MinVersion)
}

func (s *TLSTestSuite) TestMinimumTLSVersionRejectsDeprecatedVersions() {
	s.settings.GlobalSettings().Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
	s.settings.GlobalSettings().Set(config.SocketCertificateFile, s.CertificateFile)

	for _, version := range []string{"SSL30", "TLS10", "TLS11", "bogus"} {
		s.settings.GlobalSettings().Set(config.SocketMinimumTLSVersion, version)
		_, err := loadTLSConfig(s.settings.GlobalSettings())
		s.EqualError(err, `"`+version+`" is invalid for SocketMinimumTLSVersion`)
	}
}

func (s *TLSTestSuite) TestVerifiedHandshake() {
	for _, version := range []string{"TLS12", "TLS13"} {
		s.Run(version, func() {
			acceptorSettings := NewSessionSettings()
			acceptorSettings.Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
			acceptorSettings.Set(config.SocketCertificateFile, s.CertificateFile)
			acceptorSettings.Set(config.SocketCAFile, s.CAFile)
			acceptorSettings.Set(config.SocketMinimumTLSVersion, version)
			acceptorConfig, err := loadTLSConfig(acceptorSettings)
			s.Require().NoError(err)

			initiatorSettings := NewSessionSettings()
			initiatorSettings.Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
			initiatorSettings.Set(config.SocketCertificateFile, s.CertificateFile)
			initiatorSettings.Set(config.SocketCAFile, s.CAFile)
			initiatorSettings.Set(config.SocketServerName, "localhost")
			initiatorSettings.Set(config.SocketMinimumTLSVersion, version)
			initiatorConfig, err := loadTLSConfig(initiatorSettings)
			s.Require().NoError(err)

			listener, err := tls.Listen("tcp", "127.0.0.1:0", acceptorConfig)
			s.Require().NoError(err)
			defer listener.Close()

			acceptErr := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					acceptErr <- err
					return
				}
				defer conn.Close()
				acceptErr <- conn.(*tls.Conn).Handshake()
			}()

			conn, err := tls.Dial("tcp", listener.Addr().String(), initiatorConfig)
			s.Require().NoError(err)
			defer conn.Close()
			s.Require().NoError(<-acceptErr)

			state := conn.ConnectionState()
			s.GreaterOrEqual(state.Version, acceptorConfig.MinVersion)
			s.Len(state.VerifiedChains, 1)
		})
	}
}

func (s *TLSTestSuite) TestVerifiedHandshakeRejectsClientWithoutCert() {
	acceptorSettings := NewSessionSettings()
	acceptorSettings.Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
	acceptorSettings.Set(config.SocketCertificateFile, s.CertificateFile)
	acceptorSettings.Set(config.SocketCAFile, s.CAFile)
	acceptorConfig, err := loadTLSConfig(acceptorSettings)
	s.Require().NoError(err)

	initiatorSettings := NewSessionSettings()
	initiatorSettings.Set(config.SocketUseSSL, "Y")
	initiatorSettings.Set(config.SocketCAFile, s.CAFile)
	initiatorSettings.Set(config.SocketServerName, "localhost")
	initiatorConfig, err := loadTLSConfig(initiatorSettings)
	s.Require().NoError(err)

	listener, err := tls.Listen("tcp", "127.0.0.1:0", acceptorConfig)
	s.Require().NoError(err)
	defer listener.Close()

	acceptErr := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			acceptErr <- err
			return
		}
		defer conn.Close()
		acceptErr <- conn.(*tls.Conn).Handshake()
	}()

	conn, err := net.Dial("tcp", listener.Addr().String())
	s.Require().NoError(err)
	client := tls.Client(conn, initiatorConfig)
	defer client.Close()
	_ = client.Handshake()

	s.ErrorContains(<-acceptErr, "client didn't provide a certificate")
}

func (s *TLSTestSuite) TestLoadTLSBytesMissingKeyOrCert() {
	s.settings.GlobalSettings().SetRaw(config.SocketPrivateKeyBytes, s.PrivateKeyBytes)
	_, err := loadTLSConfig(s.settings.GlobalSettings())
	s.NotNil(err)
	s.EqualError(err, "Conditionally Required Setting: SocketCertificateBytes")

	s.SetupTest()
	s.settings.GlobalSettings().SetRaw(config.SocketCertificateBytes, s.CertificateBytes)
	_, err = loadTLSConfig(s.settings.GlobalSettings())
	s.NotNil(err)
	s.EqualError(err, "Conditionally Required Setting: SocketPrivateKeyBytes")
}

func (s *TLSTestSuite) TestLoadTLSBytesInvalidKeyOrCert() {
	s.settings.GlobalSettings().SetRaw(config.SocketPrivateKeyBytes, s.PrivateKeyBytes)
	s.settings.GlobalSettings().SetRaw(config.SocketCertificateBytes, []byte("not a cert"))
	_, err := loadTLSConfig(s.settings.GlobalSettings())
	s.NotNil(err)
	s.EqualError(err, "failed to parse key pair: tls: failed to find any PEM data in certificate input")

	s.SetupTest()
	s.settings.GlobalSettings().SetRaw(config.SocketCertificateBytes, s.CertificateBytes)
	s.settings.GlobalSettings().SetRaw(config.SocketPrivateKeyBytes, []byte("not a key"))
	_, err = loadTLSConfig(s.settings.GlobalSettings())
	s.NotNil(err)
	s.EqualError(err, "failed to parse key pair: tls: failed to find any PEM data in key input")
}

func (s *TLSTestSuite) TestLoadTLSBytesNoCA() {
	s.settings.GlobalSettings().SetRaw(config.SocketPrivateKeyBytes, s.PrivateKeyBytes)
	s.settings.GlobalSettings().SetRaw(config.SocketCertificateBytes, s.CertificateBytes)

	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.NoError(err)
	s.NotNil(tlsConfig)

	s.Len(tlsConfig.Certificates, 1)
	s.Nil(tlsConfig.RootCAs)
	s.Nil(tlsConfig.ClientCAs)
	s.Equal(tls.RequireAndVerifyClientCert, tlsConfig.ClientAuth)
}

func (s *TLSTestSuite) TestLoadTLSBytesWithBadCA() {
	s.settings.GlobalSettings().SetRaw(config.SocketPrivateKeyBytes, s.PrivateKeyBytes)
	s.settings.GlobalSettings().SetRaw(config.SocketCertificateBytes, s.CertificateBytes)
	s.settings.GlobalSettings().SetRaw(config.SocketCABytes, []byte("bar"))

	_, err := loadTLSConfig(s.settings.GlobalSettings())
	s.NotNil(err)
	s.EqualError(err, "failed to parse CA bundle from raw bytes")
}

func (s *TLSTestSuite) TestLoadTLSBytesWithCA() {
	s.settings.GlobalSettings().SetRaw(config.SocketPrivateKeyBytes, s.PrivateKeyBytes)
	s.settings.GlobalSettings().SetRaw(config.SocketCertificateBytes, s.CertificateBytes)
	s.settings.GlobalSettings().SetRaw(config.SocketCABytes, s.CABytes)

	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Nil(err)
	s.NotNil(tlsConfig)

	s.Len(tlsConfig.Certificates, 1)
	s.NotNil(tlsConfig.RootCAs)
	s.NotNil(tlsConfig.ClientCAs)
	s.Equal(tls.RequireAndVerifyClientCert, tlsConfig.ClientAuth)
}

func (s *TLSTestSuite) TestLoadTLSBytesWithOnlyCA() {
	s.settings.GlobalSettings().Set(config.SocketUseSSL, "Y")
	s.settings.GlobalSettings().SetRaw(config.SocketCABytes, s.CABytes)

	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Nil(err)
	s.NotNil(tlsConfig)

	s.NotNil(tlsConfig.RootCAs)
	s.NotNil(tlsConfig.ClientCAs)
}

func (s *TLSTestSuite) TestServerNameWithCertsFromBytes() {
	s.settings.GlobalSettings().SetRaw(config.SocketPrivateKeyBytes, s.PrivateKeyBytes)
	s.settings.GlobalSettings().SetRaw(config.SocketCertificateBytes, s.CertificateBytes)
	s.settings.GlobalSettings().Set(config.SocketServerName, "DummyServerNameWithCerts")

	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Nil(err)
	s.NotNil(tlsConfig)
	s.Equal("DummyServerNameWithCerts", tlsConfig.ServerName)
}

func (s *TLSTestSuite) TestCurvePreferences() {
	s.settings.GlobalSettings().Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
	s.settings.GlobalSettings().Set(config.SocketCertificateFile, s.CertificateFile)

	s.settings.GlobalSettings().Set(config.SocketCurvePreferences, "X25519MLKEM768, X25519,CurveP256")
	tlsConfig, err := loadTLSConfig(s.settings.GlobalSettings())
	s.Require().NoError(err)
	s.Equal([]tls.CurveID{tls.X25519MLKEM768, tls.X25519, tls.CurveP256}, tlsConfig.CurvePreferences)

	s.settings.GlobalSettings().Set(config.SocketMinimumTLSVersion, "TLS13")
	s.settings.GlobalSettings().Set(config.SocketCurvePreferences, "SecP384r1MLKEM1024,SecP256r1MLKEM768,X25519MLKEM768")
	tlsConfig, err = loadTLSConfig(s.settings.GlobalSettings())
	s.Require().NoError(err)
	s.Equal([]tls.CurveID{tls.SecP384r1MLKEM1024, tls.SecP256r1MLKEM768, tls.X25519MLKEM768}, tlsConfig.CurvePreferences)
}

func (s *TLSTestSuite) TestCurvePreferencesRejectsInvalidNames() {
	s.settings.GlobalSettings().Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
	s.settings.GlobalSettings().Set(config.SocketCertificateFile, s.CertificateFile)

	for _, value := range []string{"", "X25519,", "x25519", "X448", "X25519MLKEM768,bogus"} {
		s.settings.GlobalSettings().Set(config.SocketCurvePreferences, value)
		_, err := loadTLSConfig(s.settings.GlobalSettings())
		s.EqualError(err, `"`+value+`" is invalid for SocketCurvePreferences`)
	}
}

func (s *TLSTestSuite) TestCurvePreferencesPostQuantumOnlyNeedsTLS13() {
	s.settings.GlobalSettings().Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
	s.settings.GlobalSettings().Set(config.SocketCertificateFile, s.CertificateFile)
	s.settings.GlobalSettings().Set(config.SocketCurvePreferences, "X25519MLKEM768")

	for _, minVersion := range []string{"", "TLS12"} {
		if minVersion != "" {
			s.settings.GlobalSettings().Set(config.SocketMinimumTLSVersion, minVersion)
		}
		_, err := loadTLSConfig(s.settings.GlobalSettings())
		s.EqualError(err, "SocketCurvePreferences=X25519MLKEM768 allows only post-quantum key exchange, which needs SocketMinimumTLSVersion=TLS13")
	}
}

// TestCurvePreferencesHandshake checks which key exchange two peers configured
// with SocketCurvePreferences negotiate, and that a peer requiring
// post-quantum key exchange refuses one that does not offer it.
func (s *TLSTestSuite) TestCurvePreferencesHandshake() {
	const (
		requirePQ = "X25519MLKEM768,SecP256r1MLKEM768,SecP384r1MLKEM1024"
		preferPQ  = "X25519MLKEM768,X25519,CurveP256"
		classical = "X25519,CurveP256"
	)

	for _, tt := range []struct {
		name                string
		acceptor, initiator string
		minVersion          string
		want                tls.CurveID
	}{
		{name: "defaults", want: tls.X25519MLKEM768},
		{name: "both require PQ", acceptor: requirePQ, initiator: requirePQ, minVersion: "TLS13", want: tls.X25519MLKEM768},
		{name: "acceptor requires PQ, initiator default", acceptor: requirePQ, minVersion: "TLS13", want: tls.X25519MLKEM768},
		{name: "initiator requires PQ, acceptor default", initiator: requirePQ, minVersion: "TLS13", want: tls.X25519MLKEM768},
		{name: "acceptor prefers PQ, initiator classical", acceptor: preferPQ, initiator: classical, want: tls.X25519},
		{name: "acceptor requires PQ, initiator classical", acceptor: requirePQ, initiator: classical, minVersion: "TLS13"},
		{name: "initiator requires PQ, acceptor classical", acceptor: classical, initiator: requirePQ, minVersion: "TLS13"},
	} {
		s.Run(tt.name, func() {
			load := func(curves string, initiator bool) *tls.Config {
				settings := NewSessionSettings()
				settings.Set(config.SocketPrivateKeyFile, s.PrivateKeyFile)
				settings.Set(config.SocketCertificateFile, s.CertificateFile)
				settings.Set(config.SocketCAFile, s.CAFile)
				if initiator {
					settings.Set(config.SocketServerName, "localhost")
				}
				if tt.minVersion != "" {
					settings.Set(config.SocketMinimumTLSVersion, tt.minVersion)
				}
				if curves != "" {
					settings.Set(config.SocketCurvePreferences, curves)
				}
				tlsConfig, err := loadTLSConfig(settings)
				s.Require().NoError(err)
				return tlsConfig
			}

			listener, err := tls.Listen("tcp", "127.0.0.1:0", load(tt.acceptor, false))
			s.Require().NoError(err)
			defer listener.Close()

			acceptErr := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					acceptErr <- err
					return
				}
				defer conn.Close()
				acceptErr <- conn.(*tls.Conn).Handshake()
			}()

			conn, err := tls.Dial("tcp", listener.Addr().String(), load(tt.initiator, true))
			serverErr := <-acceptErr
			if tt.want == 0 {
				s.Error(err)
				s.Error(serverErr)
				return
			}
			s.Require().NoError(err)
			defer conn.Close()
			s.Require().NoError(serverErr)
			s.Equal(tt.want, conn.ConnectionState().CurveID)
		})
	}
}

// A completed handshake without post-quantum key exchange is logged as a
// warning, and one with it, or a connection that is not TLS, is not.
func (s *TLSTestSuite) TestWarnIfNotPostQuantum() {
	for _, tt := range []struct {
		name   string
		client *tls.Config
		want   string
	}{
		{name: "post-quantum", client: &tls.Config{}},
		{name: "classical key exchange", client: &tls.Config{CurvePreferences: []tls.CurveID{tls.X25519}}, want: "version TLS 1.3, key exchange X25519,"},
		{name: "TLS 1.2", client: &tls.Config{MaxVersion: tls.VersionTLS12}, want: "version TLS 1.2,"},
	} {
		s.Run(tt.name, func() {
			certificate, err := tls.LoadX509KeyPair(s.CertificateFile, s.PrivateKeyFile)
			s.Require().NoError(err)
			listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{certificate}})
			s.Require().NoError(err)
			defer listener.Close()

			serverConn := make(chan net.Conn, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					serverConn <- nil
					return
				}
				_ = conn.(*tls.Conn).Handshake()
				serverConn <- conn
			}()

			tt.client.InsecureSkipVerify = true
			clientConn, err := tls.Dial("tcp", listener.Addr().String(), tt.client)
			s.Require().NoError(err)
			defer clientConn.Close()
			server := <-serverConn
			s.Require().NotNil(server)
			defer server.Close()

			for _, conn := range []net.Conn{clientConn, server} {
				log := &eventLog{}
				warnIfNotPostQuantum(log, conn)
				if tt.want == "" {
					s.Empty(log.events)
					continue
				}
				s.Require().Len(log.events, 1)
				s.Contains(log.events[0], "Warning: TLS connection does not use post-quantum key exchange")
				s.Contains(log.events[0], tt.want)
				s.Contains(log.events[0], config.SocketCurvePreferences)
			}
		})
	}

	s.Run("not TLS", func() {
		client, server := net.Pipe()
		defer client.Close()
		defer server.Close()
		log := &eventLog{}
		warnIfNotPostQuantum(log, client)
		s.Empty(log.events)
	})

	s.Run("handshake not complete", func() {
		client, server := net.Pipe()
		defer client.Close()
		defer server.Close()
		log := &eventLog{}
		warnIfNotPostQuantum(log, tls.Client(client, &tls.Config{}))
		s.Empty(log.events)
	})
}
