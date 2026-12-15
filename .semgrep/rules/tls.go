// Rule tests for tls.yaml. The go tool ignores directories whose names start
// with a dot, so this file is never built.
package rules

import "crypto/tls"

func insecureSkipVerify(settingValue bool) {
	// ruleid: gofix-tls-insecure-skip-verify
	_ = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: true}

	cfg := &tls.Config{}
	// ruleid: gofix-tls-insecure-skip-verify
	cfg.InsecureSkipVerify = true

	// ok: gofix-tls-insecure-skip-verify
	cfg.InsecureSkipVerify = settingValue

	// ok: gofix-tls-insecure-skip-verify
	_ = &tls.Config{InsecureSkipVerify: false}
}

func oldVersions() {
	// ruleid: gofix-tls-version-below-1.2
	_ = &tls.Config{MinVersion: tls.VersionTLS10}

	// ruleid: gofix-tls-version-below-1.2
	_ = &tls.Config{MinVersion: tls.VersionTLS11}

	// ruleid: gofix-tls-version-below-1.2
	_ = &tls.Config{MinVersion: tls.VersionSSL30}

	// ok: gofix-tls-version-below-1.2
	_ = &tls.Config{MinVersion: tls.VersionTLS12}
}

func cipherSuites() {
	var ids []uint16
	// ruleid: gofix-tls-insecure-cipher-suites
	for _, suite := range tls.InsecureCipherSuites() {
		ids = append(ids, suite.ID)
	}

	// ok: gofix-tls-insecure-cipher-suites
	for _, suite := range tls.CipherSuites() {
		ids = append(ids, suite.ID)
	}
	_ = ids
}
