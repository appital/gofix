package gofix

import (
	"context"
	"errors"
	"fmt"
	"os"
)

// SettingsSource loads the settings an Acceptor or Initiator runs with, for
// example from a file or a database. The engine calls it from Run, to load the
// settings it starts with, and from each Reload, passing the context it was
// given, so a SettingsSource may block and may fail. It is never called from
// NewAcceptor or NewInitiator.
//
// The engine copies the Settings a SettingsSource returns, so a SettingsSource
// may return the same Settings each time and change them between calls, but not
// while the engine is calling it.
//
// A SettingsSource should only read the settings and return them, and must not
// change anything outside the engine, for example by marking sessions in a
// database as applied. Returning settings does not mean the engine will use
// them: Run and Reload may reject them, for example because of a bad setting or
// a port in use, or give up because their context is done, and then leave the
// engine as it was. The engine may also call a SettingsSource any number of
// times, since Run can be retried and Reload called whenever the caller likes.
// Anything that should follow a change of settings belongs with the caller of
// Run or Reload, once it has their result.
//
// A SettingsSource that may block should return once ctx is done. Reload holds
// a lock while it calls the SettingsSource, and Run waits for a Reload in
// progress before it shuts the engine down, so a SettingsSource that never
// returns keeps other Reloads waiting and keeps Run from returning.
type SettingsSource func(ctx context.Context) (*Settings, error)

// StaticSettings returns a SettingsSource that always returns settings, for
// settings that are already loaded. Reload applies the changes made to
// settings since the engine last loaded them, so if they never change it
// leaves the engine as it is.
func StaticSettings(settings *Settings) SettingsSource {
	return func(context.Context) (*Settings, error) {
		return settings, nil
	}
}

// FileSettings returns a SettingsSource that reads the settings file at path
// with ParseSettings each time it is called. Run therefore reports a file that
// is missing or cannot be parsed, and Reload applies the changes made to the
// file since it was last read. It returns ctx's error, without reading the
// file, if ctx is already done.
func FileSettings(path string) SettingsSource {
	return func(ctx context.Context) (*Settings, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()

		settings, err := ParseSettings(f)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		return settings, nil
	}
}

var (
	errNilSettingsSource = errors.New("SettingsSource is nil")
	errNilSettings       = errors.New("SettingsSource returned nil Settings")
)

// load calls the source, and returns a copy of the Settings it returns, or an
// error if it fails or returns no Settings. The engine compares the settings
// each Reload loads with those it last loaded, so it must not share them with
// the source, which may change them.
func (s SettingsSource) load(ctx context.Context) (*Settings, error) {
	settings, err := s(ctx)
	if err != nil {
		return nil, fmt.Errorf("loading settings: %w", err)
	}
	if settings == nil {
		return nil, fmt.Errorf("loading settings: %w", errNilSettings)
	}
	return settings.clone(), nil
}
