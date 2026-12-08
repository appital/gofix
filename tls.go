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
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"

	"github.com/appital/gofix/config"
)

func loadTLSConfig(settings *SessionSettings) (*tls.Config, error) {
	var err error
	allowSkipClientCerts := false
	if settings.HasSetting(config.SocketUseSSL) {
		allowSkipClientCerts, err = settings.BoolSetting(config.SocketUseSSL)
		if err != nil {
			return nil, err
		}
	}

	var serverName string
	if settings.HasSetting(config.SocketServerName) {
		serverName, err = settings.Setting(config.SocketServerName)
		if err != nil {
			return nil, err
		}
	}

	insecureSkipVerify := false
	if settings.HasSetting(config.SocketInsecureSkipVerify) {
		insecureSkipVerify, err = settings.BoolSetting(config.SocketInsecureSkipVerify)
		if err != nil {
			return nil, err
		}
	}

	if !settings.HasSetting(config.SocketPrivateKeyFile) &&
		!settings.HasSetting(config.SocketCertificateFile) &&
		!settings.HasSetting(config.SocketPrivateKeyBytes) &&
		!settings.HasSetting(config.SocketCertificateBytes) {
		if !allowSkipClientCerts {
			return nil, nil
		}
	}

	tlsConfig := defaultTLSConfig()
	tlsConfig.ServerName = serverName
	tlsConfig.InsecureSkipVerify = insecureSkipVerify
	if err = setMinVersionExplicit(settings, tlsConfig); err != nil {
		return nil, err
	}
	if err = setCurvePreferences(settings, tlsConfig); err != nil {
		return nil, err
	}

	if settings.HasSetting(config.SocketPrivateKeyFile) || settings.HasSetting(config.SocketCertificateFile) {

		var privateKeyFile string
		var certificateFile string

		privateKeyFile, err = settings.Setting(config.SocketPrivateKeyFile)
		if err != nil {
			return nil, err
		}

		certificateFile, err = settings.Setting(config.SocketCertificateFile)
		if err != nil {
			return nil, err
		}

		tlsConfig.Certificates = make([]tls.Certificate, 1)

		if tlsConfig.Certificates[0], err = tls.LoadX509KeyPair(certificateFile, privateKeyFile); err != nil {
			return nil, fmt.Errorf("failed to load key pair: %w", err)
		}
	} else if settings.HasSetting(config.SocketPrivateKeyBytes) || settings.HasSetting(config.SocketCertificateBytes) {
		privateKeyBytes, err := settings.RawSetting(config.SocketPrivateKeyBytes)
		if err != nil {
			return nil, err
		}

		certificateBytes, err := settings.RawSetting(config.SocketCertificateBytes)
		if err != nil {
			return nil, err
		}

		tlsConfig.Certificates = make([]tls.Certificate, 1)

		certificate, err := tls.X509KeyPair(certificateBytes, privateKeyBytes)
		if err != nil {
			return nil, fmt.Errorf("failed to parse key pair: %w", err)
		}

		tlsConfig.Certificates[0] = certificate
	}

	if !allowSkipClientCerts {
		tlsConfig.ClientAuth = tls.RequireAndVerifyClientCert
	}

	if !settings.HasSetting(config.SocketCAFile) && !settings.HasSetting(config.SocketCABytes) {
		return tlsConfig, nil
	}

	certPool := x509.NewCertPool()
	if settings.HasSetting(config.SocketCAFile) {
		caFile, err := settings.Setting(config.SocketCAFile)
		if err != nil {
			return nil, err
		}

		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("failed to read CA bundle: %w", err)
		}

		if !certPool.AppendCertsFromPEM(pem) {
			err = fmt.Errorf("failed to parse %v", caFile)
			return nil, err
		}
	} else {
		caBytes, err := settings.RawSetting(config.SocketCABytes)
		if err != nil {
			return nil, err
		}

		if !certPool.AppendCertsFromPEM(caBytes) {
			err = errors.New("failed to parse CA bundle from raw bytes")
			return nil, err
		}
	}

	tlsConfig.RootCAs = certPool
	tlsConfig.ClientCAs = certPool

	return tlsConfig, nil
}

func defaultTLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
	}
}

func setMinVersionExplicit(settings *SessionSettings, tlsConfig *tls.Config) error {
	if !settings.HasSetting(config.SocketMinimumTLSVersion) {
		return nil
	}

	minVersion, err := settings.Setting(config.SocketMinimumTLSVersion)
	if err != nil {
		return err
	}

	switch minVersion {
	case "TLS12":
		tlsConfig.MinVersion = tls.VersionTLS12
	case "TLS13":
		tlsConfig.MinVersion = tls.VersionTLS13
	default:
		return IncorrectFormatForSetting{Setting: config.SocketMinimumTLSVersion, Value: []byte(minVersion)}
	}

	return nil
}

// curvesByName are the key exchange groups SocketCurvePreferences accepts,
// keyed by the name tls.CurveID.String gives them.
var curvesByName = map[string]tls.CurveID{
	tls.X25519MLKEM768.String():     tls.X25519MLKEM768,
	tls.SecP256r1MLKEM768.String():  tls.SecP256r1MLKEM768,
	tls.SecP384r1MLKEM1024.String(): tls.SecP384r1MLKEM1024,
	tls.X25519.String():             tls.X25519,
	tls.CurveP256.String():          tls.CurveP256,
	tls.CurveP384.String():          tls.CurveP384,
	tls.CurveP521.String():          tls.CurveP521,
}

// isPostQuantum reports whether curve is a hybrid post-quantum key exchange,
// which only TLS 1.3 supports.
func isPostQuantum(curve tls.CurveID) bool {
	switch curve {
	case tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024:
		return true
	}
	return false
}

// connectionStater is implemented by *tls.Conn, and by any wrapper of one
// that exposes its connection state, such as a connection returned by a
// custom NewListenerCallback.
type connectionStater interface {
	ConnectionState() tls.ConnectionState
}

// warnIfNotPostQuantum logs a warning to log if conn is a TLS connection whose
// handshake has completed without post-quantum key exchange. A connection that
// does not expose its TLS state is not checked.
func warnIfNotPostQuantum(log Log, conn net.Conn) {
	stater, ok := conn.(connectionStater)
	if !ok {
		return
	}
	state := stater.ConnectionState()
	if !state.HandshakeComplete {
		return
	}
	if state.Version >= tls.VersionTLS13 && isPostQuantum(state.CurveID) {
		return
	}

	keyExchange := "none"
	if state.CurveID != 0 {
		keyExchange = state.CurveID.String()
	}
	log.OnEventf("Warning: TLS connection does not use post-quantum key exchange (version %s, key exchange %s, cipher suite %s); set %s to require it",
		tls.VersionName(state.Version), keyExchange, tls.CipherSuiteName(state.CipherSuite), config.SocketCurvePreferences)
}

// setCurvePreferences sets tlsConfig.CurvePreferences from
// SocketCurvePreferences. If the setting is absent, CurvePreferences is left
// nil, so crypto/tls uses its defaults. It must be called after
// setMinVersionExplicit.
func setCurvePreferences(settings *SessionSettings, tlsConfig *tls.Config) error {
	if !settings.HasSetting(config.SocketCurvePreferences) {
		return nil
	}

	value, err := settings.Setting(config.SocketCurvePreferences)
	if err != nil {
		return err
	}

	invalid := IncorrectFormatForSetting{Setting: config.SocketCurvePreferences, Value: []byte(value)}
	names := strings.Split(value, ",")
	curves := make([]tls.CurveID, 0, len(names))
	classical := false
	for _, name := range names {
		curve, ok := curvesByName[strings.TrimSpace(name)]
		if !ok {
			return invalid
		}
		curves = append(curves, curve)
		classical = classical || !isPostQuantum(curve)
	}

	// TLS 1.2 has no post-quantum key exchange, so a list without a classical
	// group could never complete a TLS 1.2 handshake.
	if !classical && tlsConfig.MinVersion < tls.VersionTLS13 {
		return fmt.Errorf("%s=%s allows only post-quantum key exchange, which needs %s=TLS13",
			config.SocketCurvePreferences, value, config.SocketMinimumTLSVersion)
	}

	tlsConfig.CurvePreferences = curves
	return nil
}
